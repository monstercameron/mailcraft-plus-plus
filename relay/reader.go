// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

const readerLogin = "/reader/v1/login"

// Domain separation keeps a captured reader token unusable as a browser cookie.
// Entries share the owner's existing limit, expiry, revocation and second factor.
func readerDigest(value string) [32]byte { return sha256.Sum256([]byte("reader\x00" + value)) }

type readerQuery struct {
	View, Folder, Query, ID, Snapshot string
	Offset                            int
	UnreadOnly                        bool
}

func (q readerQuery) valid() bool {
	if q.Offset < 0 || q.Offset > 100000 || len(q.Query) > 512 || len(q.Folder) > 512 || len(q.Snapshot) > 64 ||
		(q.Offset != 0 && len(q.Snapshot) != 64) || (q.View != "search" && q.Query != "") ||
		(q.View != "folder" && (q.Folder != "" || q.UnreadOnly)) || (q.View != "detail" && q.ID != "") {
		return false
	}
	switch q.View {
	case "inbox", "unread", "important", "codes", "folders", "all":
		return true
	case "folder":
		return q.Folder != ""
	case "detail":
		return len(q.ID) == 64 && q.Offset == 0 && len(q.Snapshot) == 64
	case "search":
		return true
	}
	return false
}
func (s *relay) reader(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if s.verifier == nil || !strings.HasPrefix(s.origin, "https://") || r.Method != "POST" || r.URL.RawQuery != "" || r.URL.RawPath != "" ||
		r.Header.Get("X-Personal-Mail") != "1" || r.Header.Get("Origin") != s.origin || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Cookie") != "" {
		w.WriteHeader(403)
		return
	}
	if path == readerLogin {
		if r.Header.Get("Authorization") != "" {
			w.WriteHeader(400)
			return
		}
		if keys := r.Header.Values("X-Reader-Key"); len(keys) > 1 || (len(keys) == 1 && parseReaderKey(keys[0]) == nil) {
			w.WriteHeader(400)
			return
		}
		s.login(w, r, [32]byte{})
		return
	}
	if path == "/reader/v1/challenge" || path == "/reader/v1/resume" {
		s.resumeReader(w, r)
		return
	}
	value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(value) != 64 || len(r.Header.Values("Authorization")) != 1 {
		w.WriteHeader(401)
		return
	}
	digest := readerDigest(value)
	var mark arrivalMark
	if path == "/reader/v1/alerts" || path == "/reader/v1/arrival" {
		mark = s.arrivalMark()
	}
	a := &s.owners
	a.mu.Lock()
	entry := a.active[digest]
	if entry == nil || !entry.readerOnly || !time.Now().Before(entry.until) {
		a.mu.Unlock()
		w.WriteHeader(401)
		return
	}
	if entry.device != nil && !time.Now().Before(entry.device.accessUntil) {
		a.mu.Unlock()
		w.WriteHeader(401)
		return
	}
	if path == "/reader/v1/logout" {
		saved := a.revoke(digest)
		a.mu.Unlock()
		if !saved {
			w.WriteHeader(503)
			return
		}
		s.recordSecurity("logout", r)
		w.WriteHeader(204)
		return
	}
	// A notification grant can check a cursor or revoke itself, never read mail
	// or create another grant. Keep this check ahead of all general routes.
	if entry.alerts != nil || path == "/reader/v1/alerts" || path == "/reader/v1/arrival" {
		defer a.mu.Unlock()
		a.alertRoute(w, path, entry, mark)
		return
	}
	if path == "/reader/v1/pause" && entry.device != nil {
		entry.device.accessUntil = time.Time{}
		a.mu.Unlock()
		w.WriteHeader(204)
		return
	}
	a.mu.Unlock()
	if path == "/reader/v1/filing" || path == "/reader/v1/action" {
		if entry.device == nil {
			w.WriteHeader(403)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(entry.ctx, cancel)
		defer stop()
		if path == "/reader/v1/action" {
			s.readerAction(w, r.WithContext(ctx), entry.device)
			return
		}
		s.filing(w, r.WithContext(ctx), entry.device)
		return
	}
	if path == "/reader/v1/refresh" {
		s.readerRefresh(w, r)
		return
	}
	if path == "/reader/v1/status" {
		if s.store != nil {
			if revision := s.store.readerRevision(r.Context()); revision != "" {
				w.Header().Set("X-Reader-Snapshot", revision)
			}
		}
		if revision := s.inboxRevision(); revision != "" {
			w.Header().Set("X-Reader-Inbox", revision)
		}
		w.WriteHeader(204)
		return
	}
	if path != "/reader/v1/page" {
		w.WriteHeader(404)
		return
	}
	var q readerQuery
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	d.DisallowUnknownFields()
	if d.Decode(&q) != nil || d.Decode(new(any)) != io.EOF || !q.valid() {
		w.WriteHeader(400)
		return
	}
	if s.store == nil || !s.sealedReady() {
		w.WriteHeader(503)
		return
	}
	select {
	case s.documentSlots <- struct{}{}:
		defer func() { <-s.documentSlots }()
	default:
		w.WriteHeader(429)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	stop := context.AfterFunc(entry.ctx, cancel)
	defer stop()
	page, status := s.store.readerPage(ctx, q, s.importanceReader)
	if status != 200 {
		w.WriteHeader(status)
		return
	}
	body, err := json.Marshal(page)
	if err != nil || len(body) > 13<<20 || ctx.Err() != nil {
		w.WriteHeader(503)
		return
	}
	a.mu.Lock()
	live := a.active[digest] == entry && time.Now().Before(entry.until) && (entry.device == nil || time.Now().Before(entry.device.accessUntil))
	a.mu.Unlock()
	if !live {
		w.WriteHeader(401)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}
