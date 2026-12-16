// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/emersion/go-imap/v2"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func phoneFixture(t *testing.T, s *relay) (*syntheticIMAP, chan []byte) {
	t.Helper()
	fake := newSyntheticIMAP()
	fake.validity = 7
	fake.inbox = []syntheticMsg{{uid: 1}, {uid: 2}, {uid: 45}}
	s.mailDial = fake.dial
	sent := make(chan []byte, 20)
	google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			json.NewEncoder(w).Encode(map[string]any{"access_token": "fixture", "token_type": "Bearer", "expires_in": 3600, "scope": gmailSendScope + " " + gmailUserEmailScope})
		case "/userinfo":
			json.NewEncoder(w).Encode(map[string]any{"email": "demo@example.org", "verified_email": true})
		case "/send":
			var req struct{ Raw string }
			if json.NewDecoder(r.Body).Decode(&req) != nil {
				w.WriteHeader(400)
				return
			}
			mime, e := base64.RawURLEncoding.DecodeString(req.Raw)
			if e != nil {
				w.WriteHeader(400)
				return
			}
			sent <- mime
			json.NewEncoder(w).Encode(map[string]string{"id": "fixture-message"})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(google.Close)
	configureTestGmailSender(s, google, "demo@example.org")
	return fake, sent
}

func TestSignedPhoneActions(t *testing.T) {
	s, creds := ownerFixture(t)
	readerSeed(t, s)
	fake, sent := phoneFixture(t, s)
	s.gmail.run = &worker{ctx: t.Context(), auth: login{Email: "demo@example.org"}}
	t.Cleanup(func() { s.gmail.run = nil })
	token := readerCall(t, s, "login", "", creds, 204).Header().Get("X-Reader-Token")
	readerCall(t, s, "action", token, "{}", 403)
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	device := &readerDevice{id: "phone", key: &key.PublicKey}
	id := fingerprint([]byte("reader/" + bodyID(accountID("demo@example.org"), 7, imap.UID(1))))
	count := 0
	do := func(action string, code int, signed bool, nonce int) {
		t.Helper()
		in := phoneAction{ID: id, Action: action, At: time.Now().Unix(), Nonce: fmt.Sprintf("%032x", nonce)}
		if action == "reply" || action == "replyAll" || action == "forward" || action == "new" {
			in.From = "demo@example.org"
			in.To = "test@example.org"
			in.Subject = "Re: Test"
			in.Text = "Synthetic response"
			if action == "new" {
				in.ID = ""
			}
		}
		raw, _ := json.Marshal(in)
		if action == "new" {
			// Exercise the Android wire format with a payload above the old 1 MiB limit.
			var msg map[string]any
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatal(err)
			}
			msg["Bcc"] = "audit@example.org"
			msg["Attachments"] = []map[string]string{{
				"Name": "sample.pdf", "Type": "application/pdf",
				"Data": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("test"), 256<<10)),
			}}
			raw, _ = json.Marshal(msg)
		}
		req := httptest.NewRequest("POST", s.origin+"/reader/v1/action", bytes.NewReader(raw))
		if signed {
			digest := sha256.Sum256([]byte("MailCraft action v1\n" + s.origin + "\nphone\n" + string(raw)))
			sig, e := ecdsa.SignASN1(rand.Reader, key, digest[:])
			if e != nil {
				t.Fatal(e)
			}
			req.Header.Set("X-Action-Signature", base64.StdEncoding.EncodeToString(sig))
		}
		w := httptest.NewRecorder()
		s.readerAction(w, req, device)
		if w.Code != code {
			t.Fatalf("%s status %d want %d", action, w.Code, code)
		}
	}
	check := func(read, important bool) {
		t.Helper()
		p, status := s.store.readerPage(t.Context(), readerQuery{View: "inbox"}, "")
		for _, row := range p.Rows {
			if row.ID == id {
				if row.Read != read || row.Important != important {
					t.Fatalf("wrong flags %v %v", row.Read, row.Important)
				}
				return
			}
		}
		t.Fatal("message missing", status)
	}
	do("prepare", 200, false, 0)
	for _, action := range []string{"unimportant", "important", "read", "unread", "reply", "replyAll", "forward", "new", "trash"} {
		count++
		do(action, 403, false, count)
		do(action, 200, true, count)
		if action != "trash" {
			do(action, 409, true, count)
		}
		switch action {
		case "unimportant":
			check(false, false)
		case "important", "unread":
			check(false, true)
		case "read":
			check(true, true)
		}
	}
	if len(sent) != 4 {
		t.Fatal("duplicate or missing delivery", len(sent))
	}
	for i := 0; i < 4; i++ {
		msg, err := mail.ReadMessage(bytes.NewReader(<-sent))
		if err != nil {
			t.Fatal(err)
		}
		if i == 3 {
			if msg.Header.Get("Bcc") != "audit@example.org" || !strings.HasPrefix(msg.Header.Get("Content-Type"), "multipart/mixed") {
				t.Fatal("outbound file or blind copy missing from signed send")
			}
		} else if msg.Header.Get("Bcc") != "" {
			t.Fatal("unexpected blind copy")
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.inbox) != 2 || fake.inbox[0].uid != 2 || fake.inbox[1].uid != 45 {
		t.Fatal("wrong trash target")
	}
	if _, code := s.store.phoneSource(t.Context(), id); code != 404 {
		t.Fatal("trashed message visible")
	}
}
func TestPhoneRecipientsAndThreading(t *testing.T) {
	src := phoneSource{email: "owner@example.org", entry: entry{Header: []byte("From: Alice <alice@example.org>\r\nReply-To: Team <team@example.org>\r\nTo: owner@example.org, Bob <bob@example.org>\r\nCc: bob@example.org, cc@example.org\r\nBcc: secret@example.org\r\nReferences: <root@example.org>\r\nMessage-ID: <parent@example.org>\r\n\r\n")}}
	to, cc := replyRecipients(sourceHeader(src), src.email)
	if to != "team@example.org" || cc != "bob@example.org, cc@example.org" {
		t.Fatal("wrong recipients", to, cc)
	}
	in := phoneAction{Action: "replyAll", From: src.email, To: to, Cc: cc, Subject: "Re: Caf\u00e9", Text: "Test\nresponse"}
	raw, e := composePhone(in, src)
	if e != nil {
		t.Fatal(e)
	}
	msg, e := mail.ReadMessage(bytes.NewReader(raw))
	if e != nil || msg.Header.Get("In-Reply-To") != "<parent@example.org>" || !strings.Contains(msg.Header.Get("References"), "<root@example.org>") || msg.Header.Get("Bcc") != "" {
		t.Fatal("reply metadata")
	}
	in.Action = "forward"
	raw, e = composePhone(in, src)
	if e != nil || bytes.Contains(raw, []byte("References:")) || bytes.Contains(raw, []byte("In-Reply-To:")) {
		t.Fatal("forward inherited thread")
	}
	in.Subject = "test\r\nBcc: secret@example.org"
	if _, e = composePhone(in, src); e == nil {
		t.Fatal("invalid subject accepted")
	}
	in.Subject = "ok"
	in.From = "other@example.org"
	if _, e = composePhone(in, src); e == nil {
		t.Fatal("sender changed")
	}
}
