// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func syntheticMIME(from, to, cc, bcc, body string) []byte {
	var b strings.Builder
	b.WriteString("Date: Tue, 15 Dec 2026 10:00:00 +0000\r\n")
	if from != "" {
		b.WriteString("From: " + from + "\r\n")
	}
	if to != "" {
		b.WriteString("To: " + to + "\r\n")
	}
	if cc != "" {
		b.WriteString("Cc: " + cc + "\r\n")
	}
	if bcc != "" {
		b.WriteString("Bcc: " + bcc + "\r\n")
	}
	b.WriteString("Subject: Synthetic test\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	b.WriteString("\r\n")
	b.WriteString(body)
	return []byte(b.String())
}

func makeGmailSendPayload(t *testing.T, email string, raw []byte) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{
		"email": email,
		"raw":   base64.RawURLEncoding.EncodeToString(raw),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func testGmailClient(ts *httptest.Server) *http.Client {
	tr := ts.Client().Transport.(*http.Transport).Clone()
	tr.Proxy = nil
	return &http.Client{
		Transport:     tr,
		Timeout:       5 * time.Second,
		CheckRedirect: gmailRedirectPolicy,
	}
}

func configureTestGmailSender(s *relay, ts *httptest.Server, sender string) {
	s.gmailSend = &gmailSender{
		clientID:        "synthetic-client-id",
		clientSecret:    "synthetic-client-secret-do-not-leak",
		refreshToken:    "synthetic-refresh-token-do-not-leak",
		sender:          strings.ToLower(sender),
		tokenURL:        ts.URL + "/token",
		userInfoURL:     ts.URL + "/userinfo",
		sendURL:         ts.URL + "/send",
		tokenTimeout:    2 * time.Second,
		userInfoTimeout: 2 * time.Second,
		sendTimeout:     2 * time.Second,
		client:          testGmailClient(ts),
	}
}

func postGmailSend(s *relay, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, s.origin+"/store/gmail-send", strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
	req.Header.Set("X-Personal-Mail", "1")
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func TestGmailSendConfigValidation(t *testing.T) {
	envOf := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	if g, err := gmailSenderFromEnv(envOf(map[string]string{})); err != nil || g != nil {
		t.Fatalf("empty env: got (%v, %v)", g, err)
	}
	incompleteCases := []map[string]string{
		{"GMAIL_CLIENT_ID": "id"},
		{"GMAIL_CLIENT_ID": "id", "GMAIL_CLIENT_SECRET": "sec", "GMAIL_REFRESH_TOKEN": "ref"},
		{"GMAIL_CLIENT_ID": "id", "GMAIL_CLIENT_SECRET": "sec", "GMAIL_SENDER": "alice@example.org"},
		{"GMAIL_CLIENT_ID": " ", "GMAIL_CLIENT_SECRET": "sec", "GMAIL_REFRESH_TOKEN": "ref", "GMAIL_SENDER": "alice@example.org"},
		{"GMAIL_CLIENT_ID": "id\r\n", "GMAIL_CLIENT_SECRET": "sec", "GMAIL_REFRESH_TOKEN": "ref", "GMAIL_SENDER": "alice@example.org"},
		{"GMAIL_CLIENT_ID": "id", "GMAIL_CLIENT_SECRET": "bad secret", "GMAIL_REFRESH_TOKEN": "ref", "GMAIL_SENDER": "alice@example.org"},
		{"GMAIL_CLIENT_ID": "id", "GMAIL_CLIENT_SECRET": "sec", "GMAIL_REFRESH_TOKEN": "ref\x00x", "GMAIL_SENDER": "alice@example.org"},
		{"GMAIL_CLIENT_ID": "id", "GMAIL_CLIENT_SECRET": "sec", "GMAIL_REFRESH_TOKEN": "ref", "GMAIL_SENDER": "Alice <alice@example.org>"},
		{"GMAIL_CLIENT_ID": "id", "GMAIL_CLIENT_SECRET": "sec", "GMAIL_REFRESH_TOKEN": "ref", "GMAIL_SENDER": "not-an-email"},
		{"GMAIL_CLIENT_ID": "id", "GMAIL_CLIENT_SECRET": "sec", "GMAIL_REFRESH_TOKEN": "ref", "GMAIL_SENDER": "alice@localhost"},
		{"GMAIL_CLIENT_ID": "id", "GMAIL_CLIENT_SECRET": "sec", "GMAIL_REFRESH_TOKEN": "ref", "GMAIL_SENDER": "a@example.org,b@example.org"},
	}
	for i, tc := range incompleteCases {
		if g, err := gmailSenderFromEnv(envOf(tc)); err == nil || g != nil {
			t.Fatalf("case %d: expected error for invalid/incomplete config, got (%v, %v)", i, g, err)
		}
	}

	g, err := gmailSenderFromEnv(envOf(map[string]string{
		"GMAIL_CLIENT_ID":     "cid-1",
		"GMAIL_CLIENT_SECRET": "csec-1",
		"GMAIL_REFRESH_TOKEN": "rtok-1",
		"GMAIL_SENDER":        "Alice@Example.ORG",
	}))
	if err != nil || g == nil {
		t.Fatalf("valid env failed: %v", err)
	}
	if g.sender != "alice@example.org" {
		t.Fatalf("expected lowercased sender, got %q", g.sender)
	}
	if g.tokenURL != gmailTokenEndpoint || g.userInfoURL != gmailUserInfoEndpoint || g.sendURL != gmailSendEndpoint {
		t.Fatal("expected fixed official Google HTTPS endpoints")
	}
	if validateGmailEndpoint("http://oauth2.googleapis.com/token") == nil {
		t.Fatal("accepted non-HTTPS endpoint")
	}
	if validateGmailEndpoint("https://oauth2.googleapis.com/token?x=1") == nil {
		t.Fatal("accepted endpoint with query string")
	}

	// Verify X-Mail-Gmail-API header only appears on authorized /store responses when configured.
	s, _ := fixture(t)
	getPrefs := func(authed bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, s.origin+"/store/preferences", nil)
		req.Header.Set("X-Personal-Mail", "1")
		if authed {
			req.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		return w
	}
	if w := getPrefs(true); w.Header().Get("X-Mail-Gmail-API") != "" {
		t.Fatalf("unexpected X-Mail-Gmail-API when unconfigured: %q", w.Header().Get("X-Mail-Gmail-API"))
	}
	s.gmailSend = g
	s.receiveOnly = true
	if w := getPrefs(false); w.Code != http.StatusForbidden || w.Header().Get("X-Mail-Gmail-API") != "" {
		t.Fatalf("unauthorized /store leaked header or wrong code: %d %q", w.Code, w.Header().Get("X-Mail-Gmail-API"))
	}
	if w := getPrefs(true); w.Code != http.StatusNoContent || w.Header().Get("X-Mail-Gmail-API") != "1" || w.Header().Get("X-Mail-Receive-Only") != "1" {
		t.Fatalf("expected authorized /store headers, got code=%d api=%q ro=%q", w.Code, w.Header().Get("X-Mail-Gmail-API"), w.Header().Get("X-Mail-Receive-Only"))
	}
	// SMTP tunnel remains disabled when MAIL_RECEIVE_ONLY=1 even if Gmail API is configured.
	smtpReq := httptest.NewRequest(http.MethodGet, s.origin+"/tunnel/smtp", nil)
	smtpReq.Header.Set("Origin", s.origin)
	smtpReq.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
	smtpW := httptest.NewRecorder()
	s.ServeHTTP(smtpW, smtpReq)
	if smtpW.Code != http.StatusForbidden {
		t.Fatalf("expected SMTP 403 when receiveOnly=true, got %d", smtpW.Code)
	}
}

func TestGmailSendRouteGuards(t *testing.T) {
	s, _ := fixture(t)
	payload := makeGmailSendPayload(t, "alice@example.org", syntheticMIME("alice@example.org", "bob@example.org", "", "", "hello"))

	// Missing session, wrong origin, missing X-Personal-Mail, wrong host, query string -> 403.
	for _, bad := range []string{"session", "origin", "header", "host", "query", "sec-fetch"} {
		target := s.origin + "/store/gmail-send"
		if bad == "query" {
			target += "?a=1"
		}
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(payload))
		req.Header.Set("Origin", s.origin)
		req.Header.Set("X-Personal-Mail", "1")
		req.Header.Set("Content-Type", "application/json")
		if bad != "session" {
			req.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
		}
		if bad == "origin" {
			req.Header.Set("Origin", "https://evil.example")
		}
		if bad == "header" {
			req.Header.Del("X-Personal-Mail")
		}
		if bad == "host" {
			req.Host = "evil.example"
		}
		if bad == "sec-fetch" {
			req.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("guard %s: expected 403 got %d", bad, w.Code)
		}
	}

	// Wrong method -> 405.
	getReq := httptest.NewRequest(http.MethodGet, s.origin+"/store/gmail-send", nil)
	getReq.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
	getReq.Header.Set("X-Personal-Mail", "1")
	getW := httptest.NewRecorder()
	s.ServeHTTP(getW, getReq)
	if getW.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /store/gmail-send expected 405 got %d", getW.Code)
	}

	// Wrong Content-Type -> 415.
	ctReq := httptest.NewRequest(http.MethodPost, s.origin+"/store/gmail-send", strings.NewReader(payload))
	ctReq.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
	ctReq.Header.Set("X-Personal-Mail", "1")
	ctReq.Header.Set("Origin", s.origin)
	ctReq.Header.Set("Content-Type", "text/plain")
	ctW := httptest.NewRecorder()
	s.ServeHTTP(ctW, ctReq)
	if ctW.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain expected 415 got %d", ctW.Code)
	}

	// Unconfigured relay -> 503 failed/not_configured.
	w := postGmailSend(s, payload)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured expected 503 got %d", w.Code)
	}
	var resp gmailSendResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Status != "failed" || resp.Code != "not_configured" {
		t.Fatalf("unexpected unconfigured body: %s", w.Body.String())
	}

	// Password-protected owner session enforcement.
	osRelay, loginBody := ownerFixture(t)
	db, err := openStorage(filepath.Join(osRelay.root, "owner.sqlite"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	osRelay.store = db
	t.Cleanup(func() { osRelay.store.db.Close() })

	// No session cookie -> 403.
	noSess := httptest.NewRequest(http.MethodPost, osRelay.origin+"/store/gmail-send", strings.NewReader(payload))
	noSess.Header.Set("Origin", osRelay.origin)
	noSess.Header.Set("X-Personal-Mail", "1")
	noSess.Header.Set("Content-Type", "application/json")
	noSessW := httptest.NewRecorder()
	osRelay.ServeHTTP(noSessW, noSess)
	if noSessW.Code != http.StatusForbidden {
		t.Fatalf("owner mode without cookie expected 403 got %d", noSessW.Code)
	}

	// Valid owner session -> reaches handler (503 since unconfigured), then revoked after lock -> 403.
	cookie := ownerRequest(t, osRelay, "/session/login", nil, loginBody, osRelay.origin, "", 204).Result().Cookies()[0]
	authedReq := httptest.NewRequest(http.MethodPost, osRelay.origin+"/store/gmail-send", strings.NewReader(payload))
	authedReq.AddCookie(cookie)
	authedReq.Header.Set("Origin", osRelay.origin)
	authedReq.Header.Set("X-Personal-Mail", "1")
	authedReq.Header.Set("Content-Type", "application/json")
	authedW := httptest.NewRecorder()
	osRelay.ServeHTTP(authedW, authedReq)
	if authedW.Code != http.StatusServiceUnavailable {
		t.Fatalf("owner mode with valid cookie expected 503 got %d", authedW.Code)
	}
	ownerRequest(t, osRelay, "/session/lock", cookie, "", osRelay.origin, "", 204)
	lockedReq := httptest.NewRequest(http.MethodPost, osRelay.origin+"/store/gmail-send", strings.NewReader(payload))
	lockedReq.AddCookie(cookie)
	lockedReq.Header.Set("Origin", osRelay.origin)
	lockedReq.Header.Set("X-Personal-Mail", "1")
	lockedReq.Header.Set("Content-Type", "application/json")
	lockedW := httptest.NewRecorder()
	osRelay.ServeHTTP(lockedW, lockedReq)
	if lockedW.Code != http.StatusForbidden {
		t.Fatalf("locked owner session expected 403 got %d", lockedW.Code)
	}
}

func TestGmailSendSuccessAndPayload(t *testing.T) {
	s, _ := fixture(t)
	s.receiveOnly = true // Sending via Gmail API still works even when SMTP receive-only is enabled.

	var sendCalls atomic.Int32
	var gotRaw []byte
	accessToken := "synthetic-access-token-secret-xyz"

	google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if r.Method != http.MethodPost {
				t.Errorf("token method %s", r.Method)
			}
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse form: %v", err)
			}
			if r.PostForm.Get("grant_type") != "refresh_token" ||
				r.PostForm.Get("client_id") != "synthetic-client-id" ||
				r.PostForm.Get("client_secret") != "synthetic-client-secret-do-not-leak" ||
				r.PostForm.Get("refresh_token") != "synthetic-refresh-token-do-not-leak" {
				t.Errorf("unexpected token form: %v", r.PostForm)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": accessToken,
				"token_type":   "Bearer",
				"expires_in":   3599,
				"scope":        gmailSendScope + " " + gmailUserEmailScope,
			})
		case "/userinfo":
			if r.Header.Get("Authorization") != "Bearer "+accessToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"email":          "Alice@example.org",
				"verified_email": true,
			})
		case "/send":
			sendCalls.Add(1)
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+accessToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var req struct {
				Raw string `json:"raw"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			decoded, err := base64.RawURLEncoding.Strict().DecodeString(req.Raw)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			gotRaw = decoded
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "gmail-msg-42", "threadId": "gmail-thr-42"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer google.Close()
	configureTestGmailSender(s, google, "alice@example.org")

	raw := syntheticMIME(
		"\"Alice\" <alice@example.org>",
		"Bob <bob@example.org>",
		"Carol <carol@example.org>",
		"Dave <dave@example.org>",
		"Hello over HTTPS!",
	)
	w := postGmailSend(s, makeGmailSendPayload(t, "alice@example.org", raw))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 got %d: %s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Mail-Gmail-API") != "1" || w.Header().Get("X-Mail-Storage") != "aes-gcm-v1" {
		t.Fatalf("missing response headers: %v", w.Header())
	}
	var resp gmailSendResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Status != "sent" {
		t.Fatalf("unexpected response: %s", w.Body.String())
	}
	if sendCalls.Load() != 1 {
		t.Fatalf("expected 1 send call, got %d", sendCalls.Load())
	}
	if !bytes.Equal(gotRaw, raw) {
		t.Fatal("sent MIME payload did not match input")
	}
	// Ensure no secrets ever leak to browser responses.
	for _, secret := range []string{"synthetic-client-secret-do-not-leak", "synthetic-refresh-token-do-not-leak", accessToken} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("response leaked secret %q", secret)
		}
	}
}

func TestGmailSendScopeAndAccountChecks(t *testing.T) {
	raw := syntheticMIME("alice@example.org", "bob@example.org", "", "", "body")
	payload := makeGmailSendPayload(t, "alice@example.org", raw)

	t.Run("missing scopes", func(t *testing.T) {
		for _, scope := range []string{"", gmailSendScope, gmailUserEmailScope, "https://www.googleapis.com/auth/gmail.readonly"} {
			s, _ := fixture(t)
			var sendCalls atomic.Int32
			google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token": "tok-1",
						"token_type":   "Bearer",
						"scope":        scope,
					})
				case "/send":
					sendCalls.Add(1)
				}
			}))
			configureTestGmailSender(s, google, "alice@example.org")
			w := postGmailSend(s, payload)
			google.Close()
			if w.Code != http.StatusBadGateway {
				t.Fatalf("scope %q: expected 502 got %d", scope, w.Code)
			}
			var resp gmailSendResponse
			if json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Status != "failed" || resp.Code != "scope_mismatch" {
				t.Fatalf("scope %q: unexpected body %s", scope, w.Body.String())
			}
			if sendCalls.Load() != 0 {
				t.Fatalf("scope %q: /send must not be called", scope)
			}
		}
	})

	t.Run("authenticated account mismatch or unverified", func(t *testing.T) {
		cases := []map[string]any{
			{"email": "other@example.org", "verified_email": true},
			{"email": "alice@example.org", "verified_email": false},
			{"email": "alice@example.org"},
		}
		for i, info := range cases {
			s, _ := fixture(t)
			var sendCalls atomic.Int32
			google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token": "tok-1",
						"token_type":   "Bearer",
						"scope":        gmailSendScope + " " + gmailUserEmailScope,
					})
				case "/userinfo":
					_ = json.NewEncoder(w).Encode(info)
				case "/send":
					sendCalls.Add(1)
				}
			}))
			configureTestGmailSender(s, google, "alice@example.org")
			w := postGmailSend(s, payload)
			google.Close()
			if w.Code != http.StatusBadGateway {
				t.Fatalf("case %d: expected 502 got %d", i, w.Code)
			}
			var resp gmailSendResponse
			if json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Status != "failed" || resp.Code != "account_mismatch" {
				t.Fatalf("case %d: unexpected body %s", i, w.Body.String())
			}
			if sendCalls.Load() != 0 {
				t.Fatalf("case %d: /send must not be called", i)
			}
		}
	})

	t.Run("bound email and RFC822 From mismatch stop before OAuth", func(t *testing.T) {
		s, _ := fixture(t)
		var hits atomic.Int32
		google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
		}))
		defer google.Close()
		configureTestGmailSender(s, google, "alice@example.org")

		// Request email mismatch.
		w1 := postGmailSend(s, makeGmailSendPayload(t, "other@example.org", raw))
		if w1.Code != http.StatusUnprocessableEntity {
			t.Fatalf("req email mismatch expected 422 got %d", w1.Code)
		}
		// RFC822 From mismatch.
		badFrom := syntheticMIME("spoof@example.org", "bob@example.org", "", "", "body")
		w2 := postGmailSend(s, makeGmailSendPayload(t, "alice@example.org", badFrom))
		if w2.Code != http.StatusUnprocessableEntity {
			t.Fatalf("From mismatch expected 422 got %d", w2.Code)
		}
		if hits.Load() != 0 {
			t.Fatalf("expected 0 upstream calls on sender mismatch, got %d", hits.Load())
		}
	})

	t.Run("oauth refresh refused", func(t *testing.T) {
		s, _ := fixture(t)
		var sendCalls atomic.Int32
		google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/token":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			case "/send":
				sendCalls.Add(1)
			}
		}))
		defer google.Close()
		configureTestGmailSender(s, google, "alice@example.org")
		w := postGmailSend(s, payload)
		if w.Code != http.StatusBadGateway {
			t.Fatalf("expected 502 got %d", w.Code)
		}
		var resp gmailSendResponse
		if json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Status != "failed" || resp.Code != "oauth_refused" {
			t.Fatalf("unexpected body: %s", w.Body.String())
		}
		if sendCalls.Load() != 0 {
			t.Fatal("/send must not be called")
		}
	})
}

func TestGmailSendMIMEValidationAndSizeLimit(t *testing.T) {
	s, _ := fixture(t)
	var hits atomic.Int32
	google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer google.Close()
	configureTestGmailSender(s, google, "alice@example.org")

	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = "u" + string(rune('a'+i/26)) + string(rune('a'+i%26)) + "@example.org"
	}

	// RFC 2047 encoded-word containing CRLF injection in To display name.
	injectedWord := "=?UTF-8?B?" + base64.StdEncoding.EncodeToString([]byte("Bob\r\nBcc: evil@example.org")) + "?="

	badMessages := map[string][]byte{
		"bare_lf":          []byte("From: alice@example.org\nTo: bob@example.org\r\n\r\nhi"),
		"bare_cr":          []byte("From: alice@example.org\rTo: bob@example.org\r\n\r\nhi"),
		"nul_in_header":    []byte("From: alice@example.org\r\nTo: bob@example.org\x00\r\n\r\nhi"),
		"dup_from":         []byte("From: alice@example.org\r\nFrom: alice@example.org\r\nTo: bob@example.org\r\n\r\nhi"),
		"dup_to":           []byte("From: alice@example.org\r\nTo: bob@example.org\r\nTo: carol@example.org\r\n\r\nhi"),
		"dup_bcc":          []byte("From: alice@example.org\r\nTo: bob@example.org\r\nBcc: c@example.org\r\nBcc: d@example.org\r\n\r\nhi"),
		"sender_smuggle":   []byte("From: alice@example.org\r\nSender: evil@example.org\r\nTo: bob@example.org\r\n\r\nhi"),
		"resent_bcc":       []byte("From: alice@example.org\r\nTo: bob@example.org\r\nResent-Bcc: evil@example.org\r\n\r\nhi"),
		"multi_from":       syntheticMIME("alice@example.org, evil@example.org", "bob@example.org", "", "", "hi"),
		"no_recipients":    syntheticMIME("alice@example.org", "", "", "", "hi"),
		"bad_to":           syntheticMIME("alice@example.org", "not-an-address", "", "", "hi"),
		"bad_cc":           syntheticMIME("alice@example.org", "bob@example.org", "bad@localhost", "", "hi"),
		"bad_bcc":          syntheticMIME("alice@example.org", "bob@example.org", "", "bad@@example.org", "hi"),
		"group_syntax":     syntheticMIME("alice@example.org", "Team: bob@example.org;", "", "", "hi"),
		"rfc2047_inject":   syntheticMIME("alice@example.org", injectedWord+" <bob@example.org>", "", "", "hi"),
		"too_many_rcpts":   syntheticMIME("alice@example.org", strings.Join(tooMany, ", "), "", "", "hi"),
		"header_space":     []byte("From : alice@example.org\r\nTo: bob@example.org\r\n\r\nhi"),
		"missing_body_sep": []byte("From: alice@example.org\r\nTo: bob@example.org\r\n"),
	}
	for name, raw := range badMessages {
		w := postGmailSend(s, makeGmailSendPayload(t, "alice@example.org", raw))
		if w.Code != http.StatusBadRequest {
			t.Errorf("case %s: expected 400 got %d (%s)", name, w.Code, w.Body.String())
		}
	}

	// Non-strict base64url (padded or embedded newline) rejected.
	validRaw := syntheticMIME("alice@example.org", "bob@example.org", "", "", "hi")
	padded := base64.URLEncoding.EncodeToString(validRaw)
	if !strings.Contains(padded, "=") {
		validRaw = append(validRaw, 'x')
		padded = base64.URLEncoding.EncodeToString(validRaw)
	}
	paddedJSON, _ := json.Marshal(map[string]string{"email": "alice@example.org", "raw": padded})
	if w := postGmailSend(s, string(paddedJSON)); w.Code != http.StatusBadRequest {
		t.Fatalf("padded base64url expected 400 got %d", w.Code)
	}

	// Unknown JSON fields rejected.
	if w := postGmailSend(s, `{"email":"alice@example.org","raw":"`+base64.RawURLEncoding.EncodeToString(validRaw)+`","extra":1}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown JSON field expected 400 got %d", w.Code)
	}

	// Raw MIME > 8 MiB rejected with 413.
	oversized := append(syntheticMIME("alice@example.org", "bob@example.org", "", "", ""), bytes.Repeat([]byte("a"), gmailSendRawLimit)...)
	if len(oversized) <= gmailSendRawLimit {
		t.Fatal("expected oversized MIME")
	}
	if w := postGmailSend(s, makeGmailSendPayload(t, "alice@example.org", oversized)); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized raw MIME expected 413 got %d", w.Code)
	}
	if hits.Load() != 0 {
		t.Fatalf("validation failures must not contact Google, got %d hits", hits.Load())
	}

	// Folded valid MIME headers with quoted display name containing colon pass validation.
	folded := []byte("Date: Tue, 15 Dec 2026 10:00:00 +0000\r\n" +
		"From: \"Dept: Ops\" <alice@example.org>\r\n" +
		"To: Bob <bob@example.org>,\r\n" +
		" Carol <carol@example.org>\r\n" +
		"Bcc: Dave <dave@example.org>\r\n" +
		"Subject: Folded\r\n\r\nBody")
	if err := validateGmailSendMIME(folded, "alice@example.org"); err != nil {
		t.Fatalf("valid folded MIME rejected: %v", err)
	}
}

func TestGmailSendNoRedirectsAndAmbiguousOutcomes(t *testing.T) {
	raw := syntheticMIME("alice@example.org", "bob@example.org", "", "", "body")
	payload := makeGmailSendPayload(t, "alice@example.org", raw)

	t.Run("redirects denied on token, userinfo and send", func(t *testing.T) {
		var targetHits atomic.Int32
		redirectTarget := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer redirectTarget.Close()

		for _, where := range []string{"/token", "/userinfo", "/send"} {
			s, _ := fixture(t)
			var sendCalls atomic.Int32
			google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == where {
					if where == "/send" {
						sendCalls.Add(1)
					}
					http.Redirect(w, r, redirectTarget.URL+"/steal", http.StatusFound)
					return
				}
				switch r.URL.Path {
				case "/token":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token": "tok-1",
						"token_type":   "Bearer",
						"scope":        gmailSendScope + " " + gmailUserEmailScope,
					})
				case "/userinfo":
					_ = json.NewEncoder(w).Encode(map[string]any{"email": "alice@example.org", "verified_email": true})
				case "/send":
					sendCalls.Add(1)
				}
			}))
			configureTestGmailSender(s, google, "alice@example.org")
			w := postGmailSend(s, payload)
			google.Close()
			if where == "/send" {
				if w.Code != http.StatusGatewayTimeout || sendCalls.Load() != 1 {
					t.Fatalf("redirect on /send: expected 504 and 1 call, got %d and %d", w.Code, sendCalls.Load())
				}
			} else if w.Code != http.StatusBadGateway || sendCalls.Load() != 0 {
				t.Fatalf("redirect on %s: expected 502 and 0 send calls, got %d and %d", where, w.Code, sendCalls.Load())
			}
		}
		if targetHits.Load() != 0 {
			t.Fatalf("redirect target was contacted %d times", targetHits.Load())
		}
	})

	t.Run("ambiguous send outcomes return 504 with no retries", func(t *testing.T) {
		modes := []string{"http500", "http503", "http408", "bad200json", "missing200id", "timeout"}
		for _, mode := range modes {
			s, _ := fixture(t)
			var sendCalls atomic.Int32
			google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token": "tok-1",
						"token_type":   "Bearer",
						"scope":        gmailSendScope + " " + gmailUserEmailScope,
					})
				case "/userinfo":
					_ = json.NewEncoder(w).Encode(map[string]any{"email": "alice@example.org", "verified_email": true})
				case "/send":
					sendCalls.Add(1)
					switch mode {
					case "http500":
						w.WriteHeader(http.StatusInternalServerError)
					case "http503":
						w.WriteHeader(http.StatusServiceUnavailable)
					case "http408":
						w.WriteHeader(http.StatusRequestTimeout)
					case "bad200json":
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte("{truncated"))
					case "missing200id":
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(`{"threadId":"t1"}`))
					case "timeout":
						time.Sleep(200 * time.Millisecond)
					}
				}
			}))
			configureTestGmailSender(s, google, "alice@example.org")
			if mode == "timeout" {
				s.gmailSend.sendTimeout = 50 * time.Millisecond
			}
			w := postGmailSend(s, payload)
			google.Close()
			if w.Code != http.StatusGatewayTimeout {
				t.Fatalf("mode %s: expected 504 got %d (%s)", mode, w.Code, w.Body.String())
			}
			var resp gmailSendResponse
			if json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Status != "ambiguous" || resp.Code != "delivery_uncertain" {
				t.Fatalf("mode %s: expected distinct ambiguous response, got %s", mode, w.Body.String())
			}
			if sendCalls.Load() != 1 {
				t.Fatalf("mode %s: expected exactly 1 send attempt (no retries), got %d", mode, sendCalls.Load())
			}
		}
	})

	t.Run("definite Gmail 4xx refusals are not ambiguous and not retried", func(t *testing.T) {
		cases := []struct {
			upstream   int
			wantHTTP   int
			wantStatus string
			wantCode   string
		}{
			{http.StatusBadRequest, http.StatusUnprocessableEntity, "rejected", "gmail_rejected"},
			{http.StatusTooManyRequests, http.StatusTooManyRequests, "rejected", "rate_limited"},
			{http.StatusUnauthorized, http.StatusBadGateway, "failed", "gmail_auth_refused"},
		}
		for _, tc := range cases {
			s, _ := fixture(t)
			var sendCalls atomic.Int32
			google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token": "tok-1",
						"token_type":   "Bearer",
						"scope":        gmailSendScope + " " + gmailUserEmailScope,
					})
				case "/userinfo":
					_ = json.NewEncoder(w).Encode(map[string]any{"email": "alice@example.org", "verified_email": true})
				case "/send":
					sendCalls.Add(1)
					w.WriteHeader(tc.upstream)
				}
			}))
			configureTestGmailSender(s, google, "alice@example.org")
			w := postGmailSend(s, payload)
			google.Close()
			if w.Code != tc.wantHTTP {
				t.Fatalf("upstream %d: expected %d got %d", tc.upstream, tc.wantHTTP, w.Code)
			}
			var resp gmailSendResponse
			if json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Status != tc.wantStatus || resp.Code != tc.wantCode {
				t.Fatalf("upstream %d: unexpected body %s", tc.upstream, w.Body.String())
			}
			if sendCalls.Load() != 1 {
				t.Fatalf("upstream %d: expected 1 send call, got %d", tc.upstream, sendCalls.Load())
			}
		}
	})
}
