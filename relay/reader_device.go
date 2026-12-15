// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// Only the Android app enrolled with a device key gets a week per token.
// A signed resume rotates it without extending the original registration.
const readerAccessLifetime = 7 * 24 * time.Hour
const readerDeviceLifetime = 30 * 24 * time.Hour
const readerLabel = "Android reader"

type readerDevice struct {
	id                             string
	key                            *ecdsa.PublicKey
	digest                         [32]byte
	nonce                          string
	deadline, accessUntil, resumed time.Time
}

func parseReaderKey(encoded string) *ecdsa.PublicKey {
	if len(encoded) > 160 {
		return nil
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || base64.StdEncoding.EncodeToString(raw) != encoded {
		return nil
	}
	pub, err := x509.ParsePKIXPublicKey(raw)
	key, ok := pub.(*ecdsa.PublicKey)
	if err != nil || !ok || key.Curve != elliptic.P256() {
		return nil
	}
	return key
}

func newReaderDevice(encoded string, now time.Time) *readerDevice {
	key := parseReaderKey(encoded)
	if key == nil {
		return nil
	}
	hash := sha256.Sum256([]byte(encoded))
	return &readerDevice{id: hex.EncodeToString(hash[:]), key: key, resumed: now, accessUntil: now.Add(readerAccessLifetime)}
}

// Called under owners.mu. The active sessions table is capped at maxSessions.
func (a *ownerSessions) findDevice(id string) (*readerDevice, *ownerSession) {
	for _, e := range a.active {
		if e.readerOnly && e.device != nil && e.device.id == id {
			return e.device, e
		}
	}
	return nil, nil
}

func readerProof(origin, id, nonce, replacement string) [32]byte {
	return sha256.Sum256([]byte("MailCraft reader v1\n" + origin + "\n" + id + "\n" + nonce + "\n" + replacement))
}

// A fresh proof rotates only the reader credential. Neither a
// stolen reader token nor an alert grant can enroll or replace a device key.
func (s *relay) resumeReader(w http.ResponseWriter, r *http.Request) {
	var in struct{ ID, Nonce, Signature, Replacement string }
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	d.DisallowUnknownFields()
	if r.Header.Get("Authorization") != "" || d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF || len(in.ID) != 64 {
		w.WriteHeader(400)
		return
	}
	a := &s.owners
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	device, old := a.findDevice(in.ID)
	if device == nil || !now.Before(old.hardStop) || !now.Before(old.until) {
		w.WriteHeader(401)
		return
	}
	if r.URL.Path == "/reader/v1/challenge" {
		var b [32]byte
		rand.Read(b[:])
		device.nonce = hex.EncodeToString(b[:])
		device.deadline = now.Add(time.Minute)
		w.Header().Set("X-Reader-Challenge", device.nonce)
		w.WriteHeader(204)
		return
	}
	if device.nonce == "" || in.Nonce != device.nonce || !now.Before(device.deadline) {
		w.WriteHeader(401)
		return
	}
	device.nonce = ""
	sig, err := base64.StdEncoding.Strict().DecodeString(in.Signature)
	proof := readerProof(s.origin, in.ID, in.Nonce, in.Replacement)
	if err != nil || !ecdsa.VerifyASN1(device.key, proof[:], sig) {
		w.WriteHeader(401)
		return
	}
	next := *device
	if in.Replacement != "" {
		replacement := newReaderDevice(in.Replacement, now)
		if replacement == nil {
			w.WriteHeader(400)
			return
		}
		if other, _ := a.findDevice(replacement.id); other != nil && other != device {
			w.WriteHeader(409)
			return
		}
		next = *replacement
	}

	var token [32]byte
	rand.Read(token[:])
	value := hex.EncodeToString(token[:])
	next.digest = readerDigest(value)
	next.resumed = now
	next.accessUntil = now.Add(readerAccessLifetime)
	if next.accessUntil.After(old.hardStop) {
		next.accessUntil = old.hardStop
	}
	a.drop(device.digest)
	ctx, cancel := context.WithCancel(context.Background())
	entry := &ownerSession{readerOnly: true, device: &next, id: old.id, started: old.started, label: readerLabel,
		until: old.until, hardStop: old.hardStop, ctx: ctx, cancel: cancel}
	a.active[next.digest] = entry
	a.schedule(next.digest, entry)
	if in.Replacement != "" && !a.saveReaders() {
		a.drop(next.digest)
		w.WriteHeader(503)
		return
	}
	w.Header().Set("X-Reader-Token", value)
	w.Header().Set("X-Reader-Device", next.id)
	w.WriteHeader(204)
}
