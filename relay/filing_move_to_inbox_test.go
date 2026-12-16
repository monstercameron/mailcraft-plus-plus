// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
)

func enrollFilingDevice(t *testing.T, s *relay, creds string) (token, deviceID string, key *ecdsa.PrivateKey) {
	t.Helper()
	var err error
	key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", s.origin+readerLogin, strings.NewReader(creds))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", s.origin)
	r.Header.Set("X-Personal-Mail", "1")
	r.Header.Set("X-Reader-Key", base64.StdEncoding.EncodeToString(raw))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 204 {
		t.Fatalf("enroll returned %d", w.Code)
	}
	return w.Header().Get("X-Reader-Token"), w.Header().Get("X-Reader-Device"), key
}

func signedFilingCall(t *testing.T, s *relay, token, deviceID string, key *ecdsa.PrivateKey, body string, sign bool, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", s.origin+"/reader/v1/filing", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", s.origin)
	r.Header.Set("X-Personal-Mail", "1")
	r.Header.Set("Authorization", "Bearer "+token)
	if sign {
		digest := sha256.Sum256([]byte("MailCraft filing v1\n" + s.origin + "\n" + deviceID + "\n" + body))
		sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("X-Filing-Signature", base64.StdEncoding.EncodeToString(sig))
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("filing call %s returned %d, want %d", body, w.Code, want)
	}
	return w
}

func readerIDFor(email string, validity, uid uint32) string {
	return fingerprint([]byte("reader/" + bodyID(accountID(email), validity, imap.UID(uid))))
}

func TestMoveFiledMailToInboxSigned(t *testing.T) {
	s, creds := ownerFixture(t)
	readerSeed(t, s)
	ctx := t.Context()
	token, deviceID, key := enrollFilingDevice(t, s, creds)

	// Locate already-filed message UID 4 ("Travel receipt") via reader API.
	travelPage, code := s.store.readerPage(ctx, readerQuery{View: "folder", Folder: "Travel"}, "")
	if code != 200 || len(travelPage.Rows) != 1 || travelPage.Rows[0].Subject != "Travel receipt" {
		t.Fatalf("unexpected initial travel folder: code=%d rows=%+v", code, travelPage.Rows)
	}
	filedID := travelPage.Rows[0].ID

	// 1. Options on already-filed mail returns Folder and message metadata.
	w := signedFilingCall(t, s, token, deviceID, key, `{"Action":"options","ID":"`+filedID+`"}`, false, 200)
	var opt filingResponse
	if err := json.Unmarshal(w.Body.Bytes(), &opt); err != nil {
		t.Fatal(err)
	}
	if opt.Folder != "Travel" || opt.Sender != "team@example.org" || opt.Subject != "Travel receipt" {
		t.Fatalf("unexpected options for filed mail: %+v", opt)
	}

	// 2. Reject any non-single-message or non-Inbox filing attempts on filed mail.
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"Action":"preview","ID":"` + filedID + `","Scope":"one","Category":"Travel","Keep":false}`, 409},
		{`{"Action":"preview","ID":"` + filedID + `","Scope":"one","Category":"Travel","Keep":true}`, 409},
		{`{"Action":"preview","ID":"` + filedID + `","Scope":"sender","Keep":true}`, 400},
		{`{"Action":"preview","ID":"` + filedID + `","Scope":"thread","Keep":true}`, 400},
		{`{"Action":"preview","ID":"` + filedID + `","Scope":"similar","Keep":true,"Phrase":"receipt"}`, 400},
		{`{"Action":"preview","ID":"` + filedID + `","Scope":"one","Keep":true,"Existing":true}`, 400},
		{`{"Action":"preview","ID":"` + filedID + `","Scope":"one","Keep":true,"Future":true}`, 400},
		{`{"Action":"preview","ID":"` + filedID + `","Scope":"one","Keep":true,"Phrase":"receipt"}`, 400},
		{`{"Action":"preview","ID":"` + filedID + `","Scope":"one","Keep":true,"Sender":"team@example.org"}`, 400},
		{`{"Action":"preview","UID":4,"Local":4,"Epoch":7,"Scope":"one","Keep":true}`, 403},
	} {
		signedFilingCall(t, s, token, deviceID, key, tc.body, false, tc.want)
	}

	// 3. Preview single-message Move to Inbox.
	previewBody := `{"Action":"preview","ID":"` + filedID + `","Scope":"one","Category":"","Phrase":"","Keep":true,"Existing":false,"Future":false}`
	w = signedFilingCall(t, s, token, deviceID, key, previewBody, false, 200)
	var prev filingResponse
	if err := json.Unmarshal(w.Body.Bytes(), &prev); err != nil {
		t.Fatal(err)
	}
	if prev.Matches != 1 || prev.Folder != "Travel" || len(prev.Examples) != 1 || prev.Examples[0].Subject != "Travel receipt" || prev.Stamp == "" {
		t.Fatalf("unexpected preview: %+v", prev)
	}

	// 4. Apply requires valid device signature and exact preview stamp.
	applyBody := `{"Action":"apply","ID":"` + filedID + `","Scope":"one","Category":"","Phrase":"","Keep":true,"Existing":false,"Future":false,"Stamp":"` + prev.Stamp + `"}`
	signedFilingCall(t, s, token, deviceID, key, applyBody, false, 403)
	wrongStamp := `{"Action":"apply","ID":"` + filedID + `","Scope":"one","Category":"","Phrase":"","Keep":true,"Existing":false,"Future":false,"Stamp":"` + opt.Stamp + `"}`
	signedFilingCall(t, s, token, deviceID, key, wrongStamp, true, 409)

	// 5. Signed apply succeeds once and rejects replay.
	signedFilingCall(t, s, token, deviceID, key, applyBody, true, 200)
	signedFilingCall(t, s, token, deviceID, key, applyBody, true, 409)
	// Cannot move the same message again while already pending Move to Inbox.
	signedFilingCall(t, s, token, deviceID, key, `{"Action":"options","ID":"`+filedID+`"}`, false, 409)
	var sealed []byte
	if err := s.store.db.QueryRow("SELECT content FROM documents WHERE name=?", filingKey).Scan(&sealed); err != nil || bytes.Contains(sealed, []byte("Travel")) {
		t.Fatalf("expected encrypted filing document, err=%v", err)
	}

	// 6. Android projection immediately moves only UID 4 back to Inbox and drops Travel category.
	travelPage, code = s.store.readerPage(ctx, readerQuery{View: "folder", Folder: "Travel"}, "")
	if code != 200 || len(travelPage.Rows) != 0 {
		t.Fatalf("expected empty Travel folder after move, got code=%d rows=%d", code, len(travelPage.Rows))
	}
	detailPage, code := s.store.readerPage(ctx, readerQuery{View: "detail", ID: filedID}, "")
	if code != 200 || len(detailPage.Rows) != 1 || detailPage.Rows[0].Folder != "Inbox" || len(detailPage.Rows[0].Categories) != 0 {
		t.Fatalf("expected Inbox projection without Travel category, got %+v", detailPage.Rows)
	}
	foldersPage, code := s.store.readerPage(ctx, readerQuery{View: "folders"}, "")
	if code != 200 || len(foldersPage.FolderCounts) != 2 ||
		foldersPage.FolderCounts[0] != (readerFolderCount{Unread: 3, Read: 40}) ||
		foldersPage.FolderCounts[1] != (readerFolderCount{Unread: 0, Read: 0}) {
		t.Fatalf("unexpected folder counts: %+v", foldersPage.FolderCounts)
	}

	// 7. Web sync receives a standard Undo filingOp with no Gmail actions and no rule changes.
	rawSync, code := s.store.filingRequest(ctx, filingInput{Action: "sync"})
	if code != 200 {
		t.Fatalf("sync failed: %d", code)
	}
	sync := rawSync.(filingSync)
	if len(sync.Ops) != 1 || len(sync.Patterns) != 0 || sync.Undo || !slices.Equal(sync.Locked, []uint32{4}) {
		t.Fatalf("unexpected sync payload: %+v", sync)
	}
	op := sync.Ops[0]
	if op.Change != nil || op.UID != 4 || !op.Choice.Undo || op.Choice.Done || op.Choice.Had || op.Choice.Local != 4 ||
		op.Choice.Target != (routeTarget{Name: "Travel", Rule: 8, Folder: 4}) {
		t.Fatalf("unexpected filing op for web sync: %+v", op)
	}

	// 8. Settling web's commit (moving UID 4 back to Inbox) clears the choice cleanly.
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, mbRaw, err := s.store.readDoc(ctx, tx, "mailbox")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseDoc(mbRaw)
	if err != nil {
		t.Fatal(err)
	}
	v := pageView{full: doc}
	book, err := s.store.filingForEdit(ctx, tx, &v)
	if err != nil || book == nil {
		t.Fatal(err)
	}
	var movedMsg readerMessage
	if err := json.Unmarshal(doc.messages[4], &movedMsg); err != nil {
		t.Fatal(err)
	}
	movedMsg.Folder = 3
	movedMsg.UID = 4
	movedMsg.Categories = nil
	doc.messages[4], _ = json.Marshal(movedMsg)
	doc.fields["pending"] = json.RawMessage(`[{"delete":{"account":1,"message":5,"uid":5,"from":"INBOX"}}]`)
	nextRaw, err := doc.encode(doc.messages)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.settleFiling(ctx, tx, book, nextRaw); err != nil {
		t.Fatal(err)
	}
	if len(book.Choices) != 0 || len(book.Actions) != 0 {
		t.Fatalf("expected settled choice to clear, got choices=%+v actions=%+v", book.Choices, book.Actions)
	}
}

func TestMoveToInboxPreservesRulesOtherMailAndPendingChoices(t *testing.T) {
	s, creds := ownerFixture(t)
	readerSeed(t, s)
	ctx := t.Context()
	token, deviceID, key := enrollFilingDevice(t, s, creds)

	// File UID 1 ("Revised vendor quote") with a Future pattern to Travel.
	prevInbox, code := s.store.filingRequest(ctx, filingInput{
		Action: "preview", Category: "Travel", Scope: "similar", UID: 1, Local: 1, Epoch: 7, Existing: true, Future: true, Phrase: "vendor",
	})
	if code != 200 {
		t.Fatalf("preview inbox failed: %d", code)
	}
	_, code = s.store.filingRequest(ctx, filingInput{
		Action: "apply", Category: "Travel", Scope: "similar", UID: 1, Local: 1, Epoch: 7, Existing: true, Future: true, Phrase: "vendor",
		Stamp: prevInbox.(filingResponse).Stamp,
	})
	if code != 200 {
		t.Fatalf("apply inbox failed: %d", code)
	}

	// Both UID 1 (pending) and UID 4 (committed) now appear in Travel.
	travelPage, code := s.store.readerPage(ctx, readerQuery{View: "folder", Folder: "Travel"}, "")
	if code != 200 || len(travelPage.Rows) != 2 {
		t.Fatalf("expected 2 Travel rows, got code=%d rows=%d", code, len(travelPage.Rows))
	}
	var uid1ID, uid4ID string
	for _, r := range travelPage.Rows {
		switch r.Subject {
		case "Revised vendor quote":
			uid1ID = r.ID
		case "Travel receipt":
			uid4ID = r.ID
		}
	}
	if uid1ID == "" || uid4ID == "" {
		t.Fatalf("missing expected Travel rows: %+v", travelPage.Rows)
	}

	// Move ONLY committed UID 4 to Inbox.
	w := signedFilingCall(t, s, token, deviceID, key, `{"Action":"preview","ID":"`+uid4ID+`","Scope":"one","Keep":true}`, false, 200)
	var prev4 filingResponse
	if err := json.Unmarshal(w.Body.Bytes(), &prev4); err != nil {
		t.Fatal(err)
	}
	signedFilingCall(t, s, token, deviceID, key, `{"Action":"apply","ID":"`+uid4ID+`","Scope":"one","Keep":true,"Stamp":"`+prev4.Stamp+`"}`, true, 200)

	// Rule pattern, b.Last, and pending UID 1 choice must all be preserved.
	rawSync, code := s.store.filingRequest(ctx, filingInput{Action: "sync"})
	if code != 200 {
		t.Fatalf("sync failed: %d", code)
	}
	sync := rawSync.(filingSync)
	if !sync.Undo || len(sync.Patterns) != 1 || len(sync.Ops) != 2 {
		t.Fatalf("rules or other mail were disturbed: %+v", sync)
	}

	// Now move pending UID 1 back to Inbox as well; pattern must still remain intact!
	w = signedFilingCall(t, s, token, deviceID, key, `{"Action":"options","ID":"`+uid1ID+`"}`, false, 200)
	var opt1 filingResponse
	if err := json.Unmarshal(w.Body.Bytes(), &opt1); err != nil {
		t.Fatal(err)
	}
	if opt1.Folder != "Travel" {
		t.Fatalf("expected pending filed mail to report Travel folder, got %+v", opt1)
	}
	w = signedFilingCall(t, s, token, deviceID, key, `{"Action":"preview","ID":"`+uid1ID+`","Scope":"one","Keep":true}`, false, 200)
	var prev1 filingResponse
	if err := json.Unmarshal(w.Body.Bytes(), &prev1); err != nil {
		t.Fatal(err)
	}
	signedFilingCall(t, s, token, deviceID, key, `{"Action":"apply","ID":"`+uid1ID+`","Scope":"one","Keep":true,"Stamp":"`+prev1.Stamp+`"}`, true, 200)

	travelPage, code = s.store.readerPage(ctx, readerQuery{View: "folder", Folder: "Travel"}, "")
	if code != 200 || len(travelPage.Rows) != 0 {
		t.Fatalf("expected 0 Travel rows after moving both back, got code=%d rows=%d", code, len(travelPage.Rows))
	}
	rawSync, code = s.store.filingRequest(ctx, filingInput{Action: "sync"})
	if code != 200 {
		t.Fatalf("sync failed: %d", code)
	}
	sync = rawSync.(filingSync)
	if len(sync.Patterns) != 1 {
		t.Fatalf("moving pending filed message removed learned pattern: %+v", sync.Patterns)
	}
	// UID 1 is still in Inbox in doc, so only UID 4 needs an undo op; UID 1 keeps late-undo protection.
	if len(sync.Ops) != 1 || sync.Ops[0].UID != 4 {
		t.Fatalf("unexpected sync ops: %+v", sync.Ops)
	}

	// Undoing the earlier batch removes the pattern without disturbing UID 4's Move-to-Inbox op.
	rawOpts, code := s.store.filingRequest(ctx, filingInput{Action: "options"})
	if code != 200 {
		t.Fatalf("options failed: %d", code)
	}
	_, code = s.store.filingRequest(ctx, filingInput{Action: "undo", Stamp: rawOpts.(filingResponse).Stamp})
	if code != 200 {
		t.Fatalf("undo failed: %d", code)
	}
	rawSync, code = s.store.filingRequest(ctx, filingInput{Action: "sync"})
	if code != 200 {
		t.Fatalf("sync after undo failed: %d", code)
	}
	sync = rawSync.(filingSync)
	if len(sync.Patterns) != 0 || len(sync.Ops) != 1 || sync.Ops[0].UID != 4 || !sync.Ops[0].Choice.Undo {
		t.Fatalf("batch undo disturbed Move to Inbox op: %+v", sync)
	}
}

func TestMoveToInboxRejectsIneligibleFiledMail(t *testing.T) {
	s, creds := ownerFixture(t)
	readerSeed(t, s)
	ctx := t.Context()
	token, deviceID, key := enrollFilingDevice(t, s, creds)

	// Mutate mailbox fixture to add:
	// - UID 10 in Archive (no filing rule)
	// - UID 11 in Travel without Travel category
	// - UID 12 in a remote folder with a rule
	// - UID 3 (never-scan excluded) moved to Travel with Travel category
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, raw, err := s.store.readDoc(ctx, tx, "mailbox")
	if err != nil {
		t.Fatal(err)
	}
	tx.Rollback()

	var mb map[string]any
	if err := json.Unmarshal(raw, &mb); err != nil {
		t.Fatal(err)
	}
	folders := mb["folders"].([]any)
	folders = append(folders,
		map[string]any{"id": 6, "account": 1, "name": "Archive", "kind": "archive"},
		map[string]any{"id": 7, "account": 1, "name": "RemoteTag", "kind": "custom", "remote": "RemoteTag"},
	)
	mb["folders"] = folders
	cats := mb["categories"].([]any)
	cats = append(cats, map[string]any{"name": "RemoteTag"})
	mb["categories"] = cats
	rules := mb["rules"].([]any)
	rules = append(rules, map[string]any{
		"account": 1, "id": 9, "enabled": true,
		"conditions": []any{map[string]any{"type": "category", "value": "RemoteTag"}},
		"actions":    []any{map[string]any{"type": "moveTo", "value": 7}},
	})
	mb["rules"] = rules

	msgs := mb["messages"].(map[string]any)
	moveTo := func(uid string, folder int, categories []string) {
		m := msgs[uid].(map[string]any)
		m["folder"] = folder
		m["uid"] = 0
		m["categories"] = categories
	}
	moveTo("10", 6, []string{"Work"})
	moveTo("11", 4, []string{"Work"})
	moveTo("12", 7, []string{"RemoteTag"})
	moveTo("3", 4, []string{"Travel"})

	pending := mb["pending"].([]any)
	for _, uid := range []int{10, 11, 12, 3} {
		pending = append(pending, map[string]any{"move": map[string]any{"account": 1, "message": uid, "uid": uid, "from": "INBOX"}})
	}
	mb["pending"] = pending

	updated, err := json.Marshal(mb)
	if err != nil {
		t.Fatal(err)
	}
	rev := `"` + fingerprint(updated) + `"`
	if _, err := s.store.db.Exec("UPDATE documents SET rev=?, content=? WHERE name='mailbox'", rev, s.store.seal("doc/mailbox/"+rev, updated)); err != nil {
		t.Fatal(err)
	}

	for _, uid := range []uint32{10, 11, 12, 3, 5} {
		rid := readerIDFor("demo@example.org", 7, uid)
		signedFilingCall(t, s, token, deviceID, key, `{"Action":"options","ID":"`+rid+`"}`, false, 409)
		signedFilingCall(t, s, token, deviceID, key, `{"Action":"preview","ID":"`+rid+`","Scope":"one","Keep":true}`, false, 409)
	}

	// UID 4 (valid Travel filed mail) succeeds before Trash, and is rejected once trashed.
	uid4 := readerIDFor("demo@example.org", 7, 4)
	signedFilingCall(t, s, token, deviceID, key, `{"Action":"options","ID":"`+uid4+`"}`, false, 200)
	if status := s.store.savePhoneChange(ctx, phoneSource{email: "demo@example.org", epoch: 7, entry: entry{UID: 4}, local: 4}, "trash"); status != 200 {
		t.Fatalf("savePhoneChange trash failed: %d", status)
	}
	signedFilingCall(t, s, token, deviceID, key, `{"Action":"options","ID":"`+uid4+`"}`, false, 409)
	signedFilingCall(t, s, token, deviceID, key, `{"Action":"preview","ID":"`+uid4+`","Scope":"one","Keep":true}`, false, 409)
}

func TestMoveToInboxCoexistsWithPendingReadAction(t *testing.T) {
	s, creds := ownerFixture(t)
	readerSeed(t, s)
	ctx := t.Context()
	token, deviceID, key := enrollFilingDevice(t, s, creds)

	uid4 := readerIDFor("demo@example.org", 7, 4)

	// Simulate phone marking UID 4 read before moving it to Inbox.
	status := s.store.savePhoneChange(ctx, phoneSource{email: "demo@example.org", epoch: 7, entry: entry{UID: 4}, local: 4}, "read")
	if status != 200 {
		t.Fatalf("savePhoneChange failed: %d", status)
	}

	w := signedFilingCall(t, s, token, deviceID, key, `{"Action":"preview","ID":"`+uid4+`","Scope":"one","Keep":true}`, false, 200)
	var prev filingResponse
	if err := json.Unmarshal(w.Body.Bytes(), &prev); err != nil {
		t.Fatal(err)
	}
	signedFilingCall(t, s, token, deviceID, key, `{"Action":"apply","ID":"`+uid4+`","Scope":"one","Keep":true,"Stamp":"`+prev.Stamp+`"}`, true, 200)

	// First sync yields the Read phoneChange while holding the Move-to-Inbox op behind it.
	rawSync, code := s.store.filingRequest(ctx, filingInput{Action: "sync"})
	if code != 200 {
		t.Fatalf("sync failed: %d", code)
	}
	sync := rawSync.(filingSync)
	if len(sync.Ops) != 1 || sync.Ops[0].Change == nil || sync.Ops[0].UID != 4 {
		t.Fatalf("expected Read action op first, got %+v", sync.Ops)
	}

	// Settle the Read action while message 4 is still in Travel.
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, mbRaw, err := s.store.readDoc(ctx, tx, "mailbox")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseDoc(mbRaw)
	if err != nil {
		t.Fatal(err)
	}
	v := pageView{full: doc}
	book, err := s.store.filingForEdit(ctx, tx, &v)
	if err != nil || book == nil {
		t.Fatal(err)
	}
	if err := s.store.settleFiling(ctx, tx, book, mbRaw); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Next sync now emits the Move-to-Inbox Undo op!
	rawSync, code = s.store.filingRequest(ctx, filingInput{Action: "sync"})
	if code != 200 {
		t.Fatalf("second sync failed: %d", code)
	}
	sync = rawSync.(filingSync)
	if len(sync.Ops) != 1 || sync.Ops[0].Change != nil || !sync.Ops[0].Choice.Undo || sync.Ops[0].UID != 4 {
		t.Fatalf("expected Move-to-Inbox op after Read settled, got %+v", sync.Ops)
	}
}
