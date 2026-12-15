// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

// The single owner's changes are serialized with password sign-in by
// owners.attempt. Enrollment is single-use and bound to the initiating session.
type factorManager struct {
	setup      *factorSetup
	challenges map[[32]byte]*webauthn.SessionData
}

type factorSetup struct {
	owner        [32]byte
	expires      time.Time
	secret       []byte
	name         string
	registration *webauthn.SessionData
}

type factorInput struct {
	Name     string `json:"name"`
	ID       string `json:"id"`
	Password string `json:"password"`
	Code     string `json:"code"`
}

type factorResult map[string]any

func factorError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(factorResult{"error": msg})
}
func factorOK(w http.ResponseWriter, out any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
func factorFailure(w http.ResponseWriter) {
	factorError(w, 503, "Sign-in settings are unavailable. Try again later.")
}

func (s *relay) factorStatus(f *factorState) factorResult {
	keys := make([]factorResult, 0, len(f.Passkeys))
	for _, key := range f.Passkeys {
		keys = append(keys, factorResult{"id": base64.RawURLEncoding.EncodeToString(key.Credential.ID), "name": key.Name})
	}
	return factorResult{"totp": f.Secret != "", "remaining": len(f.Recovery), "passkeys": keys, "supportsPasskeys": s.passkeyRP() != nil}
}

func (s *relay) factorRoutes(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if s.verifier == nil || r.URL.RawQuery != "" {
		factorError(w, 403, "Access denied.")
		return
	}
	settings := strings.HasPrefix(path, "/auth/factors/")
	valid, _, life := s.authorize(w, r)
	if settings && (!valid || life == nil) {
		factorError(w, 401, "Unlock Personal Mail again.")
		return
	}
	if r.Method == "GET" && (path == "/auth/passkeys/login.js" || path == "/auth/factors/settings.js") {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		if settings {
			_, _ = io.WriteString(w, factorSettingsJS)
		} else {
			_, _ = io.WriteString(w, factorLoginJS)
		}
		return
	}
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != "POST" || kind != "application/json" || r.Header.Get("Origin") != s.origin || r.Header.Get("X-Personal-Mail") != "1" {
		factorError(w, 403, "Access denied.")
		return
	}
	limit := int64(8192)
	ceremony := path == "/auth/factors/registered" || path == "/auth/passkeys/finish"
	if ceremony {
		limit = 128 << 10
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil || !json.Valid(body) {
		factorError(w, 400, "Invalid request.")
		return
	}
	defer clear(body)
	var input factorInput
	if ceremony {
		r.Body = io.NopCloser(bytes.NewReader(body))
	} else {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if dec.Decode(&input) != nil {
			factorError(w, 400, "Invalid request.")
			return
		}
	}
	var owner [32]byte
	if c, err := r.Cookie(s.cookie("").Name); err == nil {
		owner = sha256.Sum256([]byte(c.Value))
	}
	a := &s.owners
	if !a.attempt.TryLock() {
		factorError(w, 429, "Another sign-in is in progress. Try again.")
		return
	}
	defer a.attempt.Unlock()
	st := s.readyStore()
	if st == nil {
		factorError(w, 409, "Use your password once after a server restart.")
		return
	}
	f, err := st.readFactors(r.Context())
	if err != nil {
		factorFailure(w)
		return
	}
	if !settings {
		s.passkeyLogin(w, r, st, f, owner)
		return
	}
	if life.Err() != nil {
		factorError(w, 401, "Unlock Personal Mail again.")
		return
	}
	if path == "/auth/factors/status" {
		factorOK(w, s.factorStatus(f))
		return
	}
	now := time.Now()
	if !now.Before(a.reset) {
		a.failures = 0
		a.reset = now.Add(time.Minute)
	}
	if a.failures >= 5 {
		w.Header().Set("Retry-After", "60")
		factorError(w, 429, "Try again in a minute.")
		return
	}
	reject := func() {
		a.failures++
		s.recordSecurity("factor-rejected", r)
		factorError(w, 401, "Check your password and use a fresh code if enabled.")
	}
	m := &s.factors
	setup := m.setup
	if path == "/auth/factors/confirm" || path == "/auth/factors/registered" {
		if setup == nil || setup.owner != owner || !now.Before(setup.expires) {
			factorError(w, 409, "Setup expired. Start again.")
			return
		}
	} else {
		if !s.verifier.matches(input.Password) {
			reject()
			return
		}
		if f.Secret != "" {
			if f.consume(input.Code, now) == "" {
				reject()
				return
			}
			// A successful proof may only start one ceremony, even if cancelled.
			if st.saveFactors(r.Context(), f) != nil {
				factorFailure(w)
				return
			}
		}
	}
	if life.Err() != nil {
		factorError(w, 401, "Unlock Personal Mail again.")
		return
	}
	switch path {
	case "/auth/factors/start":
		if f.Secret != "" {
			factorError(w, 409, "Authenticator is already enabled.")
			return
		}
		secret, qr, err := s.authenticatorSetup()
		if err != nil {
			factorFailure(w)
			return
		}
		m.setup = &factorSetup{owner: owner, expires: now.Add(5 * time.Minute), secret: st.seal("pending-authenticator", []byte(secret))}
		factorOK(w, factorResult{"secret": secret, "qr": qr})
		return
	case "/auth/factors/register":
		s.startPasskey(w, f, owner, input.Name)
		return
	}
	var event string
	var out factorResult
	switch path {
	case "/auth/factors/confirm":
		if f.Secret != "" || setup.secret == nil {
			factorError(w, 409, "Restart authenticator setup.")
			return
		}
		seed, err := st.unseal("pending-authenticator", setup.secret)
		if err != nil {
			factorFailure(w)
			return
		}
		f.Secret = string(seed)
		clear(seed)
		if f.consume(input.Code, now) != "totp" {
			reject()
			return
		}
		event = "factor-enabled"
		out = factorResult{"recovery": f.rotateCodes()}
	case "/auth/factors/recover", "/auth/factors/disable":
		if f.Secret == "" {
			factorError(w, 409, "Authenticator is off.")
			return
		}
		if path == "/auth/factors/recover" {
			event = "recovery-rotated"
			out = factorResult{"recovery": f.rotateCodes()}
		} else {
			event = "factor-disabled"
			f.Secret = ""
			f.LastCounter = 0
			f.Recovery = nil
		}
	case "/auth/factors/registered":
		m.setup = nil
		if !s.finishPasskey(r, f, setup) {
			reject()
			return
		}
		event = "passkey-added"
	case "/auth/factors/remove":
		for i, key := range f.Passkeys {
			if input.ID == base64.RawURLEncoding.EncodeToString(key.Credential.ID) {
				event = "passkey-removed"
				f.Passkeys = append(f.Passkeys[:i], f.Passkeys[i+1:]...)
				break
			}
		}
		if event == "" {
			factorError(w, 404, "Passkey not found.")
			return
		}
	default:
		factorError(w, 404, "Unknown operation.")
		return
	}
	if life.Err() != nil || st.saveFactors(r.Context(), f) != nil {
		factorFailure(w)
		return
	}
	m.setup = nil
	m.challenges = nil
	a.failures = 0
	if event == "factor-enabled" || event == "passkey-removed" {
		a.mu.Lock()
		for k := range a.active {
			if k != owner {
				a.revoke(k)
			}
		}
		a.mu.Unlock()
	}
	s.recordSecurity(event, r)
	if out == nil {
		out = s.factorStatus(f)
	}
	factorOK(w, out)
}
