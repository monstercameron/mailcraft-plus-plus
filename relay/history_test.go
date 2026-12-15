// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

func datedRow(uid imap.UID, when time.Time, size int64, flags ...imap.Flag) entry {
	head := fmt.Sprintf(
		"From: Sender <%d@example.org>\r\nTo: Owner <%s>\r\nSubject: Mail %d\r\nDate: %s\r\nMessage-ID: <m-%d@example.org>\r\n\r\n",
		uid, snapshotOwner, uid, when.UTC().Format(time.RFC1123Z), uid,
	)
	return entry{UID: uid, Size: size, Flags: flags, Header: []byte(head)}
}

func TestHistoryCountSortedByDateAndDisconnectedCache(t *testing.T) {
	s, _ := fixture(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	// UIDs intentionally out of date order (restored old mail with high UID, plus future-dated mail).
	rows := []entry{
		datedRow(600, now.AddDate(0, 0, 10), 1024),              // future-dated (+10d) -> excluded by finite Until, included by All
		datedRow(550, now.Add(time.Second), 1024),               // future-dated (+1s) -> excluded by Until == now
		datedRow(500, now.AddDate(0, 0, -400), 1024),            // > 365d
		datedRow(400, now.AddDate(0, 0, -2), 1024, "\\Draft"),   // draft in Gmail -> excluded
		datedRow(300, now.AddDate(0, 0, -3), 1024),              // 3d ago, already filed locally -> excluded
		datedRow(250, now, 1024),                                // exact Until boundary -> included
		datedRow(200, now.AddDate(0, 0, -5), 1024),              // 5d ago, cached body
		datedRow(150, now.AddDate(0, 0, -20), 1024),             // 20d ago, missing body
		datedRow(100, now.AddDate(0, 0, -60), browserLimit+100), // 60d ago, >8MiB oversized header-only (not genuinely cached)
		datedRow(50, now.AddDate(0, 0, -200), 1024),             // 200d ago, cached body
	}
	published(t, s, 12, rows)

	// Cache bodies for UID 250, UID 200 and UID 50 while Gmail worker is disconnected (w == nil).
	acct := accountID(snapshotOwner)
	for _, uid := range []imap.UID{250, 200, 50} {
		if err := s.store.putMail(bodyID(acct, 12, uid), []byte("cached body")); err != nil {
			t.Fatal(err)
		}
	}

	// Mark UID 300 as locally filed out of INBOX via pending Move.
	mb := `{"accounts":[{"id":1,"email":"test@example.org"}],"folders":[{"id":2,"account":1,"kind":"inbox","uidValidity":12},{"id":3,"account":1,"kind":"custom"}],` +
		`"messages":{"9":{"id":9,"account":1,"folder":3,"date":1797000000}},"pending":[{"move":{"account":1,"message":9,"uid":300,"from":"INBOX","to":3}}],"nextId":10}`
	if _, err := s.store.db.Exec("INSERT INTO documents VALUES(?,?,?,1)", "mailbox", "r1", s.store.seal("doc/mailbox/r1", []byte(mb))); err != nil {
		t.Fatal(err)
	}

	check := func(since, until int64, wantEligible, wantCached, wantOversized, wantMissing int) {
		t.Helper()
		req, _ := json.Marshal(map[string]any{"Email": snapshotOwner, "Validity": 12, "Since": since, "Until": until})
		raw := mailCall(t, s, "history-count", string(req), 200)
		var got historyCount
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Validity != 12 || got.TotalIndex != len(rows) || got.Connected ||
			got.Eligible != wantEligible || got.Cached != wantCached || got.Oversized != wantOversized || got.Missing != wantMissing ||
			got.Cached+got.Oversized+got.Missing != got.Eligible {
			t.Fatalf("since=%d until=%d got %+v want eligible=%d cached=%d oversized=%d missing=%d",
				since, until, got, wantEligible, wantCached, wantOversized, wantMissing)
		}
	}

	untilNow := now.Unix()
	check(now.AddDate(0, 0, -7).Unix(), untilNow, 2, 2, 0, 0)   // UID 250 (exact now), 200 (future 600 & 550 excluded!)
	check(now.AddDate(0, 0, -30).Unix(), untilNow, 3, 2, 0, 1)  // + UID 150
	check(now.AddDate(0, 0, -90).Unix(), untilNow, 4, 2, 1, 1)  // + UID 100 (>8MiB oversized, NOT counted in Cached!)
	check(now.AddDate(0, 0, -365).Unix(), untilNow, 5, 3, 1, 1) // + UID 50
	check(0, 0, 8, 3, 1, 4)                                     // All: includes future 600, 550 and old 500

	// Verify gmail-history-batch enforces the same inclusive [Since, Until] window, excluding future-dated UIDs 600 & 550.
	batchReq, _ := json.Marshal(map[string]any{
		"Email": snapshotOwner, "Validity": 12, "Since": now.AddDate(0, 0, -7).Unix(), "Until": untilNow,
		"Page": 0, "Limit": 32, "KnownUIDs": []uint32{},
	})
	var gotBatch historyBatch
	if err := json.Unmarshal(mailCall(t, s, "history-batch", string(batchReq), 200), &gotBatch); err != nil {
		t.Fatal(err)
	}
	if len(gotBatch.Rows) != 2 || gotBatch.Rows[0].UID != 250 || gotBatch.Rows[1].UID != 200 || !gotBatch.Done {
		t.Fatalf("7d batch leaked future-dated mail or missed boundary: %+v", gotBatch)
	}

	// Cached body is served even when Gmail worker is disconnected; oversized returns 413; missing body returns 409.
	mailCall(t, s, "message", `{"Email":"test@example.org","Validity":12,"UID":200}`, 200)
	mailCall(t, s, "message", `{"Email":"test@example.org","Validity":12,"UID":100}`, 413)
	mailCall(t, s, "message", `{"Email":"test@example.org","Validity":12,"UID":150}`, 409)

	// Mismatched epoch returns 409; invalid inputs return 400 (including negative Until and Until < Since).
	mailCall(t, s, "history-count", `{"Email":"test@example.org","Validity":13,"Since":0}`, 409)
	mailCall(t, s, "history-count", `{"Email":"test@example.org","Validity":0,"Since":0}`, 400)
	mailCall(t, s, "history-count", `{"Email":"test@example.org","Validity":12,"Since":-1}`, 400)
	mailCall(t, s, "history-count", `{"Email":"test@example.org","Validity":12,"Since":100,"Until":-1}`, 400)
	mailCall(t, s, "history-count", `{"Email":"test@example.org","Validity":12,"Since":200,"Until":100}`, 400)
	mailCall(t, s, "history-batch", `{"Email":"test@example.org","Validity":12,"Since":200,"Until":100,"Page":0,"Limit":10}`, 400)
}

func TestHistoryBatchBoundedMultiPageAndSafeMerge(t *testing.T) {
	s, _ := fixture(t)
	baseTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	// Build 420 dated messages (3 pages: 0..199, 200..399, 400..419).
	// Store page 0 and page 1 in SQLite mailbox; leave page 2 only in Gmail index.
	rows := make([]entry, 0, 420)
	messages := map[uint64]json.RawMessage{}
	for i := 420; i >= 1; i-- {
		when := baseTime.Add(time.Duration(i) * time.Minute)
		rows = append(rows, datedRow(imap.UID(i), when, 512))
		if i > 20 { // UIDs 420..21 (first 400 newest) are already stored in SQLite mailbox
			messages[uint64(i)] = json.RawMessage(fmt.Sprintf(
				`{"id":%d,"account":1,"folder":2,"uid":%d,"date":%d,"received":%d}`,
				i, i, when.Unix(), when.Unix(),
			))
		}
	}
	published(t, s, 9, rows)

	initialDoc, err := json.Marshal(map[string]any{
		"accounts": []map[string]any{{"id": 1, "email": snapshotOwner}},
		"folders":  []inboxFolder{{ID: 2, Account: 1, Kind: "inbox", UIDValidity: 9}, {ID: 3, Account: 1, Kind: "custom"}},
		"messages": messages,
		"nextId":   1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec("INSERT INTO documents VALUES(?,?,?,1)", "mailbox", "v1", s.store.seal("doc/mailbox/v1", initialDoc)); err != nil {
		t.Fatal(err)
	}

	// Browser is on page 0: knows UIDs 420..221 (200 items).
	page0Known := make([]uint32, 0, 200)
	for uid := uint32(420); uid >= 221; uid-- {
		page0Known = append(page0Known, uid)
	}
	var cursor *historyCursor
	seen := map[imap.UID]bool{}

	// Walk page 0 in bounded batches of 32 until NextPage == 1.
	for {
		body := map[string]any{"Email": snapshotOwner, "Validity": 9, "Since": 0, "Page": 0, "Limit": 32, "KnownUIDs": page0Known}
		if cursor != nil {
			body["CursorDate"] = cursor.Date
			body["CursorUID"] = cursor.UID
		}
		req, _ := json.Marshal(body)
		raw := mailCall(t, s, "history-batch", string(req), 200)
		var batch historyBatch
		if err := json.Unmarshal(raw, &batch); err != nil {
			t.Fatal(err)
		}
		if len(batch.Rows) != 0 || len(batch.ReadyUIDs) > 32 {
			t.Fatalf("page 0 should use ReadyUIDs only and stay bounded: rows=%d ready=%d", len(batch.Rows), len(batch.ReadyUIDs))
		}
		for _, uid := range batch.ReadyUIDs {
			if seen[uid] {
				t.Fatalf("duplicate UID %d", uid)
			}
			seen[uid] = true
		}
		if batch.NextCursor != nil {
			cursor = batch.NextCursor
		}
		if batch.NextPage != nil {
			if *batch.NextPage != 1 {
				t.Fatalf("expected NextPage=1, got %d", *batch.NextPage)
			}
			break
		}
		if batch.Done {
			t.Fatal("ended prematurely on page 0")
		}
	}
	if len(seen) != 200 {
		t.Fatalf("expected 200 page-0 UIDs, got %d", len(seen))
	}

	// Critical safety check: while still on page 0, calling again at cursor (start of page 1,
	// which IS in SQLite off-page!) must NEVER return Rows (would cause duplicate IDs / 412).
	reqOffPage, _ := json.Marshal(map[string]any{
		"Email": snapshotOwner, "Validity": 9, "Since": 0, "Page": 0, "Limit": 32,
		"CursorDate": cursor.Date, "CursorUID": cursor.UID, "KnownUIDs": page0Known,
	})
	var offBatch historyBatch
	if err := json.Unmarshal(mailCall(t, s, "history-batch", string(reqOffPage), 200), &offBatch); err != nil {
		t.Fatal(err)
	}
	if len(offBatch.Rows) != 0 || len(offBatch.ReadyUIDs) != 0 || offBatch.NextPage == nil || *offBatch.NextPage != 1 {
		t.Fatalf("off-page SQLite record leaked into page 0 batch: %+v", offBatch)
	}

	// Now navigate cleanly to page 2 (UIDs 20..1, not in SQLite yet) and verify bounded Rows load & merge cleanly.
	curBeforePage2 := historyCursor{Date: baseTime.Add(21 * time.Minute).Unix(), UID: 21}
	reqPage2, _ := json.Marshal(map[string]any{
		"Email": snapshotOwner, "Validity": 9, "Since": 0, "Page": 2, "Limit": 12,
		"CursorDate": curBeforePage2.Date, "CursorUID": curBeforePage2.UID, "KnownUIDs": []uint32{},
	})
	var p2First historyBatch
	if err := json.Unmarshal(mailCall(t, s, "history-batch", string(reqPage2), 200), &p2First); err != nil {
		t.Fatal(err)
	}
	if len(p2First.Rows) != 12 || p2First.Rows[0].UID != 20 || p2First.Rows[11].UID != 9 || p2First.Done {
		t.Fatalf("unexpected first page-2 batch: len=%d done=%v", len(p2First.Rows), p2First.Done)
	}

	// Verify project + merge on page 2 with those new rows preserves all 400 off-page messages intact.
	view, err := project(initialDoc, "v1", 2)
	if err != nil {
		t.Fatal(err)
	}
	pageDoc, err := parseDoc(view.body)
	if err != nil {
		t.Fatal(err)
	}
	nextID := uint64(1000)
	for _, r := range p2First.Rows {
		pageDoc.messages[nextID] = json.RawMessage(fmt.Sprintf(`{"id":%d,"account":1,"folder":2,"uid":%d,"date":%d}`, nextID, r.UID, baseTime.Unix()))
		nextID++
	}
	pageDoc.fields["nextId"] = json.RawMessage(fmt.Sprintf("%d", nextID))
	editedBody, err := pageDoc.encode(pageDoc.messages)
	if err != nil {
		t.Fatal(err)
	}
	_, merged, err := view.merge(editedBody)
	if err != nil {
		t.Fatalf("merge failed on page 2 bounded batch: %v", err)
	}
	full, err := parseDoc(merged)
	if err != nil || len(full.messages) != 412 {
		t.Fatalf("expected 412 total messages after page-2 merge, got %d err=%v", len(full.messages), err)
	}
}

func TestProjectPinsNeuralHistoryPendingAndPreservesOldSnapshots(t *testing.T) {
	messages := map[uint64]mailboxMessage{}
	for i := 450; i >= 1; i-- {
		messages[uint64(i)] = mailboxMessage{ID: uint64(i), Account: 1, Folder: 2, UID: uint32(i), Date: int64(i)}
	}
	// Old snapshot without neuralHistory still projects and merges identically.
	oldData, err := json.Marshal(map[string]any{
		"folders":  []inboxFolder{{ID: 2, Account: 1, Kind: "inbox", UIDValidity: 10}},
		"messages": messages,
		"nextId":   500,
	})
	if err != nil {
		t.Fatal(err)
	}
	oldView, err := project(oldData, "rev0", 0)
	if err != nil || len(oldView.visible) != 200 || oldView.visible[12] {
		t.Fatalf("old snapshot projection broke: err=%v len=%d", err, len(oldView.visible))
	}

	// Snapshot with neuralHistory.pending pins off-page unfinished UIDs so reload/resume never duplicates.
	withHist, err := json.Marshal(map[string]any{
		"folders":  []inboxFolder{{ID: 2, Account: 1, Kind: "inbox", UIDValidity: 10}},
		"messages": messages,
		"nextId":   500,
		"neuralHistory": map[string]any{
			"account": 1,
			"epoch":   10,
			"page":    2,
			"state":   "paused",
			"pending": map[string]any{"12": map[string]any{"due": 0, "delay": 0}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	view, err := project(withHist, "rev1", 0)
	if err != nil || !view.visible[12] || len(view.visible) != 201 {
		t.Fatalf("neuralHistory pending UID not pinned: err=%v visible12=%v len=%d", err, view.visible[12], len(view.visible))
	}
	_, merged, err := view.merge(view.body)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseDoc(merged)
	if err != nil || len(doc.messages) != 450 {
		t.Fatalf("lost off-page messages during neuralHistory merge: err=%v count=%d", err, len(doc.messages))
	}
}

func TestHistoryRouteGuards(t *testing.T) {
	s, _ := fixture(t)
	for _, route := range []string{"/store/gmail-history-count", "/store/gmail-history-batch"} {
		for _, bad := range []string{"session", "origin", "host"} {
			req := httptest.NewRequest("POST", s.origin+route, bytes.NewReader([]byte(`{}`)))
			req.Header.Set("Origin", s.origin)
			req.Header.Set("X-Personal-Mail", "1")
			if bad != "session" {
				req.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
			}
			if bad == "origin" {
				req.Header.Set("Origin", "https://untrusted.example")
			}
			if bad == "host" {
				req.Host = "untrusted.example"
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			if w.Code != 403 {
				t.Errorf("%s %s expected 403 got %d", route, bad, w.Code)
			}
		}
	}
}
