// SPDX-License-Identifier: MIT
package main

import (
	"testing"
	"time"
)

func TestReaderAlerts(t *testing.T) {
	s, credentials := ownerFixture(t)
	reader := readerCall(t, s, "login", "", credentials, 204).Header().Get("X-Reader-Token")
	readerCall(t, s, "alerts", reader, "{}", 503)
	run := &worker{auth: login{Email: "demo@example.org"}, snapshot: &index{Validity: 7, Rows: []entry{{UID: 45}}}}
	s.gmail.run = run
	readerCall(t, s, "arrival", reader, "{}", 403)
	w := readerCall(t, s, "alerts", reader, "{}", 204)
	token := w.Header().Get("X-Reader-Token")
	initial := w.Header().Get("X-Reader-Arrival")
	if len(token) != 64 || len(initial) != 64 || reader == token || w.Body.Len() != 0 {
		t.Fatal("bad enrollment")
	}
	readerCall(t, s, "logout", reader, "{}", 204)
	for _, route := range []string{"page", "alerts", "status"} {
		readerCall(t, s, route, token, "{}", 403)
	}
	ownerRequest(t, s, "/store/mailbox", s.cookie(token), "", "", "", 403)
	check := func() string {
		w := readerCall(t, s, "arrival", token, "{}", 204)
		if w.Body.Len() != 0 || w.Header().Get("X-Reader-Token") != "" {
			t.Fatal("unexpected alert data")
		}
		return w.Header().Get("X-Reader-Arrival")
	}
	run.snapshot.Rows[0].UID = 40
	if check() != initial {
		t.Fatal("deletion triggered notification")
	}
	run.snapshot.Rows[0].UID = 46
	changed := check()
	if changed == initial || changed[:32] != initial[:32] || check() != changed {
		t.Fatal("unstable change")
	}
	run.snapshot.Validity++
	if check()[:32] == initial[:32] {
		t.Fatal("missing mailbox reset")
	}
	s.owners.mu.Lock()
	s.owners.active[readerDigest(token)].until = time.Now().Add(-time.Minute)
	s.owners.mu.Unlock()
	readerCall(t, s, "arrival", token, "{}", 401)
}
