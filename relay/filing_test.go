// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
)

func TestLearnedFiling(t *testing.T) {
	s, creds := ownerFixture(t)
	readerSeed(t, s)
	ctx := t.Context()
	token := readerCall(t, s, "login", "", creds, 204).Header().Get("X-Reader-Token")
	readerCall(t, s, "filing", token, "{}", 403)
	call := func(in filingInput, status int) any {
		t.Helper()
		r, code := s.store.filingRequest(ctx, in)
		if code != status {
			t.Fatalf("%s status %d, expected %d", in.Action, code, status)
		}
		return r
	}
	in := filingInput{Action: "options", Category: "Travel"}
	if r := call(in, 200).(filingResponse); len(r.Categories) != 1 || !slices.Contains(r.Suggestions, "team@example.org") {
		t.Fatalf("missing suggestions %+v", r)
	}
	in = filingInput{Action: "preview", Category: "Travel", Scope: "similar", UID: 1, Local: 1, Epoch: 7, Existing: true, Future: true, Phrase: "vendor"}
	preview := call(in, 200).(filingResponse)
	if preview.Matches != 1 || preview.Examples[0].Subject != "Revised vendor quote" {
		t.Fatal(preview)
	}
	in.Action = "apply"
	in.Stamp = preview.Stamp
	bad := in
	bad.Scope = "sender"
	call(bad, 409)
	bad = in
	bad.UID = 3
	bad.Local = 3
	call(bad, 409)
	bad = in
	bad.UID = 4
	bad.Local = 4
	call(bad, 409)
	bad = in
	bad.UID = 5
	bad.Local = 5
	call(bad, 409)
	bad = in
	bad.Category = "Trash"
	call(bad, 409)
	bad = in
	bad.Epoch++
	call(bad, 409)
	bad = in
	bad.Scope = "thread"
	call(bad, 422)
	bad = in
	bad.Phrase = "zzz"
	call(bad, 422)
	call(in, 200)
	call(in, 409)
	var sealed []byte
	if err := s.store.db.QueryRow("SELECT content FROM documents WHERE name=?", filingKey).Scan(&sealed); err != nil || bytes.Contains(sealed, []byte("vendor")) || bytes.Contains(sealed, []byte("team@example.org")) {
		t.Fatal("unencrypted choice", err)
	}
	sync := call(filingInput{Action: "sync"}, 200).(filingSync)
	if len(sync.Ops) != 1 || sync.Ops[0].UID != 1 || len(sync.Patterns) != 1 || sync.Patterns[0].After != 45 || len(sync.Locked) != 1 {
		t.Fatal(sync)
	}
	call(filingInput{Action: "sync", Known: sync.Stamp}, 204)
	folder := func(n int) {
		p, code := s.store.readerPage(ctx, readerQuery{View: "folder", Folder: "Travel"}, "")
		if code != 200 || len(p.Rows) != n {
			t.Fatalf("reader got %d status %d expected %d", len(p.Rows), code, n)
		}
	}
	folder(2)
	call(filingInput{Action: "undo", Stamp: preview.Stamp}, 409)
	call(filingInput{Action: "undo", Stamp: call(filingInput{Action: "options"}, 200).(filingResponse).Stamp}, 200)
	folder(1)
	sync = call(filingInput{Action: "sync"}, 200).(filingSync)
	if len(sync.Patterns)+len(sync.Ops)+len(sync.Locked) != 0 {
		t.Fatal("undo failed")
	}
	in = filingInput{Action: "preview", Scope: "sender", Sender: "team@example.org", Existing: true, Keep: true, Future: true}
	r := call(in, 200).(filingResponse)
	if r.Matches != 41 || len(r.Examples) != 5 {
		t.Fatal(r.Matches)
	}
	in.Action = "apply"
	in.Stamp = r.Stamp
	call(in, 200)
	sync = call(filingInput{Action: "sync"}, 200).(filingSync)
	call(filingInput{Action: "forget", ID: sync.Patterns[0].ID, Stamp: call(filingInput{Action: "options"}, 200).(filingResponse).Stamp}, 200)
	sync = call(filingInput{Action: "sync"}, 200).(filingSync)
	if len(sync.Locked) != 41 || len(sync.Patterns) != 0 || len(sync.Ops) != 0 {
		t.Fatal("forget changed past mail")
	}
}

// Undo arrives after the writer fetched an approval but before its PATCH.
func TestLateFilingUndo(t *testing.T) {
	s, _ := ownerFixture(t)
	readerSeed(t, s)
	ctx := t.Context()
	req := filingInput{Action: "preview", Category: "Travel", Scope: "one", UID: 1, Local: 1, Epoch: 7}
	call := func(r filingInput) any {
		t.Helper()
		v, n := s.store.filingRequest(ctx, r)
		if n != 200 {
			t.Fatal(n)
		}
		return v
	}
	req.Stamp = call(req).(filingResponse).Stamp
	req.Action = "apply"
	call(req)
	approved := call(filingInput{Action: "options"}).(filingResponse)
	call(filingInput{Action: "undo", Stamp: approved.Stamp})
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, raw, err := s.store.readDoc(ctx, tx, "mailbox")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseDoc(raw)
	if err != nil {
		t.Fatal(err)
	}
	v := pageView{full: doc}
	b, err := s.store.filingForEdit(ctx, tx, &v)
	if err != nil || !v.approved[1] {
		t.Fatal(err)
	}
	var row readerMessage
	if json.Unmarshal(doc.messages[1], &row) != nil {
		t.Fatal("missing seed")
	}
	row.Folder = 4
	row.UID = 0
	row.Categories = append(row.Categories, "Travel")
	doc.messages[1], _ = json.Marshal(row)
	doc.fields["pending"] = json.RawMessage(`[{"move":{"account":1,"message":1,"uid":1,"from":"INBOX"}}]`)
	moved, err := doc.encode(doc.messages)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.settleFiling(ctx, tx, b, moved); err != nil {
		t.Fatal(err)
	}
	c, ok := b.Choices[1]
	if !ok || !c.Undo || c.Done {
		t.Fatal("lost undo")
	}
	projectChoice(c, &row, 3, map[uint64]string{4: "Travel"})
	if row.Folder != 3 || len(row.Categories) != 1 || row.Categories[0] != "Work" {
		t.Fatal("wrong projection")
	}
	if err = s.store.settleFiling(ctx, tx, b, raw); err != nil || len(b.Choices) != 0 {
		t.Fatal("undo never settled", err)
	}
}

func TestGuidanceOnly(t *testing.T) {
	a, b := rescanFixture(t), rescanFixture(t)
	b.fields["neuralGuidance"] = json.RawMessage(`[{"account":1,"rule":8,"category":"Travel","include":"airlines"}]`)
	if q := updateRescan(a, b, rescanQueue{}, 2000); len(q.Items) > 0 || q.Due != 0 {
		t.Fatal("unexpected rescan")
	}
}
