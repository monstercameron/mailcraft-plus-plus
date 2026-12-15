// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func securityFixture(t *testing.T) (*relay, string) {
	t.Helper()
	s, body := ownerFixture(t)
	s.audit.path = securityAuditPath(filepath.Join(t.TempDir(), "inbox.sqlite"))
	return s, body
}

func securityLogin(t *testing.T, s *relay, loginBody, ua string) (*http.Cookie, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, s.origin+"/session/login", strings.NewReader(loginBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", s.origin)
	req.Header.Set("X-Personal-Mail", "1")
	if ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	req.RemoteAddr = "198.51.100.42:54321"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("login returned %d, expected 204", w.Code)
	}
	cookies := w.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login did not set session cookie")
	}
	c := cookies[0]
	key := sha256.Sum256([]byte(c.Value))
	s.owners.mu.Lock()
	entry := s.owners.active[key]
	if entry == nil {
		s.owners.mu.Unlock()
		t.Fatal("active session missing after login")
	}
	if entry.label == "" {
		entry.label = deviceLabel(req)
	}
	if entry.started.IsZero() {
		entry.started = time.Now().UTC()
	}
	id := entry.id
	s.owners.mu.Unlock()
	return c, id
}

func callSecurity(s *relay, method, path string, c *http.Cookie, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, s.origin+path, strings.NewReader(body))
	req.RemoteAddr = "198.51.100.42:54321"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if c != nil {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	s.securityCenter(w, req)
	return w
}

func TestDeviceLabelCoarseSanitized(t *testing.T) {
	cases := []struct {
		name     string
		ua       string
		platform string
		want     string
	}{
		{
			name: "chrome windows",
			ua:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Safari/537.36",
			want: "Chrome on Windows",
		},
		{
			name: "edge windows",
			ua:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Safari/537.36 Edg/134.0.1.2",
			want: "Edge on Windows",
		},
		{
			name: "safari macos",
			ua:   "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15",
			want: "Safari on macOS",
		},
		{
			name: "safari iphone",
			ua:   "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1",
			want: "Safari on iPhone",
		},
		{
			name: "safari ipad",
			ua:   "Mozilla/5.0 (iPad; CPU OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1",
			want: "Safari on iPad",
		},
		{
			name: "chrome iphone",
			ua:   "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/134.0.0.0 Mobile/15E148 Safari/604.1",
			want: "Chrome on iPhone",
		},
		{
			name: "firefox linux",
			ua:   "Mozilla/5.0 (X11; Linux x86_64; rv:136.0) Gecko/20100101 Firefox/136.0",
			want: "Firefox on Linux",
		},
		{
			name: "chrome android",
			ua:   "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Mobile Safari/537.36",
			want: "Chrome on Android",
		},
		{
			name: "chrome chromeos",
			ua:   "Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Safari/537.36",
			want: "Chrome on ChromeOS",
		},
		{
			name:     "client hint platform fallback",
			ua:       "CustomAgent/1.0",
			platform: `"macOS"`,
			want:     "Browser on macOS",
		},
		{
			name: "hostile xss and ip in ua",
			ua:   `<script>alert(1)</script> 198.51.100.42 ` + strings.Repeat("X", 2048),
			want: "Unknown device",
		},
		{
			name: "empty ua",
			ua:   "",
			want: "Unknown device",
		},
	}

	if got := deviceLabel(nil); got != "Unknown device" {
		t.Fatalf("deviceLabel(nil) = %q, want Unknown device", got)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://mail.example.org/security", nil)
			if tc.ua != "" {
				req.Header.Set("User-Agent", tc.ua)
			}
			if tc.platform != "" {
				req.Header.Set("Sec-CH-UA-Platform", tc.platform)
			}
			got := deviceLabel(req)
			if got != tc.want {
				t.Fatalf("deviceLabel() = %q, want %q", got, tc.want)
			}
			if strings.ContainsAny(got, "<>\"'0123456789") {
				t.Fatalf("deviceLabel leaked raw details: %q", got)
			}
		})
	}
}

func TestSecurityAuditPersistenceAndBound(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "inbox.sqlite")
	auditPath := securityAuditPath(dbPath)
	if filepath.Dir(auditPath) != dir || filepath.Base(auditPath) != "security-audit.json" {
		t.Fatalf("unexpected audit path: %q", auditPath)
	}

	s, _ := ownerFixture(t)
	s.audit.path = auditPath
	base := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	tick := 0
	s.audit.now = func() time.Time {
		tick++
		return base.Add(time.Duration(tick) * time.Second)
	}

	rawUA := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/134.0.9999.1 Safari/537.36"
	req := httptest.NewRequest(http.MethodPost, s.origin+"/session/login", nil)
	req.Header.Set("User-Agent", rawUA)
	req.Header.Set("Cookie", "__Host-inbox_session=secret-cookie-value-xyz")
	req.RemoteAddr = "198.51.100.77:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.88")

	// Invalid event codes must be ignored.
	s.recordSecurity("", req)
	s.recordSecurity("<script>", req)
	s.recordSecurity("123bad", req)

	for i := range maxSecurityEvents + 12 {
		code := "login_success"
		if i%3 == 1 {
			code = "login_failure"
		} else if i%3 == 2 {
			code = "lock"
		}
		s.recordSecurity(code, req)
	}

	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("audit file not persisted: %v", err)
	}
	text := string(raw)
	for _, forbidden := range []string{"134.0.9999.1", "AppleWebKit", "secret-cookie-value-xyz", "198.51.100.77", "203.0.113.88"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("audit file leaked sensitive token %q", forbidden)
		}
	}

	// Reload in a fresh relay instance to verify disk persistence and cap.
	s2, _ := ownerFixture(t)
	s2.audit.path = auditPath
	events := s2.recentSecurityEvents()
	if len(events) != maxSecurityEvents {
		t.Fatalf("reloaded %d events, want %d", len(events), maxSecurityEvents)
	}
	if !events[0].At.After(events[len(events)-1].At) {
		t.Fatalf("events not ordered newest-first: first=%v last=%v", events[0].At, events[len(events)-1].At)
	}
	if events[0].Label != "Chrome on Windows" {
		t.Fatalf("unexpected reloaded label: %q", events[0].Label)
	}

	// Tampered file values must be sanitized on load.
	tampered := `{"version":1,"events":[{"at":"2026-06-15T12:00:00Z","event":"login_success","label":"<img src=x> 198.51.100.1"},{"at":"2026-06-15T12:01:00Z","event":"bad<event>","label":"Chrome on Windows"}]}`
	if err := os.WriteFile(auditPath, []byte(tampered), 0600); err != nil {
		t.Fatal(err)
	}
	s3, _ := ownerFixture(t)
	s3.audit.path = auditPath
	reloaded := s3.recentSecurityEvents()
	if len(reloaded) != 1 || reloaded[0].Label != "Unknown device" || reloaded[0].Event != "login_success" {
		t.Fatalf("tampered audit was not sanitized: %+v", reloaded)
	}
}

func TestSecurityCenterAuthAndLoginFallback(t *testing.T) {
	s, loginBody := securityFixture(t)

	// No cookie on GET /security renders the static login page (401).
	w := callSecurity(s, http.MethodGet, "/security", nil, "", nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /security returned %d, want 401", w.Code)
	}
	if !strings.Contains(w.Body.String(), "Owner password") || strings.Contains(w.Body.String(), "Active devices") {
		t.Fatal("unauthenticated /security did not render static login page")
	}
	if w.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("login page Referrer-Policy = %q, want same-origin", w.Header().Get("Referrer-Policy"))
	}

	// Bogus cookie is rejected across all endpoints.
	badCookie := &http.Cookie{Name: s.cookie("").Name, Value: "not-a-valid-session"}
	if got := callSecurity(s, http.MethodGet, "/security", badCookie, "", nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("bad cookie /security returned %d, want 401", got.Code)
	}
	if got := callSecurity(s, http.MethodGet, "/security/panel.js", badCookie, "", nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("bad cookie /security/panel.js returned %d, want 401", got.Code)
	}
	if got := callSecurity(s, http.MethodGet, "/security/data", badCookie, "", map[string]string{"X-Personal-Mail": "1"}); got.Code != http.StatusUnauthorized {
		t.Fatalf("bad cookie /security/data returned %d, want 401", got.Code)
	}
	if got := callSecurity(s, http.MethodPost, "/security/revoke", badCookie, `{"id":"deadbeef"}`, map[string]string{
		"Origin":          s.origin,
		"X-Personal-Mail": "1",
		"Content-Type":    "application/json",
	}); got.Code != http.StatusUnauthorized {
		t.Fatalf("bad cookie /security/revoke returned %d, want 401", got.Code)
	}

	// Expired session is rejected and falls back to login page.
	c, _ := securityLogin(t, s, loginBody, "Mozilla/5.0 (Windows NT 10.0) Firefox/136.0")
	key := sha256.Sum256([]byte(c.Value))
	s.owners.mu.Lock()
	s.owners.active[key].until = time.Now().Add(-time.Second)
	s.owners.mu.Unlock()
	if got := callSecurity(s, http.MethodGet, "/security", c, "", nil); got.Code != http.StatusUnauthorized || !strings.Contains(got.Body.String(), "Owner password") {
		t.Fatalf("expired session /security returned %d, want 401 login page", got.Code)
	}

	// Passwordless loopback relay has no active owner lifetime and must reject.
	local, err := newRelay(t.TempDir(), "http://127.0.0.1:8772", "")
	if err != nil {
		t.Fatal(err)
	}
	localCookie := local.cookie(local.session)
	if got := callSecurity(local, http.MethodGet, "/security", localCookie, "", nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("passwordless /security returned %d, want 401", got.Code)
	}
	if got := callSecurity(local, http.MethodGet, "/security/data", localCookie, "", map[string]string{"X-Personal-Mail": "1"}); got.Code != http.StatusUnauthorized {
		t.Fatalf("passwordless /security/data returned %d, want 401", got.Code)
	}

	// Host, query string, Sec-Fetch-Site, and method restrictions.
	c2, _ := securityLogin(t, s, loginBody, "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Safari/605.1.15")
	badHostReq := httptest.NewRequest(http.MethodGet, "https://evil.example/security", nil)
	badHostReq.AddCookie(c2)
	rec := httptest.NewRecorder()
	s.securityCenter(rec, badHostReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wrong host returned %d, want 403", rec.Code)
	}
	if got := callSecurity(s, http.MethodGet, "/security?extra=1", c2, "", nil); got.Code != http.StatusForbidden {
		t.Fatalf("query string returned %d, want 403", got.Code)
	}
	if got := callSecurity(s, http.MethodGet, "/security", c2, "", map[string]string{"Sec-Fetch-Site": "cross-site"}); got.Code != http.StatusForbidden {
		t.Fatalf("cross-site fetch returned %d, want 403", got.Code)
	}
	if got := callSecurity(s, http.MethodPost, "/security", c2, "", map[string]string{"Origin": s.origin}); got.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /security returned %d, want 405", got.Code)
	}
	if got := callSecurity(s, http.MethodGet, "/security/revoke", c2, "", map[string]string{"X-Personal-Mail": "1"}); got.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /security/revoke returned %d, want 405", got.Code)
	}
}

func TestSecurityDashboardHTMLPanelJSAndSlots(t *testing.T) {
	s, loginBody := securityFixture(t)
	c, _ := securityLogin(t, s, loginBody, "Mozilla/5.0 (Windows NT 10.0) Chrome/134.0.0.0 Safari/537.36")

	page := callSecurity(s, http.MethodGet, "/security", c, "", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("GET /security returned %d, want 200", page.Code)
	}
	if ct := page.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	csp := page.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "script-src 'unsafe-inline'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("unsafe CSP: %q", csp)
	}
	if page.Header().Get("Cache-Control") != "no-store" || page.Header().Get("X-Frame-Options") != "DENY" || page.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing required security response headers")
	}

	htmlBody := page.Body.String()
	for _, want := range []string{
		`<script src="/security/panel.js" defer></script>`,
		`prefers-color-scheme:dark`,
		`id="device-list"`,
		`id="activity-list"`,
		`role="status"`,
		`role="alert"`,
	} {
		if !strings.Contains(htmlBody, want) {
			t.Fatalf("dashboard HTML missing %q", want)
		}
	}
	baseRec := httptest.NewRecorder()
	renderSecurityDashboard(baseRec, "", "")
	baseHTML := baseRec.Body.String()
	for _, forbidden := range []string{"<script>", "onclick=", "onload=", "onerror=", "http://", "https://"} {
		if strings.Contains(strings.ToLower(baseHTML), forbidden) {
			t.Fatalf("dashboard HTML contains forbidden construct %q", forbidden)
		}
	}
	if strings.TrimSpace(factorSettingsHTML) != "" && !strings.Contains(htmlBody, strings.TrimSpace(factorSettingsHTML)) {
		t.Fatal("dashboard HTML omitted factorSettingsHTML")
	}
	if strings.TrimSpace(backupSettingsHTML) != "" && !strings.Contains(htmlBody, strings.TrimSpace(backupSettingsHTML)) {
		t.Fatal("dashboard HTML omitted backupSettingsHTML")
	}

	// Verify explicit trusted slot rendering without escaping.
	slotRec := httptest.NewRecorder()
	renderSecurityDashboard(
		slotRec,
		template.HTML(`<section id="passkey-box"><h2>Passkeys &amp; Authenticator</h2></section>`),
		template.HTML(`<section id="backup-box"><h2>Recovery Backup</h2></section>`),
	)
	if slotRec.Code != http.StatusOK {
		t.Fatalf("renderSecurityDashboard returned %d", slotRec.Code)
	}
	rendered := slotRec.Body.String()
	if !strings.Contains(rendered, `<section id="passkey-box"><h2>Passkeys &amp; Authenticator</h2></section>`) {
		t.Fatal("factor slot HTML was escaped or missing")
	}
	if !strings.Contains(rendered, `<section id="backup-box"><h2>Recovery Backup</h2></section>`) {
		t.Fatal("backup slot HTML was escaped or missing")
	}

	// Verify /security/panel.js serves clean, innerHTML-free JS and concatenates slot JS.
	jsResp := callSecurity(s, http.MethodGet, "/security/panel.js", c, "", nil)
	if jsResp.Code != http.StatusOK {
		t.Fatalf("GET /security/panel.js returned %d, want 200", jsResp.Code)
	}
	if ct := jsResp.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Fatalf("unexpected JS Content-Type: %q", ct)
	}
	for _, forbidden := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval("} {
		if strings.Contains(securityPanelJS, forbidden) {
			t.Fatalf("securityPanelJS contains forbidden DOM API %q", forbidden)
		}
	}
	if strings.TrimSpace(factorSettingsJS) != "" && !strings.Contains(jsResp.Body.String(), factorSettingsJS) {
		t.Fatal("/security/panel.js omitted factorSettingsJS")
	}
	if strings.TrimSpace(backupSettingsJS) != "" && !strings.Contains(jsResp.Body.String(), backupSettingsJS) {
		t.Fatal("/security/panel.js omitted backupSettingsJS")
	}

	jsSlotRec := httptest.NewRecorder()
	renderSecurityPanelJS(jsSlotRec, "/* factor-slot-sentinel */", "/* backup-slot-sentinel */")
	if !strings.Contains(jsSlotRec.Body.String(), "/* factor-slot-sentinel */") || !strings.Contains(jsSlotRec.Body.String(), "/* backup-slot-sentinel */") {
		t.Fatal("renderSecurityPanelJS did not concatenate factor and backup JS slots")
	}
}

func TestSecurityDataAndNoSideEffects(t *testing.T) {
	s, loginBody := securityFixture(t)
	firstCookie, firstID := securityLogin(t, s, loginBody, "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/134.0.0.0 Safari/537.36")
	secondCookie, secondID := securityLogin(t, s, loginBody, "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) Version/18.1 Safari/604.1")

	// Insert an already-expired third session to confirm GET omits it without side effects.
	var expiredKey [32]byte
	_, _ = rand.Read(expiredKey[:])
	expCtx, expCancel := context.WithCancel(context.Background())
	t.Cleanup(expCancel)
	s.owners.mu.Lock()
	s.owners.active[expiredKey] = &ownerSession{
		id:       hex.EncodeToString(expiredKey[:8]),
		label:    "Firefox on Linux",
		started:  time.Now().Add(-2 * time.Hour),
		until:    time.Now().Add(-time.Minute),
		hardStop: time.Now().Add(time.Hour),
		ctx:      expCtx,
		cancel:   expCancel,
		timer:    time.NewTimer(time.Hour),
	}
	firstKey := sha256.Sum256([]byte(firstCookie.Value))
	beforeUntil := s.owners.active[firstKey].until
	beforeCount := len(s.owners.active)
	s.owners.mu.Unlock()

	recReq := httptest.NewRequest(http.MethodPost, s.origin+"/session/login", nil)
	recReq.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Safari/605.1.15")
	recReq.RemoteAddr = "198.51.100.42:54321"
	s.recordSecurity("login_failure", recReq)
	s.recordSecurity("login_success", recReq)

	// Missing custom header or wrong Origin must fail with 403.
	if got := callSecurity(s, http.MethodGet, "/security/data", firstCookie, "", nil); got.Code != http.StatusForbidden {
		t.Fatalf("GET /security/data without X-Personal-Mail returned %d, want 403", got.Code)
	}
	if got := callSecurity(s, http.MethodGet, "/security/data", firstCookie, "", map[string]string{
		"X-Personal-Mail": "1",
		"Origin":          "https://other.example",
	}); got.Code != http.StatusForbidden {
		t.Fatalf("GET /security/data with bad Origin returned %d, want 403", got.Code)
	}

	resp := callSecurity(s, http.MethodGet, "/security/data", firstCookie, "", map[string]string{
		"X-Personal-Mail": "1",
		"Origin":          s.origin,
	})
	if resp.Code != http.StatusOK {
		t.Fatalf("GET /security/data returned %d, want 200", resp.Code)
	}
	rawBody := resp.Body.String()
	for _, secret := range []string{firstCookie.Value, secondCookie.Value, "198.51.100.42", "203.0.113.9", "134.0.0.0", "10_15_7"} {
		if strings.Contains(rawBody, secret) {
			t.Fatalf("/security/data leaked %q", secret)
		}
	}

	var data securityDataResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &data); err != nil {
		t.Fatalf("invalid JSON from /security/data: %v", err)
	}
	if data.CurrentSessionID != firstID {
		t.Fatalf("currentSessionId = %q, want %q", data.CurrentSessionID, firstID)
	}
	if len(data.Devices) != 2 {
		t.Fatalf("got %d active devices, want 2", len(data.Devices))
	}
	if !data.Devices[0].Current || data.Devices[0].ID != firstID || data.Devices[0].Label != "Chrome on Windows" {
		t.Fatalf("unexpected current device: %+v", data.Devices[0])
	}
	if data.Devices[1].Current || data.Devices[1].ID != secondID || data.Devices[1].Label != "Safari on iPhone" {
		t.Fatalf("unexpected second device: %+v", data.Devices[1])
	}
	for _, d := range data.Devices {
		if d.StartedAt.IsZero() || d.LastSeenAt.IsZero() || d.IdleExpiresAt.IsZero() || d.ExpiresAt.IsZero() {
			t.Fatalf("device missing timestamps: %+v", d)
		}
	}
	if len(data.RecentActivity) != 4 || data.RecentActivity[2].Event != "login-password" || data.RecentActivity[3].Event != "login-password" || data.RecentActivity[0].Event != "login_success" || data.RecentActivity[1].Event != "login_failure" {
		t.Fatalf("unexpected recent activity: %+v", data.RecentActivity)
	}

	// Verify GET caused no side effects on active sessions or audit entries.
	s.owners.mu.Lock()
	afterUntil := s.owners.active[firstKey].until
	afterCount := len(s.owners.active)
	s.owners.mu.Unlock()
	if !beforeUntil.Equal(afterUntil) {
		t.Fatal("GET /security/data modified idle deadline")
	}
	if beforeCount != afterCount || expCtx.Err() != nil {
		t.Fatal("GET /security/data mutated session map")
	}
	if len(s.recentSecurityEvents()) != 4 {
		t.Fatal("GET /security/data modified audit log")
	}
}

func TestSecurityRevoke(t *testing.T) {
	s, loginBody := securityFixture(t)
	firstCookie, firstID := securityLogin(t, s, loginBody, "Mozilla/5.0 (Windows NT 10.0) Edge/134.0")
	secondCookie, secondID := securityLogin(t, s, loginBody, "Mozilla/5.0 (X11; Linux x86_64) Firefox/136.0")

	secondKey := sha256.Sum256([]byte(secondCookie.Value))
	s.owners.mu.Lock()
	secondCtx := s.owners.active[secondKey].ctx
	s.owners.mu.Unlock()

	goodHeaders := map[string]string{
		"Origin":          s.origin,
		"X-Personal-Mail": "1",
		"Content-Type":    "application/json",
		"Sec-Fetch-Site":  "same-origin",
	}

	// CSRF / header / media-type / body guards.
	if got := callSecurity(s, http.MethodPost, "/security/revoke", firstCookie, `{"id":"`+secondID+`"}`, map[string]string{
		"X-Personal-Mail": "1",
		"Content-Type":    "application/json",
	}); got.Code != http.StatusForbidden {
		t.Fatalf("missing Origin returned %d, want 403", got.Code)
	}
	if got := callSecurity(s, http.MethodPost, "/security/revoke", firstCookie, `{"id":"`+secondID+`"}`, map[string]string{
		"Origin":          "https://other.example",
		"X-Personal-Mail": "1",
		"Content-Type":    "application/json",
	}); got.Code != http.StatusForbidden {
		t.Fatalf("wrong Origin returned %d, want 403", got.Code)
	}
	if got := callSecurity(s, http.MethodPost, "/security/revoke", firstCookie, `{"id":"`+secondID+`"}`, map[string]string{
		"Origin":       s.origin,
		"Content-Type": "application/json",
	}); got.Code != http.StatusForbidden {
		t.Fatalf("missing X-Personal-Mail returned %d, want 403", got.Code)
	}
	if got := callSecurity(s, http.MethodPost, "/security/revoke", firstCookie, `{"id":"`+secondID+`"}`, map[string]string{
		"Origin":          s.origin,
		"X-Personal-Mail": "1",
		"Content-Type":    "text/plain",
	}); got.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("wrong Content-Type returned %d, want 415", got.Code)
	}
	for _, badBody := range []string{`{}`, `{"id":""}`, `{"id":"not-hex!"}`, `{"id":"` + secondID + `","extra":true}`, `{"id":"` + secondID + `"}{}`} {
		if got := callSecurity(s, http.MethodPost, "/security/revoke", firstCookie, badBody, goodHeaders); got.Code != http.StatusBadRequest {
			t.Fatalf("bad body %s returned %d, want 400", badBody, got.Code)
		}
	}
	if got := callSecurity(s, http.MethodPost, "/security/revoke", firstCookie, `{"id":"`+strings.Repeat("a", maxRevokeBodyBytes+10)+`"}`, goodHeaders); got.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body returned %d, want 413", got.Code)
	}

	// Stale session generation header rejected.
	staleHeaders := map[string]string{
		"Origin":          s.origin,
		"X-Personal-Mail": "1",
		"Content-Type":    "application/json",
		"X-Mail-Session":  "stale",
	}
	if got := callSecurity(s, http.MethodPost, "/security/revoke", firstCookie, `{"id":"`+secondID+`"}`, staleHeaders); got.Code != http.StatusConflict {
		t.Fatalf("stale X-Mail-Session returned %d, want 409", got.Code)
	}

	// Revoking the current session via /security/revoke must be refused.
	if got := callSecurity(s, http.MethodPost, "/security/revoke", firstCookie, `{"id":"`+firstID+`"}`, goodHeaders); got.Code != http.StatusConflict {
		t.Fatalf("revoking current session returned %d, want 409", got.Code)
	}
	// Unknown session returns 404.
	if got := callSecurity(s, http.MethodPost, "/security/revoke", firstCookie, `{"id":"0123456789abcdef"}`, goodHeaders); got.Code != http.StatusNotFound {
		t.Fatalf("revoking unknown session returned %d, want 404", got.Code)
	}

	// Revoking the other active session succeeds via a.revoke.
	if got := callSecurity(s, http.MethodPost, "/security/revoke", firstCookie, `{"id":"`+secondID+`"}`, goodHeaders); got.Code != http.StatusNoContent {
		t.Fatalf("revoking other session returned %d, want 204", got.Code)
	}
	if secondCtx.Err() == nil {
		t.Fatal("revoked session context was not cancelled")
	}
	// Revoked session is immediately locked out.
	if got := callSecurity(s, http.MethodGet, "/security/data", secondCookie, "", map[string]string{"X-Personal-Mail": "1"}); got.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session still accessed /security/data: %d", got.Code)
	}
	// Re-revoking returns 404.
	if got := callSecurity(s, http.MethodPost, "/security/revoke", firstCookie, `{"id":"`+secondID+`"}`, goodHeaders); got.Code != http.StatusNotFound {
		t.Fatalf("second revoke of same session returned %d, want 404", got.Code)
	}

	// Current session remains valid and sees the updated device list + audit event.
	after := callSecurity(s, http.MethodGet, "/security/data", firstCookie, "", map[string]string{"X-Personal-Mail": "1"})
	if after.Code != http.StatusOK {
		t.Fatalf("current session /security/data returned %d, want 200", after.Code)
	}
	var data securityDataResponse
	if err := json.Unmarshal(after.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Devices) != 1 || data.Devices[0].ID != firstID {
		t.Fatalf("unexpected devices after revoke: %+v", data.Devices)
	}
	if len(data.RecentActivity) == 0 || data.RecentActivity[0].Event != "session_revoke" {
		t.Fatalf("missing session_revoke audit event: %+v", data.RecentActivity)
	}
}
