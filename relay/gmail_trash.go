// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

var errTrashDestination = errors.New("unique special-use Trash mailbox unavailable")

type trashResult struct {
	Validity  uint32   `json:"Validity"`
	UID       imap.UID `json:"UID"`
	Revision  string   `json:"Revision"`
	Total     int      `json:"Total"`
	Refreshed bool     `json:"Refreshed"`
}

func hasMailboxAttr(attrs []imap.MailboxAttr, want imap.MailboxAttr) bool {
	for _, attr := range attrs {
		if strings.EqualFold(string(attr), string(want)) {
			return true
		}
	}
	return false
}

// Discover the unique selectable IMAP special-use \Trash mailbox. Never guess
// by localized name and never target INBOX or a non-selectable mailbox.
func specialUseTrash(boxes []*imap.ListData) (string, error) {
	var found string
	for _, box := range boxes {
		if box == nil || !hasMailboxAttr(box.Attrs, imap.MailboxAttrTrash) {
			continue
		}
		if hasMailboxAttr(box.Attrs, imap.MailboxAttrNoSelect) || hasMailboxAttr(box.Attrs, imap.MailboxAttrNonExistent) {
			continue
		}
		name := box.Mailbox
		if name == "" || strings.EqualFold(name, "INBOX") || strings.ContainsAny(name, "\x00\r\n") {
			continue
		}
		if found == "" {
			found = name
		} else if found != name {
			return "", errTrashDestination
		}
	}
	if found == "" {
		return "", errTrashDestination
	}
	return found, nil
}

func (s *relay) requestWorkerRefresh(w *worker) *scanTicket {
	g := &s.gmail
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.run != w || w == nil || w.ctx.Err() != nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.next == nil {
		w.next = &scanTicket{done: make(chan struct{})}
		select {
		case w.refresh <- struct{}{}:
		default:
		}
		s.log().syncRefresh()
	}
	return w.next
}

// Refresh the authoritative Inbox index after UID MOVE succeeds. If an
// already-in-flight scan finishes first with the old UID still present, wait
// for the subsequent scan that observes the post-move Inbox.
func (s *relay) refreshAfterTrash(ctx context.Context, w *worker, validity uint32, uid imap.UID) (*index, bool) {
	wait := min(s.gmail.getStartTimeout(), 30*time.Second)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for attempt := 0; attempt < 2; attempt++ {
		ticket := s.requestWorkerRefresh(w)
		if ticket == nil {
			return nil, false
		}
		select {
		case <-ticket.done:
		case <-ctx.Done():
			return nil, false
		case <-w.ctx.Done():
			return nil, false
		case <-timer.C:
			return nil, false
		}
		idx := ticket.value
		if idx == nil {
			continue
		}
		if idx.Validity != validity {
			return nil, false
		} else {
			if _, stillPresent := idx.find(uid); stillPresent {
				continue
			}
		}
		return idx, true
	}
	return nil, false
}

// POST /store/gmail-trash { Email, Validity, UID }.
// User-confirmed single-message move from Gmail INBOX to the server's unique
// special-use \Trash mailbox using IMAP UID MOVE only. Never expunges, sets
// flags, touches unrelated UIDs, or mutates local mailbox documents.
func (s *relay) trashGmail(out http.ResponseWriter, r *http.Request, w *worker, email string, validity uint32, uid imap.UID) {
	if validity == 0 || uid == 0 {
		out.WriteHeader(400)
		return
	}
	if w == nil || w.auth.Email != email || w.ctx.Err() != nil {
		out.WriteHeader(409)
		return
	}
	_, live := w.status()
	if live == nil || live.Validity != validity {
		out.WriteHeader(409)
		return
	}
	if _, found := live.find(uid); !found {
		out.WriteHeader(404)
		return
	}
	account := accountID(email)
	if status := s.store.currentMessage(r.Context(), account, validity, uid); status != 200 {
		out.WriteHeader(status)
		return
	}

	if status := s.moveUIDToTrash(r.Context(), w, validity, uid); status != 200 {
		out.WriteHeader(status)
		return
	}

	result := trashResult{Validity: validity, UID: uid}
	if idx, ok := s.refreshAfterTrash(r.Context(), w, validity, uid); ok && idx != nil {
		result.Revision = idx.revision
		result.Total = len(idx.Rows)
		result.Refreshed = true
	}
	_ = json.NewEncoder(out).Encode(result)
}

func (s *relay) moveUIDToTrash(parent context.Context, w *worker, validity uint32, uid imap.UID) int {
	ctx, stop := context.WithTimeout(parent, 45*time.Second)
	defer stop()
	end := context.AfterFunc(w.ctx, stop)
	defer end()

	conn, err := s.mailDial(ctx, s.imap)
	if err != nil {
		return 503
	}
	abort := context.AfterFunc(ctx, func() { conn.Close() })
	defer abort()

	c := imapclient.New(conn, nil)
	defer c.Close()

	if err = c.WaitGreeting(); err != nil {
		return 503
	}
	if err = c.Login(w.auth.Email, w.auth.Password).Wait(); err != nil {
		var status *imap.Error
		if errors.As(err, &status) && status.Type == imap.StatusResponseTypeNo {
			return 409
		}
		return 503
	}

	// Refuse unless the server explicitly advertises MOVE or IMAP4rev2 so
	// go-imap/v2 can never fall back to COPY + STORE \Deleted + EXPUNGE.
	caps, err := c.Capability().Wait()
	if err != nil {
		return 503
	}
	if caps == nil || (!caps.Has(imap.CapMove) && !caps.Has(imap.CapIMAP4rev2)) {
		return 502
	}

	var listOpts *imap.ListOptions
	if caps.Has(imap.CapSpecialUse) && (caps.Has(imap.CapIMAP4rev2) || caps.Has(imap.CapListExtended)) {
		listOpts = &imap.ListOptions{ReturnSpecialUse: true}
	}
	boxes, err := c.List("", "*", listOpts).Collect()
	if err != nil {
		return 502
	}
	trashBox, err := specialUseTrash(boxes)
	if err != nil {
		return 502
	}

	sel, err := c.Select("INBOX", nil).Wait()
	if err != nil || sel == nil || sel.UIDValidity == 0 || sel.NumMessages > 100000 {
		return 502
	}
	if sel.UIDValidity != validity {
		return 409
	}

	// Confirm the exact UID is still present in live INBOX before UID MOVE.
	msgs, err := c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true}).Collect()
	if err != nil {
		if ctx.Err() != nil {
			return 503
		}
		return 502
	}
	if len(msgs) == 0 {
		return 404
	}
	if len(msgs) != 1 || msgs[0].UID != uid {
		return 502
	}
	if w.ctx.Err() != nil || ctx.Err() != nil || !c.Caps().Has(imap.CapMove) {
		return 409
	}

	// Single-UID IMAP UID MOVE only (guaranteed by UIDSet + MOVE/IMAP4rev2 check).
	if _, err = c.Move(imap.UIDSetNum(uid), trashBox).Wait(); err != nil {
		if ctx.Err() != nil {
			return 503
		}
		return 502
	}
	return 200
}
