// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"sync"

	"github.com/emersion/go-imap/v2"
)

// The encrypted account record is the last *complete* read-only Inbox scan.
// This single-account cache holds at most one decoded copy, immutable once
// published. It is independent of the browser's editable mailbox revision.
type lastScan struct {
	mu       sync.Mutex
	account  string
	revision string
	value    *index
	sources  map[string]bool
}

func fingerprint(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (s *storage) completeIndex(ctx context.Context, account string) (*index, error) {
	view := &s.inbox
	view.mu.Lock()
	defer view.mu.Unlock()
	if view.value != nil && view.account == account {
		return view.value, nil
	}
	var sealed []byte
	err := s.db.QueryRowContext(ctx, "SELECT content FROM gmail WHERE id=?", account).Scan(&sealed)
	if err != nil {
		return nil, err
	}
	data, err := s.unseal("gmail/"+account, sealed)
	if err != nil {
		return nil, err
	}
	var idx index
	if len(data) > 48<<20 || json.Unmarshal(data, &idx) != nil || idx.Validity == 0 || idx.Rows == nil || len(idx.Rows) > 100000 {
		return nil, errInbox
	}
	for i, m := range idx.Rows {
		if m.UID == 0 || (i > 0 && idx.Rows[i-1].UID <= m.UID) || len(m.Header) > 256<<10 {
			return nil, errInbox
		}
	}
	idx.revision = fingerprint(data)
	view.account, view.revision, view.value, view.sources = account, idx.revision, &idx, nil
	return &idx, nil
}

// The source of an attachment is an opaque hash. Recreate membership from the
// committed encrypted snapshots, including after restart. A missing index is
// never evidence that an old download is still in Inbox.
func (s *storage) sourceCurrent(ctx context.Context, source string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM gmail WHERE length(id)=64 AND instr(id,'/')=0")
	if err != nil {
		return false, err
	}
	var accounts []string
	for rows.Next() {
		var account string
		if err := rows.Scan(&account); err != nil {
			rows.Close()
			return false, err
		}
		accounts = append(accounts, account)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, account := range accounts {
		idx, err := s.completeIndex(ctx, account)
		if err != nil {
			return false, err
		}
		view := &s.inbox
		view.mu.Lock()
		if view.value != idx {
			view.mu.Unlock()
			return false, errInbox
		}
		if view.sources == nil {
			view.sources = make(map[string]bool, len(idx.Rows))
			for _, m := range idx.Rows {
				view.sources[attKey(bodyID(account, idx.Validity, m.UID))] = true
			}
		}
		found := view.sources[source]
		view.mu.Unlock()
		if found {
			return true, nil
		}
	}
	return false, nil
}

func (idx *index) find(uid imap.UID) (entry, bool) {
	i := sort.Search(len(idx.Rows), func(i int) bool { return idx.Rows[i].UID <= uid })
	if i >= len(idx.Rows) || idx.Rows[i].UID != uid {
		return entry{}, false
	}
	return idx.Rows[i], true
}

func (s *storage) currentMessage(ctx context.Context, account string, validity uint32, uid imap.UID) int {
	idx, err := s.completeIndex(ctx, account)
	if errors.Is(err, sql.ErrNoRows) {
		return 409
	}
	if err != nil {
		return 503
	}
	if idx.Validity != validity {
		return 409
	}
	if _, found := idx.find(uid); !found {
		return 404
	}
	return 200
}

type flagUpdate struct {
	UID   imap.UID
	Flags []imap.Flag
}
type reconciliation struct {
	Revision    string
	Validity    uint32
	Total       int
	Rows        []entry
	Removed     []imap.UID
	Flags       []flagUpdate
	Reset, More bool
	Lists       *mailWindow `json:"Lists,omitempty"`
}

// POST /store/gmail-reconcile { Email, Validity, KnownUIDs, Page }. The
// requested page scopes additions only. A missing UID in a page never means
// removal. Only an explicit KnownUID absent from this full snapshot can be
// reported removed. The browser runs the native sync merge with local edits.
func (s *storage) reconcile(ctx context.Context, out http.ResponseWriter, email string, validity uint32, known []imap.UID, page *int, lists ...bool) {
	limit := 1024
	if len(lists) > 0 && lists[0] {
		limit = 1536
	}
	if len(known) > limit || (len(known) > 0 && validity == 0) || page == nil {
		out.WriteHeader(400)
		return
	}
	idx, err := s.completeIndex(ctx, accountID(email))
	if errors.Is(err, sql.ErrNoRows) {
		out.WriteHeader(204)
		return
	}
	if err != nil {
		out.WriteHeader(503)
		return
	}
	report := reconciliation{Revision: idx.revision, Validity: idx.Validity, Total: len(idx.Rows), Rows: []entry{}, Removed: []imap.UID{}, Flags: []flagUpdate{}}
	if validity != 0 && validity != idx.Validity {
		report.Reset = true
		json.NewEncoder(out).Encode(report)
		return
	}
	visible := make(map[imap.UID]bool, len(known))
	for _, uid := range known {
		if uid == 0 || visible[uid] {
			out.WriteHeader(400)
			return
		}
		visible[uid] = true
		if m, ok := idx.find(uid); ok {
			flags := m.Flags
			if flags == nil {
				flags = []imap.Flag{}
			}
			report.Flags = append(report.Flags, flagUpdate{uid, flags})
		} else {
			report.Removed = append(report.Removed, uid)
		}
	}
	var doc *mailboxDoc
	existing, err := s.knownSources(ctx, email, idx.Validity, &doc)
	if errors.Is(err, errEpoch) {
		report.Reset = true
		report.Flags = []flagUpdate{}
		report.Removed = []imap.UID{}
		json.NewEncoder(out).Encode(report)
		return
	}
	if err != nil {
		out.WriteHeader(503)
		return
	}
	start, end := bounds(*page, len(idx.Rows))
	sorted := sortedHeaders(idx.Rows)
	additions := sorted[start:end]
	if len(lists) > 0 && lists[0] && doc != nil {
		report.Lists = doc.mailWindow(idx, *page)
		if report.Lists != nil {
			// Include older unmaterialized headers even if all of the recent
			// positions were consumed by already-filed mail.
			additions = append([]entry(nil), additions...)
			for _, uids := range [][]imap.UID{report.Lists.Unread, report.Lists.Inbox, report.Lists.All} {
				for _, uid := range uids {
					if src, ok := idx.find(uid); ok {
						additions = append(additions, src)
					}
				}
			}
		}
	}
	bytes := 0
	for _, m := range additions {
		if visible[m.UID] || existing[m.UID] {
			continue
		}
		if len(m.Header) == 0 {
			out.WriteHeader(503)
			return
		}
		if len(report.Rows) >= inboxPageSize || bytes+len(m.Header) > 5<<20 {
			report.More = true
			break
		}
		bytes += len(m.Header)
		report.Rows = append(report.Rows, m)
		visible[m.UID] = true
	}
	json.NewEncoder(out).Encode(report)
}

var errEpoch = errors.New("Gmail Inbox UID validity changed")
