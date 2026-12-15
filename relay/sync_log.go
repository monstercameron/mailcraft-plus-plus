// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
)

const (
	defaultProgressLogInterval = 30 * time.Second
	redactedLogValue           = "[REDACTED]"
)

var errStorage = errors.New("storage failure")

var defaultSyncLogger = newSyncLogger(os.Stdout, os.Stderr)

var (
	allowedLogMessages = map[string]bool{
		"relay started":                true,
		"mail tunnel open":             true,
		"mail tunnel connect failed":   true,
		"gmail start rejected":         true,
		"gmail start timeout":          true,
		"gmail start failed":           true,
		"gmail sync started":           true,
		"gmail sync stopped":           true,
		"gmail sync refresh requested": true,
		"gmail sync connecting":        true,
		"gmail sync indexing":          true,
		"gmail sync scan complete":     true,
		"gmail sync downloading":       true,
		"gmail sync up to date":        true,
		"gmail sync failed":            true,
		"gmail sync auth refused":      true,
	}
	allowedLogComponents = map[string]bool{
		"relay":  true,
		"tunnel": true,
		"gmail":  true,
		"sync":   true,
	}
	allowedLogEvents = map[string]bool{
		"startup":               true,
		"tunnel_open":           true,
		"tunnel_connect_failed": true,
		"gmail_start_rejected":  true,
		"gmail_start_timeout":   true,
		"gmail_start_failed":    true,
		"background_start":      true,
		"background_stop":       true,
		"sync_refresh":          true,
		"sync_connecting":       true,
		"sync_indexing":         true,
		"sync_scan_complete":    true,
		"sync_downloading":      true,
		"sync_up_to_date":       true,
		"sync_failed":           true,
	}
	allowedLogStates = map[string]bool{
		"paused":        true,
		"connecting":    true,
		"indexing":      true,
		"syncing":       true,
		"downloading":   true,
		"up_to_date":    true,
		"retrying":      true,
		"sign_in_again": true,
	}
	allowedLogTunnels = map[string]bool{
		"imap": true,
		"smtp": true,
	}
	allowedLogReasons = map[string]bool{
		"invalid_input": true,
		"timeout":       true,
		"canceled":      true,
		"stopped":       true,
		"auth_refused":  true,
		"scan_failed":   true,
	}
	allowedLogCategories = map[string]bool{
		"auth_refused":      true,
		"storage_auth":      true,
		"storage_error":     true,
		"imap_protocol":     true,
		"tls_error":         true,
		"dns_error":         true,
		"timeout":           true,
		"canceled":          true,
		"connection_closed": true,
		"network_error":     true,
		"unknown":           true,
	}
)

type syncHandler struct {
	info slog.Handler
	warn slog.Handler
}

func newSyncHandler(stdout, stderr io.Writer) *syncHandler {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	opts := &slog.HandlerOptions{
		Level:       slog.LevelInfo,
		ReplaceAttr: sanitizeLogAttr,
	}
	return &syncHandler{
		info: slog.NewTextHandler(stdout, opts),
		warn: slog.NewTextHandler(stderr, opts),
	}
}

func (h *syncHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.info.Enabled(ctx, level) || h.warn.Enabled(ctx, level)
}

func (h *syncHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		return h.warn.Handle(ctx, r)
	}
	return h.info.Handle(ctx, r)
}

func (h *syncHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &syncHandler{
		info: h.info.WithAttrs(attrs),
		warn: h.warn.WithAttrs(attrs),
	}
}

func (h *syncHandler) WithGroup(name string) slog.Handler {
	return &syncHandler{
		info: h.info.WithGroup(name),
		warn: h.warn.WithGroup(name),
	}
}

func isSafeLogKey(k string) bool {
	if k == "" || len(k) > 32 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func sanitizeLogAttr(groups []string, a slog.Attr) slog.Attr {
	a.Value = a.Value.Resolve()
	key := a.Key
	if !isSafeLogKey(key) {
		key = "redacted"
	}
	if len(groups) > 0 {
		return slog.String(key, redactedLogValue)
	}
	switch a.Key {
	case slog.TimeKey:
		if a.Value.Kind() == slog.KindTime {
			return slog.Time(a.Key, a.Value.Time().UTC())
		}
		return slog.String(a.Key, redactedLogValue)
	case slog.LevelKey:
		return a
	case slog.MessageKey:
		if a.Value.Kind() == slog.KindString && allowedLogMessages[a.Value.String()] {
			return a
		}
		return slog.String(a.Key, redactedLogValue)
	case "component":
		return allowStringAttr(a, allowedLogComponents)
	case "event":
		return allowStringAttr(a, allowedLogEvents)
	case "state":
		return allowStringAttr(a, allowedLogStates)
	case "tunnel":
		return allowStringAttr(a, allowedLogTunnels)
	case "reason":
		return allowStringAttr(a, allowedLogReasons)
	case "category":
		return allowStringAttr(a, allowedLogCategories)
	case "total", "headers", "stored", "large", "pending":
		if a.Value.Kind() == slog.KindInt64 && a.Value.Int64() >= 0 {
			return a
		}
		if a.Value.Kind() == slog.KindUint64 {
			return a
		}
		return slog.String(a.Key, redactedLogValue)
	case "llm", "jev", "receive_only", "reused":
		if a.Value.Kind() == slog.KindBool {
			return a
		}
		return slog.String(a.Key, redactedLogValue)
	case "backoff", "next_check":
		if a.Value.Kind() == slog.KindDuration {
			return a
		}
		return slog.String(a.Key, redactedLogValue)
	default:
		return slog.String(key, redactedLogValue)
	}
}

func allowStringAttr(a slog.Attr, allowed map[string]bool) slog.Attr {
	if a.Value.Kind() == slog.KindString && allowed[a.Value.String()] {
		return a
	}
	return slog.String(a.Key, redactedLogValue)
}

func classifyError(err error) string {
	if err == nil {
		return "unknown"
	}
	if errors.Is(err, errLogin) {
		return "auth_refused"
	}
	if errors.Is(err, errSealed) {
		return "storage_auth"
	}
	if errors.Is(err, errStorage) || errors.Is(err, sql.ErrConnDone) || errors.Is(err, sql.ErrTxDone) {
		return "storage_error"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var imapErr *imap.Error
	if errors.Is(err, errInbox) || errors.As(err, &imapErr) {
		return "imap_protocol"
	}
	var alert tls.AlertError
	var recErr tls.RecordHeaderError
	var certInvalid x509.CertificateInvalidError
	var unknownAuth x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	if errors.As(err, &alert) || errors.As(err, &recErr) || errors.As(err, &certInvalid) || errors.As(err, &unknownAuth) || errors.As(err, &hostErr) {
		return "tls_error"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return "connection_closed"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns_error"
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return "timeout"
		}
		return "network_error"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return "network_error"
	}
	return "unknown"
}

func cleanLogDuration(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	if d >= time.Second {
		return d.Round(time.Second)
	}
	return d.Round(time.Millisecond)
}

type syncLogger struct {
	logger           *slog.Logger
	mu               sync.Mutex
	progressInterval time.Duration
	now              func() time.Time
	lastState        string
	lastProgressAt   time.Time
}

func newSyncLogger(stdout, stderr io.Writer) *syncLogger {
	return &syncLogger{
		logger:           slog.New(newSyncHandler(stdout, stderr)),
		progressInterval: defaultProgressLogInterval,
		now:              time.Now,
	}
}

func (l *syncLogger) currentTime() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

func (l *syncLogger) interval() time.Duration {
	if l.progressInterval > 0 {
		return l.progressInterval
	}
	return defaultProgressLogInterval
}

func (l *syncLogger) recordTransition(state string) {
	l.mu.Lock()
	l.lastState = state
	l.lastProgressAt = time.Time{}
	l.mu.Unlock()
}

func (l *syncLogger) allowProgress(state string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.currentTime()
	if l.lastState != state || l.lastProgressAt.IsZero() || now.Sub(l.lastProgressAt) >= l.interval() {
		l.lastState = state
		l.lastProgressAt = now
		return true
	}
	return false
}

func (l *syncLogger) startup(llm, jev, receiveOnly bool) {
	l.recordTransition("paused")
	l.logger.Info("relay started",
		slog.String("component", "relay"),
		slog.String("event", "startup"),
		slog.String("state", "paused"),
		slog.Bool("llm", llm),
		slog.Bool("jev", jev),
		slog.Bool("receive_only", receiveOnly),
	)
}

func (l *syncLogger) tunnelOpen(kind string) {
	l.logger.Info("mail tunnel open",
		slog.String("component", "tunnel"),
		slog.String("event", "tunnel_open"),
		slog.String("tunnel", kind),
	)
}

func (l *syncLogger) tunnelConnectFailed(kind string, err error) {
	l.logger.Warn("mail tunnel connect failed",
		slog.String("component", "tunnel"),
		slog.String("event", "tunnel_connect_failed"),
		slog.String("tunnel", kind),
		slog.String("category", classifyError(err)),
	)
}

func (l *syncLogger) gmailStartRejected(reason string) {
	l.logger.Warn("gmail start rejected",
		slog.String("component", "gmail"),
		slog.String("event", "gmail_start_rejected"),
		slog.String("reason", reason),
	)
}

func (l *syncLogger) gmailStartTimeout() {
	l.logger.Warn("gmail start timeout",
		slog.String("component", "gmail"),
		slog.String("event", "gmail_start_timeout"),
		slog.String("reason", "timeout"),
	)
}

func (l *syncLogger) gmailStartFailed(reason string) {
	l.logger.Warn("gmail start failed",
		slog.String("component", "gmail"),
		slog.String("event", "gmail_start_failed"),
		slog.String("reason", reason),
	)
}

func (l *syncLogger) backgroundStart() {
	l.recordTransition("")
	l.logger.Info("gmail sync started",
		slog.String("component", "sync"),
		slog.String("event", "background_start"),
		slog.String("state", "connecting"),
	)
}

func (l *syncLogger) backgroundStop(reason string) {
	l.recordTransition("paused")
	l.logger.Info("gmail sync stopped",
		slog.String("component", "sync"),
		slog.String("event", "background_stop"),
		slog.String("state", "paused"),
		slog.String("reason", reason),
	)
}

func (l *syncLogger) syncRefresh() {
	l.logger.Info("gmail sync refresh requested",
		slog.String("component", "sync"),
		slog.String("event", "sync_refresh"),
		slog.Bool("reused", true),
	)
}

func (l *syncLogger) syncConnecting() {
	l.recordTransition("connecting")
	l.logger.Info("gmail sync connecting",
		slog.String("component", "sync"),
		slog.String("event", "sync_connecting"),
		slog.String("state", "connecting"),
	)
}

func (l *syncLogger) syncIndexing(p progress) {
	if !l.allowProgress("indexing") {
		return
	}
	l.logger.Info("gmail sync indexing",
		slog.String("component", "sync"),
		slog.String("event", "sync_indexing"),
		slog.String("state", "indexing"),
		slog.Int("total", p.Total),
		slog.Int("headers", p.Headers),
		slog.Int("stored", p.Stored),
		slog.Int("large", p.Large),
	)
}

func (l *syncLogger) syncScanComplete(p progress, pending int) {
	l.recordTransition("syncing")
	l.logger.Info("gmail sync scan complete",
		slog.String("component", "sync"),
		slog.String("event", "sync_scan_complete"),
		slog.String("state", "syncing"),
		slog.Int("total", p.Total),
		slog.Int("headers", p.Headers),
		slog.Int("stored", p.Stored),
		slog.Int("large", p.Large),
		slog.Int("pending", pending),
	)
}

func (l *syncLogger) syncDownloading(p progress) {
	if !l.allowProgress("downloading") {
		return
	}
	l.logger.Info("gmail sync downloading",
		slog.String("component", "sync"),
		slog.String("event", "sync_downloading"),
		slog.String("state", "downloading"),
		slog.Int("total", p.Total),
		slog.Int("headers", p.Headers),
		slog.Int("stored", p.Stored),
		slog.Int("large", p.Large),
	)
}

func (l *syncLogger) syncUpToDate(p progress, nextCheck time.Duration) {
	l.recordTransition("up_to_date")
	l.logger.Info("gmail sync up to date",
		slog.String("component", "sync"),
		slog.String("event", "sync_up_to_date"),
		slog.String("state", "up_to_date"),
		slog.Int("total", p.Total),
		slog.Int("headers", p.Headers),
		slog.Int("stored", p.Stored),
		slog.Int("large", p.Large),
		slog.Duration("next_check", cleanLogDuration(nextCheck)),
	)
}

func (l *syncLogger) syncFailed(err error, backoff time.Duration, refused bool) {
	if refused {
		l.recordTransition("sign_in_again")
		l.logger.Error("gmail sync auth refused",
			slog.String("component", "sync"),
			slog.String("event", "sync_failed"),
			slog.String("state", "sign_in_again"),
			slog.String("category", "auth_refused"),
			slog.Duration("backoff", 0),
		)
		return
	}
	l.recordTransition("retrying")
	l.logger.Warn("gmail sync failed",
		slog.String("component", "sync"),
		slog.String("event", "sync_failed"),
		slog.String("state", "retrying"),
		slog.String("category", classifyError(err)),
		slog.Duration("backoff", cleanLogDuration(backoff)),
	)
}
