// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

const bodyLimit = 32 << 20
const browserLimit = 8 << 20

var errInbox = errors.New("incomplete Gmail response")
var errLogin = errors.New("Gmail sign-in refused")

type login struct{ Email, Password string }
type entry struct {
	UID    imap.UID
	Size   int64
	Flags  []imap.Flag
	Header []byte
}
type index struct {
	revision string
	Validity uint32
	Rows     []entry
}
type progress struct {
	Revision                      string
	Validity                      uint32
	State                         string
	Total, Headers, Stored, Large int
}
type gmailSync struct {
	signin       sync.Mutex
	events       cacheEvents
	mu           sync.Mutex
	run          *worker
	startTimeout time.Duration
	pollInterval time.Duration
	retryInitial time.Duration
	retryMax     time.Duration
}

func (g *gmailSync) getStartTimeout() time.Duration {
	if g.startTimeout > 0 {
		return g.startTimeout
	}
	return 150 * time.Second
}

func (g *gmailSync) getPollInterval() time.Duration {
	if g.pollInterval > 0 {
		return g.pollInterval
	}
	return 5 * time.Minute
}

func (g *gmailSync) getRetryInitial() time.Duration {
	if g.retryInitial > 0 {
		return g.retryInitial
	}
	return time.Minute
}

func (g *gmailSync) getRetryMax() time.Duration {
	if g.retryMax > 0 {
		return g.retryMax
	}
	return 15 * time.Minute
}

type scanTicket struct {
	done  chan struct{}
	value *index
}
type worker struct {
	events       *cacheEvents
	ctx          context.Context
	stop         context.CancelFunc
	auth         login
	next         *scanTicket
	readerScanAt time.Time
	nextBody     time.Time
	finished     chan struct{}
	refresh      chan struct{}
	mu           sync.RWMutex
	report       progress
	snapshot     *index
}

func (w *worker) update(change func(*progress)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change(&w.report)
	w.events.signal()
}
func (w *worker) status() (progress, *index) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.report, w.snapshot
}
func (w *worker) finishScan(idx *index) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.next != nil {
		w.next.value = idx
		close(w.next.done)
		w.next = nil
	}
}
func (g *gmailSync) stop() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.run != nil {
		g.run.stop()
		<-g.run.finished
		g.run = nil
		g.events.signal()
	}
}
func (s *relay) startGmail(auth login) (*worker, *scanTicket) {
	g := &s.gmail
	g.mu.Lock()
	defer g.mu.Unlock()
	if w := g.run; w != nil {
		if w.auth == auth && w.ctx.Err() == nil {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.next == nil {
				w.next = &scanTicket{done: make(chan struct{})}
				select {
				case w.refresh <- struct{}{}:
				default:
				}
				s.log().syncRefresh()
			}
			return w, w.next
		}
		w.stop()
		<-w.finished
	}
	ctx, cancel := context.WithCancel(context.Background())
	ticket := &scanTicket{done: make(chan struct{})}
	w := &worker{events: &g.events, ctx: ctx, stop: cancel, auth: auth, next: ticket, finished: make(chan struct{}), refresh: make(chan struct{}, 1), report: progress{State: "Connecting"}}
	g.run = w
	g.events.signal()
	s.log().backgroundStart()
	go s.background(w)
	return w, ticket
}
func accountID(email string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ToLower(email))))
}
func bodyID(account string, v uint32, id imap.UID) string {
	return fmt.Sprintf("%s/%d/%d", account, v, id)
}
func (s *storage) putMail(id string, data []byte) error {
	indexWrite := len(id) == 64 && !strings.Contains(id, "/")
	if indexWrite {
		s.inbox.mu.Lock()
		defer s.inbox.mu.Unlock()
		s.inbox.value = nil
		s.inbox.sources = nil
	}
	_, err := s.db.Exec("INSERT INTO gmail(id,content) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET content=excluded.content", id, s.seal("gmail/"+id, data))
	if indexWrite && err == nil {
		s.inbox.account, s.inbox.revision = id, fingerprint(data)
	}
	return err
}
func (s *storage) getMail(id string) ([]byte, error) {
	var b []byte
	if err := s.db.QueryRow("SELECT content FROM gmail WHERE id=?", id).Scan(&b); err != nil {
		return nil, err
	}
	return s.unseal("gmail/"+id, b)
}

func (s *relay) connect(ctx context.Context, auth login) (*imapclient.Client, *imap.SelectData, error) {
	return s.openGmailInbox(ctx, auth, true)
}

func (s *relay) openGmailInbox(ctx context.Context, auth login, readOnly bool) (*imapclient.Client, *imap.SelectData, error) {
	conn, err := s.mailDial(ctx, s.imap)
	if err != nil {
		return nil, nil, err
	}
	abort := context.AfterFunc(ctx, func() { conn.Close() })
	defer abort()
	var timedOut atomic.Bool
	timeout := time.AfterFunc(45*time.Second, func() { timedOut.Store(true); conn.Close() })
	defer timeout.Stop()
	c := imapclient.New(conn, nil)
	if err = c.WaitGreeting(); err != nil {
		c.Close()
		if timedOut.Load() && ctx.Err() == nil {
			return nil, nil, context.DeadlineExceeded
		}
		return nil, nil, err
	}
	if err = c.Login(auth.Email, auth.Password).Wait(); err != nil {
		c.Close()
		if timedOut.Load() && ctx.Err() == nil {
			return nil, nil, context.DeadlineExceeded
		}
		var status *imap.Error
		// Throttling and service outages may also use NO. Neither proves
		// that the saved app password is invalid.
		if errors.As(err, &status) && status.Type == imap.StatusResponseTypeNo && (status.Code == imap.ResponseCodeAuthenticationFailed || status.Code == imap.ResponseCodeExpired) {
			return nil, nil, errLogin
		}
		return nil, nil, err
	}
	sel, err := c.Select("INBOX", &imap.SelectOptions{ReadOnly: readOnly}).Wait()
	if err != nil || sel.UIDValidity == 0 || sel.NumMessages > 100000 {
		c.Close()
		if err != nil && timedOut.Load() && ctx.Err() == nil {
			return nil, nil, context.DeadlineExceeded
		}
		return nil, nil, errInbox
	}
	return c, sel, nil
}

// Fetch inexpensive flags first. Reuse headers only within a UIDVALIDITY epoch.
func (s *relay) scan(w *worker, c *imapclient.Client, sel *imap.SelectData) (*index, error) {
	account := accountID(w.auth.Email)
	var snap progress
	w.update(func(p *progress) { p.State = "Indexing"; p.Total = int(sel.NumMessages); p.Headers = 0; snap = *p })
	s.log().syncIndexing(snap)
	var previous index
	if raw, err := s.store.getMail(account); err == nil {
		if json.Unmarshal(raw, &previous) != nil {
			return nil, errSealed
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		if errors.Is(err, errSealed) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w", errStorage, err)
	}
	known := make(map[imap.UID][]byte)
	if previous.Validity == sel.UIDValidity {
		for _, m := range previous.Rows {
			known[m.UID] = m.Header
		}
	}
	current := &index{Validity: sel.UIDValidity, Rows: make([]entry, 0, sel.NumMessages)}
	missing := make(map[imap.UID]int)
	var ids []imap.UID
	for end := sel.NumMessages; end > 0; {
		first := uint32(1)
		if end > 1000 {
			first = end - 999
		}
		var set imap.SeqSet
		set.AddRange(first, end)
		msgs, err := c.Fetch(set, &imap.FetchOptions{UID: true, Flags: true, RFC822Size: true}).Collect()
		if err != nil {
			return nil, err
		}
		for _, m := range msgs {
			if m.UID == 0 || m.RFC822Size <= 0 {
				continue
			}
			if m.Flags == nil {
				m.Flags = []imap.Flag{}
			}
			h := known[m.UID]
			if len(h) == 0 {
				missing[m.UID] = len(current.Rows)
				ids = append(ids, m.UID)
			}
			current.Rows = append(current.Rows, entry{m.UID, m.RFC822Size, m.Flags, h})
		}
		end = first - 1
	}
	if len(current.Rows) != int(sel.NumMessages) {
		return nil, errInbox
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] > ids[j] })
	header := &imap.FetchItemBodySection{Peek: true, Specifier: imap.PartSpecifierHeader, HeaderFields: strings.Fields("FROM TO CC DATE SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES CONTENT-TYPE REPLY-TO AUTO-SUBMITTED PRECEDENCE LIST-ID LIST-UNSUBSCRIBE X-AUTO-RESPONSE-SUPPRESS")}
	for len(ids) > 0 {
		if !pause(w.ctx, 250*time.Millisecond) {
			return nil, context.Canceled
		}
		n := min(200, len(ids))
		msgs, err := c.Fetch(imap.UIDSetNum(ids[:n]...), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{header}}).Collect()
		if err != nil {
			return nil, err
		}
		for _, m := range msgs {
			i, ok := missing[m.UID]
			if !ok || len(m.BodySection) != 1 {
				continue
			}
			b := m.BodySection[0].Bytes
			if len(b) == 0 || len(b) > 256<<10 {
				return nil, errInbox
			}
			current.Rows[i].Header = b
			delete(missing, m.UID)
		}
		var batch progress
		w.update(func(p *progress) { p.Headers = len(current.Rows) - len(missing); batch = *p })
		s.log().syncIndexing(batch)
		ids = ids[n:]
	}
	if len(missing) > 0 {
		return nil, errInbox
	}
	sort.Slice(current.Rows, func(i, j int) bool { return current.Rows[i].UID > current.Rows[j].UID })
	for i := 1; i < len(current.Rows); i++ {
		if current.Rows[i].UID == current.Rows[i-1].UID {
			return nil, errInbox
		}
	}
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(current)
	if err != nil || len(raw) > 48<<20 {
		return nil, errInbox
	}
	current.revision = fingerprint(raw)
	if err = s.store.putMail(account, raw); err != nil {
		return nil, fmt.Errorf("%w: %w", errStorage, err)
	}
	return current, nil
}

// A complete BODY.PEEK[] literal may differ slightly from RFC822.SIZE.
// The decoder validates framing. Require the same UID and Message-ID.
func matchesLiteral(m entry, data []byte) bool {
	n := int64(len(data))
	if n <= 0 || n > bodyLimit {
		return false
	}
	if n == m.Size {
		return true
	}
	if n > m.Size+4096 || n < m.Size-4096 {
		return false
	}
	expected, err := mail.ReadMessage(bytes.NewReader(m.Header))
	if err != nil {
		return false
	}
	actual, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return false
	}
	id := expected.Header.Get("Message-ID")
	return id != "" && id == actual.Header.Get("Message-ID")
}
func (s *relay) download(c *imapclient.Client, key string, m entry) ([]byte, error) {
	if m.Size <= 0 || m.Size > bodyLimit {
		return nil, errInbox
	}
	messages, err := c.Fetch(imap.UIDSetNum(m.UID), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{{Peek: true}}}).Collect()
	if err != nil {
		return nil, err
	}
	for _, got := range messages {
		if got.UID == m.UID && len(got.BodySection) == 1 && matchesLiteral(m, got.BodySection[0].Bytes) {
			b := got.BodySection[0].Bytes
			if err := s.store.putMail(key, b); err != nil {
				return nil, fmt.Errorf("%w: %w", errStorage, err)
			}
			return b, nil
		}
	}
	return nil, errInbox
}
func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
func (s *relay) cycle(w *worker) error {
	w.update(func(p *progress) { p.State = "Connecting" })
	s.log().syncConnecting()
	c, sel, err := s.connect(w.ctx, w.auth)
	if err != nil {
		return err
	}
	defer c.Close()
	cancel := context.AfterFunc(w.ctx, func() { c.Close() })
	defer cancel()
	idx, err := s.scan(w, c, sel)
	if err != nil {
		return err
	}
	account := accountID(w.auth.Email)
	rows, err := s.store.db.Query("SELECT id FROM gmail WHERE id LIKE ?", fmt.Sprintf("%s/%d/%%", account, idx.Validity))
	if err != nil {
		return fmt.Errorf("%w: %w", errStorage, err)
	}
	have := make(map[string]bool)
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			rows.Close()
			return fmt.Errorf("%w: %w", errStorage, err)
		}
		have[key] = true
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return fmt.Errorf("%w: %w", errStorage, err)
	}
	var pending []entry
	p := progress{Revision: idx.revision, Validity: idx.Validity, State: "Syncing", Total: len(idx.Rows), Headers: len(idx.Rows)}
	for _, m := range idx.Rows {
		if have[bodyID(account, idx.Validity, m.UID)] {
			p.Stored++
		} else if m.Size > bodyLimit {
			p.Large++
		} else {
			pending = append(pending, m)
		}
	}
	w.mu.Lock()
	w.snapshot = idx
	w.report = p
	w.mu.Unlock()
	w.events.signal()
	s.log().syncScanComplete(p, len(pending))
	w.finishScan(idx)
	deadline := time.Now().Add(s.gmail.getPollInterval())
	// UIDs reflect restoration order. Prefer recent dates while preserving UID search in snapshot.
	for _, m := range sortedHeaders(pending) {
		if time.Now().After(deadline) {
			return nil
		}
		// A foreground refresh interrupts the wait, not the rate limit.
		if d := time.Until(w.nextBody); d > 0 {
			select {
			case <-w.ctx.Done():
				return context.Canceled
			case <-w.refresh:
				return nil
			case <-time.After(min(d, time.Until(deadline))):
			}
			if time.Now().After(deadline) {
				return nil
			}
		}
		if w.ctx.Err() != nil {
			return context.Canceled
		}
		id := bodyID(account, idx.Validity, m.UID)
		var exists int
		if err = s.store.db.QueryRow("SELECT EXISTS(SELECT 1 FROM gmail WHERE id=?)", id).Scan(&exists); err != nil {
			return fmt.Errorf("%w: %w", errStorage, err)
		}
		if exists == 0 {
			if _, err = s.download(c, id, m); err != nil {
				return err
			}
			w.nextBody = time.Now().Add(max(2*time.Second, time.Duration(m.Size)*time.Second/(16<<10)))
		}
		var snap progress
		w.update(func(p *progress) { p.Stored++; snap = *p })
		s.log().syncDownloading(snap)
		select {
		case <-w.refresh:
			return nil
		default:
		}
	}
	snap, _ := w.status()
	wait := max(0, time.Until(deadline))
	s.log().syncUpToDate(snap, wait)
	w.update(func(p *progress) { p.State = "Up to date" })
	select {
	case <-w.ctx.Done():
	case <-w.refresh:
	case <-time.After(wait):
	}
	return nil
}
func (s *relay) background(w *worker) {
	stopReason := "stopped"
	defer func() {
		s.log().backgroundStop(stopReason)
		w.stop()
		close(w.finished)
	}()
	retryInitial := s.gmail.getRetryInitial()
	retryMax := s.gmail.getRetryMax()
	retry := retryInitial
	for w.ctx.Err() == nil {
		err := s.cycle(w)
		if w.ctx.Err() != nil {
			return
		}
		if err == nil {
			retry = retryInitial
			continue
		}
		refused := errors.Is(err, errLogin)
		if refused {
			stopReason = "auth_refused"
			s.rejectGmail(w.auth)
			s.log().syncFailed(err, 0, true)
		} else {
			s.log().syncFailed(err, retry, false)
		}
		w.update(func(p *progress) {
			p.State = "Retrying"
			if refused {
				p.State = "Sign in again"
			}
		})
		w.finishScan(nil)
		if refused {
			return
		}
		select {
		case <-w.ctx.Done():
			return
		case <-w.refresh:
		case <-time.After(retry):
		}
		retry = min(retryMax, retry*2)
	}
}
func (s *relay) gmailAPI(out http.ResponseWriter, r *http.Request, key string) {
	bad := func(code int) { out.WriteHeader(code) }
	g := &s.gmail
	g.mu.Lock()
	w := g.run
	g.mu.Unlock()
	out.Header().Set("Content-Type", "application/json")
	if key == "gmail-attachment-status" && r.Method == "GET" {
		used, err := s.store.attachmentUsage(r.Context())
		if err != nil {
			bad(503)
			return
		}
		json.NewEncoder(out).Encode(attachmentStatus{Used: used, Limit: attachmentLimit})
		return
	}
	if key == "gmail-status" && r.Method == "GET" {
		p := progress{State: "Paused"}
		if w != nil {
			p, _ = w.status()
		}
		json.NewEncoder(out).Encode(p)
		return
	}
	if r.Method != "POST" {
		bad(405)
		return
	}
	if key == "gmail-stop" {
		g.signin.Lock()
		defer g.signin.Unlock()
		g.stop()
		if _, err := s.store.db.Exec("DELETE FROM gmail_signin"); err != nil {
			bad(503)
			return
		}
		bad(204)
		return
	}
	if key == "gmail-prepare" {
		s.prepareGmail(out, r)
		return
	}
	var req struct {
		Email, Password string
		Validity        uint32
		UID             imap.UID
		Page            *int
		KnownUIDs       []imap.UID
		Lists           bool
		After           imap.UID
		Limit           int
		Since           int64
		Until           int64
		CursorDate      *int64
		CursorUID       imap.UID
	}
	if json.NewDecoder(http.MaxBytesReader(out, r.Body, 32<<10)).Decode(&req) != nil || (req.Page != nil && *req.Page < 0) || req.Email == "" || len(req.Email) > 320 || strings.ContainsAny(req.Email, "\x00\r\n") {
		if key == "gmail-start" {
			s.log().gmailStartRejected("invalid_input")
		}
		bad(400)
		return
	}
	account := accountID(req.Email)
	switch key {
	case "gmail-reconcile":
		s.store.reconcile(r.Context(), out, req.Email, req.Validity, req.KnownUIDs, req.Page, req.Lists)
	case "gmail-history-count":
		s.historyCount(r.Context(), out, w, req.Email, req.Validity, req.Since, req.Until, req.CursorDate, req.CursorUID)
	case "gmail-history-batch":
		s.historyBatch(r.Context(), out, req.Email, req.Validity, req.Since, req.Until, req.Page, req.Limit, req.CursorDate, req.CursorUID, req.KnownUIDs)
	case "gmail-arrivals":
		if req.Limit < 1 || req.Limit > 32 || req.Validity == 0 {
			bad(400)
			return
		}
		snapshot, e := s.store.completeIndex(r.Context(), account)
		if e != nil {
			bad(503)
			return
		}
		if snapshot.Validity != req.Validity {
			bad(409)
			return
		}
		// The index is immutable and UID-descending, including when two scans overlap.
		// Return the oldest unseen UIDs first regardless of date, page and message count.
		rows := arrivals(snapshot.Rows, req.After, req.Limit)
		json.NewEncoder(out).Encode(struct {
			Validity uint32
			Total    int
			Rows     []entry
		}{snapshot.Validity, len(snapshot.Rows), rows})
	case "gmail-index":
		data, err := s.store.getMail(account)
		if errors.Is(err, sql.ErrNoRows) {
			bad(204)
			return
		}
		if err != nil {
			bad(503)
			return
		}
		if req.Page == nil {
			out.Write(data)
			return
		}
		var idx index
		if json.Unmarshal(data, &idx) != nil {
			bad(503)
			return
		}
		s.store.writeIndex(r.Context(), out, &idx, req.Page, req.Email, req.KnownUIDs)
	case "gmail-start":
		if req.Password != "" && (len(req.Password) != 16 || strings.ContainsAny(req.Password, "\x00\r\n")) {
			s.log().gmailStartRejected("invalid_input")
			bad(400)
			return
		}
		g.signin.Lock()
		auth, status := s.resolveGmail(login{req.Email, req.Password})
		if status != 200 {
			g.signin.Unlock()
			bad(status)
			return
		}
		w, ticket := s.startGmail(auth)
		g.signin.Unlock()
		timer := time.NewTimer(s.gmail.getStartTimeout())
		defer timer.Stop()
		select {
		case <-ticket.done:
		case <-r.Context().Done():
			s.log().gmailStartFailed("canceled")
			return
		case <-w.ctx.Done():
			s.log().gmailStartFailed("stopped")
			bad(503)
			return
		case <-timer.C:
			s.log().gmailStartTimeout()
			bad(503)
			return
		}
		if ticket.value == nil {
			if p, _ := w.status(); p.State == "Sign in again" && s.rememberGmail() {
				bad(422)
				return
			}
			s.log().gmailStartFailed("scan_failed")
			bad(503)
			return
		}
		if req.Password != "" && s.rememberGmail() {
			g.signin.Lock()
			err := s.saveCurrentGmail(w)
			g.signin.Unlock()
			if err != nil {
				bad(503)
				return
			}
		}
		s.store.writeIndex(r.Context(), out, ticket.value, req.Page, req.Email, req.KnownUIDs)
	case "gmail-attachments", "gmail-message":
		if req.Validity == 0 || req.UID == 0 {
			bad(400)
			return
		}
		if status := s.store.currentMessage(r.Context(), account, req.Validity, req.UID); status != 200 {
			bad(status)
			return
		}
		id := bodyID(account, req.Validity, req.UID)
		if key == "gmail-attachments" {
			s.listAttachments(out, r, w, req.Email, req.Validity, req.UID, id)
			return
		}
		if idx, err := s.store.completeIndex(r.Context(), account); err == nil && idx.Validity == req.Validity {
			if row, found := idx.find(req.UID); found && row.Size > browserLimit {
				bad(413)
				return
			}
		}
		data, status := s.messageSource(r.Context(), w, req.Email, req.Validity, req.UID, id, browserLimit)
		if status != 200 {
			bad(status)
			return
		}
		if status := s.store.currentMessage(r.Context(), account, req.Validity, req.UID); status != 200 {
			bad(status)
			return
		}
		out.Header().Set("Content-Type", "application/octet-stream")
		out.Write(data)
	case "gmail-trash":
		s.trashGmail(out, r, w, req.Email, req.Validity, req.UID)
	default:
		bad(404)
	}
}

// Return a bounded slice with an ascending, exclusive continuation cursor.
func arrivals(rows []entry, after imap.UID, limit int) []entry {
	pos := sort.Search(len(rows), func(i int) bool { return rows[i].UID <= after })
	out := make([]entry, 0, min(pos, limit))
	size := 0
	for pos > 0 && len(out) < limit {
		pos--
		size += len(rows[pos].Header)
		if size > 5<<20 && len(out) > 0 {
			break
		}
		out = append(out, rows[pos])
	}
	return out
}

// Both routes use the existing read-only Gmail mirror. Only the attachment
// route may inspect larger mail, and never sends its raw MIME to the browser.
func (s *relay) messageSource(ctx context.Context, w *worker, email string, validity uint32, uid imap.UID, id string, limit int64) ([]byte, int) {
	data, err := s.store.getMail(id)
	if errors.Is(err, sql.ErrNoRows) {
		if w == nil || w.auth.Email != email || w.ctx.Err() != nil {
			return nil, 409
		}
		_, idx := w.status()
		if idx == nil || idx.Validity != validity {
			return nil, 409
		}
		i := sort.Search(len(idx.Rows), func(i int) bool { return idx.Rows[i].UID <= uid })
		if i >= len(idx.Rows) || idx.Rows[i].UID != uid {
			return nil, 404
		}
		if idx.Rows[i].Size > limit {
			return nil, 413
		}
		ctx, stop := context.WithCancel(ctx)
		defer stop()
		end := context.AfterFunc(w.ctx, stop)
		defer end()
		c, sel, e := s.connect(ctx, w.auth)
		if e != nil {
			return nil, 503
		}
		defer c.Close()
		abort := context.AfterFunc(ctx, func() { c.Close() })
		defer abort()
		if sel.UIDValidity != validity {
			return nil, 409
		}
		data, err = s.download(c, id, idx.Rows[i])
	}
	if err != nil {
		return nil, 503
	}
	if int64(len(data)) > limit {
		return nil, 413
	}
	return data, 200
}
