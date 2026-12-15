// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

func TestMailboxWindowsAcrossPages(t *testing.T) {
	idx := &index{Validity: 7}
	msgs := map[int]any{}
	for n := 210; n >= 1; n-- {
		m := map[string]any{"id": n, "uid": n, "folder": 1, "account": 1, "received": n, "read": n > 3}
		if n == 209 {
			m["uid"] = 0
			m["folder"] = 2
		}
		msgs[n] = m
		idx.Rows = append(idx.Rows, entry{UID: imap.UID(n)})
	}
	raw, err := json.Marshal(map[string]any{
		"folders":  []any{map[string]any{"id": 1, "kind": "inbox", "account": 1, "uidValidity": 7}, map[string]any{"id": 2, "kind": "custom", "account": 1}},
		"messages": msgs, "pending": []any{map[string]any{"move": source{Account: 1, UID: 209, Message: 209, From: "INBOX"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	view, err := projectIndex(raw, "start", 0, idx)
	if err != nil {
		t.Fatal(err)
	}
	first := view.full.mailWindow(idx, 0)
	second := view.full.mailWindow(idx, 1)
	if first.AllTotal != 210 || first.InboxTotal != 209 || first.UnreadTotal != 3 ||
		!slices.Equal(first.Unread, []imap.UID{3, 2, 1}) || !slices.Equal(first.All[:3], []imap.UID{210, 209, 208}) ||
		len(first.Inbox) != 200 || first.Inbox[199] != 10 || len(second.All) != 10 || second.All[0] != 10 ||
		len(second.Inbox) != 9 || len(second.Unread) != 0 || !view.visible[1] || view.visible[5] {
		t.Fatal("wrong Inbox, All Mail or off-page unread projection")
	}
	_, merged, err := view.merge(view.body)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseDoc(merged)
	if err != nil || len(doc.messages) != 210 {
		t.Fatal("off-page mail lost")
	}
	idx.Validity++
	if doc.mailWindow(idx, 0) != nil {
		t.Fatal("wrong UID epoch")
	}
}

func TestEffectiveRead(t *testing.T) {
	var m mailboxMessage
	if err := json.Unmarshal([]byte("{\"id\":1,\"folder\":1,\"synced\":{\"uid\":1,\"read\":false}}"), &m); err != nil {
		t.Fatal(err)
	}
	src := entry{UID: 1, Flags: []imap.Flag{imap.FlagSeen}}
	if !m.effectiveRead(1, src) {
		t.Fatal("Gmail read flag missed")
	}
	m.Synced.Read = true
	if m.effectiveRead(1, src) {
		t.Fatal("lost local unread change")
	}
	m.Folder = 2
	m.Synced.Read = false
	if m.effectiveRead(1, src) {
		t.Fatal("lost private filing state")
	}
}

func TestReaderWindowsAndStatus(t *testing.T) {
	s, creds := ownerFixture(t)
	readerSeed(t, s)
	token := readerCall(t, s, "login", "", creds, 204).Header().Get("X-Reader-Token")
	status := func() string { return readerCall(t, s, "status", token, "{}", 204).Header().Get("X-Reader-Snapshot") }
	page, code := s.store.readerPage(t.Context(), readerQuery{View: "all"}, "")
	if code != 200 || len(page.Rows) != 30 || page.Next != 30 || page.Rows[3].Subject != "Travel receipt" || page.Snapshot != status() {
		t.Fatalf("all mail first page or revision mismatch %d", code)
	}
	more, code := s.store.readerPage(t.Context(), readerQuery{View: "all", Snapshot: page.Snapshot, Offset: page.Next}, "")
	if code != 200 || len(more.Rows) != 13 || more.Next != 0 {
		t.Fatalf("wrong all mail continuation %d", code)
	}
	tx, err := s.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	_, raw, err := s.store.readDoc(t.Context(), tx, "mailbox")
	tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseDoc(raw)
	if err != nil {
		t.Fatal(err)
	}
	var msg map[string]any
	if err = json.Unmarshal(doc.messages[1], &msg); err != nil {
		t.Fatal(err)
	}
	msg["read"] = true
	msg["date"] = 1 // urgent, now oldest
	doc.messages[1], err = json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := doc.encode(doc.messages)
	if err != nil {
		t.Fatal(err)
	}
	rev := fmt.Sprintf("%q", fingerprint(updated))
	if _, err = s.store.db.Exec("UPDATE documents SET content=?,rev=? WHERE name='mailbox'", s.store.seal("doc/mailbox/"+rev, updated), rev); err != nil {
		t.Fatal(err)
	}
	latest := status()
	if latest == "" || latest == page.Snapshot {
		t.Fatal("mailbox-only change missed")
	}
	unread, code := s.store.readerPage(t.Context(), readerQuery{View: "unread"}, "")
	if code != 200 || len(unread.Rows) != 2 || unread.Snapshot != latest {
		t.Fatal("unread not updated")
	}
	more, code = s.store.readerPage(t.Context(), readerQuery{View: "all", Snapshot: latest, Offset: 30}, "")
	if code != 200 || len(more.Rows) != 13 || !more.Rows[12].Important {
		t.Fatal("important message promoted in All Mail")
	}
}

func TestReaderRefreshSharesWorker(t *testing.T) {
	s, creds := ownerFixture(t)
	readerCall(t, s, "refresh", "", "{}", 401)
	token := readerCall(t, s, "login", "", creds, 204).Header().Get("X-Reader-Token")
	refresh := func() string { return readerCall(t, s, "refresh", token, "{}", 204).Header().Get("X-Reader-Refresh") }
	if refresh() != "paused" {
		t.Fatal("missing worker")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := &worker{ctx: ctx, stop: cancel, finished: make(chan struct{}), refresh: make(chan struct{}, 1), snapshot: &index{}}
	close(w.finished)
	s.gmail.run = w
	go func() {
		select {
		case <-w.refresh:
			w.finishScan(w.snapshot)
		case <-ctx.Done():
		}
	}()
	if refresh() != "complete" || refresh() != "complete" || len(w.refresh) > 0 {
		t.Fatal("unnecessary second scan")
	}
	w.mu.Lock()
	w.readerScanAt = time.Time{}
	w.next = &scanTicket{done: make(chan struct{})}
	w.mu.Unlock()
	timer := time.AfterFunc(40*time.Millisecond, func() { w.finishScan(w.snapshot) })
	defer timer.Stop()
	if refresh() != "complete" || len(w.refresh) > 0 {
		t.Fatal("did not join pending scan")
	}
}
