// SPDX-License-Identifier: MIT
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSafeSummaryText(t *testing.T) {
	for _, raw := range []string{"a\x1bb", "a\u202Eb", "a\u2069b", "a\uFFFCb", "a\x00b", "a\xffb"} {
		if _, ok := validSummaryText(raw, listSummaryBounds); ok {
			t.Errorf("accepted display controls in %q", raw)
		}
	}
	if got, ok := validSummaryText("One\r\n\t\u0645\u0631\u062D\u0628\u0627", listSummaryBounds); !ok || got != "One\n\t\u0645\u0631\u062D\u0628\u0627" {
		t.Fatalf("unexpected change to normal RTL text %q", got)
	}
}

func TestIdentityCitationPrivacy(t *testing.T) {
	const raw = "https://Example.ORG/company/team/alice?utm_source=tracking#bio"
	const clean = "https://example.org/company/team/alice"
	report, ok := sanitizeIdentityReport(identityReport{Summary: "Results at " + raw, Sources: []string{raw, clean}})
	if !ok || strings.Contains(report.Summary, "tracking") || len(report.Sources) != 1 || report.Sources[0] != clean {
		t.Fatalf("unexpected identity result: %#v", report)
	}
	for _, source := range []string{
		"http://example.org/company", "javascript:alert(1)", "https://user@example.org/", "https://example.org:443/",
		"https://example.org:/", "https://localhost/", "https://printer.local/", "https://host.internal/", "https://127.0.0.1/",
		"https://[::1]/", "https://example.org/a%E2%80%AEb", "https://example.org/a\\b", "https://example.org/a%0Ab",
	} {
		if _, ok := sanitizeCitationURL(source); ok {
			t.Errorf("unsafe source %q accepted", source)
		}
	}
	if _, ok := sanitizeIdentityReport(identityReport{Summary: "Hidden\u202Etext", Sources: []string{clean}}); ok {
		t.Error("unsafe summary accepted")
	}
}

func TestIdentityCachedAndStaleReports(t *testing.T) {
	s, _ := fixture(t)
	s.responsesAPI = true
	s.llmModel = defaultMailModel
	in := identityRequest{Email: "owner@example.org", Sender: "alice@example.org", Topic: "payment", Validity: 2, UID: 99}
	account := accountID(in.Email)
	key := "identity/" + accountID(account+"|"+in.Sender)
	save := func(key string, value any) {
		data, err := json.Marshal(value)
		if err != nil {
			t.Error(err)
			return
		}
		if err := s.store.putMail(key, data); err != nil {
			t.Error(err)
		}
	}
	save(account, index{Validity: in.Validity, Rows: []entry{{UID: in.UID, Header: []byte(contactHeader)}}})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A new Inbox generation invalidates the pending search.
		save(account, index{Validity: 3})
		io.WriteString(w, webReply)
	}))
	defer provider.Close()
	s.llm.address = provider.URL
	post := func() *httptest.ResponseRecorder {
		data, _ := json.Marshal(in)
		r := httptest.NewRequest("POST", s.origin+"/tunnel/identity", strings.NewReader(string(data)))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.identity(w, r)
		return w
	}
	if w := post(); w.Code != 204 || w.Body.Len() != 0 {
		t.Fatalf("stale response returned: %d", w.Code)
	}
	if _, err := s.store.getMail(key); err == nil {
		t.Fatal("stale response cached")
	}
	save(account, index{Validity: in.Validity, Rows: []entry{{UID: in.UID, Header: []byte(contactHeader)}}})
	save(key, cachedIdentity{UID: in.UID, Validity: in.Validity, Report: identityReport{Summary: "Existing report", Sources: []string{"https://example.org/profile?t=tracking", "https://printer.local"}}})
	w := post()
	var cached identityReport
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &cached) != nil || len(cached.Sources) != 1 || cached.Sources[0] != "https://example.org/profile" {
		t.Fatal("legacy report was not sanitized")
	}
}
