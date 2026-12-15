// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// A second login starts from an empty cookie jar, with no browser-local copy.
// A new process also starts with an empty page cache and a different session.
func TestOwnerStateAcrossDevices(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("demo"), 0600); err != nil {
		t.Fatal(err)
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		t.Fatal(err)
	}
	pass := hex.EncodeToString(secret[:])
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "state.sqlite")
	open := func() *relay {
		t.Helper()
		s, err := newRelay(dir, "https://mail.example.org", pass)
		if err != nil {
			t.Fatal(err)
		}
		s.store, err = openStorage(db, key[:])
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	defer func() { _ = s.store.db.Close() }()
	login := func() *cookiejar.Jar {
		t.Helper()
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", s.origin+"/session/login", bytes.NewBufferString("password="+pass))
		req.Header.Set("Origin", s.origin)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("login: %d", w.Code)
		}
		jar.SetCookies(req.URL, w.Result().Cookies())
		return jar
	}
	request := func(jar *cookiejar.Jar, name, tag, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "PATCH"
		}
		req := httptest.NewRequest(method, s.origin+"/store/"+name, bytes.NewBufferString(body))
		for _, cookie := range jar.Cookies(req.URL) {
			req.AddCookie(cookie)
		}
		req.Header.Set("Origin", s.origin)
		req.Header.Set("X-Personal-Mail", "1")
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("If-Match", tag)
		req.Header.Set("X-Prefix", "0")
		req.Header.Set("X-Suffix", "0")
		if name == "mailbox" {
			req.Header.Set("X-Inbox-Page", "0")
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s got %d, want %d", method, name, w.Code, want)
		}
		return w
	}
	one := login()
	docs := map[string]string{
		"preferences": `{"theme":"dark","ribbonCollapsed":true,"listSummaries":true,"neuralSpam":true,"neuralLunaReview":true,"neuralAfter":[1,55,10],"view":{"sortDescending":true}}`,
		"mailbox":     `{"version":1,"messages":{},"folders":[{"id":2,"name":"Inbox","account":1,"kind":"inbox"},{"id":3,"name":"Travel","account":1,"kind":"custom"}],"categories":[{"name":"Travel","color":[47,111,208]}],"rules":[{"id":4,"name":"Travel","enabled":true,"actions":[{"type":"moveTo","value":3}]}],"neuralGuidance":[{"account":1,"rule":4,"category":"Travel","description":"Booked travel","include":"Tickets","exclude":"Fare sales"}],"nextId":5}`,
	}
	for name, body := range docs {
		tag := request(one, name, "", "", 204).Header().Get("ETag")
		request(one, name, tag, body, 204)
	}
	verify := func(device *cookiejar.Jar) {
		t.Helper()
		for name, body := range docs {
			got := request(device, name, "", "", 200)
			var a, b any
			if json.Unmarshal(got.Body.Bytes(), &a) != nil || json.Unmarshal([]byte(body), &b) != nil || !reflect.DeepEqual(a, b) {
				t.Fatalf("%s did not restore", name)
			}
		}
	}
	previous := request(one, "preferences", "", "", 200).Header().Get("ETag")
	if !s.store.preferencesCurrent(t.Context(), previous) {
		t.Fatal("current settings blocked")
	}
	two := login()
	verify(two)
	for name, body := range docs {
		tag := request(one, name, "", "", 200).Header().Get("ETag")
		changed := bytes.ReplaceAll([]byte(body), []byte("Travel"), []byte("Trips"))
		if name == "preferences" {
			changed = bytes.ReplaceAll(changed, []byte("true"), []byte("false"))
		}
		request(two, name, tag, string(changed), 204)
		request(one, name, tag, body, 412)
		docs[name] = string(changed)
	}
	if s.store.preferencesCurrent(t.Context(), previous) {
		t.Fatal("outdated AI settings accepted")
	}
	for _, endpoint := range []string{"/tunnel/jev", "/tunnel/llm", "/tunnel/identity"} {
		req := httptest.NewRequest(http.MethodPost, s.origin+endpoint, bytes.NewBufferString("{}"))
		req.Header.Set("Origin", s.origin)
		req.Header.Set("X-Mail-Preferences", previous)
		for _, c := range one.Cookies(req.URL) {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusConflict {
			t.Fatalf("%s permitted stale settings: %d", endpoint, w.Code)
		}
	}
	verify(login())
	if err := s.store.db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(db)
	if err != nil || bytes.Contains(raw, []byte("Fare sales")) || bytes.Contains(raw, []byte("neuralLunaReview")) {
		t.Fatal("state was not encrypted")
	}
	s = open()
	request(one, "preferences", "", "", 403)
	verify(login())
}
