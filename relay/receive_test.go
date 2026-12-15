// SPDX-License-Identifier: MIT
package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReceiveOnly(t *testing.T) {
	s, ts := fixture(t)
	s.receiveOnly = true
	for _, path := range []string{"/store/preferences", "/tunnel/smtp"} {
		req := httptest.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Header.Set("Origin", ts.URL)
		req.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
		req.Header.Set("X-Personal-Mail", "1")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if path == "/tunnel/smtp" {
			if w.Code != http.StatusForbidden {
				t.Fatalf("SMTP status %d", w.Code)
			}
		} else if w.Header().Get("X-Mail-Receive-Only") != "1" || w.Code != http.StatusNoContent {
			t.Fatalf("missing receive-only capability or unexpected status %d", w.Code)
		}
	}
}
