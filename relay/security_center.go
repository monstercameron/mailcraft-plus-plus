// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	maxSecurityEvents     = 64
	maxSecurityAuditBytes = 64 << 10
	maxRevokeBodyBytes    = 4096

	securityDashboardCSP = "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self' https://accounts.google.com"
	securityAssetCSP     = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
)

// securityEvent holds a low-sensitivity security audit entry with no PII,
// network addresses, raw User-Agent strings, or session tokens.
type securityEvent struct {
	At    time.Time `json:"at"`
	Event string    `json:"event"`
	Label string    `json:"label"`
}

type securityAuditFile struct {
	Version int             `json:"version"`
	Events  []securityEvent `json:"events"`
}

// securityAudit stores a bounded ring of recent low-sensitivity security events
// in memory and optionally persists them next to SQLite when path is set.
type securityAudit struct {
	mu     sync.Mutex
	path   string
	loaded bool
	events []securityEvent
	now    func() time.Time
}

type securityDeviceView struct {
	ID            string    `json:"id"`
	Label         string    `json:"label"`
	Current       bool      `json:"current"`
	StartedAt     time.Time `json:"startedAt"`
	LastSeenAt    time.Time `json:"lastSeenAt"`
	IdleExpiresAt time.Time `json:"idleExpiresAt"`
	ExpiresAt     time.Time `json:"expiresAt"`
}

type securityDataResponse struct {
	CurrentSessionID string               `json:"currentSessionId"`
	IdleSeconds      int64                `json:"idleSeconds"`
	LifetimeSeconds  int64                `json:"lifetimeSeconds"`
	Devices          []securityDeviceView `json:"devices"`
	RecentActivity   []securityEvent      `json:"recentActivity"`
}

type securityDashboardData struct {
	FactorSettings template.HTML
	BackupSettings template.HTML
}

var (
	securityDashboardOnce sync.Once
	securityDashboardTmpl *template.Template
	securityDashboardErr  error
)

func parsedSecurityDashboard() (*template.Template, error) {
	securityDashboardOnce.Do(func() {
		securityDashboardTmpl, securityDashboardErr = template.New("security_dashboard").Parse(securityDashboardHTML)
	})
	return securityDashboardTmpl, securityDashboardErr
}

// securityAuditPath returns the sibling audit file path next to the SQLite DB.
func securityAuditPath(dbPath string) string {
	if strings.TrimSpace(dbPath) == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(dbPath), "security-audit.json")
}

// deviceLabel maps request headers to a fixed, coarse browser/platform label.
// It never echoes raw header bytes, versions, hostnames, or network addresses.
func deviceLabel(r *http.Request) string {
	if r == nil {
		return "Unknown device"
	}
	ua := r.Header.Get("User-Agent")
	if len(ua) > 512 {
		ua = ua[:512]
	}
	low := strings.ToLower(ua)

	var browser string
	switch {
	case strings.Contains(low, "edg/") || strings.Contains(low, "edga/") || strings.Contains(low, "edgios/") || strings.Contains(low, "edge/"):
		browser = "Edge"
	case strings.Contains(low, "opr/") || strings.Contains(low, "opera"):
		browser = "Opera"
	case strings.Contains(low, "vivaldi/"):
		browser = "Vivaldi"
	case strings.Contains(low, "firefox/") || strings.Contains(low, "fxios/"):
		browser = "Firefox"
	case strings.Contains(low, "chrome/") || strings.Contains(low, "crios/") || strings.Contains(low, "chromium/"):
		browser = "Chrome"
	case strings.Contains(low, "safari/"):
		browser = "Safari"
	}

	var platform string
	switch {
	case strings.Contains(low, "iphone"):
		platform = "iPhone"
	case strings.Contains(low, "ipad"):
		platform = "iPad"
	case strings.Contains(low, "ipod"):
		platform = "iOS"
	case strings.Contains(low, "android"):
		platform = "Android"
	case strings.Contains(low, "cros"):
		platform = "ChromeOS"
	case strings.Contains(low, "windows"):
		platform = "Windows"
	case strings.Contains(low, "macintosh") || strings.Contains(low, "mac os x"):
		platform = "macOS"
	case strings.Contains(low, "freebsd") || strings.Contains(low, "openbsd") || strings.Contains(low, "netbsd"):
		platform = "BSD"
	case strings.Contains(low, "linux"):
		platform = "Linux"
	}

	if platform == "" {
		ch := strings.ToLower(strings.Trim(strings.TrimSpace(r.Header.Get("Sec-CH-UA-Platform")), "\"'"))
		switch ch {
		case "windows":
			platform = "Windows"
		case "macos":
			platform = "macOS"
		case "linux":
			platform = "Linux"
		case "android":
			platform = "Android"
		case "ios":
			platform = "iOS"
		case "chrome os", "chromeos":
			platform = "ChromeOS"
		}
	}

	switch {
	case browser != "" && platform != "":
		return browser + " on " + platform
	case browser != "":
		return browser
	case platform != "":
		return "Browser on " + platform
	default:
		return "Unknown device"
	}
}

func isAllowedBrowserLabel(s string) bool {
	switch s {
	case "Browser", "Chrome", "Edge", "Firefox", "Opera", "Safari", "Vivaldi":
		return true
	default:
		return false
	}
}

func isAllowedPlatformLabel(s string) bool {
	switch s {
	case "Android", "BSD", "ChromeOS", "Linux", "Windows", "iOS", "iPad", "iPhone", "macOS":
		return true
	default:
		return false
	}
}

func sanitizeDeviceLabel(raw string) string {
	if raw == "Unknown device" || raw == alertLabel || raw == readerLabel {
		return raw
	}
	if isAllowedBrowserLabel(raw) && raw != "Browser" {
		return raw
	}
	if browser, platform, ok := strings.Cut(raw, " on "); ok {
		if isAllowedBrowserLabel(browser) && isAllowedPlatformLabel(platform) {
			return browser + " on " + platform
		}
	}
	return "Unknown device"
}

func sanitizeSecurityEventCode(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(s), 48))
	for i := 0; i < len(s) && b.Len() < 48; i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_', c == '-', c == '.':
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('_')
		default:
			return ""
		}
	}
	out := b.String()
	if out == "" || out[0] < 'a' || out[0] > 'z' {
		return ""
	}
	return out
}

func (a *securityAudit) clock() time.Time {
	if a.now != nil {
		return a.now().UTC()
	}
	return time.Now().UTC()
}

func (a *securityAudit) loadLocked() {
	if a.loaded || a.path == "" {
		return
	}
	a.loaded = true
	f, err := os.Open(a.path)
	if err != nil {
		return
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxSecurityAuditBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxSecurityAuditBytes {
		return
	}
	var doc securityAuditFile
	if json.Unmarshal(raw, &doc) != nil || doc.Version != 1 {
		return
	}
	clean := make([]securityEvent, 0, min(len(doc.Events), maxSecurityEvents))
	for _, ev := range doc.Events {
		code := sanitizeSecurityEventCode(ev.Event)
		if code == "" || ev.At.IsZero() {
			continue
		}
		clean = append(clean, securityEvent{
			At:    ev.At.UTC().Truncate(time.Second),
			Event: code,
			Label: sanitizeDeviceLabel(ev.Label),
		})
	}
	if len(clean) > maxSecurityEvents {
		clean = append([]securityEvent(nil), clean[len(clean)-maxSecurityEvents:]...)
	}
	a.events = clean
}

func (a *securityAudit) saveLocked() {
	if a.path == "" {
		return
	}
	dir := filepath.Dir(a.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	data, err := json.Marshal(securityAuditFile{
		Version: 1,
		Events:  a.events,
	})
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".security-audit-*")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err = tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return
	}
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return
	}
	if err = tmp.Close(); err != nil {
		return
	}
	if err = os.Rename(tmpPath, a.path); err != nil {
		return
	}
	cleanup = false
}

// recordSecurity appends a bounded low-sensitivity security event (timestamp,
// event code, coarse device label) and persists it when s.audit.path is set.
func (s *relay) recordSecurity(event string, r *http.Request) {
	if s == nil {
		return
	}
	code := sanitizeSecurityEventCode(event)
	if code == "" {
		return
	}
	label := deviceLabel(r)

	a := &s.audit
	a.mu.Lock()
	defer a.mu.Unlock()
	a.loadLocked()
	a.events = append(a.events, securityEvent{
		At:    a.clock().Truncate(time.Second),
		Event: code,
		Label: label,
	})
	if len(a.events) > maxSecurityEvents {
		trimmed := make([]securityEvent, maxSecurityEvents)
		copy(trimmed, a.events[len(a.events)-maxSecurityEvents:])
		a.events = trimmed
	}
	a.saveLocked()
}

func (s *relay) recentSecurityEvents() []securityEvent {
	a := &s.audit
	a.mu.Lock()
	defer a.mu.Unlock()
	a.loadLocked()
	out := make([]securityEvent, len(a.events))
	for i := range a.events {
		out[i] = a.events[len(a.events)-1-i]
	}
	return out
}

func (s *relay) expectedHost() (string, bool) {
	if s == nil {
		return "", false
	}
	_, host, ok := strings.Cut(s.origin, "://")
	if !ok || host == "" {
		return "", false
	}
	return host, true
}

// securityCenter serves /security, /security/panel.js, /security/data, and
// /security/revoke after host and Sec-Fetch-Site checks.
func (s *relay) securityCenter(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Content-Security-Policy", securityAssetCSP)

	host, ok := s.expectedHost()
	if !ok || r.Host != host {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	if r.URL.RawQuery != "" {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	site := r.Header.Get("Sec-Fetch-Site")
	if site != "" && site != "same-origin" && site != "none" {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}

	switch r.URL.Path {
	case "/security":
		s.handleSecurityPage(w, r)
	case "/security/panel.js":
		s.handleSecurityPanelJS(w, r)
	case "/security/backup", "/security/backup-stop":
		s.backupSettings(w, r)
	case "/security/data":
		s.handleSecurityData(w, r)
	case "/security/revoke":
		s.handleSecurityRevoke(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *relay) handleSecurityPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" && origin != s.origin {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	valid, handled, lifetime := s.authorize(w, r)
	if handled {
		return
	}
	if !valid || !s.ownerLifetimeActive(lifetime) {
		s.signInPage(w, http.StatusUnauthorized, "")
		return
	}
	renderSecurityDashboard(w, template.HTML(strings.TrimSpace(factorSettingsHTML)), template.HTML(strings.TrimSpace(backupSettingsHTML)))
}

func renderSecurityDashboard(w http.ResponseWriter, factorHTML, backupHTML template.HTML) {
	tmpl, err := parsedSecurityDashboard()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, securityDashboardData{
		FactorSettings: factorHTML,
		BackupSettings: backupHTML,
	}); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", securityDashboardCSP)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func (s *relay) handleSecurityPanelJS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" && origin != s.origin {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	valid, handled, lifetime := s.authorize(w, r)
	if handled {
		return
	}
	if !valid || !s.ownerLifetimeActive(lifetime) {
		http.Error(w, "Locked", http.StatusUnauthorized)
		return
	}
	renderSecurityPanelJS(w, factorSettingsJS, backupSettingsJS)
}

func renderSecurityPanelJS(w http.ResponseWriter, factorJS, backupJS string) {
	h := w.Header()
	h.Set("Content-Type", "text/javascript; charset=utf-8")
	h.Set("Content-Security-Policy", securityAssetCSP)
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	var b strings.Builder
	b.WriteString(securityPanelJS)
	if strings.TrimSpace(factorJS) != "" {
		b.WriteString("\n;\n")
		b.WriteString(factorJS)
	}
	if strings.TrimSpace(backupJS) != "" {
		b.WriteString("\n;\n")
		b.WriteString(backupJS)
	}
	_, _ = io.WriteString(w, b.String())
}

func (s *relay) handleSecurityData(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("X-Personal-Mail") != "1" || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != s.origin) {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	valid, handled, lifetime := s.authorize(w, r)
	if handled {
		return
	}
	if !valid || !s.ownerLifetimeActive(lifetime) {
		http.Error(w, "Locked", http.StatusUnauthorized)
		return
	}

	cookie, err := r.Cookie(s.cookie("").Name)
	if err != nil {
		http.Error(w, "Locked", http.StatusUnauthorized)
		return
	}
	curKey := sha256.Sum256([]byte(cookie.Value))

	now := time.Now().UTC()
	var currentID string
	devices := make([]securityDeviceView, 0)

	a := &s.owners
	a.mu.Lock()
	cur := a.active[curKey]
	if cur == nil || cur.ctx != lifetime || !now.Before(cur.until) || !now.Before(cur.hardStop) {
		a.mu.Unlock()
		http.Error(w, "Locked", http.StatusUnauthorized)
		return
	}
	currentID = cur.id
	for k, v := range a.active {
		if v == nil || v.ctx == nil || v.ctx.Err() != nil || !now.Before(v.until) || !now.Before(v.hardStop) {
			continue
		}
		started := v.started.UTC()
		if started.IsZero() && !v.hardStop.IsZero() {
			started = v.hardStop.Add(-sessionLifetime).UTC()
		}
		lastSeen := v.until.Add(-sessionIdle).UTC()
		if v.alerts != nil {
			lastSeen = v.alerts.checked.UTC()
		}
		if v.device != nil {
			lastSeen = v.device.resumed.UTC()
		}
		if !started.IsZero() && lastSeen.Before(started) {
			lastSeen = started
		}
		if lastSeen.After(now) {
			lastSeen = now
		}
		devices = append(devices, securityDeviceView{
			ID:            v.id,
			Label:         sanitizeDeviceLabel(v.label),
			Current:       k == curKey,
			StartedAt:     started.Truncate(time.Second),
			LastSeenAt:    lastSeen.Truncate(time.Second),
			IdleExpiresAt: v.until.UTC().Truncate(time.Second),
			ExpiresAt:     v.hardStop.UTC().Truncate(time.Second),
		})
	}
	a.mu.Unlock()

	sort.Slice(devices, func(i, j int) bool {
		if devices[i].Current != devices[j].Current {
			return devices[i].Current
		}
		if !devices[i].LastSeenAt.Equal(devices[j].LastSeenAt) {
			return devices[i].LastSeenAt.After(devices[j].LastSeenAt)
		}
		if !devices[i].StartedAt.Equal(devices[j].StartedAt) {
			return devices[i].StartedAt.After(devices[j].StartedAt)
		}
		return devices[i].ID < devices[j].ID
	})

	resp := securityDataResponse{
		CurrentSessionID: currentID,
		IdleSeconds:      int64(sessionIdle / time.Second),
		LifetimeSeconds:  int64(sessionLifetime / time.Second),
		Devices:          devices,
		RecentActivity:   s.recentSecurityEvents(),
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func validSessionIDFormat(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func (s *relay) handleSecurityRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	if r.Header.Get("Origin") != s.origin || r.Header.Get("X-Personal-Mail") != "1" {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	valid, handled, lifetime := s.authorize(w, r)
	if handled {
		return
	}
	if !valid || !s.ownerLifetimeActive(lifetime) {
		http.Error(w, "Locked", http.StatusUnauthorized)
		return
	}
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}

	var req struct {
		ID string `json:"id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRevokeBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "Invalid revoke request", http.StatusBadRequest)
		return
	}
	if dec.Decode(new(any)) != io.EOF {
		http.Error(w, "Invalid revoke request", http.StatusBadRequest)
		return
	}
	if !validSessionIDFormat(req.ID) {
		http.Error(w, "Invalid session id", http.StatusBadRequest)
		return
	}

	cookie, err := r.Cookie(s.cookie("").Name)
	if err != nil {
		http.Error(w, "Locked", http.StatusUnauthorized)
		return
	}
	curKey := sha256.Sum256([]byte(cookie.Value))

	now := time.Now()
	a := &s.owners
	a.mu.Lock()
	cur := a.active[curKey]
	if cur == nil || cur.ctx != lifetime || !now.Before(cur.until) || !now.Before(cur.hardStop) {
		if cur != nil && (!now.Before(cur.until) || !now.Before(cur.hardStop)) {
			a.revoke(curKey)
		}
		a.mu.Unlock()
		http.Error(w, "Locked", http.StatusUnauthorized)
		return
	}
	if generation := r.Header.Get("X-Mail-Session"); generation != "" && generation != cur.id {
		a.mu.Unlock()
		http.Error(w, "Session changed", http.StatusConflict)
		return
	}
	if req.ID == cur.id {
		a.mu.Unlock()
		http.Error(w, "Cannot revoke the current session", http.StatusConflict)
		return
	}

	var targetKey [32]byte
	found := false
	for k, v := range a.active {
		if k == curKey || v == nil {
			continue
		}
		if v.id == req.ID {
			if !now.Before(v.until) || !now.Before(v.hardStop) || v.ctx == nil || v.ctx.Err() != nil {
				a.revoke(k)
				break
			}
			targetKey = k
			found = true
			break
		}
	}
	if !found {
		a.mu.Unlock()
		http.Error(w, "Session not found", http.StatusNotFound)
		return
	}
	saved := a.revoke(targetKey)
	a.mu.Unlock()
	if !saved {
		w.WriteHeader(503)
		return
	}

	s.recordSecurity("session_revoke", r)
	w.WriteHeader(http.StatusNoContent)
}

const securityDashboardHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Security — Personal Mail</title>
<style>
:root{
  color-scheme:light dark;
  --bg:#f3f5f8;
  --surface:#ffffff;
  --surface-2:#f8f9fb;
  --ink:#1a2029;
  --muted:#525d6d;
  --border:#ccd3df;
  --border-subtle:#e2e7f0;
  --blue:#195ba7;
  --blue-soft:#e8f1fb;
  --btn:#ffffff;
  --danger:#aa2424;
  --danger-bg:#fdf1f1;
  --danger-border:#e6b8b8;
  --ok:#136f3a;
  --ok-bg:#ebf7ef;
  --warn:#8a5300;
  --warn-bg:#fff6e5;
}
@media(prefers-color-scheme:dark){
  :root{
    --bg:#17181c;
    --surface:#25262b;
    --surface-2:#1e2025;
    --ink:#f1f2f6;
    --muted:#a8b0bd;
    --border:#454953;
    --border-subtle:#343740;
    --blue:#8fc0ff;
    --blue-soft:#1b2c43;
    --btn:#0d2039;
    --danger:#ffaaa5;
    --danger-bg:#3b2022;
    --danger-border:#6e363a;
    --ok:#7ee0a8;
    --ok-bg:#183224;
    --warn:#ffd27d;
    --warn-bg:#382b14;
  }
}
*{box-sizing:border-box}
body{
  margin:0;
  background:var(--bg);
  color:var(--ink);
  font:14px/1.5 "Segoe UI",system-ui,-apple-system,sans-serif;
  min-height:100dvh;
}
.skip-link{
  position:absolute;
  left:-9999px;
  top:12px;
  background:var(--blue);
  color:var(--btn);
  padding:8px 14px;
  border-radius:6px;
  font-weight:600;
  text-decoration:none;
  z-index:10;
}
.skip-link:focus{left:12px}
:focus-visible{outline:2px solid var(--blue);outline-offset:2px}
.shell{
  width:min(100%,840px);
  margin:0 auto;
  padding:24px 18px 48px;
}
.topbar{
  display:flex;
  flex-wrap:wrap;
  align-items:center;
  justify-content:space-between;
  gap:14px;
  margin-bottom:20px;
}
.brand{
  display:flex;
  align-items:center;
  gap:12px;
}
.brand-icon{
  width:36px;
  height:36px;
  border-radius:10px;
  background:var(--blue-soft);
  color:var(--blue);
  display:grid;
  place-items:center;
  flex:none;
}
.brand h1{
  margin:0;
  font-size:21px;
  line-height:1.2;
  letter-spacing:-.3px;
  font-weight:600;
}
.brand p{
  margin:2px 0 0;
  color:var(--muted);
  font-size:13px;
}
.actions{
  display:flex;
  flex-wrap:wrap;
  gap:8px;
  align-items:center;
}
.btn,button{
  font:inherit;
  display:inline-flex;
  align-items:center;
  justify-content:center;
  gap:6px;
  border-radius:7px;
  padding:8px 13px;
  font-weight:600;
  cursor:pointer;
  text-decoration:none;
  border:1px solid transparent;
  transition:filter .12s ease,background-color .12s ease;
}
.btn:hover,button:hover{filter:brightness(1.05)}
.btn:disabled,button:disabled{opacity:.55;cursor:not-allowed;filter:none}
.btn-primary{background:var(--blue);color:var(--btn)}
.btn-secondary{background:var(--surface);color:var(--ink);border-color:var(--border)}
.btn-danger{background:var(--danger-bg);color:var(--danger);border-color:var(--danger-border)}
.stack{display:grid;gap:16px}
.card{
  background:var(--surface);
  border:1px solid var(--border);
  border-radius:12px;
  padding:20px 22px;
}
.card-head{
  display:flex;
  flex-wrap:wrap;
  align-items:center;
  justify-content:space-between;
  gap:8px;
  margin-bottom:6px;
}
.card h2,.panel-slot h2{
  margin:0;
  font-size:16px;
  font-weight:600;
  letter-spacing:-.15px;
}
.card h3,.panel-slot h3{
  margin:0 0 6px;
  font-size:14px;
  font-weight:600;
}
.lead{
  margin:0 0 16px;
  color:var(--muted);
  font-size:13px;
}
.status-banner{
  border-radius:10px;
  padding:11px 14px;
  margin-bottom:16px;
  border:1px solid var(--border);
  background:var(--surface);
  font-size:13px;
}
.status-banner.is-ok{background:var(--ok-bg);color:var(--ok);border-color:transparent}
.status-banner.is-error{background:var(--danger-bg);color:var(--danger);border-color:var(--danger-border)}
.badge{
  display:inline-flex;
  align-items:center;
  padding:2px 9px;
  border-radius:999px;
  font-size:12px;
  font-weight:600;
  background:var(--surface-2);
  color:var(--muted);
  border:1px solid var(--border-subtle);
}
.badge-current{background:var(--blue-soft);color:var(--blue);border-color:transparent}
.badge-ok{background:var(--ok-bg);color:var(--ok);border-color:transparent}
.badge-warn{background:var(--warn-bg);color:var(--warn);border-color:transparent}
.badge-danger{background:var(--danger-bg);color:var(--danger);border-color:transparent}
.device-list,.activity-list{
  list-style:none;
  margin:0;
  padding:0;
  display:grid;
  gap:10px;
}
.device-item{
  background:var(--surface-2);
  border:1px solid var(--border-subtle);
  border-radius:10px;
  padding:14px 16px;
  display:flex;
  flex-wrap:wrap;
  align-items:flex-start;
  justify-content:space-between;
  gap:12px;
}
.device-main{min-width:220px;flex:1 1 260px}
.device-title{
  display:flex;
  flex-wrap:wrap;
  align-items:center;
  gap:8px;
  margin-bottom:8px;
}
.device-name{font-weight:600;font-size:14px}
.meta-grid{
  margin:0;
  display:grid;
  grid-template-columns:repeat(auto-fit,minmax(145px,1fr));
  gap:6px 14px;
  font-size:12px;
}
.meta-grid dt{color:var(--muted);margin:0}
.meta-grid dd{margin:1px 0 0;font-variant-numeric:tabular-nums}
.device-actions{
  display:flex;
  align-items:center;
  gap:8px;
}
.activity-item{
  display:flex;
  flex-wrap:wrap;
  align-items:center;
  justify-content:space-between;
  gap:8px 14px;
  padding:10px 12px;
  border-radius:8px;
  background:var(--surface-2);
  border:1px solid var(--border-subtle);
  font-size:13px;
}
.activity-left{
  display:flex;
  flex-wrap:wrap;
  align-items:center;
  gap:8px;
}
.activity-label{color:var(--muted)}
.activity-time{
  color:var(--muted);
  font-size:12px;
  font-variant-numeric:tabular-nums;
}
.empty-state{
  margin:0;
  color:var(--muted);
  font-size:13px;
  padding:12px 14px;
  border-radius:8px;
  background:var(--surface-2);
  border:1px dashed var(--border);
}
.panel-slot{display:grid;gap:16px}
.panel-slot:not(:has(> section)):not(:has(> .card)){
  background:var(--surface);
  border:1px solid var(--border);
  border-radius:12px;
  padding:20px 22px;
}
.panel-slot > section:not(.card){
  background:var(--surface);
  border:1px solid var(--border);
  border-radius:12px;
  padding:20px 22px;
}
.panel-slot input,.panel-slot select,.panel-slot textarea{
  font:inherit;
  background:var(--bg);
  color:inherit;
  border:1px solid var(--border);
  border-radius:7px;
  padding:8px 11px;
}
.panel-slot button:not(.btn-secondary):not(.btn-danger){
  background:var(--blue);
  color:var(--btn);
}
.panel-slot p{color:var(--muted)}
@media(prefers-reduced-motion:reduce){
  .btn,button{transition:none}
}
[hidden]{display:none!important}
#factor-settings-slot section{padding:20px;border:1px solid var(--border);border-radius:14px}
#factor-settings-slot details{padding:12px 0}
#factor-settings-slot summary{cursor:pointer;font-weight:600}
#factor-settings-slot form{margin:14px 0}
#factor-settings-slot input,#factor-settings-slot button{font:inherit;color:inherit;background:transparent;border:1px solid currentColor;border-radius:7px;padding:8px 10px;max-width:100%;margin:5px 0}
#factor-settings-slot img{max-width:100%;height:auto}
#factor-settings-slot button{cursor:pointer}
#factor-settings-slot code,#factor-settings-slot pre{overflow-wrap:anywhere;white-space:pre-wrap}
</style>
</head>
<body>
<a class="skip-link" href="#main-content">Skip to security settings</a>
<div class="shell">
  <header class="topbar">
    <div class="brand">
      <div class="brand-icon" aria-hidden="true">
        <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">
          <path d="M12 3 5 6v6c0 4.6 3 7.8 7 9 4-1.2 7-4.4 7-9V6l-7-3Z"/>
          <path d="m9.5 12.2 1.8 1.8 3.6-3.8"/>
        </svg>
      </div>
      <div>
        <h1>Security</h1>
        <p>Personal Mail</p>
      </div>
    </div>
    <nav class="actions" aria-label="Security actions">
      <a class="btn btn-secondary" href="/">Back to mail</a>
      <button type="button" class="btn btn-secondary" id="refresh-security">Refresh</button>
      <button type="button" class="btn btn-secondary" id="lock-now">Lock this device</button>
    </nav>
  </header>

  <div id="security-status" class="status-banner is-ok" role="status" aria-live="polite" hidden></div>
  <div id="security-error" class="status-banner is-error" role="alert" hidden></div>

  <main id="main-content" class="stack">
    <section class="card" aria-labelledby="devices-heading">
      <div class="card-head">
        <h2 id="devices-heading">Active devices</h2>
        <span id="device-count" class="badge" aria-live="polite">Loading…</span>
      </div>
      <p class="lead">Sessions currently unlocked in Personal Mail. Only coarse device labels and session timestamps are shown.</p>
      <ul id="device-list" class="device-list" aria-busy="true">
        <li class="empty-state">Loading active devices…</li>
      </ul>
    </section>

    <section class="card" aria-labelledby="gmail-signin-heading">
      <h2 id="gmail-signin-heading">Gmail sign-in</h2>
      <p class="lead">Your server encrypts the Google app password so you can sync from other devices. Forgetting it stops background sync. Cached messages stay available.</p>
      <button type="button" class="btn btn-secondary" id="forget-gmail">Forget Gmail sign-in</button>
    </section>

    {{if .FactorSettings}}<div class="panel-slot" id="factor-settings-slot" data-slot="factors">{{.FactorSettings}}</div>{{end}}

    {{if .BackupSettings}}<div class="panel-slot" id="backup-settings-slot" data-slot="backups">{{.BackupSettings}}</div>{{end}}

    <section class="card" aria-labelledby="activity-heading">
      <div class="card-head">
        <h2 id="activity-heading">Recent security activity</h2>
        <span id="activity-count" class="badge" aria-live="polite"></span>
      </div>
      <p class="lead">Latest sign-ins, failed attempts, locks, and device revocations stored on this server.</p>
      <ol id="activity-list" class="activity-list" aria-busy="true">
        <li class="empty-state">Loading recent activity…</li>
      </ol>
    </section>
  </main>
</div>
<script src="/security/sync.js" defer></script>
<script src="/security/panel.js" defer></script>
</body>
</html>`

const securityPanelJS = `(() => {
  "use strict";

  const deviceList = document.getElementById("device-list");
  const deviceCount = document.getElementById("device-count");
  const activityList = document.getElementById("activity-list");
  const activityCount = document.getElementById("activity-count");
  const statusBanner = document.getElementById("security-status");
  const errorBanner = document.getElementById("security-error");
  const refreshBtn = document.getElementById("refresh-security");
  const lockBtn = document.getElementById("lock-now");

  let currentSessionId = "";
  let loading = false;

  const timeFormat = new Intl.DateTimeFormat(undefined, {
    dateStyle: "medium",
    timeStyle: "short",
  });

  const eventLabels = {
    "login-password": {text:"Signed in with password",tone:"badge-ok"},
    "login-passkey": {text:"Signed in with passkey",tone:"badge-ok"},
    "login-totp": {text:"Signed in with authenticator",tone:"badge-ok"},
    "login-recovery": {text:"Used recovery code",tone:"badge-warn"},
    "login-rejected": {text:"Sign-in rejected",tone:"badge-danger"},
    "factor-enabled": {text:"Authenticator enabled",tone:"badge-ok"},
    "factor-disabled": {text:"Authenticator disabled",tone:"badge-warn"},
    "factor-rejected": {text:"Verification rejected",tone:"badge-danger"},
    "passkey-added": {text:"Passkey added",tone:"badge-ok"},
    "passkey-removed": {text:"Passkey removed",tone:"badge-warn"},
    "recovery-rotated": {text:"Recovery codes replaced",tone:"badge-warn"},
    backup_verified: {text:"Backup verified",tone:"badge-ok"},
    backup_connected: {text:"Drive connected",tone:"badge-ok"},
    backup_failed: {text:"Backup failed",tone:"badge-danger"},
    backup_stopped: {text:"Backups stopped",tone:"badge-warn"},
    login_success: { text: "Signed in", tone: "badge-ok" },
    login: { text: "Signed in", tone: "badge-ok" },
    login_failure: { text: "Failed sign-in", tone: "badge-danger" },
    login_failed: { text: "Failed sign-in", tone: "badge-danger" },
    login_throttled: { text: "Sign-in rate limited", tone: "badge-warn" },
    rate_limited: { text: "Sign-in rate limited", tone: "badge-warn" },
    lock: { text: "Session locked", tone: "" },
    session_lock: { text: "Session locked", tone: "" },
    session_revoke: { text: "Device signed out", tone: "badge-warn" },
    revoke: { text: "Device signed out", tone: "badge-warn" },
    passkey_added: { text: "Passkey added", tone: "badge-ok" },
    passkey_removed: { text: "Passkey removed", tone: "badge-warn" },
    totp_enabled: { text: "Authenticator enabled", tone: "badge-ok" },
    totp_disabled: { text: "Authenticator disabled", tone: "badge-warn" },
    backup_downloaded: { text: "Backup exported", tone: "" },
    recovery_code_used: { text: "Recovery code used", tone: "badge-warn" },
  };

  function showStatus(message) {
    if (!statusBanner) return;
    if (!message) {
      statusBanner.hidden = true;
      statusBanner.textContent = "";
      return;
    }
    statusBanner.textContent = message;
    statusBanner.hidden = false;
  }

  function showError(message) {
    if (!errorBanner) return;
    if (!message) {
      errorBanner.hidden = true;
      errorBanner.textContent = "";
      return;
    }
    errorBanner.textContent = message;
    errorBanner.hidden = false;
  }

  function formatTimestamp(iso) {
    if (!iso || typeof iso !== "string") return "Unknown";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return "Unknown";
    return timeFormat.format(d);
  }

  function createTimeElement(iso, className) {
    const el = document.createElement("time");
    if (className) el.className = className;
    if (typeof iso === "string" && iso) {
      el.setAttribute("datetime", iso);
      el.title = iso;
    }
    el.textContent = formatTimestamp(iso);
    return el;
  }

  function describeEvent(code) {
    const key = typeof code === "string" ? code.toLowerCase() : "";
    if (Object.prototype.hasOwnProperty.call(eventLabels, key)) {
      return eventLabels[key];
    }
    if (!key) {
      return { text: "Security event", tone: "" };
    }
    const readable = key.replace(/[_.-]+/g, " ");
    return {
      text: readable.charAt(0).toUpperCase() + readable.slice(1),
      tone: "",
    };
  }

  function addMeta(dl, label, iso) {
    const wrap = document.createElement("div");
    const dt = document.createElement("dt");
    dt.textContent = label;
    const dd = document.createElement("dd");
    dd.appendChild(createTimeElement(iso, ""));
    wrap.appendChild(dt);
    wrap.appendChild(dd);
    dl.appendChild(wrap);
  }

  function renderEmpty(list, message) {
    const li = document.createElement("li");
    li.className = "empty-state";
    li.textContent = message;
    list.replaceChildren(li);
  }

  function renderDevices(devices) {
    if (!deviceList) return;
    const items = Array.isArray(devices) ? devices : [];
    if (deviceCount) {
      deviceCount.textContent = items.length === 1 ? "1 active" : items.length + " active";
    }
    if (items.length === 0) {
      renderEmpty(deviceList, "No active sessions found.");
      deviceList.setAttribute("aria-busy", "false");
      return;
    }

    const fragment = document.createDocumentFragment();
    for (const device of items) {
      const li = document.createElement("li");
      li.className = "device-item";

      const main = document.createElement("div");
      main.className = "device-main";

      const title = document.createElement("div");
      title.className = "device-title";

      const name = document.createElement("span");
      name.className = "device-name";
      name.textContent = typeof device.label === "string" && device.label ? device.label : "Unknown device";
      title.appendChild(name);

      if (device.current) {
        const badge = document.createElement("span");
        badge.className = "badge badge-current";
        badge.textContent = "This device";
        title.appendChild(badge);
      }

      const meta = document.createElement("dl");
      meta.className = "meta-grid";
      addMeta(meta, "Signed in", device.startedAt);
      addMeta(meta, "Last active", device.lastSeenAt);
      addMeta(meta, "Idle timeout", device.idleExpiresAt);
      addMeta(meta, "Session limit", device.expiresAt);

      main.appendChild(title);
      main.appendChild(meta);
      li.appendChild(main);

      const actions = document.createElement("div");
      actions.className = "device-actions";
      if (device.current) {
        const note = document.createElement("span");
        note.className = "badge";
        note.textContent = "Current session";
        actions.appendChild(note);
      } else if (typeof device.id === "string" && device.id) {
        const btn = document.createElement("button");
        btn.type = "button";
        btn.className = "btn btn-danger";
        btn.textContent = "Sign out";
        btn.setAttribute("aria-label", "Sign out " + name.textContent);
        btn.addEventListener("click", () => revokeSession(device.id, name.textContent, btn));
        actions.appendChild(btn);
      }
      li.appendChild(actions);
      fragment.appendChild(li);
    }

    deviceList.replaceChildren(fragment);
    deviceList.setAttribute("aria-busy", "false");
  }

  function renderActivity(events) {
    if (!activityList) return;
    const items = Array.isArray(events) ? events : [];
    if (activityCount) {
      activityCount.textContent = items.length === 0 ? "" : items.length + " recorded";
    }
    if (items.length === 0) {
      renderEmpty(activityList, "No recent security activity recorded yet.");
      activityList.setAttribute("aria-busy", "false");
      return;
    }

    const fragment = document.createDocumentFragment();
    for (const item of items) {
      const li = document.createElement("li");
      li.className = "activity-item";

      const left = document.createElement("div");
      left.className = "activity-left";

      const meta = describeEvent(item.event);
      const badge = document.createElement("span");
      badge.className = meta.tone ? "badge " + meta.tone : "badge";
      badge.textContent = meta.text;

      const label = document.createElement("span");
      label.className = "activity-label";
      label.textContent = typeof item.label === "string" && item.label ? item.label : "Unknown device";

      left.appendChild(badge);
      left.appendChild(label);
      li.appendChild(left);
      li.appendChild(createTimeElement(item.at, "activity-time"));
      fragment.appendChild(li);
    }

    activityList.replaceChildren(fragment);
    activityList.setAttribute("aria-busy", "false");
  }

  async function loadSecurityData(announce) {
    if (loading) return;
    loading = true;
    if (refreshBtn) refreshBtn.disabled = true;
    if (deviceList) deviceList.setAttribute("aria-busy", "true");
    if (activityList) activityList.setAttribute("aria-busy", "true");
    showError("");
    try {
      const res = await fetch("/security/data", {
        method: "GET",
        credentials: "same-origin",
        cache: "no-store",
        headers: { "X-Personal-Mail": "1" },
      });
      if (res.status === 401) {
        window.location.reload();
        return;
      }
      if (!res.ok) {
        throw new Error("Could not load security details (" + res.status + ").");
      }
      const data = await res.json();
      currentSessionId = typeof data.currentSessionId === "string" ? data.currentSessionId : "";
      renderDevices(data.devices);
      renderActivity(data.recentActivity);
      if (announce) {
        showStatus("Security details updated.");
      }
    } catch (err) {
      showError(err instanceof Error ? err.message : "Could not load security details.");
      if (deviceList) deviceList.setAttribute("aria-busy", "false");
      if (activityList) activityList.setAttribute("aria-busy", "false");
    } finally {
      loading = false;
      if (refreshBtn) refreshBtn.disabled = false;
    }
  }

  async function revokeSession(id, label, btn) {
    if (!id) return;
    btn.disabled = true;
    showError("");
    showStatus("");
    try {
      const headers = {
        "Content-Type": "application/json",
        "X-Personal-Mail": "1",
      };
      if (currentSessionId) {
        headers["X-Mail-Session"] = currentSessionId;
      }
      const res = await fetch("/security/revoke", {
        method: "POST",
        credentials: "same-origin",
        cache: "no-store",
        headers,
        body: JSON.stringify({ id }),
      });
      if (res.status === 401) {
        window.location.reload();
        return;
      }
      if (!res.ok) {
        const text = (await res.text()).trim();
        throw new Error(text || "Could not sign out that device (" + res.status + ").");
      }
      showStatus("Signed out " + label + ".");
      await loadSecurityData(false);
    } catch (err) {
      showError(err instanceof Error ? err.message : "Could not sign out that device.");
      btn.disabled = false;
    }
  }

  async function lockCurrentDevice() {
    if (lockBtn) lockBtn.disabled = true;
    showError("");
    try {
      const headers = { "X-Personal-Mail": "1" };
      if (currentSessionId) {
        headers["X-Mail-Session"] = currentSessionId;
      }
      const res = await fetch("/session/lock", {
        method: "POST",
        credentials: "same-origin",
        cache: "no-store",
        headers,
      });
      if (res.ok || res.status === 401) {
        window.location.assign("/");
        return;
      }
      throw new Error("Could not lock this session (" + res.status + ").");
    } catch (err) {
      showError(err instanceof Error ? err.message : "Could not lock this session.");
      if (lockBtn) lockBtn.disabled = false;
    }
  }

  const forget = document.getElementById("forget-gmail");
  if (forget) forget.addEventListener("click", async () => {
    if (!confirm("Stop Gmail sync and forget the saved app password on this server? Cached messages will stay available.")) return;
    forget.disabled = true;
    showError("");
    try {
      const headers = {"X-Personal-Mail":"1"};
      if (currentSessionId) headers["X-Mail-Session"] = currentSessionId;
      const res = await fetch("/store/gmail-stop", {method:"POST",credentials:"same-origin",cache:"no-store",redirect:"error",headers});
      if (res.status !== 204) throw new Error();
      showStatus("Gmail sign-in forgotten. Use Sync Inbox to connect again.");
    } catch {
      showError("Could not forget Gmail sign-in. Refresh this page and try again.");
    } finally {
      forget.disabled = false;
    }
  });
  if (refreshBtn) {
    refreshBtn.addEventListener("click", () => loadSecurityData(true));
  }
  if (lockBtn) {
    lockBtn.addEventListener("click", lockCurrentDevice);
  }
  document.addEventListener("security:refresh", () => loadSecurityData(false));
  loadSecurityData(false);
})();
`
