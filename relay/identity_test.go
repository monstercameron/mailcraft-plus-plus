// SPDX-License-Identifier: MIT
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const contactHeader = "From: Alice Example <alice@example.org>\r\nReply-To: box@example.net\r\nSubject: Private test invoice\r\n\r\n"
const webReply = `{"status":"completed","output":[{"type":"web_search_call","status":"completed"},{"type":"message","content":[{"type":"output_text","text":"No matching public listing.","annotations":[{"type":"url_citation","url":"https://example.org/company"},{"type":"url_citation","url":"javascript:alert(1)"},{"type":"url_citation","url":"https://example.org@invalid.example.org/"}]}]}]}`

func TestIdentityLookup(t *testing.T) {
	s, _ := fixture(t)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		text := string(body)
		for _, bad := range []string{"alice@", "box@", "owner@", "Private test", "@example.org"} {
			if strings.Contains(text, bad) {
				t.Error("private field forwarded")
			}
		}
		for _, expected := range []string{"Alice Example", "example.org", "gpt-6-luna", `"effort":"high"`, "web_search", "LinkedIn", `"store":false`} {
			if !strings.Contains(text, expected) {
				t.Error("missing field", expected)
			}
		}
		io.WriteString(w, webReply)
	}))
	defer provider.Close()
	s.responsesAPI = true
	s.llmModel = defaultMailModel
	s.llm.address = provider.URL
	in := identityRequest{Email: "owner@example.org", Sender: "alice@example.org", Topic: "payment", Validity: 2, UID: 99}
	idx := index{Validity: 2, Rows: []entry{{UID: 99, Header: []byte(contactHeader)}}}
	data, _ := json.Marshal(idx)
	if err := s.store.putMail(accountID(in.Email), data); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		payload, _ := json.Marshal(in)
		r := httptest.NewRequest("POST", s.origin+"/tunnel/identity", strings.NewReader(string(payload)))
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var report identityReport
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &report) != nil || len(report.Sources) != 1 || report.Sources[0] != "https://example.org/company" {
			t.Fatal("unexpected report", w.Code, w.Body.String())
		}
	}
	if calls.Load() != 1 {
		t.Fatal("duplicate provider requests")
	}
	idx.Rows = append(idx.Rows, entry{UID: 1, Header: []byte(contactHeader)})
	if _, ok := firstContact(&idx, in); ok {
		t.Fatal("older sender matched")
	}
	idx.Rows = idx.Rows[:1]
	for _, header := range []string{"List-ID: abc", "Auto-Submitted: auto-generated", "In-Reply-To: <original>", "Precedence: bulk", "List-Unsubscribe: <https://example.org>"} {
		idx.Rows[0].Header = []byte(header + "\r\n" + contactHeader)
		if _, ok := firstContact(&idx, in); ok {
			t.Fatal("automated sender matched", header)
		}
	}
	if _, ok := identityResult([]byte(strings.Replace(webReply, "web_search_call", "noop", 1))); ok {
		t.Fatal("missing actual search")
	}
	if _, ok := identityResult([]byte(strings.ReplaceAll(webReply, "url_citation", "noop"))); ok {
		t.Fatal("missing actual citation")
	}
}
