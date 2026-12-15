// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func ownerRequest(t *testing.T, s *relay, path string, c *http.Cookie, body, origin, id string, want int) *httptest.ResponseRecorder {
	t.Helper()
	method := "GET"
	if path == "/session/login" || path == "/session/lock" || path == "/session/touch" {
		method = "POST"
	}
	req := httptest.NewRequest(method, s.origin+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	req.Header.Set("X-Personal-Mail", "1")
	req.Header.Set("X-Mail-Session", id)
	if c != nil {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s returned %d, expected %d", path, w.Code, want)
	}
	return w
}
func ownerFixture(t *testing.T) (*relay, string) {
	t.Helper()
	var b [32]byte
	rand.Read(b[:])
	password := hex.EncodeToString(b[:])
	s, err := newRelay(t.TempDir(), "https://mail.example.org", password)
	if err != nil {
		t.Fatal(err)
	}
	testFactorDB(t, s)
	t.Cleanup(func() {
		s.owners.mu.Lock()
		defer s.owners.mu.Unlock()
		for k := range s.owners.active {
			s.owners.revoke(k)
		}
	})
	return s, fmt.Sprintf(`{"password":%q}`, password)
}

func TestOwnerLockAndExpiry(t *testing.T) {
	s, body := ownerFixture(t)
	page := ownerRequest(t, s, "/", nil, "", "", "", 401)
	if page.Header().Get("Referrer-Policy") != "same-origin" || !strings.Contains(page.Body.String(), "Owner password") || page.Header().Get("WWW-Authenticate") != "" || strings.Contains(page.Body.String(), "mailcraft_canvas") {
		t.Fatal("unexpected sign-in challenge")
	}
	ownerRequest(t, s, "/session/login", nil, body, "https://other.example", "", 403)
	ownerRequest(t, s, "/session/login", nil, body, s.origin, "", 204)
	login := func() *http.Cookie {
		c := ownerRequest(t, s, "/session/login", nil, body, s.origin, "", 204).Result().Cookies()[0]
		if c.Name != "__Host-inbox_session" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Domain != "" || c.Path != "/" {
			t.Fatal("unsafe cookie attributes")
		}
		return c
	}
	first, second := login(), login()
	if first.Value == second.Value {
		t.Fatal("shared session")
	}
	key := sha256.Sum256([]byte(first.Value))
	s.owners.mu.Lock()
	entry := s.owners.active[key]
	deadline := entry.until
	s.owners.mu.Unlock()
	status := ownerRequest(t, s, "/session/status", first, "", s.origin, "", 200)
	if !strings.Contains(status.Body.String(), entry.id) || strings.Contains(status.Body.String(), first.Value) {
		t.Fatal("status must identify the session without exposing its credential")
	}
	ownerRequest(t, s, "/session/lock", first, "", "https://other.example", "", 403)
	ownerRequest(t, s, "/session/lock", first, "", s.origin, "stale", 409)
	if !deadline.Equal(entry.until) {
		t.Fatal("background requests extended idle deadline")
	}
	ownerRequest(t, s, "/session/touch", first, "", s.origin, entry.id, 204)
	if entry.until.Before(deadline) {
		t.Fatal("active session shortened")
	}
	ownerRequest(t, s, "/session/lock", first, "", s.origin, entry.id, 204)
	if entry.ctx.Err() == nil {
		t.Fatal("session activity not cancelled")
	}
	ownerRequest(t, s, "/session/status", first, "", s.origin, "", 401)
	ownerRequest(t, s, "/store/mailbox", first, "", s.origin, "", 403)
	ownerRequest(t, s, "/session/status", second, "", s.origin, "", 200)
	s.owners.mu.Lock()
	entry = s.owners.active[sha256.Sum256([]byte(second.Value))]
	entry.hardStop = time.Now().Add(time.Minute)
	s.owners.mu.Unlock()
	ownerRequest(t, s, "/session/touch", second, "", s.origin, "", 204)
	s.owners.mu.Lock()
	if !entry.until.Equal(entry.hardStop) {
		t.Error("touch extended absolute lifetime")
	}
	entry.until = time.Now().Add(-time.Second)
	s.owners.mu.Unlock()
	ownerRequest(t, s, "/session/touch", second, "", s.origin, "", 401)
	ownerRequest(t, s, "/session/status", second, "", s.origin, "", 401)
}

func TestOwnerThrottlesAndClosesEvents(t *testing.T) {
	s, body := ownerFixture(t)
	ts := httptest.NewUnstartedServer(s)
	s.origin = "http://" + ts.Listener.Addr().String()
	ts.Start()
	defer ts.Close()
	c := ownerRequest(t, s, "/session/login", nil, body, s.origin, "", 204).Result().Cookies()[0]
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/tunnel/events", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {ts.URL}, "Cookie": {c.Name + "=" + c.Value}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, _, err = ws.Read(ctx); err != nil {
		t.Fatal(err)
	}
	ownerRequest(t, s, "/session/lock", c, "", s.origin, "", 204)
	if _, _, err = ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("open WebSocket outlived screen lock")
	}
	for range 5 {
		ownerRequest(t, s, "/session/login", nil, `{"password":"incorrect"}`, s.origin, "", 401)
	}
	ownerRequest(t, s, "/session/login", nil, body, s.origin, "", 429)
}
