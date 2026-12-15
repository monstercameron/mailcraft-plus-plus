// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Persist only signed-resume registrations outside SQLite backups. Restoring a
// backup must never bring back a revoked phone, browser token or alert grant.
type readerRegistry struct {
	path, binding string
	store         *storage
}
type registeredPhone struct {
	Public, ID     string
	Started, Until time.Time
}

func (s *relay) enableReaderKeys(dbPath string) error {
	a := &s.owners
	reg := &readerRegistry{path: dbPath + ".reader-keys", binding: "reader-keys/v1/" + s.origin + "/" + fingerprint(s.verifier.key[:]), store: s.store}
	a.registry = reg
	data, err := os.ReadFile(reg.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	raw, err := reg.store.unseal(reg.binding, data)
	var phones []registeredPhone
	if err != nil || json.Unmarshal(raw, &phones) != nil || len(phones) > maxSessions {
		// A changed password verifier, origin or encryption key invalidates enrollment.
		return os.Remove(reg.path)
	}
	if a.active == nil {
		a.active = make(map[[32]byte]*ownerSession)
	}
	now := time.Now()
	for _, p := range phones {
		if !now.Before(p.Until) || p.Started.After(now) || p.Until.After(p.Started.Add(readerDeviceLifetime)) || !validSessionIDFormat(p.ID) {
			continue
		}
		d := newReaderDevice(p.Public, now)
		if d == nil {
			continue
		}
		// No valid bearer until the phone signs a fresh challenge.
		rand.Read(d.digest[:])
		d.accessUntil = time.Time{}
		ctx, cancel := context.WithCancel(context.Background())
		e := &ownerSession{readerOnly: true, device: d, label: readerLabel, id: p.ID, started: p.Started, until: p.Until, hardStop: p.Until, ctx: ctx, cancel: cancel}
		a.active[d.digest] = e
		a.schedule(d.digest, e)
	}
	return nil
}

// Called under owners.mu. Publish an entire generation with a single rename.
// If storage is full, invalidate the old registry rather than retaining stale grants.
func (a *ownerSessions) saveReaders() bool {
	reg := a.registry
	if reg == nil {
		return true
	}
	if err := reg.save(a); err != nil {
		_ = os.Remove(reg.path)
		return false
	}
	return true
}
func (reg *readerRegistry) save(a *ownerSessions) error {
	var phones []registeredPhone
	for _, e := range a.active {
		if e.device == nil {
			continue
		}
		raw, err := x509.MarshalPKIXPublicKey(e.device.key)
		if err != nil {
			return err
		}
		phones = append(phones, registeredPhone{base64.StdEncoding.EncodeToString(raw), e.id, e.started, e.hardStop})
	}
	body, err := json.Marshal(phones)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(reg.path), ".reader-keys-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(reg.store.seal(reg.binding, body)); err == nil {
		err = f.Sync()
	}
	closed := f.Close()
	if err != nil {
		return err
	}
	if closed != nil {
		return closed
	}
	return os.Rename(f.Name(), reg.path)
}
