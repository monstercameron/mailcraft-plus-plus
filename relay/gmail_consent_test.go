// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testGmailClientID     = "synthetic-client-id.apps.example.invalid"
	testGmailClientSecret = "synthetic-client-secret-value"
	testGmailSender       = "owner@example.org"
	testGmailRefreshToken = "synthetic-refresh-token-1234567890"
	testGmailAccessToken  = "synthetic-access-token-abcdef"
)

func gmailConsentFixture(t *testing.T) (*relay, *http.Cookie, string, []byte) {
	t.Helper()
	var pw [32]byte
	if _, err := rand.Read(pw[:]); err != nil {
		t.Fatal(err)
	}
	password := hex.EncodeToString(pw[:])
	dir := t.TempDir()
	s, err := newRelay(dir, "https://mail.example.org", password)
	if err != nil {
		t.Fatal(err)
	}
	master := bytes.Repeat([]byte{42}, 32)
	dbPath := filepath.Join(dir, "data", "consent.sqlite")
	s.store, err = openStorage(dbPath, master)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.owners.mu.Lock()
		for k := range s.owners.active {
			s.owners.revoke(k)
		}
		s.owners.mu.Unlock()
		if s.store != nil && s.store.db != nil {
			_ = s.store.db.Close()
		}
	})

	t.Setenv("GMAIL_CLIENT_ID", testGmailClientID)
	t.Setenv("GMAIL_CLIENT_SECRET", testGmailClientSecret)
	t.Setenv("GMAIL_SENDER", "Owner@Example.org")

	loginReq := httptest.NewRequest(http.MethodPost, s.origin+"/session/login", strings.NewReader(fmt.Sprintf(`{"password":%q}`, password)))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", s.origin)
	loginReq.Header.Set("X-Personal-Mail", "1")
	loginRec := httptest.NewRecorder()
	s.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusNoContent {
		t.Fatalf("owner login failed: %d", loginRec.Code)
	}
	cookies := loginRec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 session cookie, got %d", len(cookies))
	}
	return s, cookies[0], dbPath, master
}

func startConsentFlow(t *testing.T, s *relay, ownerCookie *http.Cookie) (state, challenge string, bindCookie *http.Cookie) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, s.origin+"/gmail/connect", nil)
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(ownerCookie)
	rec := httptest.NewRecorder()
	s.gmailConsent(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /gmail/connect status %d, want 303", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("invalid redirect location: %v", err)
	}
	if loc.Scheme != "https" || loc.Host != "accounts.google.com" || loc.Path != "/o/oauth2/v2/auth" {
		t.Fatalf("unexpected authorization endpoint: %s", loc.String())
	}
	q := loc.Query()
	if q.Get("client_id") != testGmailClientID ||
		q.Get("redirect_uri") != s.origin+"/gmail/callback" ||
		q.Get("response_type") != "code" ||
		q.Get("scope") != "openid email https://www.googleapis.com/auth/gmail.send" ||
		q.Get("access_type") != "offline" ||
		q.Get("prompt") != "consent" ||
		q.Get("code_challenge_method") != "S256" ||
		len(q.Get("code_challenge")) < 43 ||
		len(q.Get("state")) < 43 {
		t.Fatalf("unexpected OAuth query params: %v", q)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == gmailConsentCookieName {
			bindCookie = c
		}
	}
	if bindCookie == nil {
		t.Fatal("missing __Host- binding cookie")
	}
	if !bindCookie.HttpOnly || !bindCookie.Secure || bindCookie.SameSite != http.SameSiteLaxMode || bindCookie.Path != "/" || bindCookie.Domain != "" || bindCookie.MaxAge <= 0 {
		t.Fatalf("unsafe binding cookie attributes: %+v", bindCookie)
	}
	if bindCookie.Value == q.Get("state") || len(bindCookie.Value) < 43 {
		t.Fatal("binding cookie must be an independent random secret")
	}
	return q.Get("state"), q.Get("code_challenge"), bindCookie
}

func TestGmailConsentFlowAndEncryptedStorage(t *testing.T) {
	s, ownerCookie, dbPath, master := gmailConsentFixture(t)

	// Before authorization, stored refresh token is empty.
	if got := s.gmailRefreshToken(); got != "" {
		t.Fatalf("expected empty token before consent, got non-empty")
	}

	// GET /gmail/connect renders same-origin confirmation form without secrets.
	getReq := httptest.NewRequest(http.MethodGet, s.origin+"/gmail/connect", nil)
	getReq.Header.Set("Sec-Fetch-Site", "same-origin")
	getReq.AddCookie(ownerCookie)
	getRec := httptest.NewRecorder()
	s.gmailConsent(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /gmail/connect status %d", getRec.Code)
	}
	if getRec.Header().Get("Cache-Control") != "no-store" ||
		getRec.Header().Get("Referrer-Policy") != "same-origin" ||
		!strings.Contains(getRec.Header().Get("Content-Security-Policy"), "form-action 'self'") {
		t.Fatalf("unexpected headers on connect page: %v", getRec.Header())
	}
	connectBody := getRec.Body.String()
	if !strings.Contains(connectBody, `action="/gmail/connect"`) || !strings.Contains(connectBody, testGmailSender) {
		t.Fatalf("connect form missing expected fields")
	}
	if strings.Contains(connectBody, testGmailClientSecret) || strings.Contains(connectBody, testGmailClientID) {
		t.Fatal("connect page leaked OAuth client credentials")
	}

	state, challenge, bindCookie := startConsentFlow(t, s, ownerCookie)

	var tokenHits, userinfoHits atomic.Int32
	google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			tokenHits.Add(1)
			if r.Method != http.MethodPost {
				t.Errorf("token method %s", r.Method)
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			verifier := r.PostForm.Get("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
			if r.PostForm.Get("grant_type") != "authorization_code" ||
				r.PostForm.Get("code") != "synthetic-auth-code" ||
				r.PostForm.Get("client_id") != testGmailClientID ||
				r.PostForm.Get("client_secret") != testGmailClientSecret ||
				r.PostForm.Get("redirect_uri") != s.origin+"/gmail/callback" ||
				gotChallenge != challenge {
				t.Errorf("unexpected token exchange form: %v", r.PostForm)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  testGmailAccessToken,
				"refresh_token": testGmailRefreshToken,
				"token_type":    "Bearer",
				"scope":         "openid https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/gmail.send",
			})
		case "/userinfo":
			userinfoHits.Add(1)
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+testGmailAccessToken || r.Header.Get("Cookie") != "" {
				t.Errorf("unexpected userinfo request headers")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sub":            "synthetic-sub-001",
				"email":          "OWNER@EXAMPLE.ORG",
				"email_verified": true,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer google.Close()

	s.consent.client = google.Client()
	s.consent.tokenURL = google.URL + "/token"
	s.consent.userinfoURL = google.URL + "/userinfo"

	// Cross-site callback carries SameSite=Lax binding cookie without SameSite=Strict owner session cookie.
	cbURL := s.origin + "/gmail/callback?state=" + url.QueryEscape(state) + "&code=synthetic-auth-code"
	cbReq := httptest.NewRequest(http.MethodGet, cbURL, nil)
	cbReq.Header.Set("Sec-Fetch-Site", "cross-site")
	cbReq.Header.Set("Sec-Fetch-Mode", "navigate")
	cbReq.Header.Set("Sec-Fetch-Dest", "document")
	cbReq.AddCookie(bindCookie)
	cbRec := httptest.NewRecorder()
	s.gmailConsent(cbRec, cbReq)
	if cbRec.Code != http.StatusOK {
		t.Fatalf("GET /gmail/callback status %d: %s", cbRec.Code, cbRec.Body.String())
	}
	if cbRec.Header().Get("Cache-Control") != "no-store" || cbRec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("unexpected callback headers: %v", cbRec.Header())
	}
	cbBody := cbRec.Body.String()
	for _, secret := range []string{testGmailRefreshToken, testGmailAccessToken, testGmailClientSecret, state, bindCookie.Value} {
		if strings.Contains(cbBody, secret) {
			t.Fatalf("callback body leaked sensitive value")
		}
	}
	var cleared bool
	for _, c := range cbRec.Result().Cookies() {
		if c.Name == gmailConsentCookieName && c.MaxAge < 0 && c.HttpOnly && c.Secure && c.Path == "/" {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("callback did not clear binding cookie")
	}
	if tokenHits.Load() != 1 || userinfoHits.Load() != 1 {
		t.Fatalf("unexpected upstream call counts: token=%d userinfo=%d", tokenHits.Load(), userinfoHits.Load())
	}

	if got := s.gmailRefreshToken(); got != testGmailRefreshToken {
		t.Fatalf("gmailRefreshToken mismatch")
	}

	// Single-use state replay must be rejected without calling Google again.
	replayReq := httptest.NewRequest(http.MethodGet, cbURL, nil)
	replayReq.AddCookie(bindCookie)
	replayRec := httptest.NewRecorder()
	s.gmailConsent(replayRec, replayReq)
	if replayRec.Code != http.StatusForbidden {
		t.Fatalf("replayed callback status %d, want 403", replayRec.Code)
	}
	if tokenHits.Load() != 1 {
		t.Fatal("replayed callback triggered upstream token exchange")
	}

	// Verify plaintext refresh token is never persisted unencrypted on disk.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(dbPath + suffix)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(testGmailRefreshToken)) {
			t.Fatalf("plaintext refresh token found in %s%s", dbPath, suffix)
		}
	}

	// Reopen encrypted storage to confirm persistence across restart.
	if err := s.store.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openStorage(dbPath, master)
	if err != nil {
		t.Fatal(err)
	}
	s.store = reopened
	if got := s.gmailRefreshToken(); got != testGmailRefreshToken {
		t.Fatal("refresh token not readable after storage reopen")
	}

	// AAD binds both sender and client ID.
	t.Setenv("GMAIL_SENDER", "different@example.org")
	if got := s.gmailRefreshToken(); got != "" {
		t.Fatal("token decrypted for different sender")
	}
	t.Setenv("GMAIL_SENDER", testGmailSender)
	t.Setenv("GMAIL_CLIENT_ID", "different-client-id.apps.example.invalid")
	if got := s.gmailRefreshToken(); got != "" {
		t.Fatal("token decrypted for different client ID")
	}
	t.Setenv("GMAIL_CLIENT_ID", testGmailClientID)
	if got := s.gmailRefreshToken(); got != testGmailRefreshToken {
		t.Fatal("token should still decrypt for original sender and client ID")
	}

	// Tampered ciphertext in internal table fails authentication.
	var sealed []byte
	if err := s.store.db.QueryRow("SELECT content FROM gmail_oauth_tokens WHERE id=?", gmailTokenRowID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := s.store.db.Exec("UPDATE gmail_oauth_tokens SET content=? WHERE id=?", sealed, gmailTokenRowID); err != nil {
		t.Fatal(err)
	}
	if got := s.gmailRefreshToken(); got != "" {
		t.Fatal("tampered ciphertext was accepted")
	}
}

func TestGmailConsentAuthAndGuards(t *testing.T) {
	s, ownerCookie, _, _ := gmailConsentFixture(t)

	// Unauthenticated GET -> 401 sign-in challenge (not connect form).
	req := httptest.NewRequest(http.MethodGet, s.origin+"/gmail/connect", nil)
	rec := httptest.NewRecorder()
	s.gmailConsent(rec, req)
	if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), `action="/gmail/connect"`) {
		t.Fatalf("unauthenticated GET /gmail/connect: %d", rec.Code)
	}

	// Unauthenticated POST -> 401.
	req = httptest.NewRequest(http.MethodPost, s.origin+"/gmail/connect", nil)
	req.Header.Set("Origin", s.origin)
	rec = httptest.NewRecorder()
	s.gmailConsent(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated POST /gmail/connect: %d", rec.Code)
	}

	// Cross-origin and missing Origin POST -> 403.
	for _, origin := range []string{"", "https://evil.example"} {
		req = httptest.NewRequest(http.MethodPost, s.origin+"/gmail/connect", nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		req.AddCookie(ownerCookie)
		rec = httptest.NewRecorder()
		s.gmailConsent(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("POST /gmail/connect origin=%q got %d, want 403", origin, rec.Code)
		}
	}

	// Cross-site Sec-Fetch-Site rejected on both GET and POST /gmail/connect.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req = httptest.NewRequest(method, s.origin+"/gmail/connect", nil)
		req.Header.Set("Origin", s.origin)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.AddCookie(ownerCookie)
		rec = httptest.NewRecorder()
		s.gmailConsent(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s /gmail/connect cross-site got %d, want 403", method, rec.Code)
		}
	}

	// Non-empty query on /gmail/connect -> 403.
	req = httptest.NewRequest(http.MethodGet, s.origin+"/gmail/connect?extra=1", nil)
	req.AddCookie(ownerCookie)
	rec = httptest.NewRecorder()
	s.gmailConsent(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET /gmail/connect with query got %d, want 403", rec.Code)
	}

	// Unsupported media type on POST /gmail/connect -> 415.
	req = httptest.NewRequest(http.MethodPost, s.origin+"/gmail/connect", strings.NewReader(`{}`))
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(ownerCookie)
	rec = httptest.NewRecorder()
	s.gmailConsent(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("POST JSON got %d, want 415", rec.Code)
	}

	// Wrong Host header -> 403.
	req = httptest.NewRequest(http.MethodGet, s.origin+"/gmail/connect", nil)
	req.Host = "evil.example"
	req.AddCookie(ownerCookie)
	rec = httptest.NewRecorder()
	s.gmailConsent(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wrong Host got %d, want 403", rec.Code)
	}

	// Disallowed HTTP methods -> 405.
	for _, tc := range []struct{ method, path string }{
		{http.MethodPut, "/gmail/connect"},
		{http.MethodPost, "/gmail/callback"},
		{http.MethodHead, "/gmail/callback"},
	} {
		req = httptest.NewRequest(tc.method, s.origin+tc.path, nil)
		req.AddCookie(ownerCookie)
		rec = httptest.NewRecorder()
		s.gmailConsent(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s got %d, want 405", tc.method, tc.path, rec.Code)
		}
	}

	// Non-navigation Sec-Fetch-Mode on callback -> 403.
	req = httptest.NewRequest(http.MethodGet, s.origin+"/gmail/callback?state=abc&code=xyz", nil)
	req.Header.Set("Sec-Fetch-Mode", "cors")
	rec = httptest.NewRecorder()
	s.gmailConsent(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("callback cors mode got %d, want 403", rec.Code)
	}

	// Missing env vars -> 503.
	for _, envKey := range []string{"GMAIL_CLIENT_ID", "GMAIL_CLIENT_SECRET", "GMAIL_SENDER"} {
		t.Run("missing_"+envKey, func(t *testing.T) {
			t.Setenv(envKey, "")
			req := httptest.NewRequest(http.MethodGet, s.origin+"/gmail/connect", nil)
			req.AddCookie(ownerCookie)
			rec := httptest.NewRecorder()
			s.gmailConsent(rec, req)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("missing %s got %d, want 503", envKey, rec.Code)
			}
			if s.gmailRefreshToken() != "" {
				t.Fatal("gmailRefreshToken must be empty when env incomplete")
			}
		})
	}

	// Invalid sender format -> 503.
	t.Run("invalid_sender", func(t *testing.T) {
		t.Setenv("GMAIL_SENDER", "Owner <owner@example.org>")
		req := httptest.NewRequest(http.MethodGet, s.origin+"/gmail/connect", nil)
		req.AddCookie(ownerCookie)
		rec := httptest.NewRecorder()
		s.gmailConsent(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("invalid sender got %d, want 503", rec.Code)
		}
	})

	// Missing encrypted store -> 503.
	origStore := s.store
	s.store = nil
	req = httptest.NewRequest(http.MethodGet, s.origin+"/gmail/connect", nil)
	req.AddCookie(ownerCookie)
	rec = httptest.NewRecorder()
	s.gmailConsent(rec, req)
	if rec.Code != http.StatusServiceUnavailable || s.gmailRefreshToken() != "" {
		t.Fatalf("nil store got %d, want 503", rec.Code)
	}
	s.store = origStore

	// Non-HTTPS origin -> 403.
	httpRelay, err := newRelay(t.TempDir(), "http://127.0.0.1:8772", "")
	if err != nil {
		t.Fatal(err)
	}
	httpRelay.store = origStore
	req = httptest.NewRequest(http.MethodGet, httpRelay.origin+"/gmail/connect", nil)
	rec = httptest.NewRecorder()
	httpRelay.gmailConsent(rec, req)
	if rec.Code != http.StatusForbidden || httpRelay.gmailRefreshToken() != "" {
		t.Fatalf("non-HTTPS relay got %d, want 403", rec.Code)
	}

	// Missing verifier even with HTTPS origin -> 403.
	origVerifier := s.verifier
	s.verifier = nil
	req = httptest.NewRequest(http.MethodGet, s.origin+"/gmail/connect", nil)
	rec = httptest.NewRecorder()
	s.gmailConsent(rec, req)
	if rec.Code != http.StatusForbidden || s.gmailRefreshToken() != "" {
		t.Fatalf("nil verifier got %d, want 403", rec.Code)
	}
	s.verifier = origVerifier
}

func TestGmailConsentBindingExpiryAndOwnerLifetime(t *testing.T) {
	t.Run("cookie_binding_and_no_burn_on_wrong_browser", func(t *testing.T) {
		s, ownerCookie, _, _ := gmailConsentFixture(t)
		state, _, bindCookie := startConsentFlow(t, s, ownerCookie)

		var tokenHits atomic.Int32
		google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/token" {
				tokenHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  testGmailAccessToken,
					"refresh_token": testGmailRefreshToken,
					"token_type":    "Bearer",
					"scope":         gmailOAuthScope,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"email": testGmailSender, "email_verified": true})
		}))
		defer google.Close()
		s.consent.client = google.Client()
		s.consent.tokenURL = google.URL + "/token"
		s.consent.userinfoURL = google.URL + "/userinfo"

		cbURL := s.origin + "/gmail/callback?state=" + url.QueryEscape(state) + "&code=abc"

		// Missing cookie -> 403, does not burn state.
		rec := httptest.NewRecorder()
		s.gmailConsent(rec, httptest.NewRequest(http.MethodGet, cbURL, nil))
		if rec.Code != http.StatusForbidden || tokenHits.Load() != 0 {
			t.Fatalf("missing cookie got %d, tokenHits=%d", rec.Code, tokenHits.Load())
		}

		// Wrong cookie -> 403, does not burn state.
		req := httptest.NewRequest(http.MethodGet, cbURL, nil)
		req.AddCookie(newGmailConsentCookie("wrong-browser-binding", 600))
		rec = httptest.NewRecorder()
		s.gmailConsent(rec, req)
		if rec.Code != http.StatusForbidden || tokenHits.Load() != 0 {
			t.Fatalf("wrong cookie got %d, tokenHits=%d", rec.Code, tokenHits.Load())
		}

		// Originating browser with valid cookie still succeeds.
		req = httptest.NewRequest(http.MethodGet, cbURL, nil)
		req.AddCookie(bindCookie)
		rec = httptest.NewRecorder()
		s.gmailConsent(rec, req)
		if rec.Code != http.StatusOK || s.gmailRefreshToken() != testGmailRefreshToken {
			t.Fatalf("originating browser failed after wrong-browser probe: %d", rec.Code)
		}
	})

	t.Run("expired_state_rejected", func(t *testing.T) {
		s, ownerCookie, _, _ := gmailConsentFixture(t)
		now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
		s.consent.now = func() time.Time { return now }
		state, _, bindCookie := startConsentFlow(t, s, ownerCookie)

		now = now.Add(gmailConsentTTL + time.Second)
		req := httptest.NewRequest(http.MethodGet, s.origin+"/gmail/callback?state="+url.QueryEscape(state)+"&code=abc", nil)
		req.AddCookie(bindCookie)
		rec := httptest.NewRecorder()
		s.gmailConsent(rec, req)
		if rec.Code != http.StatusForbidden || s.gmailRefreshToken() != "" {
			t.Fatalf("expired state got %d, want 403", rec.Code)
		}
	})

	t.Run("owner_lock_cancels_pending_flow", func(t *testing.T) {
		s, ownerCookie, _, _ := gmailConsentFixture(t)
		state, _, bindCookie := startConsentFlow(t, s, ownerCookie)

		lockReq := httptest.NewRequest(http.MethodPost, s.origin+"/session/lock", nil)
		lockReq.Header.Set("Origin", s.origin)
		lockReq.Header.Set("X-Personal-Mail", "1")
		lockReq.AddCookie(ownerCookie)
		lockRec := httptest.NewRecorder()
		s.ServeHTTP(lockRec, lockReq)
		if lockRec.Code != http.StatusNoContent {
			t.Fatalf("lock failed: %d", lockRec.Code)
		}

		req := httptest.NewRequest(http.MethodGet, s.origin+"/gmail/callback?state="+url.QueryEscape(state)+"&code=abc", nil)
		req.AddCookie(bindCookie)
		rec := httptest.NewRecorder()
		s.gmailConsent(rec, req)
		if rec.Code != http.StatusUnauthorized || s.gmailRefreshToken() != "" {
			t.Fatalf("callback after owner lock got %d, want 401", rec.Code)
		}
	})

	t.Run("owner_idle_expiry_cancels_pending_flow", func(t *testing.T) {
		s, ownerCookie, _, _ := gmailConsentFixture(t)
		state, _, bindCookie := startConsentFlow(t, s, ownerCookie)

		key := sha256.Sum256([]byte(ownerCookie.Value))
		s.owners.mu.Lock()
		s.owners.active[key].until = time.Now().Add(-time.Second)
		s.owners.mu.Unlock()

		req := httptest.NewRequest(http.MethodGet, s.origin+"/gmail/callback?state="+url.QueryEscape(state)+"&code=abc", nil)
		req.AddCookie(bindCookie)
		rec := httptest.NewRecorder()
		s.gmailConsent(rec, req)
		if rec.Code != http.StatusUnauthorized || s.gmailRefreshToken() != "" {
			t.Fatalf("callback after idle expiry got %d, want 401", rec.Code)
		}
	})
}

func TestGmailConsentUpstreamAndVerificationFailures(t *testing.T) {
	t.Run("oauth_error_and_duplicate_params", func(t *testing.T) {
		s, ownerCookie, _, _ := gmailConsentFixture(t)
		state, _, bindCookie := startConsentFlow(t, s, ownerCookie)

		// Duplicate state parameter rejected.
		dupReq := httptest.NewRequest(http.MethodGet, s.origin+"/gmail/callback?state="+url.QueryEscape(state)+"&state=other&code=abc", nil)
		dupReq.AddCookie(bindCookie)
		dupRec := httptest.NewRecorder()
		s.gmailConsent(dupRec, dupReq)
		if dupRec.Code != http.StatusBadRequest {
			t.Fatalf("duplicate state got %d, want 400", dupRec.Code)
		}

		// Provider error consumes state and returns 400.
		errReq := httptest.NewRequest(http.MethodGet, s.origin+"/gmail/callback?state="+url.QueryEscape(state)+"&error=access_denied", nil)
		errReq.AddCookie(bindCookie)
		errRec := httptest.NewRecorder()
		s.gmailConsent(errRec, errReq)
		if errRec.Code != http.StatusBadRequest || s.gmailRefreshToken() != "" {
			t.Fatalf("error callback got %d, want 400", errRec.Code)
		}

		// Consumed state cannot be reused.
		againReq := httptest.NewRequest(http.MethodGet, s.origin+"/gmail/callback?state="+url.QueryEscape(state)+"&code=abc", nil)
		againReq.AddCookie(bindCookie)
		againRec := httptest.NewRecorder()
		s.gmailConsent(againRec, againReq)
		if againRec.Code != http.StatusForbidden {
			t.Fatalf("reuse after error got %d, want 403", againRec.Code)
		}
	})

	cases := []struct {
		name         string
		tokenFn      func(http.ResponseWriter, *http.Request)
		userinfoFn   func(http.ResponseWriter, *http.Request)
		wantStatus   int
		shortTimeout bool
	}{
		{
			name: "token_redirect_refused",
			tokenFn: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/redirected", http.StatusFound)
			},
			wantStatus: http.StatusBadGateway,
		},
		{
			name: "userinfo_redirect_refused",
			tokenFn: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  testGmailAccessToken,
					"refresh_token": testGmailRefreshToken,
					"token_type":    "Bearer",
					"scope":         gmailOAuthScope,
				})
			},
			userinfoFn: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/redirected", http.StatusFound)
			},
			wantStatus: http.StatusBadGateway,
		},
		{
			name: "missing_refresh_token",
			tokenFn: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token": testGmailAccessToken,
					"token_type":   "Bearer",
					"scope":        gmailOAuthScope,
				})
			},
			wantStatus: http.StatusBadGateway,
		},
		{
			name: "missing_gmail_send_scope",
			tokenFn: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  testGmailAccessToken,
					"refresh_token": testGmailRefreshToken,
					"token_type":    "Bearer",
					"scope":         "openid email",
				})
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name: "unexpected_extra_scope",
			tokenFn: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  testGmailAccessToken,
					"refresh_token": testGmailRefreshToken,
					"token_type":    "Bearer",
					"scope":         gmailOAuthScope + " https://mail.google.com/",
				})
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name: "unverified_email_rejected",
			tokenFn: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  testGmailAccessToken,
					"refresh_token": testGmailRefreshToken,
					"token_type":    "Bearer",
					"scope":         gmailOAuthScope,
				})
			},
			userinfoFn: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"email":          testGmailSender,
					"email_verified": false,
				})
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name: "sender_mismatch_rejected",
			tokenFn: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  testGmailAccessToken,
					"refresh_token": testGmailRefreshToken,
					"token_type":    "Bearer",
					"scope":         gmailOAuthScope,
				})
			},
			userinfoFn: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"email":          "someone-else@example.org",
					"email_verified": true,
				})
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name: "token_timeout",
			tokenFn: func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
				}
			},
			wantStatus:   http.StatusBadGateway,
			shortTimeout: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, ownerCookie, _, _ := gmailConsentFixture(t)
			if tc.shortTimeout {
				s.consent.timeout = 120 * time.Millisecond
			}
			state, _, bindCookie := startConsentFlow(t, s, ownerCookie)

			var redirectFollowed atomic.Bool
			google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					if tc.tokenFn != nil {
						tc.tokenFn(w, r)
					}
				case "/userinfo":
					if tc.userinfoFn != nil {
						tc.userinfoFn(w, r)
					}
				case "/redirected":
					redirectFollowed.Store(true)
					w.WriteHeader(http.StatusOK)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer google.Close()

			s.consent.client = google.Client()
			s.consent.tokenURL = google.URL + "/token"
			s.consent.userinfoURL = google.URL + "/userinfo"

			req := httptest.NewRequest(http.MethodGet, s.origin+"/gmail/callback?state="+url.QueryEscape(state)+"&code=synthetic-code", nil)
			req.AddCookie(bindCookie)
			rec := httptest.NewRecorder()
			s.gmailConsent(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("got status %d, want %d", rec.Code, tc.wantStatus)
			}
			if redirectFollowed.Load() {
				t.Fatal("OAuth HTTP client followed a redirect")
			}
			if s.gmailRefreshToken() != "" {
				t.Fatal("failed consent persisted a refresh token")
			}
		})
	}
}
