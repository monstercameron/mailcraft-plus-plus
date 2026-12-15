// SPDX-License-Identifier: MIT
package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func fixture(t *testing.T) (*relay, *httptest.Server) {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(nil)
	s, err := newRelay(root, "http://"+ts.Listener.Addr().String(), "")
	if err != nil {
		t.Fatal(err)
	}
	s.store, err = openStorage(filepath.Join(root, "data", "test.sqlite"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	ts.Config.Handler = s
	ts.Start()
	t.Cleanup(func() { ts.Close(); s.gmail.stop(); s.store.db.Close() })
	return s, ts
}

func TestStorage(t *testing.T) {
	s, _ := fixture(t)
	do := func(method, key, tag, pre, post, body string, want int) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, s.origin+"/store/"+key, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
		req.Header.Set("X-Personal-Mail", "1")
		req.Header.Set("Origin", s.origin)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("If-Match", tag)
		req.Header.Set("X-Prefix", pre)
		req.Header.Set("X-Suffix", post)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s expected %d got %d", method, key, want, w.Code)
		}
		return w
	}
	r := do("GET", "mailbox", "", "", "", "", 204)
	v0 := r.Header().Get("ETag")
	r = do("PATCH", "mailbox", v0, "0", "0", `{"subject":"hi"}`, 204)
	v := r.Header().Get("ETag")
	do("PATCH", "mailbox", v0, "0", "0", `{"old":true}`, 412)
	do("PATCH", "mailbox", v, "1000", "0", "", 400)
	do("PATCH", "mailbox", v, "0", "0", "[", 422)
	do("PATCH", "mailbox", v, "12", "2", "héllo", 204)
	do("PATCH", "preferences", v0, "0", "0", "{}", 204)
	if err := s.store.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := openStorage(filepath.Join(s.root, "data", "test.sqlite"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s.store = db
	if got := do("GET", "mailbox", "", "", "", "", 200).Body.String(); got != `{"subject":"héllo"}` {
		t.Fatalf("readback %q", got)
	}
	do("GET", "other", "", "", "", "", 404)
}

func TestGuards(t *testing.T) {
	s, _ := fixture(t)
	if _, err := newRelay(".", "https://mail.example", ""); err == nil {
		t.Fatal("unenforced password")
	}
	if _, err := upstream("http://public.example/", ""); err == nil {
		t.Fatal("clear text")
	}
	for _, route := range []string{"/tunnel/imap", "/tunnel/smtp", "/tunnel/llm", "/tunnel/jev", "/store/mailbox", "/store/gmail-start", "/store/gmail-status", "/store/gmail-index", "/store/gmail-message", "/store/gmail-trash", "/store/gmail-stop"} {
		for _, bad := range []string{"session", "origin", "host"} {
			req := httptest.NewRequest("POST", s.origin+route, nil)
			req.Header.Set("Origin", s.origin)
			req.Header.Set("X-Personal-Mail", "1")
			if bad != "session" {
				req.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
			}
			if bad == "origin" {
				req.Header.Set("Origin", "https://untrusted.example")
			}
			if bad == "host" {
				req.Host = "untrusted.example"
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			if w.Code != 403 {
				t.Errorf("%s %s %d", route, bad, w.Code)
			}
		}
	}
}

func TestBinaryTunnels(t *testing.T) {
	s, ts := fixture(t)
	for _, kind := range []string{"imap", "smtp"} {
		upstream := make(chan string, 1)
		s.mailDial = func(_ context.Context, dst string) (net.Conn, error) {
			a, b := net.Pipe()
			upstream <- dst
			go func() { defer b.Close(); _, _ = io.Copy(b, b) }()
			return a, nil
		}
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/tunnel/"+kind, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {ts.URL}, "Cookie": {"inbox_session=" + s.session}}})
		if err != nil {
			t.Fatal(err)
		}
		got := <-upstream
		if (kind == "imap" && got != "imap.gmail.com:993") || (kind == "smtp" && got != "smtp.gmail.com:465") {
			t.Fatal(got)
		}
		raw := []byte{0, 1, 13, 10, 255, 128}
		if err = ws.Write(ctx, websocket.MessageBinary, raw); err != nil {
			t.Fatal(err)
		}
		typ, out, err := ws.Read(ctx)
		if err != nil || typ != websocket.MessageBinary || !bytes.Equal(raw, out) {
			t.Fatal(typ, out, err)
		}
		ws.CloseNow()
	}
}

func TestProviderHeaders(t *testing.T) {
	s, _ := fixture(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mock" || r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != "" {
			t.Error("unexpected upstream headers")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: complete\n\n")
	}))
	defer target.Close()
	s.llm = endpoint{target.URL, "mock"}
	s.jev = s.llm
	for _, kind := range []string{"llm", "jev"} {
		r := httptest.NewRequest("POST", s.origin+"/tunnel/"+kind, strings.NewReader("{}"))
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		if rec.Code != 200 || !rec.Flushed || rec.Body.String() != "data: complete\n\n" {
			t.Fatal("stream", rec.Code)
		}
	}
}

// Local test executable only. No network dial to a mail provider or a model.
func TestBrowserSandbox(t *testing.T) {
	if os.Getenv("MAIL_SANDBOX") != "1" {
		t.Skip("interactive fixture")
	}
	s, err := newRelay("../dist/web", "http://127.0.0.1:8788", "")
	if err != nil {
		t.Fatal(err)
	}
	s.store, err = openStorage(filepath.Join(t.TempDir(), "test.sqlite"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer s.store.db.Close()
	s.mailDial = func(_ context.Context, dst string) (net.Conn, error) {
		a, b := net.Pipe()
		go fake(b, dst == s.imap)
		return a, nil
	}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/jev" {
			fmt.Fprint(w, `{"answers":{"category":{"type":"choice","choice":"action","confidence":0.92},"reply":{"type":"noul","noul":0.97}}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"The meeting is on Friday.\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer model.Close()
	s.llm = endpoint{model.URL, ""}
	s.jev = endpoint{model.URL + "/jev", ""}
	t.Fatal(http.ListenAndServe("127.0.0.1:8788", s))
}

func fake(c net.Conn, imap bool) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Minute))
	msg := "From: Test Team <team@example.org>\r\nTo: Tester <tester@studio.example>\r\nSubject: Friday meeting\r\nDate: Thu, 10 Dec 2026 12:00:00 +0000\r\nMessage-ID: <friday@studio.example>\r\n\r\nCan you join our meeting on Friday?\r\n"
	say := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
	if imap {
		say("* OK Fake IMAP ready")
	} else {
		say("220 Test SMTP ready")
	}
	scan := bufio.NewScanner(c)
	data := false
	for scan.Scan() {
		f := strings.Fields(scan.Text())
		if data {
			if scan.Text() == "." {
				data = false
				say("250 queued")
			}
			continue
		}
		if len(f) < 1 {
			return
		}
		if imap {
			if len(f) < 2 {
				return
			}
			switch f[1] {
			case "AUTHENTICATE", "LOGIN":
			case "CAPABILITY":
				say("* CAPABILITY IMAP4rev1 AUTH=PLAIN")
			case "LOGOUT":
				return
			case "SELECT", "EXAMINE":
				say("* 1 EXISTS")
				say("* OK [UIDVALIDITY 42] UIDs stable")
			case "FETCH":
				if strings.Contains(scan.Text(), "X-GM-MSGID") {
					say(fmt.Sprintf("* 1 FETCH (UID 72 FLAGS () RFC822.SIZE %d X-GM-MSGID 491 X-GM-LABELS ())", len(msg)))
				} else {
					say(fmt.Sprintf("* 1 FETCH (UID 72 FLAGS () RFC822.SIZE %d)", len(msg)))
				}
			case "UID":
				if len(f) > 2 && f[2] == "FETCH" {
					if strings.Contains(scan.Text(), "HEADER.FIELDS") {
						h, _, _ := strings.Cut(msg, "\r\n\r\n")
						h += "\r\n\r\n"
						say(fmt.Sprintf("* 1 FETCH (UID 72 BODY[HEADER.FIELDS (FROM TO SUBJECT)] {%d}", len(h)))
						say(h + ")")
					} else {
						say(fmt.Sprintf("* 1 FETCH (UID 72 FLAGS () BODY[] {%d}", len(msg)))
						say(msg + ")")
					}
				}
			default:
				say(f[0] + " BAD unsupported")
				continue
			}
			say(f[0] + " OK completed")
		} else {
			switch f[0] {
			case "QUIT":
				return
			case "AUTH":
				say("235 OK")
			case "EHLO":
				say("250-test")
				say("250 AUTH PLAIN")
			case "DATA":
				say("354 go ahead")
				data = true
			default:
				say("250 OK")
			}
		}
	}
}
