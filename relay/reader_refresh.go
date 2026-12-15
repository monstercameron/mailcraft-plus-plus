// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"net/http"
	"time"
)

const readerVersionSQL = `SELECT coalesce((SELECT rev FROM documents WHERE name='mailbox'),'"empty"')||'/'||coalesce((SELECT rev FROM documents WHERE name='preferences'),'"empty"')||'/'||coalesce((SELECT rev FROM documents WHERE name='learned-filing'),'"empty"')`

func readerSnapshot(rev, key, indexRev string) string {
	return fingerprint([]byte("reader-v1-importance/" + rev + "/" + key + "/" + indexRev))
}

// The foreground watcher must see filing and flag edits even when no new UID
// arrived. Only read revision tags here, never the mailbox document.
func (s *storage) readerRevision(ctx context.Context) string {
	s.inbox.mu.Lock()
	indexRev, key := s.inbox.revision, s.inbox.account
	s.inbox.mu.Unlock()
	if indexRev == "" {
		return ""
	}
	var rev string
	if s.db.QueryRowContext(ctx, readerVersionSQL).Scan(&rev) != nil {
		return ""
	}
	return readerSnapshot(rev, key, indexRev)
}

// Only an authenticated foreground gesture requests an earlier scan. Concurrent
// readers share the worker ticket. A slow IMAP scan continues after HTTP returns.
func (s *relay) readerRefresh(out http.ResponseWriter, r *http.Request) {
	g := &s.gmail
	g.mu.Lock()
	w := g.run
	if w == nil || w.ctx == nil || w.ctx.Err() != nil || w.refresh == nil {
		g.mu.Unlock()
		out.Header().Set("X-Reader-Refresh", "paused")
		out.WriteHeader(204)
		return
	}
	w.mu.Lock()
	ticket := w.next
	if ticket == nil && time.Since(w.readerScanAt) < 15*time.Second {
		state := "complete"
		if w.snapshot == nil || w.report.State == "Retrying" || w.report.State == "Sign in again" {
			state = "paused"
		}
		w.mu.Unlock()
		g.mu.Unlock()
		out.Header().Set("X-Reader-Refresh", state)
		out.WriteHeader(204)
		return
	}
	if ticket == nil {
		ticket = &scanTicket{done: make(chan struct{})}
		w.next = ticket
		select {
		case w.refresh <- struct{}{}:
		default:
		}
		s.log().syncRefresh()
	}
	w.readerScanAt = time.Now()
	w.mu.Unlock()
	g.mu.Unlock()
	state := "pending"
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-r.Context().Done():
		return
	case <-w.ctx.Done():
		state = "paused"
	case <-ticket.done:
		state = "complete"
		if ticket.value == nil {
			state = "paused"
		}
	case <-timer.C:
	}
	out.Header().Set("X-Reader-Refresh", state)
	out.WriteHeader(204)
}
