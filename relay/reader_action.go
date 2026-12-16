// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
)

// A reader token can inspect recipients. Only a fresh signature by the
// enrolled phone can change a message or submit a reviewed draft.
type phoneAction struct {
	Action, ID, Nonce, From, To, Cc, Subject, Text string
	Bcc                                            string            `json:",omitempty"`
	Attachments                                    []phoneAttachment `json:",omitempty"`
	At                                             int64
}
type phoneSource struct {
	email string
	epoch uint32
	entry entry
	local uint64
}
type phoneChange struct {
	Local           uint64
	Important, Read *bool
	Trash           bool
}

func (s *storage) phoneSource(ctx context.Context, id string) (phoneSource, int) {
	var src phoneSource
	mb, _, _, err := s.readerDocs(ctx)
	if err != nil || len(mb.Accounts) != 1 {
		return src, 409
	}
	a := mb.Accounts[0]
	src.email = a.Email
	if canonicalEmailAddress(a.Email) == "" {
		return src, 409
	}
	if id == "" {
		return src, 200
	}
	if len(id) != 64 {
		return src, 400
	}
	key := accountID(a.Email)
	idx, err := s.completeIndex(ctx, key)
	if err != nil {
		return src, 503
	}
	src.epoch = idx.Validity
	var inbox uint64
	allowed := map[uint64]bool{}
	for _, f := range mb.Folders {
		if f.Account != a.ID {
			continue
		}
		if f.Kind == "inbox" {
			if f.UIDValidity != idx.Validity || inbox != 0 {
				return src, 409
			}
			inbox = f.ID
		}
		if f.Kind == "inbox" || f.Kind == "custom" || f.Kind == "archive" {
			allowed[f.ID] = true
		}
	}
	if inbox == 0 {
		return src, 409
	}
	for _, r := range idx.Rows {
		if fingerprint([]byte("reader/"+bodyID(key, idx.Validity, r.UID))) == id {
			src.entry = r
			break
		}
	}
	uid := uint32(src.entry.UID)
	if uid == 0 || hasDraftFlag(src.entry.Flags) {
		return src, 404
	}
	if mb.filing.Key == key && mb.filing.Epoch == idx.Validity && mb.filing.Actions[uid].Trash {
		return src, 404
	}
	for _, m := range mb.Messages {
		if m != nil && m.Account == a.ID && m.Folder == inbox && m.UID == uid {
			if m.Draft {
				return src, 404
			}
			src.local = m.ID
		}
	}
	for _, p := range mb.Pending {
		for _, op := range []*source{p.Move, p.Delete} {
			if op == nil || op.Account != a.ID || op.UID != uid || !strings.EqualFold(op.From, "INBOX") {
				continue
			}
			m := mb.Messages[op.Message]
			if op == p.Delete || m == nil || m.Account != a.ID || m.Draft || !allowed[m.Folder] {
				return src, 404
			}
			src.local = m.ID
		}
	}
	return src, 200
}

func replyRecipients(h mail.Header, owner string) (string, string) {
	seen := map[string]bool{strings.ToLower(owner): true}
	var to, cc []string
	add := func(name string, out *[]string) {
		for _, v := range h[name] {
			list, err := mail.ParseAddressList(v)
			if err != nil {
				continue
			}
			for _, a := range list {
				email := canonicalEmailAddress(a.Address)
				if email != "" && !seen[email] && len(seen) <= gmailSendMaxRecipients {
					seen[email] = true
					*out = append(*out, a.Address)
				}
			}
		}
	}
	if len(h["Reply-To"]) > 0 {
		add("Reply-To", &to)
	} else {
		add("From", &to)
	}
	if len(to) == 0 {
		add("To", &to)
	} else {
		add("To", &cc)
	}
	add("Cc", &cc)
	return strings.Join(to, ", "), strings.Join(cc, ", ")
}

func sourceHeader(src phoneSource) mail.Header {
	if m, e := mail.ReadMessage(bytes.NewReader(src.entry.Header)); e == nil {
		return m.Header
	}
	return mail.Header{}
}

// Consume each device operation once, before contacting Gmail. Even a relay
// restart or an uncertain network response must never resend a draft.
func (s *storage) claimPhone(ctx context.Context, device string, in phoneAction) int {
	now := time.Now().Unix()
	if in.At < now-300 || in.At > now+300 || len(in.Nonce) != 32 {
		return 409
	}
	if _, err := hex.DecodeString(in.Nonce); err != nil {
		return 400
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 503
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS phone_receipts (id TEXT PRIMARY KEY, expires INTEGER NOT NULL)"); err != nil {
		return 503
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM phone_receipts WHERE expires<?", now); err != nil {
		return 503
	}
	res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO phone_receipts VALUES(?,?)", fingerprint([]byte(device+"/"+in.Nonce)), in.At+600)
	if err != nil {
		return 503
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return 409
	}
	if tx.Commit() != nil {
		return 503
	}
	return 200
}
func (s *relay) readerAction(w http.ResponseWriter, r *http.Request, device *readerDevice) {
	if device == nil || s.store == nil || !s.sealedReady() {
		w.WriteHeader(403)
		return
	}
	// Bound memory before decoding signed messages that may carry files.
	select {
	case s.documentSlots <- struct{}{}:
		defer func() { <-s.documentSlots }()
	default:
		w.WriteHeader(429)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, phoneActionBodyLimit))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			w.WriteHeader(413)
			return
		}
		w.WriteHeader(400)
		return
	}
	var in phoneAction
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if !utf8.Valid(raw) || dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
		w.WriteHeader(400)
		return
	}
	sending := false
	switch in.Action {
	case "new", "reply", "replyAll", "forward":
		sending = true
	case "prepare", "read", "unread", "important", "unimportant", "trash":
	default:
		w.WriteHeader(400)
		return
	}
	if in.Action != "prepare" {
		sig, err := base64.StdEncoding.Strict().DecodeString(r.Header.Get("X-Action-Signature"))
		h := sha256.New()
		h.Write([]byte("MailCraft action v1\n"))
		h.Write([]byte(s.origin))
		h.Write([]byte("\n"))
		h.Write([]byte(device.id))
		h.Write([]byte("\n"))
		h.Write(raw)
		digest := h.Sum(nil)
		if err != nil || !ecdsa.VerifyASN1(device.key, digest, sig) {
			w.WriteHeader(403)
			return
		}
		if (in.Action == "new") != (in.ID == "") {
			w.WriteHeader(400)
			return
		}
	}
	if !sending && (in.Bcc != "" || len(in.Attachments) > 0) {
		w.WriteHeader(400)
		return
	}
	ctx := r.Context()
	src, status := s.store.phoneSource(ctx, in.ID)
	if status != 200 {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	g := s.activeSender()
	configured := g != nil && g.complete() && strings.EqualFold(g.sender, src.email)
	if in.Action == "prepare" {
		to, cc := replyRecipients(sourceHeader(src), src.email)
		json.NewEncoder(w).Encode(map[string]any{"From": src.email, "To": to, "Cc": cc, "Ready": configured})
		return
	}
	if status = s.store.claimPhone(ctx, device.id, in); status != 200 {
		w.WriteHeader(status)
		return
	}
	switch in.Action {
	case "new", "reply", "replyAll", "forward":
		if !configured {
			w.WriteHeader(428)
			return
		}
		mimeBody, e := composePhone(in, src)
		if e != nil {
			if errors.Is(e, errPhoneTooLarge) {
				w.WriteHeader(413)
				return
			}
			w.WriteHeader(422)
			return
		}
		g.sendValidated(w, r, mimeBody)
		return
	case "read", "unread", "trash":
		s.gmail.mu.Lock()
		worker := s.gmail.run
		s.gmail.mu.Unlock()
		if worker == nil || worker.ctx == nil || worker.ctx.Err() != nil || worker.auth.Email != src.email {
			w.WriteHeader(428)
			return
		}
		if n := s.store.currentMessage(ctx, accountID(src.email), src.epoch, src.entry.UID); n != 200 {
			w.WriteHeader(n)
			return
		}
		if in.Action == "trash" {
			status = s.moveUIDToTrash(ctx, worker, src.epoch, src.entry.UID)
		} else {
			status = s.phoneRead(ctx, worker, src, in.Action == "read")
		}
		if status != 200 {
			w.WriteHeader(status)
			return
		}
		defer s.requestWorkerRefresh(worker)
	}
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if n := s.store.savePhoneChange(save, src, in.Action); n != 200 {
		w.WriteHeader(n)
		return
	}
	json.NewEncoder(w).Encode(map[string]bool{"OK": true})
}

func (s *relay) phoneRead(parent context.Context, w *worker, src phoneSource, read bool) int {
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	stop := context.AfterFunc(w.ctx, cancel)
	defer stop()
	c, sel, e := s.openGmailInbox(ctx, w.auth, false)
	if e != nil {
		return 503
	}
	defer c.Close()
	abort := context.AfterFunc(ctx, func() { c.Close() })
	defer abort()
	if sel.UIDValidity != src.epoch {
		return 409
	}
	rows, e := c.Fetch(imap.UIDSetNum(src.entry.UID), &imap.FetchOptions{UID: true}).Collect()
	if e != nil {
		return http.StatusServiceUnavailable
	}
	if len(rows) == 0 {
		s.requestWorkerRefresh(w)
		return http.StatusGone
	}
	if len(rows) != 1 || rows[0].UID != src.entry.UID {
		return http.StatusConflict
	}
	if storeGmailFlags(c, []gmailFlagChange{{Folder: "INBOX", UID: src.entry.UID, Read: &read}}) != nil {
		return 503
	}
	return 200
}
func (s *storage) savePhoneChange(ctx context.Context, src phoneSource, action string) int {
	s.pageMu.Lock()
	defer s.pageMu.Unlock()
	key := accountID(src.email)
	uid := uint32(src.entry.UID)
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return 503
	}
	defer tx.Rollback()
	_, data, e := s.readDoc(ctx, tx, "mailbox")
	if e != nil || mailboxAccount(data) != key {
		return 409
	}
	doc, e := parseDoc(data)
	if e != nil || len(doc.inbox) != 1 {
		return 409
	}
	for _, box := range doc.inbox {
		if box.UIDValidity != src.epoch {
			return 409
		}
	}
	m, has := doc.byUID[uid]
	if has && (m.ID == 0 || m.Draft) || (src.local != 0 && src.local != m.ID) {
		return 409
	}
	_, raw, e := s.readDoc(ctx, tx, filingKey)
	if e != nil {
		return 503
	}
	b, e := loadBook(raw, key, src.epoch)
	if e != nil {
		return 503
	}
	if b.Actions == nil {
		b.Actions = map[uint32]phoneChange{}
	}
	change := b.Actions[uid]
	if change.Trash {
		return 404
	}
	change.Local = m.ID
	switch action {
	case "important", "unimportant":
		v := action == "important"
		change.Important = &v
	case "read", "unread":
		v := action == "read"
		change.Read = &v
	case "trash":
		change = phoneChange{Local: m.ID, Trash: true}
		delete(b.Choices, uid)
	default:
		return 400
	}
	b.Actions[uid] = change
	if s.saveBook(ctx, tx, b) != nil || tx.Commit() != nil {
		return 503
	}
	return 200
}
