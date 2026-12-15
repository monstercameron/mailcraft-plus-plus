// SPDX-License-Identifier: MIT
// Personal webmail transport. The browser owns mailbox decisions. The relay handles storage and provider credentials.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"
)

type endpoint struct {
	address string
	key     string
}

type relay struct {
	importanceReader string

	android       androidCache
	documentSlots chan struct{}
	store         *storage
	gmail         gmailSync
	gmailSend     *gmailSender
	consent       gmailConsentState
	summaries     summaryFlight
	origin        string
	verifier      *passwordVerifier
	owners        ownerSessions
	session       string
	mailDial      func(context.Context, string) (net.Conn, error)
	imap, smtp    string
	llm, jev      endpoint
	llmModel      string
	responsesAPI  bool
	receiveOnly   bool
	client        *http.Client
	slots         chan struct{}
	jevSlots      chan struct{}
	identitySlot  chan struct{}
	root          string
	syncLog       *syncLogger
	audit         securityAudit
	factors       factorManager
	backups       backupSchedule
	sealed        *sealedState
	getenv        func(string) string
}

func (s *relay) log() *syncLogger {
	if s == nil || s.syncLog == nil {
		return defaultSyncLogger
	}
	return s.syncLog
}

func upstream(addr, key string) (endpoint, error) {
	if addr == "" {
		return endpoint{}, nil
	}
	u, err := url.Parse(addr)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		!(u.Scheme == "https" || (u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) {
		return endpoint{}, errors.New("model endpoint must be a fixed HTTPS URL or HTTP loopback URL")
	}
	return endpoint{addr, key}, nil
}

func mailDial(ctx context.Context, addr string) (net.Conn, error) {
	dialer := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: &tls.Config{MinVersion: tls.VersionTLS12}}
	return dialer.DialContext(ctx, "tcp", addr)
}

func newRelay(root, origin, pass string) (*relay, error) {
	verifier, err := environmentVerifier(pass)
	if err != nil {
		return nil, err
	}
	return protectedRelay(root, origin, verifier)
}
func protectedRelay(root, origin string, verifier *passwordVerifier) (*relay, error) {
	u, err := url.Parse(origin)
	if err != nil || u.User != nil || u.Host == "" || u.Scheme+"://"+u.Host != origin {
		return nil, errors.New("expected a single origin without a path")
	}
	if u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback() {
		// Local only, direct navigation issues a random session cookie.
	} else if u.Scheme != "https" || verifier == nil {
		return nil, errors.New("external sites require HTTPS and an owner password")
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.ResponseHeaderTimeout = 60 * time.Second
	return &relay{documentSlots: make(chan struct{}, 3), origin: origin, root: root, verifier: verifier, session: hex.EncodeToString(token),
		imap: "imap.gmail.com:993", smtp: "smtp.gmail.com:465", mailDial: mailDial, slots: make(chan struct{}, 6), jevSlots: make(chan struct{}, 10), identitySlot: make(chan struct{}, 1),
		client:  &http.Client{Transport: tr, Timeout: 3 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		syncLog: newSyncLogger(os.Stdout, os.Stderr)}, nil
}

func equal(a, b string) bool {
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

func (s *relay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' blob: data:; connect-src 'self' "+strings.Replace(s.origin, "http", "ws", 1)+"; font-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	deny := func() { http.Error(w, "Access denied", http.StatusForbidden) }
	if r.Host != strings.SplitN(s.origin, "://", 2)[1] {
		deny()
		return
	}
	if r.URL.Path == "/drive/connect" || r.URL.Path == "/gmail/connect" || r.URL.Path == "/gmail/callback" {
		if r.URL.Path == "/gmail/callback" && !s.sealedReady() {
			s.serveSealedGmailCallback(w, r)
			return
		}
		s.gmailConsent(w, r)
		return
	}
	if r.URL.Path == "/health" && r.Method == "GET" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// The fixed, public installer accepts links from other sites. Keep the
	// host check above and the cross-site guard on all private routes below.
	if r.URL.Path == androidPath {
		s.serveAndroid(w, r)
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		deny()
		return
	}
	if strings.HasPrefix(r.URL.Path, "/reader/") {
		s.reader(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/auth/") {
		s.factorRoutes(w, r)
		return
	}
	if r.URL.Path == "/security/sync.js" && r.Method == "GET" {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		io.WriteString(w, privateSyncJS)
		return
	}
	if r.URL.Path == "/security" || strings.HasPrefix(r.URL.Path, "/security/") {
		s.securityCenter(w, r)
		return
	}
	valid, handled, lifetime := s.authorize(w, r)
	if handled {
		return
	}
	if lifetime != nil {
		ctx, cancel := context.WithCancel(r.Context())
		stop := context.AfterFunc(lifetime, cancel)
		defer func() { stop(); cancel() }()
		r = r.WithContext(ctx)
	}
	if r.URL.Path == "/session/private" {
		if !valid || lifetime == nil || r.Method != "POST" || r.Header.Get("Origin") != s.origin || r.Header.Get("X-Personal-Mail") != "1" {
			deny()
			return
		}
		s.privateSync(w, r, http.NotFound)
		return
	}
	// Browser-native downloads cannot add a custom header. The same-origin
	// session, an opaque file id and a fixed download-only route are required.
	if id, ok := strings.CutPrefix(r.URL.Path, "/download/"); ok {
		if !valid || r.URL.RawQuery != "" || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != s.origin) {
			deny()
			return
		}
		if r.Method != "GET" {
			w.WriteHeader(405)
			return
		}
		if s.store == nil {
			w.WriteHeader(503)
			return
		}
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		default:
			w.WriteHeader(429)
			return
		}
		s.store.downloadAttachment(w, r, id)
		return
	}
	if key, ok := strings.CutPrefix(r.URL.Path, "/store/"); ok {
		if !valid || r.URL.RawQuery != "" || r.Header.Get("X-Personal-Mail") != "1" || (r.Method != "GET" && r.Header.Get("Origin") != s.origin) {
			deny()
			return
		}
		if s.store == nil {
			w.WriteHeader(503)
			return
		}
		if key == "filing" {
			s.filing(w, r, nil)
			return
		}
		slots := s.slots
		if (key == "mailbox" || key == "preferences") && s.documentSlots != nil {
			slots = s.documentSlots
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.WriteHeader(429)
			return
		}
		h.Set("X-Mail-Storage", "aes-gcm-v1")
		if s.rememberGmail() {
			h.Set("X-Mail-Gmail-Login", "relay")
		}
		if s.receiveOnly {
			h.Set("X-Mail-Receive-Only", "1")
		}
		if s.gmailSendConfigured() {
			h.Set("X-Mail-Gmail-API", "1")
		}
		if key == "gmail-send" {
			s.serveGmailSend(w, r)
			return
		}
		if strings.HasPrefix(key, "gmail-") {
			s.gmailAPI(w, r, key)
			return
		}
		if lifetime != nil && (key == "mailbox" || key == "preferences") {
			s.privateSync(w, r, func(out http.ResponseWriter, req *http.Request) { s.store.serve(out, req, key) })
			return
		}
		s.store.serve(w, r, key)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/tunnel/") {
		if !valid || r.Header.Get("Origin") != s.origin || r.URL.RawQuery != "" {
			deny()
			return
		}
		if r.URL.Path == "/tunnel/events" {
			s.gmail.serveEvents(w, r)
			return
		}
		slots := s.slots
		if r.URL.Path == "/tunnel/jev" {
			slots = s.jevSlots
		} else if r.URL.Path == "/tunnel/identity" {
			slots = s.identitySlot
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "Busy", 429)
			return
		}
		if (r.URL.Path == "/tunnel/jev" || r.URL.Path == "/tunnel/llm" || r.URL.Path == "/tunnel/summary-cache" || r.URL.Path == "/tunnel/identity") && s.store != nil && !s.store.preferencesCurrent(r.Context(), r.Header.Get("X-Mail-Preferences")) {
			http.Error(w, "Settings changed. Open the latest settings before using AI.", http.StatusConflict)
			return
		}
		switch r.URL.Path {
		case "/tunnel/imap":
			s.pipe(w, r, "imap", s.imap)
		case "/tunnel/smtp":
			if s.receiveOnly {
				http.Error(w, "Sending disabled", http.StatusForbidden)
				return
			}
			s.pipe(w, r, "smtp", s.smtp)
		case "/tunnel/identity":
			s.identity(w, r)
		case "/tunnel/summary-cache":
			s.summaryCacheLookup(w, r)
		case "/tunnel/llm":
			s.model(w, r, s.llm)
		case "/tunnel/jev":
			s.model(w, r, s.jev)
		default:
			http.NotFound(w, r)
		}
		return
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		w.WriteHeader(405)
		return
	}
	if !valid {
		if r.URL.Path != "/" && r.URL.Path != "/index.html" {
			deny()
			return
		}
		if s.verifier != nil {
			s.signInPage(w, 401, "")
			return
		}
		http.SetCookie(w, s.cookie(s.session))
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	if !filepath.IsLocal(name) || strings.ContainsAny(name, "/\\:") || strings.HasPrefix(name, ".") {
		http.NotFound(w, r)
		return
	}
	switch filepath.Ext(name) {
	case ".wasm":
		h.Set("Content-Type", "application/wasm")
	case ".css", ".js", ".html", ".ttf", ".txt", ".png":
	default:
		http.NotFound(w, r)
		return
	}
	full := filepath.Join(s.root, name)
	var details *androidDetails
	if name == "index.html" {
		details = s.androidDownload()
	}
	if details != nil {
		page, err := os.ReadFile(full)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		var link bytes.Buffer
		if err := androidTemplate.Execute(&link, details); err == nil {
			page = bytes.Replace(page, []byte("<template>mailcraft-android-download</template>"), link.Bytes(), 1)
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(page))
		return
	}
	if strings.HasSuffix(name, ".wasm") || strings.HasSuffix(name, ".js") {
		h.Add("Vary", "Accept-Encoding")
		for _, coding := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
			if strings.EqualFold(strings.TrimSpace(coding), "gzip") && r.Header.Get("Range") == "" {
				if st, err := os.Stat(full + ".gz"); err == nil && st.Mode().IsRegular() {
					if strings.HasSuffix(name, ".js") {
						h.Set("Content-Type", "text/javascript")
					}
					h.Set("Content-Encoding", "gzip")
					full += ".gz"
				}
				break
			}
		}
	}
	http.ServeFile(w, r, full)
}

func (s *relay) pipe(w http.ResponseWriter, r *http.Request, kind, dst string) {
	if r.Method != "GET" {
		w.WriteHeader(405)
		return
	}
	// Upgrade only after the exact Host, Origin and cookie checks above.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	remote, err := s.mailDial(ctx, dst)
	if err != nil {
		s.log().tunnelConnectFailed(kind, err)
		_ = ws.Close(websocket.StatusInternalError, "Mail connection unavailable")
		return
	}
	s.log().tunnelOpen(kind)
	defer remote.Close()
	stream := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	ws.SetReadLimit(128 << 10)
	// Both directions are bounded. Closing either side tears down the other.
	done := make(chan struct{}, 2)
	copyBytes := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, io.LimitReader(src, 64<<20))
		done <- struct{}{}
	}
	go copyBytes(remote, stream)
	go copyBytes(stream, remote)
	select {
	case <-ctx.Done():
	case <-done:
	}
	cancel()
	_ = remote.Close()
	_ = ws.CloseNow()
}

func (s *relay) model(w http.ResponseWriter, r *http.Request, e endpoint) {
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	isMailModel := r.URL.Path == "/tunnel/llm"
	if !isMailModel && e.address == "" {
		http.Error(w, "Provider not configured", 503)
		return
	}
	if r.Header.Get("Content-Type") != "application/json" {
		w.WriteHeader(415)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
	if err != nil {
		w.WriteHeader(413)
		return
	}
	if isMailModel {
		prep, status := s.prepareMailModelRequest(b)
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		if prep.cacheKey != "" {
			s.serveCachedSummary(w, r, e, prep.payload, prep.cacheKey, prep.summaryBounds)
			return
		}
		if e.address == "" {
			http.Error(w, "Provider not configured", 503)
			return
		}
		b = prep.payload
	}
	req, err := http.NewRequestWithContext(r.Context(), "POST", e.address, bytes.NewReader(b))
	if err != nil {
		w.WriteHeader(500)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if e.key != "" {
		req.Header.Set("Authorization", "Bearer "+e.key)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		http.Error(w, "Provider unavailable", 502)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if (resp.StatusCode == 429 || resp.StatusCode == 402) && isMailModel && s.responsesAPI && quotaExhausted(resp.Body) {
			w.WriteHeader(http.StatusPaymentRequired)
		} else if resp.StatusCode == 429 {
			w.WriteHeader(429)
		} else if isMailModel && resp.StatusCode >= 400 && resp.StatusCode < 500 {
			w.WriteHeader(422)
		} else {
			http.Error(w, "Provider rejected request", 502)
		}
		return
	}
	if isMailModel && s.responsesAPI {
		writeMailAnswer(w, resp.Body)
		return
	}
	mime := "application/json"
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		mime = "text/event-stream"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Accel-Buffering", "no")
	rd := io.LimitReader(resp.Body, 4<<20)
	buf := make([]byte, 16384)
	for {
		n, err := rd.Read(buf)
		if n > 0 {
			if _, e := w.Write(buf[:n]); e != nil {
				return
			}
			if e := http.NewResponseController(w).Flush(); e != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (s *relay) close() {
	if s == nil {
		return
	}
	s.stopBackups()
	s.gmail.stop()
	s.owners.mu.Lock()
	s.owners.registry = nil // Shutdown is not a device revocation.
	for k := range s.owners.active {
		s.owners.revoke(k)
	}
	s.owners.mu.Unlock()
	if s.sealed != nil {
		s.sealed.close(s)
		return
	}
	if s.store != nil && s.store.db != nil {
		_ = s.store.db.Close()
	}
}

func initRelay(root, origin, dbPath string, getenv func(string) string) (*relay, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	verifier, err := loadOwner(getenv("RELAY_PASSWORD_HASH_FILE"), getenv("RELAY_PASSWORD"))
	if err != nil {
		return nil, err
	}
	s, err := protectedRelay(root, origin, verifier)
	if err != nil {
		return nil, err
	}
	s.getenv = getenv
	s.audit.path = securityAuditPath(dbPath)
	switch getenv("MAIL_RECEIVE_ONLY") {
	case "1":
		s.receiveOnly = true
	case "", "0":
	default:
		return nil, errors.New("MAIL_RECEIVE_ONLY must be 0 or 1")
	}
	if vaultPath := getenv("MAIL_VAULT_FILE"); vaultPath != "" {
		if err := s.enableSealed(vaultPath, dbPath); err != nil {
			return nil, err
		}
		return s, nil
	}
	master, err := loadKey(dbPath)
	if err != nil {
		return nil, err
	}
	s.store, err = openStorage(dbPath, master)
	if err == nil {
		s.prepareBackups(dbPath, master)
	}
	clear(master)
	if err != nil {
		return nil, err
	}
	if getenv("RELAY_PASSWORD_HASH_FILE") != "" && strings.HasPrefix(origin, "https://") {
		if err = s.enableReaderKeys(dbPath); err != nil {
			s.close()
			return nil, err
		}
	}
	if err = s.configureMailModel(); err != nil {
		s.close()
		return nil, err
	}
	if err = s.configureGmailSend(); err != nil {
		s.close()
		return nil, err
	}
	if key := getenv("TYPESAFE_API_KEY"); key != "" {
		s.jev = endpoint{"https://api.typesafe.ai/v1/systemone", key}
	}
	return s, nil
}

func run() error {
	if len(os.Args) == 3 && os.Args[1] == "warm-inbox" {
		return warmCache(context.Background(), os.Args[2], os.Stdin, os.Stdout)
	}
	if len(os.Args) > 1 && os.Args[1] == "restore-backup" {
		return runDriveBackupRestoreCLI(os.Args[2:], os.Stdout, os.Stderr)
	}
	addr := flag.String("listen", "127.0.0.1:8772", "Loopback listener")
	root := flag.String("root", "dist/web", "Compiled site")
	public := flag.String("origin", os.Getenv("MAIL_ORIGIN"), "Exact browser origin (HTTPS outside loopback)")
	container := flag.Bool("container", false, "Allow the container listener on all interfaces behind a loopback port mapping")
	dbPath := flag.String("db", "data/inbox.sqlite", "Private SQLite database file")
	flag.Parse()
	host, _, err := net.SplitHostPort(*addr)
	if err != nil || (!net.ParseIP(host).IsLoopback() && !(*container && host == "0.0.0.0" && *public != "")) {
		return errors.New("use loopback, or set the exact origin for a container behind a trusted proxy")
	}
	if _, err := os.Stat(filepath.Join(*root, "index.html")); err != nil {
		return err
	}
	if *public == "" {
		*public = "http://" + *addr
	}
	s, err := initRelay(*root, *public, *dbPath, os.Getenv)
	if err != nil {
		return err
	}
	defer s.close()
	if *container {
		s.importanceReader = "/importance-reader"
	}
	s.startBackups()
	server := &http.Server{Addr: *addr, Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 4 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() { <-ctx.Done(); _ = server.Close() }()
	s.log().startup(s.llm.address != "", s.jev.address != "", s.receiveOnly)
	s.resumeGmail()
	return server.ListenAndServe()
}
func main() {
	if err := run(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
