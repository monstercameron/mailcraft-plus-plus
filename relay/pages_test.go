// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/emersion/go-imap/v2"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSnapshotPageMerge(t *testing.T) {
	s, _ := fixture(t)
	call := func(page, tag string, b []byte, want int) *httptest.ResponseRecorder {
		t.Helper()
		method := "GET"
		if b != nil {
			method = "PATCH"
		}
		r := httptest.NewRequest(method, s.origin+"/store/mailbox", bytes.NewReader(b))
		r.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
		r.Header.Set("X-Personal-Mail", "1")
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Content-Type", "application/octet-stream")
		if page != "" {
			r.Header.Set("X-Inbox-Page", page)
		}
		r.Header.Set("If-Match", tag)
		r.Header.Set("X-Prefix", "0")
		r.Header.Set("X-Suffix", "0")
		out := httptest.NewRecorder()
		s.ServeHTTP(out, r)
		if out.Code != want {
			t.Fatalf("page %s %s expected %d got %d", page, method, want, out.Code)
		}
		return out
	}
	call("-1", "", nil, 400)
	start := call("0", "", nil, 204)
	if start.Header().Get("X-Inbox-Total") != "0" {
		t.Fatal("empty mailbox")
	}
	messages := map[uint64]json.RawMessage{}
	for i := uint64(1); i <= 451; i++ {
		messages[i] = json.RawMessage(fmt.Sprintf("{\"id\":%d,\"account\":1,\"folder\":3,\"uid\":%d,\"read\":true,\"gmailId\":18446744073709551614}", i, i))
	}
	messages[452] = json.RawMessage("{\"id\":452,\"folder\":4,\"uid\":444}")
	messages[453] = json.RawMessage("{\"id\":453,\"folder\":3}")
	initial, e := json.Marshal(map[string]any{"messages": messages, "folders": []inboxFolder{{ID: 3, Account: 1, Kind: "inbox"}, {ID: 4, Account: 1, Kind: "drafts"}}, "rules": []int{1}, "nextId": 500})
	if e != nil {
		t.Fatal(e)
	}
	call("0", start.Header().Get("ETag"), initial, 204)
	first := call("0", "", nil, 200)
	second := call("1", "", nil, 200)
	if first.Header().Get("X-Inbox-Total") != "451" || second.Header().Get("X-Inbox-Page") != "1" {
		t.Fatal("bad headers")
	}
	d, e := parseDoc(first.Body.Bytes())
	if e != nil || len(d.messages) != 202 || d.messages[252] == nil || d.messages[251] != nil || d.messages[452] == nil || d.messages[453] == nil {
		t.Fatal("incorrect first page", e)
	}
	original := first.Header().Get("ETag")
	call("1", original, first.Body.Bytes(), 412)
	d.messages[251] = messages[251]
	raw, _ := d.encode(d.messages)
	call("0", original, raw, 412)
	delete(d.messages, 251)
	d.messages[451] = json.RawMessage("{\"id\":451,\"account\":1,\"folder\":4}")
	d.fields["pending"] = json.RawMessage("[{\"move\":{\"account\":1,\"message\":451,\"from\":\"INBOX\",\"uid\":451,\"to\":4}}]")
	raw, _ = d.encode(d.messages)
	moved := call("0", original, raw, 204)
	if moved.Header().Get("X-Inbox-Total") != "451" {
		t.Fatal("moved message lost its source slot")
	}
	afterMove, e := parseDoc(call("1", "", nil, 200).Body.Bytes())
	if e != nil || len(afterMove.messages) != 203 || afterMove.messages[451] == nil || afterMove.messages[251] == nil || afterMove.messages[252] != nil {
		t.Fatal("move shifted page")
	}
	call("0", original, raw, 412)
	call("1", second.Header().Get("ETag"), second.Body.Bytes(), 412)
	delete(d.messages, 450)
	raw, _ = d.encode(d.messages)
	removed := call("0", moved.Header().Get("ETag"), raw, 204)
	// Fresh GET includes UID 251. A subsequent autosave of the old snapshot
	// must never drop that newly visible message.
	fresh, e := parseDoc(call("0", "", nil, 200).Body.Bytes())
	if e != nil || fresh.messages[251] == nil {
		t.Fatal("expected shifted page")
	}
	d.messages[449] = json.RawMessage("{\"id\":449,\"account\":1,\"folder\":3,\"uid\":449,\"read\":false}")
	raw, _ = d.encode(d.messages)
	call("0", removed.Header().Get("ETag"), raw, 204)
	all, e := parseDoc(call("", "", nil, 200).Body.Bytes())
	if e != nil || len(all.messages) != 452 || all.messages[450] != nil || string(all.fields["rules"]) != "[1]" {
		t.Fatal("bad merge", e)
	}
	for i := uint64(1); i <= 251; i++ {
		if !bytes.Equal(messages[i], all.messages[i]) {
			t.Fatalf("off-page message %d changed", i)
		}
	}
}
func TestIndexPage(t *testing.T) {
	s, _ := fixture(t)
	idx := index{Validity: 5}
	for i := 450; i > 0; i-- {
		idx.Rows = append(idx.Rows, entry{UID: imap.UID(i)})
	}
	b, e := json.Marshal(idx)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.store.putMail(accountID("test@example.org"), b); e != nil {
		t.Fatal(e)
	}
	data := mailCall(t, s, "index", "{\"Email\":\"test@example.org\",\"Page\":2}", 200)
	var got struct {
		Validity uint32
		Total    int
		Rows     []entry
	}
	if json.Unmarshal(data, &got) != nil || got.Total != 450 || got.Validity != 5 || len(got.Rows) != 50 || got.Rows[0].UID != 50 || got.Rows[49].UID != 1 {
		t.Fatal("incorrect Gmail slice")
	}
	mailCall(t, s, "index", "{\"Email\":\"test@example.org\",\"Page\":-1}", 400)
}

func TestChronologicalRestore(t *testing.T) {
	// Highest UID belongs to an old, newly restored letter. A filed source
	// should retain its date in the chronological window despite UID=0.
	raw := []byte("{\"accounts\":[{\"id\":1,\"email\":\"test@example.org\"}],\"folders\":[{\"id\":3,\"account\":1,\"kind\":\"inbox\",\"uidValidity\":7}]," +
		"\"messages\":{\"1\":{\"id\":1,\"folder\":3,\"account\":1,\"uid\":995,\"date\":91},\"2\":{\"id\":2,\"folder\":3,\"account\":1,\"uid\":1,\"received\":102,\"date\":45}," +
		"\"3\":{\"id\":3,\"folder\":4,\"account\":1,\"date\":99},\"4\":{\"id\":4,\"folder\":3,\"account\":1,\"uid\":45,\"date\":91}}," +
		"\"pending\":[{\"move\":{\"account\":1,\"from\":\"INBOX\",\"uid\":1000,\"message\":3,\"to\":4}}]}")
	doc, e := parseDoc(raw)
	if e != nil || len(doc.slots) != 4 {
		t.Fatal(e)
	}
	for i, id := range []uint32{1, 1000, 995, 45} {
		if doc.slots[i].uid != id {
			t.Fatal("source date ordering", doc.slots)
		}
	}
	old := []byte("Date: Sun, 8 Jan 2012 08:55:00 +0000\r\n\r\n")
	recent := []byte("Date: Mon, 14 Dec 2026 10:00:00 +0000\r\n\r\n")
	idx := index{Validity: 7, Rows: []entry{{UID: 1000, Header: old}, {UID: 995, Header: old}, {UID: 45, Header: old}, {UID: 2, Header: recent}, {UID: 1, Header: recent}}}
	sorted := sortedHeaders(idx.Rows)
	if sorted[0].UID != 2 || sorted[1].UID != 1 || idx.Rows[0].UID != 1000 {
		t.Fatal("Gmail dates or immutable worker lookup")
	}
	s, _ := fixture(t)
	rev := "legacy-test"
	_, e = s.store.db.Exec("INSERT INTO documents VALUES(?,?,?,0)", "mailbox", rev, s.store.seal("doc/mailbox/"+rev, raw))
	if e != nil {
		t.Fatal(e)
	}
	data, e := json.Marshal(idx)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.store.putMail(accountID("test@example.org"), data); e != nil {
		t.Fatal(e)
	}
	var got struct {
		Total int
		Rows  []entry
	}
	answer := mailCall(t, s, "index", "{\"Email\":\"test@example.org\",\"Page\":0,\"KnownUIDs\":[1]}", 200)
	if e = json.Unmarshal(answer, &got); e != nil || got.Total != 5 || len(got.Rows) != 2 || got.Rows[0].UID != 2 || got.Rows[1].UID != 1 {
		t.Fatal("must not re-add already stored off-page or locally filed UIDs", e)
	}
}
