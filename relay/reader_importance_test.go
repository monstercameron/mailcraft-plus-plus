// SPDX-License-Identifier: MIT
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestReaderImportanceEligibility(t *testing.T) {
	good := readerRule{Account: 1, Epoch: 7, After: 41, Sender: "audit@example.org", Important: true, Terms: []string{"audit", "deadline"}}
	header := entry{Header: []byte("From: Audit <audit@example.org>\r\nSubject: Audit deadline\r\n\r\n")}
	b := newImportanceBatch([]readerRule{good}, 1, 7)
	b.add(0, 41, good.Sender, "Audit deadline", header)
	b.add(1, 42, "stranger@example.org", "Audit deadline", header)
	b.add(2, 43, good.Sender, "Audit deadline\t+*", header)
	b.add(3, 44, good.Sender, "Audit deadline", entry{Header: []byte("From: audit@example.org\r\nX-Spam-Flag: YES\r\n\r\n")})
	b.add(4, 45, good.Sender, "Audit deadline", header)
	if len(b.positions) != 1 || b.positions[0] != 4 || b.input.String() != "Audit deadline\t+audit deadline\n" {
		t.Fatal("eligible sample or wire boundary changed")
	}
	for _, bad := range []importanceBatch{newImportanceBatch([]readerRule{good}, 1, 8), newImportanceBatch([]readerRule{good}, 2, 7)} {
		bad.add(0, 42, good.Sender, "Audit deadline", header)
		if len(bad.positions) != 0 {
			t.Fatal("cross mailbox match")
		}
	}
}

func TestReaderImportanceWithoutBrowser(t *testing.T) {
	helper := os.Getenv("MAILCRAFT_TEST_MATCHER")
	if helper == "" {
		helper = "/importance-reader"
		if _, e := os.Stat(helper); os.IsNotExist(e) {
			t.Skip("run with the Docker matcher or MAILCRAFT_TEST_MATCHER")
		}
	}
	s, creds := ownerFixture(t)
	s.importanceReader = helper
	readerSeed(t, s)
	key := accountID("demo@example.org")
	data, e := s.store.getMail(key)
	var idx index
	if e != nil || json.Unmarshal(data, &idx) != nil {
		t.Fatal("index")
	}
	for i := range idx.Rows {
		r := &idx.Rows[i]
		if r.UID < 41 {
			continue
		}
		state := "failed"
		if r.UID == 44 {
			state = "successful"
		}
		subject := fmt.Sprintf("Mortgage payment %s %d", state, r.UID)
		r.Header = []byte("From: team@example.org\r\nSubject: " + subject + "\r\nDate: " + time.Now().Add(-time.Duration(r.UID)*time.Minute).UTC().Format(time.RFC1123Z) + "\r\n\r\n")
	}
	data, e = json.Marshal(idx)
	if e != nil || s.store.putMail(key, data) != nil {
		t.Fatal("index write")
	}
	// Two headers are present only in Gmail, not the web mailbox. A third
	// has an owner's negative mark. The newer two cross the learning boundary.
	tx, err := s.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	_, raw, err := s.store.readDoc(t.Context(), tx, "mailbox")
	tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	messages := doc["messages"].(map[string]any)
	for _, key := range []string{"45", "44", "42", "41", "3", "2"} {
		delete(messages, key)
	}
	imp := doc["learnedImportance"].(map[string]any)
	imp["marks"].(map[string]any)["43"] = map[string]bool{"important": false, "manual": true}
	topic := readerRule{Account: 1, Epoch: 7, After: 41, Sender: "team@example.org", Important: true, Terms: []string{"mortgage", "payment", "failed"}}
	private := readerRule{Account: 1, Epoch: 7, Sender: "private@example.org", Important: true, SenderOnly: true}
	imp["rules"] = []readerRule{topic, private}
	raw, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	rev := fmt.Sprintf("%q", fingerprint(raw))
	if _, err = s.store.db.Exec("UPDATE documents SET rev=?,content=? WHERE name='mailbox'", rev, s.store.seal("doc/mailbox/"+rev, raw)); err != nil {
		t.Fatal(err)
	}
	token := readerCall(t, s, "login", "", creds, 204).Header().Get("X-Reader-Token")
	for _, view := range []string{"important", "inbox"} {
		body := readerCall(t, s, "page", token, "{\"view\":\""+view+"\"}", 200).Body.Bytes()
		var p readerPage
		if err = json.Unmarshal(body, &p); err != nil {
			t.Fatal(err)
		}
		if len(p.Rows) < 3 || (view == "important" && len(p.Rows) != 3) || p.Rows[0].Subject != "Revised vendor quote" || p.Rows[1].Subject != "Mortgage payment failed 42" || p.Rows[2].Subject != "Mortgage payment failed 45" {
			t.Fatalf("unexpected ordering in %s (%d)", view, len(p.Rows))
		}
		for i, r := range p.Rows {
			if r.Important != (i < 3) {
				t.Fatal("wrong projection")
			}
		}
		if strings.Contains(string(body), "senderOnly") {
			t.Fatal("rules leaked to reader")
		}
	}
	var after string
	if err = s.store.db.QueryRow("SELECT rev FROM documents WHERE name='mailbox'").Scan(&after); err != nil || after != rev {
		t.Fatal("reader mutated the mailbox")
	}
}
