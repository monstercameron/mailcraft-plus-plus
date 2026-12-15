// SPDX-License-Identifier: MIT
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReaderDevice(t *testing.T) {
	s, creds := ownerFixture(t)
	path := t.TempDir() + "/mail"
	if err := s.enableReaderKeys(path); err != nil {
		t.Fatal(err)
	}
	restart := func() {
		t.Helper()
		a := &s.owners
		a.mu.Lock()
		defer a.mu.Unlock()
		for k := range a.active {
			a.drop(k)
		}
		if err := s.enableReaderKeys(path); err != nil {
			t.Fatal(err)
		}
	}
	pair := func() (*ecdsa.PrivateKey, string) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		return k, base64.StdEncoding.EncodeToString(raw)
	}
	key, pub := pair()
	next, nextPub := pair()
	login := func(encoded string, want int) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", s.origin+readerLogin, strings.NewReader(creds))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", s.origin)
		r.Header.Set("X-Personal-Mail", "1")
		r.Header.Set("X-Reader-Key", encoded)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(w.Code)
		}
		return w
	}
	login("invalid", 400)
	w := login(pub, 204)
	id := w.Header().Get("X-Reader-Device")
	token := w.Header().Get("X-Reader-Token")
	if len(id) != 64 || len(token) != 64 {
		t.Fatal("enrollment")
	}
	// Reading with an enrolled bearer token does not authorize a
	// correction or grant access to the browser`s mailbox projection.
	readerCall(t, s, "filing", token, `{"Action":"apply"}`, 403)
	readerCall(t, s, "filing", token, `{"Action":"undo"}`, 403)
	readerCall(t, s, "filing", token, `{"Action":"forget"}`, 403)
	readerCall(t, s, "filing", token, `{"Action":"sync"}`, 403)
	assertWeek := func(value string) {
		t.Helper()
		a := &s.owners
		a.mu.Lock()
		defer a.mu.Unlock()
		grant := a.active[readerDigest(value)]
		if grant == nil || grant.device == nil || grant.device.accessUntil.Sub(grant.device.resumed) != 7*24*time.Hour || grant.hardStop.Sub(grant.started) != 30*24*time.Hour {
			t.Fatal("unexpected app token or device expiry")
		}
	}
	assertWeek(token)
	challenge := func(id string, status int) string {
		return readerCall(t, s, "challenge", "", `{"id":"`+id+`"}`, status).Header().Get("X-Reader-Challenge")
	}
	sign := func(key *ecdsa.PrivateKey, id, nonce, replacement string) string {
		hash := readerProof(s.origin, id, nonce, replacement)
		sig, err := ecdsa.SignASN1(rand.Reader, key, hash[:])
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(map[string]string{"id": id, "nonce": nonce, "signature": base64.StdEncoding.EncodeToString(sig), "replacement": replacement})
		return string(b)
	}
	readerCall(t, s, "status", token, "{}", 204)
	restart()
	readerCall(t, s, "status", token, "{}", 401)
	token = readerCall(t, s, "resume", "", sign(key, id, challenge(id, 204), ""), 204).Header().Get("X-Reader-Token")
	readerCall(t, s, "status", token, "{}", 204)
	readerCall(t, s, "pause", token, "{}", 204)
	readerCall(t, s, "page", token, `{"view":"inbox"}`, 401)
	readerCall(t, s, "challenge", token, `{"id":"`+id+`"}`, 400)
	readerCall(t, s, "resume", "", sign(next, id, challenge(id, 204), ""), 401)
	stale := sign(key, id, challenge(id, 204), "")
	a := &s.owners
	a.mu.Lock()
	device, old := a.findDevice(id)
	device.deadline = time.Now().Add(-time.Second)
	a.mu.Unlock()
	readerCall(t, s, "resume", "", stale, 401)
	signed := sign(key, id, challenge(id, 204), "")
	readerCall(t, s, "resume", "", strings.Replace(signed, `"replacement":""`, `"replacement":"`+nextPub+`"`, 1), 401)
	rotate := sign(key, id, challenge(id, 204), nextPub)
	w = readerCall(t, s, "resume", "", rotate, 204)
	challenge(id, 401)
	restart()
	challenge(id, 401)
	id = w.Header().Get("X-Reader-Device")
	newer := w.Header().Get("X-Reader-Token")
	readerCall(t, s, "status", token, "{}", 401)
	readerCall(t, s, "status", newer, "{}", 401)
	newer = readerCall(t, s, "resume", "", sign(next, id, challenge(id, 204), ""), 204).Header().Get("X-Reader-Token")
	readerCall(t, s, "status", newer, "{}", 204)
	assertWeek(newer)
	ownerRequest(t, s, "/store/mailbox", s.cookie(newer), "", "", "", 403)
	proof := sign(next, id, challenge(id, 204), "")
	w = readerCall(t, s, "resume", "", proof, 204)
	readerCall(t, s, "resume", "", proof, 401)
	last := w.Header().Get("X-Reader-Token")
	a.mu.Lock()
	current := a.active[readerDigest(last)]
	same := current.id == old.id && current.hardStop.Equal(old.hardStop)
	current.device.accessUntil = time.Now().Add(-time.Second)
	current.hardStop = time.Now().Add(12 * time.Hour)
	current.until = current.hardStop
	a.mu.Unlock()
	if !same {
		t.Fatal("resume reset expiry or dashboard identity")
	}
	readerCall(t, s, "status", last, "{}", 401)
	w = readerCall(t, s, "resume", "", sign(next, id, challenge(id, 204), ""), 204)
	last = w.Header().Get("X-Reader-Token")
	a.mu.Lock()
	limited := a.active[readerDigest(last)]
	capped := limited.device.accessUntil.Equal(current.hardStop)
	a.mu.Unlock()
	if !capped {
		t.Fatal("token outlasted device registration")
	}
	proof = sign(next, id, challenge(id, 204), "")
	a.mu.Lock()
	a.revoke(readerDigest(last))
	a.mu.Unlock()
	restart()
	readerCall(t, s, "resume", "", proof, 401)
	challenge(id, 401)
}
