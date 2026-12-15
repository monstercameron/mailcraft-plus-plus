// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRescanHttpCommit(t *testing.T) {
	s, _ := fixture(t)
	call := func(tag string, body []byte, want int) *httptest.ResponseRecorder {
		t.Helper()
		method := "GET"
		if body != nil {
			method = "PATCH"
		}
		r := httptest.NewRequest(method, s.origin+"/store/mailbox", bytes.NewReader(body))
		r.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
		r.Header.Set("X-Personal-Mail", "1")
		r.Header.Set("Origin", s.origin)
		r.Header.Set("X-Mail-Rescan", "1")
		r.Header.Set("X-Inbox-Page", "0")
		r.Header.Set("Content-Type", "application/octet-stream")
		r.Header.Set("If-Match", tag)
		r.Header.Set("X-Prefix", "0")
		r.Header.Set("X-Suffix", "0")
		out := httptest.NewRecorder()
		s.ServeHTTP(out, r)
		if out.Code != want {
			t.Fatalf("expected %d got %d", want, out.Code)
		}
		return out
	}
	start := call("", nil, 204)
	d := rescanFixture(t)
	init, _ := d.encode(d.messages)
	call(start.Header().Get("ETag"), init, 204)
	first := call("", nil, 200)
	edit, _ := parseDoc(first.Body.Bytes())
	edit.fields["rules"] = json.RawMessage("[]")
	patch, _ := edit.encode(edit.messages)
	rsp := call(first.Header().Get("ETag"), patch, 200)
	var info struct {
		Generation uint64
		Remaining  int
		Rows       []struct {
			ID      uint64
			Message json.RawMessage
		}
	}
	if json.Unmarshal(rsp.Body.Bytes(), &info) != nil || info.Remaining != 211 || len(info.Rows) != 16 || info.Rows[0].Message == nil {
		t.Fatal("no commit window")
	}
	edit.messages[1] = info.Rows[0].Message
	edit.fields["rescanReceipt"], _ = asJSON(map[string]any{"account": 1, "generation": info.Generation, "done": []int{1}})
	patch, _ = edit.encode(edit.messages)
	next := call(rsp.Header().Get("ETag"), patch, 200)
	if json.Unmarshal(next.Body.Bytes(), &info) != nil || info.Remaining != 210 || info.Rows[0].ID != 3 {
		t.Fatal("ack failed")
	}
	call(rsp.Header().Get("ETag"), patch, 412)
	fresh := call("", nil, 200)
	after, _ := parseDoc(fresh.Body.Bytes())
	if json.Unmarshal(after.fields["rescanBatch"], &info) != nil || info.Remaining != 210 || info.Rows[0].ID != 3 {
		t.Fatal("reopen lost work")
	}
}
