// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// One owner, one connected inbox. Keep this record out of mailbox pages,
// preferences, reader projections and credentials accessible to the browser.
func (s *relay) rememberGmail() bool {
	return s.verifier != nil && s.store != nil && s.store.db != nil && s.store.box != nil && s.imap == "imap.gmail.com:993"
}
func (s *relay) gmailAAD() string {
	return "personal-mail/imap-login/v1\x00" + s.origin + "\x00" + s.imap
}
func validLogin(a login) bool {
	if canonicalEmailAddress(a.Email) == "" || len(a.Password) != 16 {
		return false
	}
	for _, c := range a.Password {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func (s *relay) savedGmail() (login, []byte, error) {
	if !s.rememberGmail() {
		return login{}, nil, sql.ErrNoRows
	}
	var cipher []byte
	if err := s.store.db.QueryRow("SELECT content FROM gmail_signin WHERE id=1").Scan(&cipher); err != nil {
		return login{}, nil, err
	}
	plain, err := s.store.unseal(s.gmailAAD(), cipher)
	if err != nil {
		return login{}, nil, errSealed
	}
	defer clear(plain)
	var a login
	if json.Unmarshal(plain, &a) != nil || !validLogin(a) {
		return login{}, nil, errSealed
	}
	return a, cipher, nil
}

func (s *relay) saveGmail(a login) error {
	if !s.rememberGmail() || !validLogin(a) {
		return errSealed
	}
	plain, err := json.Marshal(a)
	if err != nil {
		return errSealed
	}
	defer clear(plain)
	_, err = s.store.db.Exec("INSERT INTO gmail_signin(id,content) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET content=excluded.content", s.store.seal(s.gmailAAD(), plain))
	return err
}

// A delayed successful scan must never resurrect a forgotten sign-in.
func (s *relay) saveCurrentGmail(w *worker) error {
	s.gmail.mu.Lock()
	defer s.gmail.mu.Unlock()
	if s.gmail.run != w || w.ctx.Err() != nil {
		return context.Canceled
	}
	return s.saveGmail(w.auth)
}

// A network failure never discards the password. A refusal only removes the
// exact credential used, even if another session replaced it in the meantime.
func (s *relay) rejectGmail(a login) {
	saved, cipher, err := s.savedGmail()
	if err == nil && saved == a {
		_, _ = s.store.db.Exec("DELETE FROM gmail_signin WHERE id=1 AND content=?", cipher)
	}
}

func (s *relay) resumeGmail() {
	s.gmail.signin.Lock()
	defer s.gmail.signin.Unlock()
	if a, _, err := s.savedGmail(); err == nil {
		s.startGmail(a)
	}
}

// 428 means ask the owner once. Never return the password to a client.
func (s *relay) resolveGmail(a login) (login, int) {
	if a.Password != "" {
		if s.rememberGmail() && !validLogin(a) {
			return login{}, 400
		}
		return a, 200
	}
	if !s.rememberGmail() {
		return login{}, 400
	}
	saved, _, err := s.savedGmail()
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errSealed) {
		return login{}, 428
	}
	if err != nil {
		return login{}, 503
	}
	if !strings.EqualFold(a.Email, saved.Email) {
		return login{}, 428
	}
	return saved, 200
}

type gmailFlagChange struct {
	Folder                  string
	UID                     imap.UID
	Read, Flagged, Answered *bool
}

// Verify first use against the fixed Gmail host. Later clients can request
// just the same Inbox flag changes the browser used to send through IMAP.
// No raw IMAP commands, hostnames or alternate folders are accepted.
func (s *relay) prepareGmail(out http.ResponseWriter, r *http.Request) {
	if !s.rememberGmail() {
		out.WriteHeader(403)
		return
	}
	var in struct {
		Email, Password string
		Validity        uint32
		Flags           []gmailFlagChange
	}
	d := json.NewDecoder(http.MaxBytesReader(out, r.Body, 32<<10))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || canonicalEmailAddress(in.Email) == "" || len(in.Flags) > 100 {
		out.WriteHeader(400)
		return
	}
	for _, op := range in.Flags {
		if op.UID == 0 || !strings.EqualFold(op.Folder, "INBOX") || in.Validity == 0 {
			out.WriteHeader(400)
			return
		}
	}
	g := &s.gmail
	g.signin.Lock()
	defer g.signin.Unlock()
	auth, status := s.resolveGmail(login{in.Email, in.Password})
	if status != 200 {
		out.WriteHeader(status)
		return
	}
	// A healthy worker already authenticated this exact credential. Avoid
	// opening another IMAP connection just to select the same read-only Inbox.
	if in.Password == "" && len(in.Flags) == 0 {
		g.mu.Lock()
		current := g.run
		g.mu.Unlock()
		if current != nil && current.ctx.Err() == nil && current.auth == auth {
			if p, idx := current.status(); idx != nil && idx.Validity != 0 && p.State != "Retrying" && p.State != "Sign in again" {
				_ = json.NewEncoder(out).Encode(struct{ Validity uint32 }{idx.Validity})
				return
			}
		}
	}
	ctx, stop := context.WithTimeout(r.Context(), 55*time.Second)
	defer stop()
	if ctx.Err() != nil {
		out.WriteHeader(503)
		return
	}
	c, sel, err := s.openGmailInbox(ctx, auth, len(in.Flags) == 0)
	if err != nil {
		if errors.Is(err, errLogin) {
			s.rejectGmail(auth)
			out.WriteHeader(422)
		} else {
			out.WriteHeader(503)
		}
		return
	}
	defer c.Close()
	abort := context.AfterFunc(ctx, func() { c.Close() })
	defer abort()
	if in.Password != "" {
		if s.saveGmail(auth) != nil {
			out.WriteHeader(503)
			return
		}
		g.mu.Lock()
		old := g.run
		g.mu.Unlock()
		if old != nil && old.auth != auth {
			g.stop()
		}
	}
	if len(in.Flags) > 0 && sel.UIDValidity != in.Validity {
		out.WriteHeader(409)
		return
	}
	if err := storeGmailFlags(c, in.Flags); err != nil {
		out.WriteHeader(503)
		return
	}
	_ = json.NewEncoder(out).Encode(struct{ Validity uint32 }{sel.UIDValidity})
}

func storeGmailFlags(c *imapclient.Client, flags []gmailFlagChange) error {
	for _, op := range flags {
		for _, v := range []struct {
			flag  imap.Flag
			value *bool
		}{{imap.FlagSeen, op.Read}, {imap.FlagFlagged, op.Flagged}, {imap.FlagAnswered, op.Answered}} {
			if v.value == nil {
				continue
			}
			action := imap.StoreFlagsAdd
			if !*v.value {
				action = imap.StoreFlagsDel
			}
			changes := &imap.StoreFlags{Op: action, Silent: true, Flags: []imap.Flag{v.flag}}
			if err := c.Store(imap.UIDSetNum(op.UID), changes, nil).Close(); err != nil {
				return err
			}
		}
	}
	return nil
}
