// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// One signal per subscriber, coalesced. Read the latest state after waking.
// No subjects, headers, provider tokens or message bodies enter this stream.
type cacheEvents struct {
	mu        sync.Mutex
	listeners map[chan struct{}]struct{}
}

func (e *cacheEvents) subscribe() (chan struct{}, func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.listeners) >= 8 {
		return nil, nil
	}
	if e.listeners == nil {
		e.listeners = make(map[chan struct{}]struct{})
	}
	ch := make(chan struct{}, 1)
	e.listeners[ch] = struct{}{}
	ch <- struct{}{}
	return ch, func() { e.mu.Lock(); delete(e.listeners, ch); e.mu.Unlock() }
}
func (e *cacheEvents) signal() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for ch := range e.listeners {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (g *gmailSync) progress() progress {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.run == nil {
		return progress{State: "Paused"}
	}
	p, _ := g.run.status()
	return p
}
func (g *gmailSync) serveEvents(out http.ResponseWriter, r *http.Request) {
	changes, unsubscribe := g.events.subscribe()
	if changes == nil {
		out.WriteHeader(http.StatusTooManyRequests)
		return
	}
	defer unsubscribe()
	ws, err := websocket.Accept(out, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx := ws.CloseRead(r.Context())
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changes:
			raw, err := json.Marshal(g.progress())
			if err != nil {
				return
			}
			write, cancel := context.WithTimeout(ctx, 5*time.Second)
			err = ws.Write(write, websocket.MessageText, raw)
			cancel()
			if err != nil {
				return
			}
		case <-ping.C:
			probe, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := ws.Ping(probe)
			cancel()
			if err != nil {
				return
			}
		}
	}
}
