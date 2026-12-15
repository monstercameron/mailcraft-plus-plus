// SPDX-License-Identifier: MIT
package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestJevSeparateTenCallLimit(t *testing.T) {
	s, _ := fixture(t)
	entered := make(chan struct{}, 11)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
		w.WriteHeader(200)
	}))
	defer server.Close()
	closed := false
	defer func() {
		if !closed {
			close(release)
		}
	}()
	s.jev = endpoint{server.URL, ""}
	call := func(verb, path string) int {
		req := httptest.NewRequest(verb, s.origin+path, strings.NewReader("{}"))
		req.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
		req.Header.Set("Origin", s.origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Personal-Mail", "1")
		out := httptest.NewRecorder()
		s.ServeHTTP(out, req)
		return out.Code
	}
	complete := make(chan int, 11)
	for i := 0; i < 10; i++ {
		go func() { complete <- call("POST", "/tunnel/jev") }()
	}
	for i := 0; i < 10; i++ {
		select {
		case <-entered:
		case <-time.After(4 * time.Second):
			t.Fatal("did not admit 10 Jev calls")
		}
	}
	go func() { complete <- call("POST", "/tunnel/jev") }()
	select {
	case <-entered:
		t.Fatal("allowed an 11th Jev call")
	case got := <-complete:
		if got != 429 {
			t.Fatal(got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("failed to reject excess calls")
	}
	if got := call("GET", "/store/preferences"); got != 204 {
		t.Fatal("storage blocked by Jev", got)
	}
	close(release)
	closed = true
	for i := 0; i < 10; i++ {
		if got := <-complete; got != 200 {
			t.Fatal(got)
		}
	}
	if got := call("POST", "/tunnel/jev"); got != 200 {
		t.Fatal("did not return slots", got)
	}
}
