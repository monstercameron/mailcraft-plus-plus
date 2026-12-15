// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

func (f *factorState) WebAuthnID() []byte          { return f.Handle }
func (f *factorState) WebAuthnName() string        { return "owner" }
func (f *factorState) WebAuthnDisplayName() string { return "Personal Mail" }
func (f *factorState) WebAuthnCredentials() []webauthn.Credential {
	out := make([]webauthn.Credential, len(f.Passkeys))
	for i, key := range f.Passkeys {
		out[i] = key.Credential
	}
	return out
}

func (s *relay) passkeyRP() *webauthn.WebAuthn {
	u, err := url.Parse(s.origin)
	if err != nil || u.Scheme != "https" {
		return nil
	}
	rp, err := webauthn.New(&webauthn.Config{
		RPID: u.Hostname(), RPOrigins: []string{s.origin}, RPDisplayName: "Personal Mail",
		AuthenticatorSelection: protocol.AuthenticatorSelection{UserVerification: protocol.VerificationRequired},
	})
	if err != nil {
		return nil
	}
	return rp
}

func (s *relay) startPasskey(w http.ResponseWriter, f *factorState, owner [32]byte, name string) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 64 || strings.IndexFunc(name, unicode.IsControl) != -1 {
		factorError(w, 400, "Choose a passkey name up to 64 characters.")
		return
	}
	if len(f.Passkeys) >= 16 {
		factorError(w, 409, "Remove an old passkey first.")
		return
	}
	rp := s.passkeyRP()
	if rp == nil {
		factorError(w, 409, "Passkeys need HTTPS.")
		return
	}
	excluded := webauthn.Credentials(f.WebAuthnCredentials()).CredentialDescriptors()
	opts, session, err := rp.BeginRegistration(f, webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired), webauthn.WithExclusions(excluded))
	if err != nil {
		factorFailure(w)
		return
	}
	s.factors.setup = &factorSetup{owner: owner, name: name, registration: session, expires: time.Now().Add(2 * time.Minute)}
	factorOK(w, opts)
}

func (s *relay) finishPasskey(r *http.Request, f *factorState, setup *factorSetup) bool {
	rp := s.passkeyRP()
	if rp == nil || setup.registration == nil {
		return false
	}
	cred, err := rp.FinishRegistration(f, *setup.registration, r)
	if err != nil || !cred.Flags.UserVerified || !cred.Flags.UserPresent {
		return false
	}
	for _, key := range f.Passkeys {
		if bytes.Equal(cred.ID, key.Credential.ID) {
			return false
		}
	}
	f.Passkeys = append(f.Passkeys, ownerPasskey{Name: setup.name, Credential: *cred})
	return true
}

func (f *factorState) identify(id, handle []byte) (webauthn.User, error) {
	if bytes.Equal(f.Handle, handle) {
		for _, key := range f.Passkeys {
			if bytes.Equal(id, key.Credential.ID) {
				return f, nil
			}
		}
	}
	return nil, errors.New("unknown passkey")
}

// The public challenge contains no credential IDs. Bind its opaque server
// record to a separate short-lived, single-use, same-site browser cookie.
func (s *relay) passkeyLogin(w http.ResponseWriter, r *http.Request, st *storage, f *factorState, owner [32]byte) {
	rp := s.passkeyRP()
	if rp == nil || len(f.Passkeys) == 0 {
		factorError(w, 409, "Use your password and set up a passkey under Security.")
		return
	}
	m := &s.factors
	now := time.Now()
	for id, session := range m.challenges {
		if !now.Before(session.Expires) {
			delete(m.challenges, id)
		}
	}
	flow := s.cookie("")
	flow.Name = "__Host-inbox_challenge"
	if r.URL.Path == "/auth/passkeys/begin" {
		if len(m.challenges) >= 64 {
			factorError(w, 429, "Try again in a minute.")
			return
		}
		opts, session, err := rp.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
		if err != nil {
			factorFailure(w)
			return
		}
		if m.challenges == nil {
			m.challenges = make(map[[32]byte]*webauthn.SessionData)
		}
		if session.Expires.IsZero() || session.Expires.After(now.Add(2*time.Minute)) {
			session.Expires = now.Add(2 * time.Minute)
		}
		flow.MaxAge = 120
		flow.Value = rand.Text()
		m.challenges[sha256.Sum256([]byte(flow.Value))] = session
		http.SetCookie(w, flow)
		factorOK(w, opts)
		return
	}
	if r.URL.Path != "/auth/passkeys/finish" {
		factorError(w, 404, "Unknown operation.")
		return
	}
	c, err := r.Cookie(flow.Name)
	flow.MaxAge = -1
	http.SetCookie(w, flow)
	if err != nil {
		factorError(w, 401, "Restart passkey sign-in.")
		return
	}
	id := sha256.Sum256([]byte(c.Value))
	session := m.challenges[id]
	delete(m.challenges, id)
	if session == nil {
		factorError(w, 401, "Restart passkey sign-in.")
		return
	}
	_, cred, err := rp.FinishPasskeyLogin(f.identify, *session, r)
	if err == nil && !cred.Authenticator.CloneWarning {
		for i, key := range f.Passkeys {
			if bytes.Equal(key.Credential.ID, cred.ID) {
				f.Passkeys[i].Credential = *cred
				if st.saveFactors(r.Context(), f) != nil {
					factorFailure(w)
					return
				}
				s.issueOwnerSession(w, r, owner, false, "passkey")
				return
			}
		}
	}
	s.recordSecurity("login-rejected", r)
	factorError(w, 401, "Passkey verification failed.")
}
