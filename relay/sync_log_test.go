// SPDX-License-Identifier: MIT
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/emersion/go-imap/v2"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func attachTestLogger(s *relay) (*lockedBuffer, *lockedBuffer, *syncLogger) {
	out := &lockedBuffer{}
	errOut := &lockedBuffer{}
	l := newSyncLogger(out, errOut)
	s.syncLog = l
	return out, errOut, l
}

func assertNoSensitiveData(t *testing.T, combined string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(combined, secret) {
			t.Fatalf("log leaked sensitive value %q:\n%s", secret, combined)
		}
	}
}

func TestSyncLogStartupAndStreams(t *testing.T) {
	out := &lockedBuffer{}
	errOut := &lockedBuffer{}
	l := newSyncLogger(out, errOut)

	l.startup(true, false, true)

	gotOut := out.String()
	gotErr := errOut.String()
	if gotErr != "" {
		t.Fatalf("unexpected stderr on startup: %s", gotErr)
	}
	for _, want := range []string{
		"level=INFO",
		`msg="relay started"`,
		"component=relay",
		"event=startup",
		"state=paused",
		"llm=true",
		"jev=false",
		"receive_only=true",
	} {
		if !strings.Contains(gotOut, want) {
			t.Fatalf("startup log missing %q:\n%s", want, gotOut)
		}
	}
}

func TestSyncLogIMAPTunnel(t *testing.T) {
	s, ts := fixture(t)
	out, errOut, _ := attachTestLogger(s)

	// 1. Successful IMAP tunnel open
	s.mailDial = func(_ context.Context, _ string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() { defer b.Close(); _, _ = io.Copy(io.Discard, b) }()
		return a, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/tunnel/imap", &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {ts.URL}, "Cookie": {"inbox_session=" + s.session}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ws.CloseNow()

	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(out.String(), "event=tunnel_open") {
		if time.Now().After(deadline) {
			t.Fatalf("missing tunnel_open log:\n%s", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(out.String(), "component=tunnel") || !strings.Contains(out.String(), "tunnel=imap") {
		t.Fatalf("unexpected tunnel_open log:\n%s", out.String())
	}
	if errOut.String() != "" {
		t.Fatalf("unexpected stderr on tunnel open:\n%s", errOut.String())
	}

	// 2. Failing IMAP tunnel dial with sensitive raw error string
	secretErr := &net.OpError{
		Op:  "dial",
		Net: "tcp",
		Err: fmt.Errorf("%w: user alice.secret@example.org token=sk-secret-999 /var/lib/mail/inbox.sqlite", context.DeadlineExceeded),
	}
	s.mailDial = func(_ context.Context, _ string) (net.Conn, error) {
		return nil, secretErr
	}
	wsFail, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/tunnel/imap", &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {ts.URL}, "Cookie": {"inbox_session=" + s.session}},
	})
	if err == nil {
		// Server accepts WS then closes after mailDial fails.
		_, _, _ = wsFail.Read(ctx)
		wsFail.CloseNow()
	}

	deadline = time.Now().Add(2 * time.Second)
	for !strings.Contains(errOut.String(), "event=tunnel_connect_failed") {
		if time.Now().After(deadline) {
			t.Fatalf("missing tunnel_connect_failed log:\n%s", errOut.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	gotErr := errOut.String()
	for _, want := range []string{"level=WARN", "component=tunnel", "event=tunnel_connect_failed", "tunnel=imap", "category=timeout"} {
		if !strings.Contains(gotErr, want) {
			t.Fatalf("tunnel failure log missing %q:\n%s", want, gotErr)
		}
	}
	assertNoSensitiveData(t, out.String()+gotErr, "alice.secret@example.org", "sk-secret-999", "/var/lib/mail/inbox.sqlite", "imap.gmail.com")
}

func TestSyncLogGmailStartInvalidAndTimeout(t *testing.T) {
	s, _ := fixture(t)
	out, errOut, _ := attachTestLogger(s)

	// Invalid JSON / missing email
	mailCall(t, s, "start", `{"Email":"","Password":"secretapppass123"}`, 400)
	// Invalid app password length
	mailCall(t, s, "start", `{"Email":"alice.secret@example.org","Password":"short-secret"}`, 400)

	gotErr := errOut.String()
	if strings.Count(gotErr, "event=gmail_start_rejected") != 2 {
		t.Fatalf("expected 2 gmail_start_rejected logs, got:\n%s", gotErr)
	}
	if !strings.Contains(gotErr, "component=gmail") || !strings.Contains(gotErr, "reason=invalid_input") {
		t.Fatalf("unexpected gmail_start_rejected log:\n%s", gotErr)
	}
	assertNoSensitiveData(t, out.String()+gotErr, "alice.secret@example.org", "secretapppass123", "short-secret")

	// Timeout waiting for initial scan
	errOut.Reset()
	out.Reset()
	s.gmail.startTimeout = 40 * time.Millisecond
	s.mailDial = func(ctx context.Context, _ string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			<-ctx.Done()
		}()
		return a, nil
	}
	mailCall(t, s, "start", `{"Email":"alice.secret@example.org","Password":"secretapppass123"}`, 503)
	s.gmail.stop()

	gotErr = errOut.String()
	for _, want := range []string{"level=WARN", "component=gmail", "event=gmail_start_timeout", "reason=timeout"} {
		if !strings.Contains(gotErr, want) {
			t.Fatalf("timeout log missing %q:\n%s", want, gotErr)
		}
	}
	gotOut := out.String()
	if !strings.Contains(gotOut, "event=background_start") || !strings.Contains(gotOut, "event=background_stop") {
		t.Fatalf("expected background start/stop logs:\n%s", gotOut)
	}
	assertNoSensitiveData(t, gotOut+gotErr, "alice.secret@example.org", "secretapppass123", accountID("alice.secret@example.org"))
}

func TestSyncLogFullLifecycleAndRedaction(t *testing.T) {
	s, _ := fixture(t)
	out, errOut, _ := attachTestLogger(s)

	const (
		secretEmail = "alice.secret@example.org"
		secretPass  = "secretapppass123"
		secretSubj  = "Confidential Payroll 2026"
		secretMsgID = "<secret-msg-98765@example.org>"
	)
	smallHeader := "From: Payroll <payroll@example.org>\r\nTo: Alice <" + secretEmail + ">\r\nSubject: " + secretSubj + "\r\nDate: Mon, 14 Dec 2026 12:00:00 +0000\r\nMessage-ID: " + secretMsgID + "\r\n\r\n"
	smallBody := smallHeader + "Confidential body content.\r\n"
	largeHeader := "From: Archive <archive@example.org>\r\nTo: Alice <" + secretEmail + ">\r\nSubject: Huge Attachment\r\nDate: Mon, 14 Dec 2026 11:00:00 +0000\r\nMessage-ID: <huge-98766@example.org>\r\n\r\n"
	largeSize := int64(bodyLimit + 1024)

	var aud audit
	s.mailDial = func(_ context.Context, _ string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			b.SetDeadline(time.Now().Add(10 * time.Second))
			in := bufio.NewScanner(b)
			w := bufio.NewWriter(b)
			fmt.Fprint(b, "* OK Fake IMAP ready\r\n")
			for in.Scan() {
				line := in.Text()
				f := strings.Fields(line)
				if len(f) < 2 {
					return
				}
				switch f[1] {
				case "LOGIN":
				case "CAPABILITY":
					fmt.Fprint(w, "* CAPABILITY IMAP4rev1\r\n")
				case "EXAMINE":
					fmt.Fprint(w, "* 2 EXISTS\r\n* OK [UIDVALIDITY 54321] epoch\r\n")
				case "FETCH":
					fmt.Fprintf(w, "* 1 FETCH (UID 98765 FLAGS () RFC822.SIZE %d)\r\n", len(smallBody))
					fmt.Fprintf(w, "* 2 FETCH (UID 98766 FLAGS (\\Seen) RFC822.SIZE %d)\r\n", largeSize)
				case "UID":
					if strings.Contains(line, "BODY.PEEK[HEADER.FIELDS") {
						fmt.Fprintf(w, "* 1 FETCH (UID 98765 BODY[HEADER.FIELDS (FROM TO)] {%d}\r\n%s)\r\n", len(smallHeader), smallHeader)
						fmt.Fprintf(w, "* 2 FETCH (UID 98766 BODY[HEADER.FIELDS (FROM TO)] {%d}\r\n%s)\r\n", len(largeHeader), largeHeader)
					} else if strings.Contains(line, "BODY.PEEK[]") {
						fmt.Fprintf(w, "* 1 FETCH (UID 98765 BODY[] {%d}\r\n%s)\r\n", len(smallBody), smallBody)
					} else {
						return
					}
				default:
					return
				}
				fmt.Fprintf(w, "%s OK done\r\n", f[0])
				if w.Flush() != nil {
					return
				}
			}
		}()
		return auditConn{a, &aud}, nil
	}

	body := fmt.Sprintf(`{"Email":%q,"Password":%q}`, secretEmail, secretPass)
	mailCall(t, s, "start", body, 200)

	deadline := time.Now().Add(4 * time.Second)
	var st progress
	for {
		raw := mailCall(t, s, "status", "", 200)
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatal(err)
		}
		if st.State == "Up to date" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker did not reach Up to date, last state: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
	mailCall(t, s, "stop", "", 204)

	if aud.writes.Load() != 0 {
		t.Fatalf("unexpected Gmail write commands: %d", aud.writes.Load())
	}
	if errOut.String() != "" {
		t.Fatalf("unexpected stderr during clean sync:\n%s", errOut.String())
	}

	gotOut := out.String()
	expectedSubstrings := []string{
		"event=background_start state=connecting",
		"event=sync_connecting state=connecting",
		"event=sync_indexing state=indexing total=2 headers=0 stored=0 large=0",
		"event=sync_scan_complete state=syncing total=2 headers=2 stored=0 large=1 pending=1",
		"event=sync_downloading state=downloading total=2 headers=2 stored=1 large=1",
		"event=sync_up_to_date state=up_to_date total=2 headers=2 stored=1 large=1 next_check=",
		"event=background_stop state=paused reason=stopped",
	}
	pos := 0
	for _, want := range expectedSubstrings {
		idx := strings.Index(gotOut[pos:], want)
		if idx < 0 {
			t.Fatalf("missing or out-of-order log segment %q in:\n%s", want, gotOut)
		}
		pos += idx + len(want)
	}

	assertNoSensitiveData(t, gotOut,
		secretEmail,
		secretPass,
		secretSubj,
		secretMsgID,
		"Confidential body",
		"Huge Attachment",
		accountID(secretEmail),
		st.Revision,
		"54321",
		"98765",
		"98766",
		"test.sqlite",
	)
}

func TestSyncLogFailureCategoryAndBackoff(t *testing.T) {
	// 1. Transient failure with exponential backoff
	s, _ := fixture(t)
	out, errOut, _ := attachTestLogger(s)
	s.gmail.retryInitial = 25 * time.Millisecond
	s.gmail.retryMax = 80 * time.Millisecond

	var attempts atomic.Int32
	s.mailDial = func(_ context.Context, _ string) (net.Conn, error) {
		attempts.Add(1)
		return nil, &imap.Error{
			Type: imap.StatusResponseTypeNo,
			Text: "raw provider detail alice.secret@example.org Bearer secret-tok-42 /etc/secret",
		}
	}

	w, _ := s.startGmail(login{"alice.secret@example.org", "secretapppass123"})
	deadline := time.Now().Add(4 * time.Second)
	for attempts.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("expected 3 retry attempts, got %d", attempts.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Wait until 3rd failure is logged
	for strings.Count(errOut.String(), "event=sync_failed") < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("expected 3 sync_failed logs:\n%s", errOut.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.gmail.stop()
	<-w.finished

	gotErr := errOut.String()
	for _, want := range []string{
		"level=WARN",
		"event=sync_failed state=retrying category=imap_protocol backoff=25ms",
		"event=sync_failed state=retrying category=imap_protocol backoff=50ms",
		"event=sync_failed state=retrying category=imap_protocol backoff=80ms",
	} {
		if !strings.Contains(gotErr, want) {
			t.Fatalf("missing backoff log %q:\n%s", want, gotErr)
		}
	}
	assertNoSensitiveData(t, out.String()+gotErr, "alice.secret@example.org", "secretapppass123", "secret-tok-42", "/etc/secret", "raw provider detail")

	// 2. Auth refused (IMAP NO on LOGIN) -> ERROR + background_stop(auth_refused)
	s2, _ := fixture(t)
	out2, errOut2, _ := attachTestLogger(s2)
	s2.mailDial = func(_ context.Context, _ string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			b.SetDeadline(time.Now().Add(5 * time.Second))
			fmt.Fprint(b, "* OK Fake IMAP ready\r\n")
			in := bufio.NewScanner(b)
			for in.Scan() {
				f := strings.Fields(in.Text())
				if len(f) < 2 {
					return
				}
				if f[1] == "LOGIN" {
					fmt.Fprintf(b, "%s NO [AUTHENTICATIONFAILED] Invalid credentials for alice.secret@example.org token=abc123\r\n", f[0])
					continue
				}
				fmt.Fprintf(b, "%s OK done\r\n", f[0])
			}
		}()
		return a, nil
	}

	w2, _ := s2.startGmail(login{"alice.secret@example.org", "secretapppass123"})
	select {
	case <-w2.finished:
	case <-time.After(4 * time.Second):
		t.Fatal("worker did not stop after auth refusal")
	}
	gotErr2 := errOut2.String()
	gotOut2 := out2.String()
	if !strings.Contains(gotErr2, "level=ERROR") || !strings.Contains(gotErr2, "event=sync_failed state=sign_in_again category=auth_refused backoff=0s") {
		t.Fatalf("unexpected auth_refused stderr:\n%s", gotErr2)
	}
	if !strings.Contains(gotOut2, "event=background_stop state=paused reason=auth_refused") {
		t.Fatalf("unexpected auth_refused stdout:\n%s", gotOut2)
	}
	assertNoSensitiveData(t, gotOut2+gotErr2, "alice.secret@example.org", "secretapppass123", "AUTHENTICATIONFAILED", "Invalid credentials", "token=abc123")
}

func TestClassifyErrorCategories(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, "unknown"},
		{"login", errLogin, "auth_refused"},
		{"sealed", errSealed, "storage_auth"},
		{"storage", fmt.Errorf("%w: /data/secret.sqlite locked", errStorage), "storage_error"},
		{"canceled", context.Canceled, "canceled"},
		{"deadline", context.DeadlineExceeded, "timeout"},
		{"inbox", errInbox, "imap_protocol"},
		{"imap_err", &imap.Error{Type: imap.StatusResponseTypeBad, Text: "secret@example.org"}, "imap_protocol"},
		{"tls", tls.AlertError(42), "tls_error"},
		{"dns", &net.DNSError{Err: "no such host", Name: "secret.internal"}, "dns_error"},
		{"eof", io.EOF, "connection_closed"},
		{"net_closed", net.ErrClosed, "connection_closed"},
		{"net_op", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("reset")}, "network_error"},
		{"unknown", errors.New("raw secret alice@example.org /etc/passwd"), "unknown"},
	}
	for _, tc := range cases {
		if got := classifyError(tc.err); got != tc.want {
			t.Errorf("%s: classifyError = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestSyncLogHandlerRedaction(t *testing.T) {
	out := &lockedBuffer{}
	errOut := &lockedBuffer{}
	l := newSyncLogger(out, errOut)

	l.logger.Info("leaked alice.secret@example.org password secretapppass123",
		slog.String("email", "alice.secret@example.org"),
		slog.String("password", "secretapppass123"),
		slog.String("token", "Bearer sk-live-9876543210"),
		slog.String("path", "/var/lib/mailcraft/data/inbox.sqlite"),
		slog.String("header", "Subject: Private Medical Record"),
		slog.String("uid", "998877"),
		slog.String("id", "deadbeefdeadbeefdeadbeefdeadbeef"),
		slog.String("reason", "alice.secret@example.org"),
		slog.String("category", "/etc/passwd"),
		slog.String("state", "secretapppass123"),
		slog.String("tunnel", "imap.gmail.com:993"),
		slog.String("alice@example.org", "badkeyval"),
		slog.Any("error", errors.New("raw provider error Bearer tok-1")),
		slog.Group("mail", slog.String("subject", "Grouped Secret")),
	)

	got := out.String()
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] markers in:\n%s", got)
	}
	assertNoSensitiveData(t, got,
		"alice.secret@example.org",
		"alice@example.org",
		"secretapppass123",
		"sk-live-9876543210",
		"/var/lib/mailcraft",
		"inbox.sqlite",
		"Private Medical Record",
		"998877",
		"deadbeef",
		"/etc/passwd",
		"imap.gmail.com",
		"badkeyval",
		"raw provider error",
		"tok-1",
		"Grouped Secret",
	)
}

func TestSyncLogProgressThrottleAndTransitions(t *testing.T) {
	out := &lockedBuffer{}
	errOut := &lockedBuffer{}
	l := newSyncLogger(out, errOut)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	l.progressInterval = 30 * time.Second

	l.syncConnecting()
	l.syncIndexing(progress{Total: 1000, Headers: 0}) // t=0s: transition -> logged

	now = now.Add(10 * time.Second)
	l.syncIndexing(progress{Total: 1000, Headers: 200}) // t=10s: throttled

	now = now.Add(19 * time.Second)
	l.syncIndexing(progress{Total: 1000, Headers: 400}) // t=29s: throttled

	now = now.Add(1 * time.Second)
	l.syncIndexing(progress{Total: 1000, Headers: 600}) // t=30s: allowed

	now = now.Add(15 * time.Second)
	l.syncIndexing(progress{Total: 1000, Headers: 800}) // t=45s: throttled

	now = now.Add(1 * time.Second)
	l.syncScanComplete(progress{Total: 1000, Headers: 1000, Stored: 0, Large: 2}, 998) // t=46s: transition -> logged

	now = now.Add(1 * time.Second)
	l.syncDownloading(progress{Total: 1000, Headers: 1000, Stored: 1, Large: 2}) // t=47s: transition -> logged

	now = now.Add(10 * time.Second)
	l.syncDownloading(progress{Total: 1000, Headers: 1000, Stored: 2, Large: 2}) // t=57s: throttled

	now = now.Add(20 * time.Second)
	l.syncDownloading(progress{Total: 1000, Headers: 1000, Stored: 3, Large: 2}) // t=77s: allowed (30s since t=47s)

	now = now.Add(3 * time.Second)
	l.syncUpToDate(progress{Total: 1000, Headers: 1000, Stored: 998, Large: 2}, 4*time.Minute) // t=80s: transition -> logged

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 7 {
		t.Fatalf("expected 7 log lines after throttling, got %d:\n%s", len(lines), out.String())
	}
	wantPerLine := []string{
		"event=sync_connecting",
		"event=sync_indexing state=indexing total=1000 headers=0",
		"event=sync_indexing state=indexing total=1000 headers=600",
		"event=sync_scan_complete state=syncing total=1000 headers=1000 stored=0 large=2 pending=998",
		"event=sync_downloading state=downloading total=1000 headers=1000 stored=1 large=2",
		"event=sync_downloading state=downloading total=1000 headers=1000 stored=3 large=2",
		"event=sync_up_to_date state=up_to_date total=1000 headers=1000 stored=998 large=2 next_check=4m0s",
	}
	for i, want := range wantPerLine {
		if !strings.Contains(lines[i], want) {
			t.Fatalf("line %d = %q, want substring %q", i, lines[i], want)
		}
	}
}

func TestCycleSetsConnectingPreservingRevision(t *testing.T) {
	s, ts := fixture(t)
	out, _, _ := attachTestLogger(s)

	var dialCount atomic.Int32
	secondEntered := make(chan struct{})
	secondRelease := make(chan struct{})

	s.mailDial = func(ctx context.Context, _ string) (net.Conn, error) {
		n := dialCount.Add(1)
		if n == 2 {
			close(secondEntered)
			select {
			case <-secondRelease:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		a, b := net.Pipe()
		go fake(b, true)
		return a, nil
	}

	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/tunnel/events", &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {ts.URL}, "Cookie": {"inbox_session=" + s.session}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()

	const auth = `{"Email":"poll@example.org","Password":"abcdefghijklmnop"}`
	mailCall(t, s, "start", auth, 200)

	// Wait for cycle 1 to reach Up to date and record its revision.
	deadline := time.Now().Add(4 * time.Second)
	var first progress
	for {
		raw := mailCall(t, s, "status", "", 200)
		if err := json.Unmarshal(raw, &first); err != nil {
			t.Fatal(err)
		}
		if first.State == "Up to date" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cycle 1 did not reach Up to date: %+v", first)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if first.Revision == "" {
		t.Fatalf("expected non-empty revision after cycle 1: %+v", first)
	}

	// Trigger cycle 2 via foreground refresh (same credentials).
	refreshDone := make(chan struct{})
	go func() {
		defer close(refreshDone)
		mailCall(t, s, "start", auth, 200)
	}()

	select {
	case <-secondEntered:
	case <-time.After(4 * time.Second):
		t.Fatal("cycle 2 did not start connecting")
	}

	// While cycle 2 is in mailDial, progress MUST be Connecting with last known Revision preserved.
	var during progress
	if err := json.Unmarshal(mailCall(t, s, "status", "", 200), &during); err != nil {
		t.Fatal(err)
	}
	if during.State != "Connecting" {
		t.Fatalf("cycle 2 state = %q, want Connecting", during.State)
	}
	if during.Revision != first.Revision {
		t.Fatalf("cycle 2 revision = %q, want preserved %q", during.Revision, first.Revision)
	}
	if during.Total != first.Total || during.Stored != first.Stored {
		t.Fatalf("cycle 2 lost last known counts: got %+v, want total=%d stored=%d", during, first.Total, first.Stored)
	}

	// Verify the browser WebSocket event stream also receives Connecting with preserved Revision.
	sawConnecting := false
	readUntil := time.Now().Add(2 * time.Second)
	for !sawConnecting {
		readCtx, readCancel := context.WithDeadline(ctx, readUntil)
		_, raw, err := ws.Read(readCtx)
		readCancel()
		if err != nil {
			t.Fatalf("did not receive Connecting event with preserved revision on websocket: %v", err)
		}
		var ev progress
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.State == "Connecting" && ev.Revision == first.Revision {
			sawConnecting = true
		}
	}

	close(secondRelease)
	<-refreshDone
	s.gmail.stop()

	if strings.Count(out.String(), "event=sync_connecting") < 2 {
		t.Fatalf("expected sync_connecting logged on each cycle:\n%s", out.String())
	}
}
