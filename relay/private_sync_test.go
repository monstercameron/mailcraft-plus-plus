// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type privateTestClient struct {
	origin    string
	sessionID string
	keyID     string
	c2s       cipher.AEAD
	s2c       cipher.AEAD
}

func privateSyncFixture(t *testing.T) (*relay, *http.Cookie, string) {
	t.Helper()
	t.Cleanup(func() { privateNow = time.Now })
	s, loginBody := ownerFixture(t)
	var err error
	s.store, err = openStorage(filepath.Join(t.TempDir(), "private.sqlite"), bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.store.db.Close() })
	cookie := ownerRequest(t, s, "/session/login", nil, loginBody, s.origin, "", 204).Result().Cookies()[0]
	return s, cookie, loginBody
}

func privateServe(s *relay, w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
	if r.URL.Path == "/session/private" {
		s.privateSync(w, r, nil)
		return
	}
	w.Header().Set("X-Mail-Storage", "aes-gcm-v1")
	if next == nil {
		key := strings.TrimPrefix(r.URL.Path, "/store/")
		next = func(rw http.ResponseWriter, req *http.Request) {
			s.store.serve(rw, req, key)
		}
	}
	s.privateSync(w, r, next)
}

func negotiatePrivateClient(t *testing.T, s *relay, cookie *http.Cookie) *privateTestClient {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientPub := priv.PublicKey().Bytes()
	payload, err := json.Marshal(privateHandshakeRequest{
		V:               privateSyncVersion,
		ClientPublicKey: base64.RawURLEncoding.EncodeToString(clientPub),
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, s.origin+"/session/private", bytes.NewReader(payload))
	req.Header.Set("Origin", s.origin)
	req.Header.Set("X-Personal-Mail", "1")
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	privateServe(s, w, req, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("handshake status %d: %s", w.Code, w.Body.String())
	}
	var resp privateHandshakeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.V != privateSyncVersion || len(resp.KeyID) != 32 || resp.SessionID == "" {
		t.Fatalf("unexpected handshake response: %+v", resp)
	}
	serverPubRaw, err := base64.RawURLEncoding.DecodeString(resp.ServerPublicKey)
	if err != nil {
		t.Fatal(err)
	}
	serverPub, err := ecdh.P256().NewPublicKey(serverPubRaw)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := priv.ECDH(serverPub)
	if err != nil {
		t.Fatal(err)
	}
	c2s, s2c, err := derivePrivateAEADs(shared, s.origin, resp.SessionID, resp.KeyID, clientPub, serverPubRaw)
	if err != nil {
		t.Fatal(err)
	}
	return &privateTestClient{
		origin:    s.origin,
		sessionID: resp.SessionID,
		keyID:     resp.KeyID,
		c2s:       c2s,
		s2c:       s2c,
	}
}

func (c *privateTestClient) buildRequest(t *testing.T, method, path string, cookie *http.Cookie, headers [][2]string, body []byte, ts int64) (*http.Request, string) {
	t.Helper()
	var ridRaw [16]byte
	var nonce [privateSyncNonceSize]byte
	if _, err := rand.Read(ridRaw[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	reqID := hex.EncodeToString(ridRaw[:])
	frame, err := packPrivateFrame(headers, body)
	if err != nil {
		t.Fatal(err)
	}
	aad := privateAAD("req", c.sessionID, c.keyID, reqID, ts, method, path, 0)
	sealed := c.c2s.Seal(nil, nonce[:], frame, aad)

	var req *http.Request
	if method == http.MethodGet {
		req = httptest.NewRequest(method, c.origin+path, nil)
		req.Header.Set(privateSyncBodyHeader, base64.RawURLEncoding.EncodeToString(sealed))
	} else {
		req = httptest.NewRequest(method, c.origin+path, bytes.NewReader(sealed))
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	req.Header.Set("Origin", c.origin)
	req.Header.Set("X-Personal-Mail", "1")
	req.Header.Set(privateSyncHeaderName, formatPrivateMeta(c.keyID, reqID, ts, nonce))
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req, reqID
}

func (c *privateTestClient) decryptResponse(t *testing.T, method, path, reqID string, w *httptest.ResponseRecorder) (http.Header, []byte) {
	t.Helper()
	meta, err := parsePrivateMeta(w.Header())
	if err != nil {
		t.Fatalf("parse response meta (status %d): %v", w.Code, err)
	}
	if meta.keyID != c.keyID || meta.reqID != reqID {
		t.Fatalf("response binding mismatch: got kid=%s rid=%s", meta.keyID, meta.reqID)
	}
	bodyless := w.Code == http.StatusNoContent || w.Code == http.StatusResetContent || w.Code == http.StatusNotModified
	var ciphertext []byte
	if bodyless {
		if w.Body.Len() != 0 {
			t.Fatalf("bodyless status %d carried %d body bytes", w.Code, w.Body.Len())
		}
		ciphertext, err = base64.RawURLEncoding.DecodeString(w.Header().Get(privateSyncBodyHeader))
		if err != nil {
			t.Fatal(err)
		}
	} else {
		ciphertext = w.Body.Bytes()
	}
	aad := privateAAD("res", c.sessionID, c.keyID, reqID, meta.ts, method, path, w.Code)
	plain, err := c.s2c.Open(nil, meta.nonce[:], ciphertext, aad)
	if err != nil {
		t.Fatalf("decrypt response (status %d): %v", w.Code, err)
	}
	pairs, body, err := unpackPrivateFrame(plain, bodyless, privateSyncMaxMailbox)
	if err != nil {
		t.Fatal(err)
	}
	out := make(http.Header)
	for _, p := range pairs {
		out.Add(p[0], p[1])
	}
	return out, body
}

func TestPrivateSyncEndToEndConflictAnd304(t *testing.T) {
	s, cookie, _ := privateSyncFixture(t)
	cli := negotiatePrivateClient(t, s, cookie)

	// 1. Initial GET /store/mailbox -> encrypted 204 with ETag & X-Mail-Storage.
	req, reqID := cli.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, privateNow().UnixMilli())
	w := httptest.NewRecorder()
	privateServe(s, w, req, nil)
	if w.Code != http.StatusNoContent {
		t.Fatalf("initial GET status %d: %s", w.Code, w.Body.String())
	}
	if w.Header().Get("ETag") != "" {
		t.Fatal("ETag leaked in outer headers")
	}
	hdrs, body := cli.decryptResponse(t, http.MethodGet, "/store/mailbox", reqID, w)
	if len(body) != 0 || hdrs.Get("X-Mail-Storage") != "aes-gcm-v1" || hdrs.Get("ETag") != `"empty"` {
		t.Fatalf("unexpected initial headers/body: %v %q", hdrs, body)
	}
	v0 := hdrs.Get("ETag")

	// 2. PATCH /store/mailbox with encrypted headers & body -> 204.
	doc := `{"subject":"private hello"}`
	req, reqID = cli.buildRequest(t, http.MethodPatch, "/store/mailbox", cookie, [][2]string{
		{"Content-Type", "application/octet-stream"},
		{"If-Match", v0},
		{"X-Prefix", "0"},
		{"X-Suffix", "0"},
	}, []byte(doc), privateNow().UnixMilli())
	w = httptest.NewRecorder()
	privateServe(s, w, req, nil)
	if w.Code != http.StatusNoContent {
		t.Fatalf("PATCH status %d: %s", w.Code, w.Body.String())
	}
	hdrs, _ = cli.decryptResponse(t, http.MethodPatch, "/store/mailbox", reqID, w)
	v1 := hdrs.Get("ETag")
	if v1 == "" || v1 == v0 {
		t.Fatalf("expected updated ETag, got %q", v1)
	}

	// 3. GET /store/mailbox -> encrypted 200; ciphertext on wire must not contain plaintext.
	req, reqID = cli.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, privateNow().UnixMilli())
	w = httptest.NewRecorder()
	privateServe(s, w, req, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET status %d", w.Code)
	}
	if bytes.Contains(w.Body.Bytes(), []byte("private hello")) {
		t.Fatal("plaintext leaked in encrypted response")
	}
	hdrs, body = cli.decryptResponse(t, http.MethodGet, "/store/mailbox", reqID, w)
	if string(body) != doc || hdrs.Get("ETag") != v1 || hdrs.Get("X-Mail-Storage") != "aes-gcm-v1" {
		t.Fatalf("GET readback mismatch: %q %v", body, hdrs)
	}

	// 4. Conditional GET with If-None-Match -> encrypted 304 Not Modified.
	req, reqID = cli.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, [][2]string{
		{"If-None-Match", v1},
	}, nil, privateNow().UnixMilli())
	w = httptest.NewRecorder()
	privateServe(s, w, req, nil)
	if w.Code != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", w.Code)
	}
	if w.Header().Get("ETag") != "" {
		t.Fatal("ETag leaked on 304 outer headers")
	}
	hdrs, body = cli.decryptResponse(t, http.MethodGet, "/store/mailbox", reqID, w)
	if len(body) != 0 || hdrs.Get("ETag") != v1 || hdrs.Get("X-Mail-Storage") != "aes-gcm-v1" {
		t.Fatalf("304 decrypted mismatch: %v %q", hdrs, body)
	}

	// 5. Stale PATCH with old ETag -> encrypted 412 Precondition Failed (conflict).
	req, reqID = cli.buildRequest(t, http.MethodPatch, "/store/mailbox", cookie, [][2]string{
		{"Content-Type", "application/octet-stream"},
		{"If-Match", v0},
		{"X-Prefix", "0"},
		{"X-Suffix", "0"},
	}, []byte(`{"stale":true}`), privateNow().UnixMilli())
	w = httptest.NewRecorder()
	privateServe(s, w, req, nil)
	if w.Code != http.StatusPreconditionFailed {
		t.Fatalf("expected 412 conflict, got %d", w.Code)
	}
	hdrs, _ = cli.decryptResponse(t, http.MethodPatch, "/store/mailbox", reqID, w)
	if hdrs.Get("ETag") != v1 || hdrs.Get("X-Mail-Storage") != "aes-gcm-v1" {
		t.Fatalf("412 decrypted headers mismatch: %v", hdrs)
	}

	// 6. Verify /store/preferences PATCH + GET round-trip.
	prefs := `{"theme":"dark"}`
	req, reqID = cli.buildRequest(t, http.MethodPatch, "/store/preferences", cookie, [][2]string{
		{"Content-Type", "application/octet-stream"},
		{"If-Match", `"empty"`},
		{"X-Prefix", "0"},
		{"X-Suffix", "0"},
	}, []byte(prefs), privateNow().UnixMilli())
	w = httptest.NewRecorder()
	privateServe(s, w, req, nil)
	if w.Code != http.StatusNoContent {
		t.Fatalf("preferences PATCH status %d", w.Code)
	}
	cli.decryptResponse(t, http.MethodPatch, "/store/preferences", reqID, w)

	req, reqID = cli.buildRequest(t, http.MethodGet, "/store/preferences", cookie, nil, nil, privateNow().UnixMilli())
	w = httptest.NewRecorder()
	privateServe(s, w, req, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("preferences GET status %d", w.Code)
	}
	_, body = cli.decryptResponse(t, http.MethodGet, "/store/preferences", reqID, w)
	if string(body) != prefs {
		t.Fatalf("preferences mismatch: %q", body)
	}
}

func TestPrivateSyncPlaintextGatingAndSessionIsolation(t *testing.T) {
	s, cookieA, loginBody := privateSyncFixture(t)
	cookieB := ownerRequest(t, s, "/session/login", nil, loginBody, s.origin, "", 204).Result().Cookies()[0]

	// Before negotiation, plaintext GET succeeds on session A.
	plainReq := func(c *http.Cookie, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, s.origin+path, nil)
		req.Header.Set("Origin", s.origin)
		req.Header.Set("X-Personal-Mail", "1")
		req.AddCookie(c)
		w := httptest.NewRecorder()
		privateServe(s, w, req, nil)
		return w
	}
	if w := plainReq(cookieA, "/store/mailbox"); w.Code != http.StatusNoContent {
		t.Fatalf("pre-negotiation plaintext failed: %d", w.Code)
	}

	// Negotiate on session A.
	cliA := negotiatePrivateClient(t, s, cookieA)

	// Session A now rejects plaintext on both /store/mailbox and /store/preferences without calling next.
	var dispatched atomic.Int32
	countingNext := func(w http.ResponseWriter, r *http.Request) {
		dispatched.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}
	for _, path := range []string{"/store/mailbox", "/store/preferences"} {
		req := httptest.NewRequest(http.MethodGet, s.origin+path, nil)
		req.Header.Set("Origin", s.origin)
		req.Header.Set("X-Personal-Mail", "1")
		req.AddCookie(cookieA)
		w := httptest.NewRecorder()
		privateServe(s, w, req, countingNext)
		if w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 plaintext gate on %s, got %d", path, w.Code)
		}
	}
	if dispatched.Load() != 0 {
		t.Fatal("plaintext request reached next on negotiated session")
	}

	// Session B (not negotiated) still allows plaintext.
	if w := plainReq(cookieB, "/store/mailbox"); w.Code != http.StatusNoContent {
		t.Fatalf("unnegotiated session B blocked: %d", w.Code)
	}

	// Session A's key cannot be used under session B's cookie -> pre-dispatch rekey.
	req, _ := cliA.buildRequest(t, http.MethodGet, "/store/mailbox", cookieB, nil, nil, privateNow().UnixMilli())
	w := httptest.NewRecorder()
	privateServe(s, w, req, countingNext)
	if w.Code != http.StatusUnauthorized || w.Header().Get(privateSyncRekeyHeader) != "1" {
		t.Fatalf("expected cross-session rekey 401, got %d rekey=%q", w.Code, w.Header().Get(privateSyncRekeyHeader))
	}
	if dispatched.Load() != 0 {
		t.Fatal("cross-session key reached next")
	}
}

func TestPrivateSyncMultiTabAndEviction(t *testing.T) {
	s, cookie, _ := privateSyncFixture(t)
	base := time.Now()
	privateNow = func() time.Time { return base }

	clients := make([]*privateTestClient, privateSyncMaxKeys)
	for i := range clients {
		base = base.Add(time.Second)
		clients[i] = negotiatePrivateClient(t, s, cookie)
	}

	// All 12 simultaneous tabs work; touching tab 0 makes tab 1 the LRU key.
	for _, idx := range []int{0, 5, 11} {
		base = base.Add(time.Second)
		req, reqID := clients[idx].buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, base.UnixMilli())
		w := httptest.NewRecorder()
		privateServe(s, w, req, nil)
		if w.Code != http.StatusNoContent {
			t.Fatalf("tab %d failed: %d", idx, w.Code)
		}
		clients[idx].decryptResponse(t, http.MethodGet, "/store/mailbox", reqID, w)
	}

	// 13th tab evicts tab 1 (least recently used), keeping total <= 12.
	base = base.Add(time.Second)
	tab13 := negotiatePrivateClient(t, s, cookie)

	var dispatched atomic.Int32
	req, _ := clients[1].buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, base.UnixMilli())
	w := httptest.NewRecorder()
	privateServe(s, w, req, func(rw http.ResponseWriter, r *http.Request) {
		dispatched.Add(1)
		rw.WriteHeader(http.StatusNoContent)
	})
	if w.Code != http.StatusUnauthorized || w.Header().Get(privateSyncRekeyHeader) != "1" || dispatched.Load() != 0 {
		t.Fatalf("expected evicted tab 1 rekey pre-dispatch, got %d rekey=%q dispatched=%d", w.Code, w.Header().Get(privateSyncRekeyHeader), dispatched.Load())
	}

	// Tab 0 (touched) and Tab 13 both still work.
	for _, c := range []*privateTestClient{clients[0], tab13} {
		req, reqID := c.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, base.UnixMilli())
		w := httptest.NewRecorder()
		privateServe(s, w, req, nil)
		if w.Code != http.StatusNoContent {
			t.Fatalf("expected active tab to work, got %d", w.Code)
		}
		c.decryptResponse(t, http.MethodGet, "/store/mailbox", reqID, w)
	}
}

func TestPrivateSyncExpiredKeyAndReloginPreDispatch(t *testing.T) {
	s, cookie, loginBody := privateSyncFixture(t)
	now := time.Now()
	privateNow = func() time.Time { return now }

	// Extend session idle window to simulate active touches across key TTL.
	digest := sha256.Sum256([]byte(cookie.Value))
	s.owners.mu.Lock()
	s.owners.active[digest].until = now.Add(2 * time.Hour)
	s.owners.mu.Unlock()

	cli := negotiatePrivateClient(t, s, cookie)

	// Advance clock past ephemeral key TTL.
	now = now.Add(privateSyncKeyTTL + time.Second)
	var dispatched atomic.Int32
	countingNext := func(rw http.ResponseWriter, r *http.Request) {
		dispatched.Add(1)
		rw.WriteHeader(http.StatusNoContent)
	}
	req, _ := cli.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, now.UnixMilli())
	w := httptest.NewRecorder()
	privateServe(s, w, req, countingNext)
	if w.Code != http.StatusUnauthorized || w.Header().Get(privateSyncRekeyHeader) != "1" || dispatched.Load() != 0 {
		t.Fatalf("expired key expected pre-dispatch rekey, got %d rekey=%q dispatched=%d", w.Code, w.Header().Get(privateSyncRekeyHeader), dispatched.Load())
	}

	// Plaintext must STILL be gated even after all ephemeral keys expired.
	plain := httptest.NewRequest(http.MethodGet, s.origin+"/store/mailbox", nil)
	plain.Header.Set("Origin", s.origin)
	plain.Header.Set("X-Personal-Mail", "1")
	plain.AddCookie(cookie)
	w = httptest.NewRecorder()
	privateServe(s, w, plain, countingNext)
	if w.Code != http.StatusForbidden || dispatched.Load() != 0 {
		t.Fatalf("plaintext gate dropped after key expiry: %d", w.Code)
	}

	// Single renegotiation succeeds.
	cli2 := negotiatePrivateClient(t, s, cookie)
	req, reqID := cli2.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, now.UnixMilli())
	w = httptest.NewRecorder()
	privateServe(s, w, req, nil)
	if w.Code != http.StatusNoContent {
		t.Fatalf("post-renegotiation request failed: %d", w.Code)
	}
	cli2.decryptResponse(t, http.MethodGet, "/store/mailbox", reqID, w)

	// Relogin creates a fresh owner session; old key triggers pre-dispatch rekey, not dispatch.
	privateNow = time.Now
	cookie2 := ownerRequest(t, s, "/session/login", cookie, loginBody, s.origin, "", 204).Result().Cookies()[0]
	req, _ = cli2.buildRequest(t, http.MethodGet, "/store/mailbox", cookie2, nil, nil, privateNow().UnixMilli())
	w = httptest.NewRecorder()
	privateServe(s, w, req, countingNext)
	if w.Code != http.StatusUnauthorized || w.Header().Get(privateSyncRekeyHeader) != "1" || dispatched.Load() != 0 {
		t.Fatalf("relogin expected pre-dispatch rekey, got %d rekey=%q dispatched=%d", w.Code, w.Header().Get(privateSyncRekeyHeader), dispatched.Load())
	}

	// Old revoked cookie must fail with 401 WITHOUT rekey header.
	req, _ = cli2.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, privateNow().UnixMilli())
	w = httptest.NewRecorder()
	privateServe(s, w, req, countingNext)
	if w.Code != http.StatusUnauthorized || w.Header().Get(privateSyncRekeyHeader) != "" || dispatched.Load() != 0 {
		t.Fatalf("revoked session expected 401 without rekey, got %d rekey=%q", w.Code, w.Header().Get(privateSyncRekeyHeader))
	}
}

func TestPrivateSyncAntiReplayAADAndDirection(t *testing.T) {
	s, cookie, _ := privateSyncFixture(t)
	cli := negotiatePrivateClient(t, s, cookie)
	nowMs := privateNow().UnixMilli()

	// Replay detection.
	req1, reqID := cli.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, nowMs)
	w1 := httptest.NewRecorder()
	privateServe(s, w1, req1, nil)
	if w1.Code != http.StatusNoContent {
		t.Fatalf("first request failed: %d", w1.Code)
	}
	cli.decryptResponse(t, http.MethodGet, "/store/mailbox", reqID, w1)

	var dispatched atomic.Int32
	countingNext := func(rw http.ResponseWriter, r *http.Request) {
		dispatched.Add(1)
		rw.WriteHeader(http.StatusNoContent)
	}
	reqReplay := httptest.NewRequest(http.MethodGet, s.origin+"/store/mailbox", nil)
	reqReplay.Header = req1.Header.Clone()
	wReplay := httptest.NewRecorder()
	privateServe(s, wReplay, reqReplay, countingNext)
	if wReplay.Code != http.StatusForbidden || dispatched.Load() != 0 {
		t.Fatalf("replay was not rejected: %d dispatched=%d", wReplay.Code, dispatched.Load())
	}

	// Stale & future timestamps outside ±60s window.
	for _, delta := range []int64{-(privateSyncMaxSkew + time.Second).Milliseconds(), (privateSyncMaxSkew + time.Second).Milliseconds()} {
		req, _ := cli.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, nowMs+delta)
		w := httptest.NewRecorder()
		privateServe(s, w, req, countingNext)
		if w.Code != http.StatusForbidden || dispatched.Load() != 0 {
			t.Fatalf("skew %d was not rejected: %d", delta, w.Code)
		}
	}

	// Cross-endpoint AAD substitution (encrypted for /store/mailbox, sent to /store/preferences).
	reqWrongPath, _ := cli.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, nowMs)
	reqWrongPath.URL.Path = "/store/preferences"
	w := httptest.NewRecorder()
	privateServe(s, w, reqWrongPath, countingNext)
	if w.Code != http.StatusBadRequest || dispatched.Load() != 0 {
		t.Fatalf("path substitution was not rejected: %d", w.Code)
	}

	// Directional key separation: encrypting request with s2c key must fail on server.
	swapped := &privateTestClient{
		origin:    cli.origin,
		sessionID: cli.sessionID,
		keyID:     cli.keyID,
		c2s:       cli.s2c,
		s2c:       cli.c2s,
	}
	reqWrongDir, _ := swapped.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, nowMs)
	w = httptest.NewRecorder()
	privateServe(s, w, reqWrongDir, countingNext)
	if w.Code != http.StatusBadRequest || dispatched.Load() != 0 {
		t.Fatalf("directional swap was not rejected: %d", w.Code)
	}

	// Tampered response status fails client AAD verification.
	reqOK, ridOK := cli.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, nowMs)
	wOK := httptest.NewRecorder()
	privateServe(s, wOK, reqOK, func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(`{"ok":true}`))
	})
	if wOK.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", wOK.Code)
	}
	meta, err := parsePrivateMeta(wOK.Header())
	if err != nil {
		t.Fatal(err)
	}
	badAAD := privateAAD("res", cli.sessionID, cli.keyID, ridOK, meta.ts, http.MethodGet, "/store/mailbox", http.StatusPreconditionFailed)
	if _, err := cli.s2c.Open(nil, meta.nonce[:], wOK.Body.Bytes(), badAAD); err == nil {
		t.Fatal("tampered response status passed GCM authentication")
	}
}

func TestPrivateSyncBoundsHostileInputsAndConcurrency(t *testing.T) {
	s, cookie, _ := privateSyncFixture(t)
	cli := negotiatePrivateClient(t, s, cookie)

	// Oversized request on /store/preferences -> 413.
	tooBig := bytes.Repeat([]byte("a"), privateSyncMaxPrefs+privateSyncMaxHeaderJSON+1024)
	req := httptest.NewRequest(http.MethodPatch, s.origin+"/store/preferences", bytes.NewReader(tooBig))
	req.Header.Set("Origin", s.origin)
	req.Header.Set("X-Personal-Mail", "1")
	req.Header.Set("Content-Type", "application/octet-stream")
	var nonce [privateSyncNonceSize]byte
	req.Header.Set(privateSyncHeaderName, formatPrivateMeta(cli.keyID, strings.Repeat("a", 32), privateNow().UnixMilli(), nonce))
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	privateServe(s, w, req, nil)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request expected 413, got %d", w.Code)
	}

	// Oversized response from next on /store/preferences -> 503.
	req, _ = cli.buildRequest(t, http.MethodGet, "/store/preferences", cookie, nil, nil, privateNow().UnixMilli())
	w = httptest.NewRecorder()
	privateServe(s, w, req, func(rw http.ResponseWriter, r *http.Request) {
		_, _ = rw.Write(bytes.Repeat([]byte("x"), privateSyncMaxPrefs+1))
	})
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("oversized response expected 503, got %d", w.Code)
	}

	// Forbidden inner headers (Cookie, Host) cannot spoof outer request; valid custom headers preserved.
	req, reqID := cli.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, [][2]string{
		{"Cookie", "spoof=1"},
		{"Host", "evil.example"},
		{"X-Custom-Header", "preserved-value"},
	}, nil, privateNow().UnixMilli())
	w = httptest.NewRecorder()
	privateServe(s, w, req, func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" || r.Host != "mail.example.org" || r.Header.Get("X-Custom-Header") != "preserved-value" {
			t.Errorf("inner request header filtering failed: cookie=%q host=%q custom=%q", r.Header.Get("Cookie"), r.Host, r.Header.Get("X-Custom-Header"))
		}
		rw.WriteHeader(http.StatusNoContent)
	})
	if w.Code != http.StatusNoContent {
		t.Fatalf("header preservation status %d", w.Code)
	}
	cli.decryptResponse(t, http.MethodGet, "/store/mailbox", reqID, w)

	// Hostile handshake inputs.
	badHandshakes := []struct {
		body string
		want int
	}{
		{`{"v":2,"clientPublicKey":"AAAA"}`, http.StatusBadRequest},
		{`{"v":1,"clientPublicKey":"not-a-point","extra":1}`, http.StatusBadRequest},
		{`{"v":1,"clientPublicKey":"` + base64.RawURLEncoding.EncodeToString(make([]byte, 65)) + `"}`, http.StatusBadRequest},
		{`{`, http.StatusBadRequest},
	}
	for _, tc := range badHandshakes {
		r := httptest.NewRequest(http.MethodPost, s.origin+"/session/private", strings.NewReader(tc.body))
		r.Header.Set("Origin", s.origin)
		r.Header.Set("X-Personal-Mail", "1")
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(cookie)
		rec := httptest.NewRecorder()
		privateServe(s, rec, r, nil)
		if rec.Code != tc.want {
			t.Fatalf("bad handshake %s: got %d want %d", tc.body, rec.Code, tc.want)
		}
	}

	// Concurrent encrypted requests on the same key must be race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, rid := cli.buildRequest(t, http.MethodGet, "/store/mailbox", cookie, nil, nil, privateNow().UnixMilli())
			rec := httptest.NewRecorder()
			privateServe(s, rec, r, nil)
			if rec.Code != http.StatusNoContent {
				t.Errorf("concurrent GET status %d", rec.Code)
				return
			}
			cli.decryptResponse(t, http.MethodGet, "/store/mailbox", rid, rec)
		}()
	}
	wg.Wait()
}

func TestPrivateSyncScriptContract(t *testing.T) {
	for _, needle := range []string{
		"mailcraft.privateSync",
		"private-sync",
		"/session/private",
		"/store/mailbox",
		"/store/preferences",
		"P-256",
		"HKDF",
		"AES-GCM",
		privateSyncInfoC2S,
		privateSyncInfoS2C,
		privateSyncRekeyHeader,
	} {
		if !strings.Contains(privateSyncJS, needle) {
			t.Fatalf("privateSyncJS missing %q", needle)
		}
	}
	for _, forbidden := range []string{"sessionStorage", "indexedDB", "eval("} {
		if strings.Contains(privateSyncJS, forbidden) {
			t.Fatalf("privateSyncJS must not reference %q", forbidden)
		}
	}
}
