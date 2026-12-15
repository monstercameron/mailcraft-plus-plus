// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"sort"
	"strings"

	"github.com/emersion/go-imap/v2"
)

type datedEntry struct {
	entry entry
	date  int64
}

// Match pages.go:sortedHeaders exactly (Date header descending, UID descending)
// while keeping parsed Unix timestamps for date-window queries and cursors.
func sortedDatedHeaders(rows []entry) []datedEntry {
	out := make([]datedEntry, len(rows))
	for i, m := range rows {
		var t int64
		if msg, e := mail.ReadMessage(bytes.NewReader(m.Header)); e == nil {
			if date, e := msg.Header.Date(); e == nil {
				t = date.Unix()
			}
		}
		out[i] = datedEntry{entry: m, date: t}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.date != b.date {
			return a.date > b.date
		}
		return a.entry.UID > b.entry.UID
	})
	return out
}

func hasDraftFlag(flags []imap.Flag) bool {
	for _, f := range flags {
		if strings.EqualFold(string(f), "\\Draft") {
			return true
		}
	}
	return false
}

// afterCursor reports whether (date, uid) comes strictly after (cursorDate, cursorUID)
// in date-descending, UID-descending order.
func afterCursor(date int64, uid imap.UID, cursorDate *int64, cursorUID imap.UID) bool {
	if cursorDate == nil {
		return true
	}
	if date != *cursorDate {
		return date < *cursorDate
	}
	return uid < cursorUID
}

func workerConnected(w *worker, email string, validity uint32) bool {
	if w == nil || w.auth.Email != email || w.ctx.Err() != nil {
		return false
	}
	_, idx := w.status()
	return idx != nil && idx.Validity == validity
}

type mailboxHistoryState struct {
	excluded  map[imap.UID]bool
	inboxSlot map[imap.UID]int
}

func (s *storage) historyMailboxState(ctx context.Context, email string, epoch uint32) (*mailboxHistoryState, error) {
	state := &mailboxHistoryState{
		excluded:  make(map[imap.UID]bool),
		inboxSlot: make(map[imap.UID]int),
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	_, raw, err := s.readDoc(ctx, tx, "mailbox")
	_ = tx.Rollback()
	if err != nil || len(raw) == 0 {
		return state, err
	}
	d, err := parseDoc(raw)
	if err != nil {
		return nil, err
	}
	var accounts []struct {
		ID    uint64
		Email string
	}
	if data := d.fields["accounts"]; data != nil {
		if json.Unmarshal(data, &accounts) != nil {
			return nil, errPage
		}
	}
	var ownerID uint64
	for _, a := range accounts {
		if strings.EqualFold(a.Email, email) {
			ownerID = a.ID
			break
		}
	}
	if ownerID == 0 && len(accounts) > 0 {
		return state, nil
	}
	for _, f := range d.inbox {
		if (ownerID == 0 || f.Account == ownerID) && f.UIDValidity != 0 && f.UIDValidity != epoch {
			return nil, errEpoch
		}
	}
	for i, sl := range d.slots {
		if ownerID != 0 && sl.account != ownerID {
			continue
		}
		uid := imap.UID(sl.uid)
		if sl.id == 0 {
			// Pending move or delete out of INBOX: already locally filed or deleted.
			state.excluded[uid] = true
			continue
		}
		var meta struct {
			Draft bool
		}
		if rawMsg := d.messages[sl.id]; rawMsg != nil && json.Unmarshal(rawMsg, &meta) == nil && meta.Draft {
			state.excluded[uid] = true
		}
		state.inboxSlot[uid] = i
	}
	return state, nil
}

func (s *storage) cachedBodySet(ctx context.Context, account string, validity uint32) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM gmail WHERE id LIKE ?", fmt.Sprintf("%s/%d/%%", account, validity))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	have := make(map[string]bool)
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		have[key] = true
	}
	return have, rows.Err()
}

type historyCount struct {
	Validity   uint32
	TotalIndex int
	Pages      int
	Eligible   int
	Cached     int
	Oversized  int
	Missing    int
	Connected  bool
	OldestDate int64
}

type historyCursor struct {
	Date int64
	UID  imap.UID
}

type historyBatch struct {
	Validity     uint32
	Total        int
	Rows         []entry
	Pages        int
	ReadyUIDs    []imap.UID
	NextCursor   *historyCursor
	NextPage     *int
	ReloadNeeded bool
	Done         bool
}

// POST /store/gmail-history-count { Email, Validity, Since, Until?, CursorDate?, CursorUID? }.
// Counts eligible Gmail Inbox mail in the complete date-sorted index within [Since, Until]
// without loading bodies or full Inbox into WASM.
func (s *relay) historyCount(ctx context.Context, out http.ResponseWriter, w *worker, email string, validity uint32, since, until int64, cursorDate *int64, cursorUID imap.UID) {
	if validity == 0 || since < 0 || until < 0 || (since > 0 && until > 0 && until < since) || (cursorDate != nil && cursorUID == 0) {
		out.WriteHeader(400)
		return
	}
	account := accountID(email)
	idx, err := s.store.completeIndex(ctx, account)
	if errors.Is(err, sql.ErrNoRows) {
		out.WriteHeader(204)
		return
	}
	if err != nil {
		out.WriteHeader(503)
		return
	}
	if idx.Validity != validity {
		out.WriteHeader(409)
		return
	}
	mbState, err := s.store.historyMailboxState(ctx, email, idx.Validity)
	if errors.Is(err, errEpoch) {
		out.WriteHeader(409)
		return
	}
	if err != nil {
		out.WriteHeader(503)
		return
	}
	have, err := s.store.cachedBodySet(ctx, account, idx.Validity)
	if err != nil {
		out.WriteHeader(503)
		return
	}
	sorted := sortedDatedHeaders(idx.Rows)
	pages := (len(sorted) + inboxPageSize - 1) / inboxPageSize
	reply := historyCount{
		Validity:   idx.Validity,
		TotalIndex: len(sorted),
		Pages:      pages,
		Connected:  workerConnected(w, email, idx.Validity),
	}
	for _, item := range sorted {
		if until > 0 && item.date > until {
			continue
		}
		if since > 0 && item.date < since {
			break
		}
		if !afterCursor(item.date, item.entry.UID, cursorDate, cursorUID) {
			continue
		}
		if hasDraftFlag(item.entry.Flags) || mbState.excluded[item.entry.UID] {
			continue
		}
		reply.Eligible++
		if item.entry.Size > browserLimit {
			reply.Oversized++
		} else if have[bodyID(account, idx.Validity, item.entry.UID)] {
			reply.Cached++
		} else {
			reply.Missing++
		}
		reply.OldestDate = item.date
	}
	_ = json.NewEncoder(out).Encode(reply)
}

// POST /store/gmail-history-batch { Email, Validity, Since, Until?, Page, Limit, CursorDate?, CursorUID?, KnownUIDs }.
// Returns at most Limit (<=32) eligible messages on the requested current page within [Since, Until].
// Off-page SQLite records are never returned as new Rows (preventing duplicate UIDs and merge 412 conflicts);
// instead NextPage points WASM to the exact page holding the next eligible message.
func (s *relay) historyBatch(ctx context.Context, out http.ResponseWriter, email string, validity uint32, since, until int64, page *int, limit int, cursorDate *int64, cursorUID imap.UID, known []imap.UID) {
	if validity == 0 || page == nil || *page < 0 || limit < 1 || limit > 32 || since < 0 || until < 0 || (since > 0 && until > 0 && until < since) || len(known) > 1024 || (cursorDate != nil && cursorUID == 0) {
		out.WriteHeader(400)
		return
	}
	visible := make(map[imap.UID]bool, len(known))
	for _, uid := range known {
		if uid == 0 || visible[uid] {
			out.WriteHeader(400)
			return
		}
		visible[uid] = true
	}
	account := accountID(email)
	idx, err := s.store.completeIndex(ctx, account)
	if errors.Is(err, sql.ErrNoRows) {
		out.WriteHeader(204)
		return
	}
	if err != nil {
		out.WriteHeader(503)
		return
	}
	if idx.Validity != validity {
		out.WriteHeader(409)
		return
	}
	mbState, err := s.store.historyMailboxState(ctx, email, idx.Validity)
	if errors.Is(err, errEpoch) {
		out.WriteHeader(409)
		return
	}
	if err != nil {
		out.WriteHeader(503)
		return
	}
	sorted := sortedDatedHeaders(idx.Rows)
	pages := (len(sorted) + inboxPageSize - 1) / inboxPageSize
	curPage := *page
	reply := historyBatch{
		Validity:  idx.Validity,
		Total:     len(sorted),
		Rows:      []entry{},
		Pages:     pages,
		ReadyUIDs: []imap.UID{},
	}
	var lastCursor *historyCursor
	rowBytes := 0
	stoppedEarly := false
	for i, item := range sorted {
		if until > 0 && item.date > until {
			continue
		}
		if since > 0 && item.date < since {
			break
		}
		if !afterCursor(item.date, item.entry.UID, cursorDate, cursorUID) {
			continue
		}
		if hasDraftFlag(item.entry.Flags) || mbState.excluded[item.entry.UID] {
			c := historyCursor{Date: item.date, UID: item.entry.UID}
			lastCursor = &c
			continue
		}
		count := len(reply.ReadyUIDs) + len(reply.Rows)
		if slotIdx, inMailbox := mbState.inboxSlot[item.entry.UID]; inMailbox {
			if visible[item.entry.UID] {
				if count >= limit {
					stoppedEarly = true
					break
				}
				reply.ReadyUIDs = append(reply.ReadyUIDs, item.entry.UID)
				c := historyCursor{Date: item.date, UID: item.entry.UID}
				lastCursor = &c
				continue
			}
			// Already stored in SQLite Inbox on a different view: never duplicate via Rows.
			target := slotIdx / inboxPageSize
			if target != curPage {
				reply.NextPage = &target
			} else if count == 0 {
				reply.ReloadNeeded = true
			}
			stoppedEarly = true
			break
		}
		target := i / inboxPageSize
		if target != curPage {
			reply.NextPage = &target
			stoppedEarly = true
			break
		}
		if count >= limit {
			stoppedEarly = true
			break
		}
		if len(item.entry.Header) == 0 {
			out.WriteHeader(503)
			return
		}
		if rowBytes+len(item.entry.Header) > 5<<20 && count > 0 {
			stoppedEarly = true
			break
		}
		rowBytes += len(item.entry.Header)
		reply.Rows = append(reply.Rows, item.entry)
		c := historyCursor{Date: item.date, UID: item.entry.UID}
		lastCursor = &c
	}
	reply.NextCursor = lastCursor
	reply.Done = !stoppedEarly
	_ = json.NewEncoder(out).Encode(reply)
}
