// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	sessionIdle     = 15 * time.Minute
	sessionLifetime = 8 * time.Hour
	maxSessions     = 12
)

type ownerSession struct {
	readerOnly      bool
	alerts          *alertState
	device          *readerDevice
	channel         *privateChannel
	started         time.Time
	label           string
	id              string // Public generation identifier, never used as a credential.
	until, hardStop time.Time
	ctx             context.Context
	cancel          context.CancelFunc
	timer           *time.Timer
}

type ownerSessions struct {
	registry *readerRegistry
	mu       sync.Mutex
	active   map[[32]byte]*ownerSession
	attempt  sync.Mutex
	failures int
	reset    time.Time
}

func (s *relay) cookie(value string) *http.Cookie {
	secure := strings.HasPrefix(s.origin, "https://")
	name := "inbox_session"
	if secure {
		name = "__Host-inbox_session"
	}
	return &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode}
}

func (a *ownerSessions) revoke(key [32]byte) bool {
	wasDevice := a.active[key] != nil && a.active[key].device != nil
	a.drop(key)
	return !wasDevice || a.saveReaders()
}

func (a *ownerSessions) drop(key [32]byte) {
	if old := a.active[key]; old != nil {
		delete(a.active, key)
		old.timer.Stop()
		old.cancel()
	}
}

// Timers are for cancelling open streams. Each request checks the deadline
// independently, even if the timer was delayed while the machine slept.
func (a *ownerSessions) schedule(key [32]byte, entry *ownerSession) {
	entry.timer = time.AfterFunc(time.Until(entry.until), func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.active[key] == entry && !time.Now().Before(entry.until) {
			a.revoke(key)
		}
	})
}

func (s *relay) login(w http.ResponseWriter, r *http.Request, key [32]byte) {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	form := kind == "application/x-www-form-urlencoded"
	if s.verifier == nil || r.Method != "POST" || r.Header.Get("Origin") != s.origin || (!form && (kind != "application/json" || r.Header.Get("X-Personal-Mail") != "1")) {
		http.Error(w, "Access denied", 403)
		return
	}
	var creds struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if form {
		if r.ParseForm() != nil || len(r.PostForm["password"]) != 1 || len(r.PostForm["code"]) > 1 {
			http.Error(w, "Invalid sign-in", 400)
			return
		}
		creds.Password = r.PostForm.Get("password")
		creds.Code = r.PostForm.Get("code")
	} else {
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if dec.Decode(&creds) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "Invalid sign-in", 400)
			return
		}
	}

	a := &s.owners
	if !a.attempt.TryLock() {
		s.loginError(w, form, 429, "Another sign-in is in progress. Try again.")
		return
	}
	defer a.attempt.Unlock()
	now := time.Now()
	if !now.Before(a.reset) {
		a.failures = 0
		a.reset = now.Add(time.Minute)
	}
	if a.failures >= 5 {
		s.recordSecurity("login_throttled", r)
		w.Header().Set("Retry-After", "60")
		s.loginError(w, form, 429, "Too many attempts. Try again in a minute.")
		return
	}
	if !s.verifier.matches(creds.Password) {
		a.failures++
		s.recordSecurity("login-rejected", r)
		s.loginError(w, form, 401, "That password didn’t match. Try again.")
		return
	}
	if err := s.unlockSealed(creds.Password); err != nil {
		s.loginError(w, form, 503, "Could not unlock mailbox storage. Check the server configuration.")
		return
	}
	method, status := s.passwordFactor(r.Context(), creds.Code)
	switch status {
	case 428:
		s.loginError(w, form, status, "Enter your password and an authenticator or recovery code.")
		return
	case 401:
		a.failures++
		s.recordSecurity("login-rejected", r)
		s.loginError(w, form, status, "Enter a fresh authenticator code or an unused recovery code.")
		return
	case 200:
		s.issueOwnerSession(w, r, key, form, method)
	default:
		s.loginError(w, form, 503, "Sign-in settings unavailable. Try again later.")
	}
}

// Requires owners.attempt. All sign-in methods rotate the session.
func (s *relay) issueOwnerSession(w http.ResponseWriter, r *http.Request, key [32]byte, form bool, method string) {
	a := &s.owners
	now := time.Now()
	a.failures = 0
	a.mu.Lock()
	if a.active == nil {
		a.active = make(map[[32]byte]*ownerSession)
	}
	a.revoke(key)
	if len(a.active) >= maxSessions {
		// Only a successful owner login can displace a session.
		var oldest [32]byte
		var expiry time.Time
		for k, v := range a.active {
			if expiry.IsZero() || v.until.Before(expiry) {
				oldest, expiry = k, v.until
			}
		}
		a.revoke(oldest)
	}
	var token [32]byte
	var id [16]byte
	rand.Read(token[:])
	rand.Read(id[:])
	value := hex.EncodeToString(token[:])
	readerOnly := r.URL.Path == readerLogin
	digest := sha256.Sum256([]byte(value))
	if readerOnly {
		digest = readerDigest(value)
	}
	ctx, cancel := context.WithCancel(context.Background())
	entry := &ownerSession{readerOnly: readerOnly, label: deviceLabel(r), started: now, id: hex.EncodeToString(id[:]), until: now.Add(sessionIdle), hardStop: now.Add(sessionLifetime), ctx: ctx, cancel: cancel}
	if readerOnly {
		if public := r.Header.Get("X-Reader-Key"); public != "" {
			// Only password + any required second factor can enroll a new device.
			device := newReaderDevice(public, now)
			if device == nil {
				cancel()
				a.mu.Unlock()
				w.WriteHeader(400)
				return
			}
			if existing, _ := a.findDevice(device.id); existing != nil {
				a.revoke(existing.digest)
			}
			device.digest = digest
			entry.device = device
			entry.label = readerLabel
			entry.hardStop = now.Add(readerDeviceLifetime)
			entry.until = entry.hardStop
			w.Header().Set("X-Reader-Device", device.id)
		}
	}
	a.active[digest] = entry
	a.schedule(digest, entry)
	if entry.device != nil && !a.saveReaders() {
		a.drop(digest)
		a.mu.Unlock()
		w.WriteHeader(503)
		return
	}
	a.mu.Unlock()
	s.recordSecurity("login-"+method, r)
	if readerOnly {
		w.Header().Set("X-Reader-Token", value)
		w.WriteHeader(204)
		return
	}
	http.SetCookie(w, s.cookie(value))
	if form {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	w.WriteHeader(204)
}

func (s *relay) loginError(w http.ResponseWriter, form bool, status int, message string) {
	if form {
		s.signInPage(w, status, message)
	} else {
		http.Error(w, message, status)
	}
}

// A passwordless local preview has no meaningful lock. A password-enabled
// site always requires a distinct signed-in session, including on loopback.
func (s *relay) authorize(w http.ResponseWriter, r *http.Request) (valid, handled bool, lifetime context.Context) {
	cookie, err := r.Cookie(s.cookie("").Name)
	var key [32]byte
	if err == nil {
		key = sha256.Sum256([]byte(cookie.Value))
	}
	path := r.URL.Path
	operation := strings.HasPrefix(path, "/session/")
	if operation && r.URL.RawQuery != "" {
		http.Error(w, "Access denied", 403)
		return false, true, nil
	}
	if path == "/session/login" {
		s.login(w, r, key)
		return false, true, nil
	}
	a := &s.owners
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	entry := a.active[key]
	if entry != nil && !now.Before(entry.until) {
		a.revoke(key)
		entry = nil
	}
	if s.verifier != nil {
		valid = entry != nil && !entry.readerOnly
		if valid {
			lifetime = entry.ctx
		}
	} else {
		valid = err == nil && equal(cookie.Value, s.session)
	}
	if !operation || path == "/session/private" {
		return valid, false, lifetime
	}
	if r.Header.Get("X-Personal-Mail") != "1" || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != s.origin) {
		http.Error(w, "Access denied", 403)
	} else if !valid {
		http.Error(w, "Locked", 401)
	} else if path == "/session/status" && r.Method == "GET" {
		id := ""
		remaining := int64(sessionIdle / time.Second)
		absolute := int64(sessionLifetime / time.Second)
		if entry != nil {
			id = entry.id
			remaining = int64(entry.until.Sub(now) / time.Second)
			absolute = int64(entry.hardStop.Sub(now) / time.Second)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"lockable": s.verifier != nil, "idleSeconds": int64(sessionIdle / time.Second), "idleRemainingSeconds": remaining, "absoluteRemainingSeconds": absolute, "sessionId": id})
	} else if entry == nil || r.Method != "POST" || r.Header.Get("Origin") != s.origin {
		http.Error(w, "Access denied", 403)
	} else if generation := r.Header.Get("X-Mail-Session"); generation != "" && generation != entry.id {
		http.Error(w, "Session changed", 409)
	} else if path == "/session/touch" {
		// The visible browser requests this for user input or explicit Stay awake. Mail sync never does.
		entry.until = now.Add(sessionIdle)
		if entry.until.After(entry.hardStop) {
			entry.until = entry.hardStop
		}
		entry.timer.Stop()
		a.schedule(key, entry)
		w.WriteHeader(204)
	} else if path == "/session/lock" {
		a.revoke(key)
		s.recordSecurity("logout", r)
		expired := s.cookie("")
		expired.MaxAge = -1
		http.SetCookie(w, expired)
		w.WriteHeader(204)
	} else {
		http.NotFound(w, r)
	}
	return false, true, nil
}
