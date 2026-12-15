// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"time"
)

const alertLabel = "Android mail alerts"

type arrivalMark struct {
	account          string
	validity, newest uint32
}

type alertState struct {
	arrivalMark
	epoch, cursor string
	checked       time.Time
}

// Only inspect the newest UID of the already committed, descending Gmail
// snapshot. A phone check never starts another scan or decrypts message bodies.
func (s *relay) inboxRevision() string {
	s.gmail.mu.Lock()
	run := s.gmail.run
	s.gmail.mu.Unlock()
	if run != nil {
		if _, idx := run.status(); idx != nil {
			return idx.revision
		}
	}
	return ""
}

func (s *relay) arrivalMark() arrivalMark {
	s.gmail.mu.Lock()
	run := s.gmail.run
	s.gmail.mu.Unlock()
	if run == nil {
		return arrivalMark{}
	}
	p, idx := run.status()
	if idx == nil || p.State == "Sign in again" || p.State == "Retrying" {
		return arrivalMark{}
	}
	mark := arrivalMark{account: accountID(run.auth.Email), validity: idx.Validity}
	if len(idx.Rows) > 0 {
		mark.newest = uint32(idx.Rows[0].UID)
	}
	return mark
}

func alertID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Caller holds a.mu. Only random, device-specific cursors leave the relay.
// Reset the baseline on UIDVALIDITY changes. Removing mail never advances it.
func (a *ownerSessions) alertRoute(w http.ResponseWriter, path string, session *ownerSession, mark arrivalMark) {
	enabling := path == "/reader/v1/alerts" && session.alerts == nil
	if !enabling && (path != "/reader/v1/arrival" || session.alerts == nil) {
		w.WriteHeader(403)
		return
	}
	if mark.validity == 0 {
		w.WriteHeader(503)
		return
	}
	now := time.Now()
	state := session.alerts
	if enabling {
		count := 0
		for _, e := range a.active {
			if e.alerts != nil {
				count++
			}
		}
		if count >= 4 || len(a.active) >= maxSessions {
			w.WriteHeader(429)
			return
		}
		token := alertID() + alertID()
		digest := readerDigest(token)
		ctx, cancel := context.WithCancel(context.Background())
		until := now.Add(90 * 24 * time.Hour)
		state = &alertState{}
		grant := &ownerSession{readerOnly: true, alerts: state, label: alertLabel, started: now, id: alertID(), until: until, hardStop: until, ctx: ctx, cancel: cancel}
		a.active[digest] = grant
		a.schedule(digest, grant)
		w.Header().Set("X-Reader-Token", token)
	}
	if state.account != mark.account || state.validity != mark.validity {
		state.arrivalMark = mark
		state.epoch = alertID()
		state.cursor = alertID()
	} else if mark.newest > state.newest {
		state.newest = mark.newest
		state.cursor = alertID()
	}
	state.checked = now
	w.Header().Set("X-Reader-Arrival", state.epoch+state.cursor)
	w.WriteHeader(204)
}
