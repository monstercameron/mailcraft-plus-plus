// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"encoding/json"
	"github.com/coder/websocket"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPushAuthenticationAndReconnect(t *testing.T) {
	s, server := fixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	dial := func(origin, key string) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/tunnel/events", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {origin}, "Cookie": {"inbox_session=" + key}}})
	}
	for _, pair := range [][2]string{{server.URL, "wrong"}, {"https://other.invalid", s.session}} {
		if _, resp, err := dial(pair[0], pair[1]); err == nil || resp == nil || resp.StatusCode != 403 {
			t.Fatal("unauthorized event connection")
		}
	}
	read := func(ws *websocket.Conn) progress {
		kind, b, err := ws.Read(ctx)
		if err != nil || kind != websocket.MessageText || strings.Contains(string(b), "private") {
			t.Fatal("invalid event", err)
		}
		var p progress
		if err = json.Unmarshal(b, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ws, _, err := dial(server.URL, s.session)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if p := read(ws); p.State != "Paused" {
		t.Fatal("initial state missing", p)
	}
	w := &worker{events: &s.gmail.events, auth: login{"private@example.org", "private"}}
	s.gmail.mu.Lock()
	s.gmail.run = w
	s.gmail.mu.Unlock()
	defer func() { s.gmail.mu.Lock(); s.gmail.run = nil; s.gmail.mu.Unlock() }()
	w.update(func(p *progress) { p.State = "Syncing"; p.Total = 100; p.Revision = "a" })
	if p := read(ws); p.Revision != "a" || p.Total != 100 {
		t.Fatal(p)
	}
	w.update(func(p *progress) { p.Stored++; p.Revision = "b" })
	if p := read(ws); p.Revision != "b" || p.Stored != 1 {
		t.Fatal(p)
	}
	ws.CloseNow()
	w.update(func(p *progress) { p.Revision = "c" })
	re, _, err := dial(server.URL, s.session)
	if err != nil {
		t.Fatal(err)
	}
	defer re.CloseNow()
	if p := read(re); p.Revision != "c" {
		t.Fatal(p)
	}
	if len(s.slots) != 0 || len(s.jevSlots) != 0 {
		t.Fatal("listener occupied data slots")
	}
}
func TestBoundedCacheEvents(t *testing.T) {
	var bus cacheEvents
	ch, done := bus.subscribe()
	for i := 0; i < 10000; i++ {
		bus.signal()
	}
	if len(ch) != 1 {
		t.Fatal("unbounded notification queue")
	}
	done()
	<-ch
	bus.signal()
	if len(ch) != 0 {
		t.Fatal("closed subscription still notified")
	}
}

func TestAutomaticReviewLockedToLuna(t *testing.T) {
	s := mockMailRelay(t)
	in := strings.Replace(synthetic, "\"stream\":true", "\"purpose\":\"junk-review\",\"stream\":false", 1)
	payload, code := s.mailModelRequest([]byte(in))
	var send map[string]any
	if code != 0 || json.Unmarshal(payload, &send) != nil || send["model"] != "gpt-6-luna" || send["max_output_tokens"] != float64(32) || send["store"] != false || send["tools"] != nil {
		t.Fatal("unexpected review payload", code)
	}
	s.llmModel = "another-model"
	if _, code = s.mailModelRequest([]byte(in)); code != 422 {
		t.Fatal("model substitution allowed")
	}
	s.responsesAPI = false
	s.llmModel = defaultMailModel
	if _, code = s.mailModelRequest([]byte(in)); code != 422 {
		t.Fatal("automatic review routed to custom endpoint")
	}
}

func TestQuietInboxHeartbeat(t *testing.T) {
	var g gmailSync
	g.run = &worker{auth: login{Email: "hidden@example.org"}, report: progress{State: "Up to date", Revision: "same", Total: 3}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.streamEvents(w, r, 25*time.Millisecond)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	for range 2 {
		kind, b, err := ws.Read(ctx)
		var p progress
		if err != nil || kind != websocket.MessageText || json.Unmarshal(b, &p) != nil || p.Revision != "same" || p.Total != 3 || strings.Contains(string(b), "hidden") {
			t.Fatal("missing or invalid quiet-inbox status", err)
		}
	}
}
