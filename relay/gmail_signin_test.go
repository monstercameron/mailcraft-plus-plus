// SPDX-License-Identifier: MIT
package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func signinCall(t *testing.T, s *relay, c *http.Cookie, route, body string, want int) {
	t.Helper()
	r := httptest.NewRequest("POST", s.origin+"/store/gmail-"+route, strings.NewReader(body))
	if c != nil {
		r.AddCookie(c)
	}
	r.Header.Set("Origin", s.origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Personal-Mail", "1")
	out := httptest.NewRecorder()
	s.ServeHTTP(out, r)
	if out.Code != want || out.Header().Get("Cache-Control") != "no-store" || bytes.Contains(out.Body.Bytes(), []byte("abcdefghijklmnop")) || bytes.Contains(out.Body.Bytes(), []byte("Password")) {
		t.Fatalf("invalid %s response: %d", route, out.Code)
	}
}

func TestGmailSigninReuse(t *testing.T) {
	s, creds := ownerFixture(t)
	defer s.gmail.stop()
	s.mailDial = func(_ context.Context, host string) (net.Conn, error) {
		if host != "imap.gmail.com:993" {
			return nil, errInbox
		}
		a, b := net.Pipe()
		go fake(b, true)
		return a, nil
	}
	signIn := func() *http.Cookie {
		return ownerRequest(t, s, "/session/login", nil, creds, s.origin, "", 204).Result().Cookies()[0]
	}
	one := signIn()
	const justEmail = `{"Email":"test@example.org"}`
	const first = `{"Email":"test@example.org","Password":"abcdefghijklmnop"}`
	signinCall(t, s, nil, "prepare", first, 403)
	signinCall(t, s, one, "prepare", justEmail, 428)
	signinCall(t, s, one, "prepare", first, 200)
	stored, cipher, err := s.savedGmail()
	if err != nil || stored.Email != "test@example.org" || stored.Password != "abcdefghijklmnop" || bytes.Contains(cipher, []byte(stored.Password)) || bytes.Contains(cipher, []byte(stored.Email)) {
		t.Fatal("credential storage")
	}
	if _, err = s.store.unseal("doc/mailbox/rev", cipher); err == nil {
		t.Fatal("credential opened as a mailbox document")
	}
	ownerRequest(t, s, "/session/lock", one, "", s.origin, "", 204)
	s.resumeGmail()
	s.gmail.mu.Lock()
	w := s.gmail.run
	s.gmail.mu.Unlock()
	if w == nil {
		t.Fatal("did not resume")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, idx := w.status(); idx != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("did not sync after restarting")
		}
		time.Sleep(10 * time.Millisecond)
	}
	two := signIn()
	signinCall(t, s, two, "prepare", `{"Email":"other@example.org"}`, 428)
	signinCall(t, s, two, "prepare", justEmail, 200)
	signinCall(t, s, two, "start", justEmail, 200)
	signinCall(t, s, two, "prepare", `{"Email":"test@example.org","Validity":42,"Flags":[{"folder":"INBOX","uid":72,"read":true,"flagged":false,"answered":true}]}`, 200)
	signinCall(t, s, two, "prepare", `{"Email":"test@example.org","Validity":9,"Flags":[{"folder":"INBOX","uid":72,"read":true}]}`, 409)
	signinCall(t, s, two, "prepare", `{"Email":"test@example.org","Validity":42,"Flags":[{"folder":"other","uid":72,"read":true}]}`, 400)
	signinCall(t, s, two, "prepare", `{"Email":"test@example.org","Host":"other.example.org"}`, 400)
	signinCall(t, s, nil, "stop", "", 403)
	signinCall(t, s, two, "stop", "", 204)
	if s.saveCurrentGmail(w) == nil {
		t.Fatal("stale worker restored a forgotten credential")
	}
	signinCall(t, s, two, "prepare", justEmail, 428)
	s.resumeGmail()
	if s.gmail.run != nil {
		t.Fatal("reconnected after forget")
	}
	signinCall(t, s, two, "start", first, 200)
	if _, _, err = s.savedGmail(); err != nil {
		t.Fatal("legacy sign-in did not persist")
	}
}

func TestGmailSigninFailureAndReplacement(t *testing.T) {
	s, creds := ownerFixture(t)
	c := ownerRequest(t, s, "/session/login", nil, creds, s.origin, "", 204).Result().Cookies()[0]
	a := login{"test@example.org", "abcdefghijklmnop"}
	if s.saveGmail(a) != nil {
		t.Fatal("save")
	}
	s.mailDial = func(context.Context, string) (net.Conn, error) { return nil, context.DeadlineExceeded }
	signinCall(t, s, c, "prepare", `{"Email":"test@example.org"}`, 503)
	s.mailDial = func(context.Context, string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			b.SetDeadline(time.Now().Add(4 * time.Second))
			fmt.Fprint(b, "* OK mock IMAP\r\n")
			scan := bufio.NewScanner(b)
			for scan.Scan() {
				fields := strings.Fields(scan.Text())
				if len(fields) < 2 {
					return
				}
				if fields[1] == "LOGIN" {
					fmt.Fprintf(b, "%s NO [UNAVAILABLE] try later\r\n", fields[0])
					return
				}
				fmt.Fprintf(b, "%s OK done\r\n", fields[0])
			}
		}()
		return a, nil
	}
	signinCall(t, s, c, "prepare", `{"Email":"test@example.org"}`, 503)
	orig := s.origin
	s.origin = "https://elsewhere.example.org"
	if _, _, err := s.savedGmail(); !errors.Is(err, errSealed) {
		t.Fatal("cross-origin reuse")
	}
	s.origin = orig
	srv := newSyntheticIMAP()
	srv.rejectLogin = true
	s.mailDial = srv.dial
	signinCall(t, s, c, "prepare", `{"Email":"test@example.org","Password":"xxxxxxxxxxxxxxxx"}`, 422)
	if v, _, err := s.savedGmail(); err != nil || v != a {
		t.Fatal("failure replaced or erased working credential")
	}
	signinCall(t, s, c, "prepare", `{"Email":"test@example.org"}`, 422)
	if _, _, err := s.savedGmail(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("refused password still stored")
	}
	if s.saveGmail(a) != nil {
		t.Fatal("save")
	}
	_, _ = s.store.db.Exec("UPDATE gmail_signin SET content=randomblob(128)")
	signinCall(t, s, c, "prepare", `{"Email":"test@example.org"}`, 428)
}
