// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/pquerna/otp/totp"
)

func readerSeed(t *testing.T, s *relay) {
	t.Helper()
	now := time.Now().UTC()
	key := accountID("demo@example.org")
	idx := index{Validity: 7}
	messages := map[int]any{}
	for i := 45; i >= 1; i-- {
		subject := fmt.Sprintf("Workshop notes %d", i)
		sender := "Design team"
		from := "team@example.org"
		body := "Outline for the next session."
		folder := 3
		uid := i
		date := now.Add(-time.Duration(i) * time.Minute)
		summary := ""
		switch i {
		case 1:
			subject = "Revised vendor quote"
			sender = "Elena Park"
			body = "Please review the revised invoice by tomorrow."
			summary = "Confirm the budget before the cutoff."
		case 2:
			subject = "Sign-in code"
			sender = "Kestrel Cloud"
			body = "Your verification code is 003 971."
		case 3:
			subject = "Private appointment"
			from = "private@example.org"
			body = "Your verification code is 812934."
			summary = "DO NOT PROJECT"
		case 4:
			subject = "Travel receipt"
			folder = 4
			uid = 0
			body = "Flight confirmation for June."
		case 5:
			subject = "Deleted mail"
			folder = 5
			uid = 0
		case 6:
			subject = "Removed from Gmail"
		}
		msg := map[string]any{"id": i, "account": 1, "folder": folder, "uid": uid, "from": map[string]string{"name": sender, "email": from}, "subject": subject, "date": date.Unix(), "read": i > 3, "listSummary": summary, "listExcerpt": body, "categories": []string{"Work"}}
		if i == 4 {
			msg["categories"] = []string{"Travel"}
		}
		messages[i] = msg
		if i == 6 {
			continue
		}
		raw := []byte("From: " + from + "\r\nSubject: " + subject + "\r\nDate: " + date.Format(time.RFC1123Z) + "\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body)
		idx.Rows = append(idx.Rows, entry{UID: imap.UID(i), Size: int64(len(raw)), Header: raw[:len(raw)-len(body)]})
		if err := s.store.putMail(bodyID(key, 7, imap.UID(i)), raw); err != nil {
			t.Fatal(err)
		}
	}
	m := map[string]any{
		"accounts":          []any{map[string]any{"id": 1, "email": "demo@example.org", "incoming": map[string]string{"host": "imap.gmail.com"}, "password": "NEVER LEAK ACCOUNT"}},
		"folders":           []any{map[string]any{"id": 3, "account": 1, "name": "Inbox", "kind": "inbox", "uidValidity": 7}, map[string]any{"id": 4, "account": 1, "name": "Travel", "kind": "custom"}, map[string]any{"id": 5, "account": 1, "name": "Trash", "kind": "deleted"}},
		"pending":           []any{map[string]any{"move": map[string]any{"account": 1, "message": 4, "uid": 4, "from": "INBOX"}}, map[string]any{"delete": map[string]any{"account": 1, "message": 5, "uid": 5, "from": "INBOX"}}},
		"messages":          messages,
		"categories":        []any{map[string]any{"name": "Travel"}},
		"rules":             []any{map[string]any{"account": 1, "id": 8, "enabled": true, "conditions": []any{map[string]any{"type": "category", "value": "Travel"}}, "actions": []any{map[string]any{"type": "moveTo", "value": 4}}}},
		"learnedImportance": map[string]any{"marks": map[string]any{"1": map[string]bool{"important": true}}},
		"mailDateReminders": []any{map[string]any{"message": 1, "day": now.Format(time.DateOnly)}},
	}
	for name, item := range map[string]any{"mailbox": m, "preferences": map[string]any{"neverScan": []string{"PRIVATE@example.org"}}} {
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		rev := fmt.Sprintf("%q", fingerprint(raw))
		if _, err = s.store.db.Exec("INSERT OR REPLACE INTO documents(name,rev,content,saved) VALUES(?,?,?,0)", name, rev, s.store.seal("doc/"+name+"/"+rev, raw)); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := json.Marshal(idx)
	if err := s.store.putMail(key, data); err != nil {
		t.Fatal(err)
	}
}

func readerCall(t *testing.T, s *relay, route, token, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", s.origin+"/reader/v1/"+route, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", s.origin)
	r.Header.Set("X-Personal-Mail", "1")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s returned %d, want %d", route, w.Code, want)
	}
	return w
}
func TestReaderIsolation(t *testing.T) {
	s, creds := ownerFixture(t)
	readerSeed(t, s)
	readerCall(t, s, "page", "", "{}", 401)
	login := readerCall(t, s, "login", "", creds, 204)
	tok := login.Header().Get("X-Reader-Token")
	if len(tok) != 64 || len(login.Result().Cookies()) != 0 {
		t.Fatal("wrong credential type")
	}
	ownerRequest(t, s, "/store/mailbox", s.cookie(tok), "", s.origin, "", 403)
	browser := ownerRequest(t, s, "/session/login", nil, creds, s.origin, "", 204).Result().Cookies()[0]
	readerCall(t, s, "page", browser.Value, "{}", 401)
	readerCall(t, s, "page", tok, "{\"view\":\"inbox\",\"write\":true}", 400)
	readerCall(t, s, "send", tok, "{}", 404)
	readerCall(t, s, "page", tok, strings.Repeat(" ", 4200)+"{}", 400)
	for _, v := range []string{"inbox", "all", "unread", "important", "search", "codes", "folder", "folders"} {
		q := readerQuery{View: v}
		if v == "folder" {
			q.Folder = "Travel"
		}
		b, _ := json.Marshal(q)
		w := readerCall(t, s, "page", tok, string(b), 200)
		for _, bad := range []string{"NEVER LEAK ACCOUNT", "DO NOT PROJECT", "Removed from Gmail", "Deleted mail"} {
			if strings.Contains(w.Body.String(), bad) {
				t.Fatal("unexpected projection", v, bad)
			}
		}
		var p readerPage
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		switch v {
		case "inbox":
			if len(p.Rows) != 30 || p.Next != 30 || p.Rows[0].Due == "" || !p.Rows[0].Important || !p.Rows[2].Excluded {
				t.Fatal("wrong page")
			}
			q.Snapshot = p.Snapshot
			q.Offset = p.Next
			next, _ := json.Marshal(q)
			w = readerCall(t, s, "page", tok, string(next), 200)
			var more readerPage
			if json.Unmarshal(w.Body.Bytes(), &more) != nil || len(more.Rows) != 12 || more.Next != 0 {
				t.Fatal("bad next page")
			}
			q.Snapshot = strings.Repeat("a", 64)
			stale, _ := json.Marshal(q)
			readerCall(t, s, "page", tok, string(stale), 409)
		case "folders":
			if len(p.Rows) != 0 || p.Next != 0 || len(p.FolderCounts) != 2 || len(p.Folders) != 2 ||
				p.Folders[0] != "Inbox" || p.FolderCounts[0] != (readerFolderCount{Unread: 3, Read: 39}) ||
				p.Folders[1] != "Travel" || p.FolderCounts[1] != (readerFolderCount{Read: 1}) {
				t.Fatalf("unexpected folders %v counts %+v", p.Folders, p.FolderCounts)
			}
		case "folder":
			if p.FolderCounts != nil {
				t.Fatal("counts should only travel with the folder list")
			}
			if len(p.Rows) != 1 || p.Rows[0].Subject != "Travel receipt" {
				t.Fatal("filed mail missing")
			}
		case "codes":
			for _, r := range p.Rows {
				if r.Excluded {
					t.Fatal("excluded source")
				}
			}
		case "important":
			if len(p.Rows) != 1 {
				t.Fatal("bad priority count")
			}
			q = readerQuery{View: "detail", ID: p.Rows[0].ID, Snapshot: p.Snapshot}
			b, _ = json.Marshal(q)
			readerCall(t, s, "page", tok, string(b), 200)
			q.ID = strings.Repeat("0", 64)
			b, _ = json.Marshal(q)
			readerCall(t, s, "page", tok, string(b), 404)
		}
	}
	readerCall(t, s, "logout", tok, "{}", 204)
	readerCall(t, s, "status", tok, "{}", 401)
}
func TestReaderCountsIncludeNewArrivalsAndSkipDrafts(t *testing.T) {
	s, _ := ownerFixture(t)
	readerSeed(t, s)
	key := accountID("demo@example.org")
	idx := index{Validity: 7, Rows: []entry{
		{UID: 49, Flags: []imap.Flag{imap.FlagDraft}},
		{UID: 48, Flags: []imap.Flag{imap.FlagSeen}},
		{UID: 47}, {UID: 46},
	}}
	raw, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.putMail(key, raw); err != nil {
		t.Fatal(err)
	}
	p, status := s.store.readerPage(t.Context(), readerQuery{View: "folders"}, "")
	if status != 200 || len(p.FolderCounts) != 2 ||
		p.FolderCounts[0] != (readerFolderCount{Unread: 2, Read: 1}) ||
		p.FolderCounts[1] != (readerFolderCount{}) {
		t.Fatalf("status %d counts %+v", status, p.FolderCounts)
	}
}

func TestReaderTrustBoundary(t *testing.T) {
	s, creds := ownerFixture(t)
	for _, bad := range []string{"Host", "Origin", "X-Personal-Mail", "Content-Type", "Sec-Fetch-Site"} {
		r := httptest.NewRequest("POST", s.origin+readerLogin, strings.NewReader(creds))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", s.origin)
		r.Header.Set("X-Personal-Mail", "1")
		if bad == "Host" {
			r.Host = "different.example.org"
		} else {
			r.Header.Set(bad, "invalid")
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal(bad, w.Code)
		}
	}
	tok := readerCall(t, s, "login", "", creds, 204).Header().Get("X-Reader-Token")
	s.owners.mu.Lock()
	s.owners.revoke(readerDigest(tok))
	s.owners.mu.Unlock()
	readerCall(t, s, "page", tok, "{}", 401)
}

// Opt-in synthetic HTTPS fixture. The ephemeral private key never leaves RAM.
// The generated public certificate is trusted by the debug build only.
func TestReaderEmulator(t *testing.T) {
	dir := os.Getenv("MAILCRAFT_READER_QA")
	if dir == "" {
		t.Skip("only for emulator instrumentation")
	}
	s, e := newRelay(t.TempDir(), "https://localhost:18443", "sample-only-reader-fixture")
	if e != nil {
		t.Fatal(e)
	}
	testFactorDB(t, s)
	readerSeed(t, s)
	phoneFixture(t, s)
	s.gmail.run = &worker{ctx: t.Context(), auth: login{Email: "demo@example.org"}, snapshot: &index{Validity: 7, Rows: []entry{{UID: 45}}}}
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(3 * time.Hour), BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, e := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	l, e := net.Listen("tcp4", "127.0.0.1:18443")
	if e != nil {
		t.Fatal(e)
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}}
	if e = os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "reader_test_ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); e != nil {
		t.Fatal(e)
	}
	result := make(chan error, 1)
	go func() { result <- srv.ServeTLS(l, "", "") }()
	t.Log("Synthetic reader ready")
	defer srv.Shutdown(context.Background())
	for range 3600 {
		select {
		case e := <-result:
			t.Fatal(e)
		case <-time.After(time.Second):
		}
		if _, e := os.Stat(filepath.Join(dir, "reader_test_ca.pem")); os.IsNotExist(e) {
			return
		}
	}
}

func TestReaderSecondFactorAndExpiry(t *testing.T) {
	f := newFactorTest(t)
	seed := f.settings("start", factorInput{Password: f.password}, 200)["secret"].(string)
	code, err := totp.GenerateCode(seed, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	recovery := f.settings("confirm", factorInput{Code: code}, 200)["recovery"].([]any)
	credentials := func(factor string) string {
		b, _ := json.Marshal(map[string]string{"password": f.password, "code": factor})
		return string(b)
	}
	readerCall(t, f.s, "login", "", credentials(""), 428)
	readerCall(t, f.s, "login", "", credentials("invalid"), 401)
	once := credentials(recovery[0].(string))
	token := readerCall(t, f.s, "login", "", once, 204).Header().Get("X-Reader-Token")
	readerCall(t, f.s, "login", "", once, 401)
	readerCall(t, f.s, "status", token, "{}", 204)
	f.s.owners.mu.Lock()
	f.s.owners.active[readerDigest(token)].until = time.Now().Add(-time.Second)
	f.s.owners.mu.Unlock()
	readerCall(t, f.s, "status", token, "{}", 401)
}
func TestReaderRefreshFollowsGmail(t *testing.T) {
	s, credentials := ownerFixture(t)
	readerSeed(t, s)
	token := readerCall(t, s, "login", "", credentials, 204).Header().Get("X-Reader-Token")
	get := func() readerPage {
		var p readerPage
		w := readerCall(t, s, "page", token, `{"view":"important"}`, 200)
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := get()
	if len(p.Rows) != 1 {
		t.Fatal("missing original")
	}
	body, _ := json.Marshal(readerQuery{View: "detail", ID: p.Rows[0].ID, Snapshot: p.Snapshot})
	// Gmail dropped this message but the local document and body still exist.
	idx := index{Validity: 7, Rows: []entry{}}
	b, _ := json.Marshal(idx)
	if err := s.store.putMail(accountID("demo@example.org"), b); err != nil {
		t.Fatal(err)
	}
	readerCall(t, s, "page", token, string(body), 409)
	fresh := get()
	if len(fresh.Rows) != 0 || fresh.Snapshot == p.Snapshot {
		t.Fatal("stale mail returned")
	}
}

func TestReaderFolderUnreadBeforePagination(t *testing.T) {
	s, creds := ownerFixture(t)
	readerSeed(t, s)
	tok := readerCall(t, s, "login", "", creds, 204).Header().Get("X-Reader-Token")
	readerCall(t, s, "page", tok, "{\"view\":\"all\",\"unreadOnly\":true}", 400)
	readerCall(t, s, "page", tok, "{\"view\":\"folder\",\"unreadOnly\":true}", 400)
	folder := func(name string, unread bool, offset int, snapshot string) readerPage {
		t.Helper()
		b, err := json.Marshal(readerQuery{View: "folder", Folder: name, UnreadOnly: unread, Offset: offset, Snapshot: snapshot})
		if err != nil {
			t.Fatal(err)
		}
		var page readerPage
		w := readerCall(t, s, "page", tok, string(b), 200)
		if err = json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Rows {
			if r.Folder != name || (unread && r.Read) {
				t.Fatal("folder filter leaked a message")
			}
		}
		return page
	}
	if p := folder("Travel", true, 0, ""); len(p.Rows) != 0 || p.Next != 0 {
		t.Fatal("expected an empty unread list")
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
	// File Inbox messages into Travel. Keep the three newest read and
	// make older mail unread, including matches beyond the first 30 rows.
	var pending []map[string]source
	if err = json.Unmarshal(doc.fields["pending"], &pending); err != nil {
		t.Fatal(err)
	}
	for id, data := range doc.messages {
		if id == 4 || id == 5 || id == 6 {
			continue
		}
		var m map[string]any
		if err = json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		m["folder"], m["uid"], m["read"] = 4, 0, id <= 3
		doc.messages[id], err = json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		pending = append(pending, map[string]source{"move": {Account: 1, Message: id, UID: uint32(id), From: "INBOX"}})
	}
	doc.fields["pending"], err = json.Marshal(pending)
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
	first := folder("Travel", true, 0, "")
	if len(first.Rows) != 30 || first.Next != 30 {
		t.Fatal("unread first page incomplete")
	}
	last := folder("Travel", true, first.Next, first.Snapshot)
	if len(last.Rows) != 9 || last.Next != 0 || last.Rows[8].Subject != "Workshop notes 45" {
		t.Fatal("missing older unread mail")
	}
	all := folder("Travel", false, 0, "")
	if len(all.Rows) != 30 || !all.Rows[0].Read || all.Snapshot != first.Snapshot {
		t.Fatal("switching filters changed mail")
	}
}
