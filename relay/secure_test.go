// SPDX-License-Identifier: MIT
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMigrateAndAuthenticate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("PRAGMA journal_mode=WAL;CREATE TABLE documents(name TEXT PRIMARY KEY,rev TEXT NOT NULL,content BLOB NOT NULL,saved INTEGER NOT NULL)"); e != nil {
		t.Fatal(e)
	}
	secret := []byte("unique test mailbox value")
	doc := []byte("{\"note\":\"" + strings.Repeat(string(secret), 32000) + "\"}")
	tag := fmt.Sprintf("\"%x\"", sha256.Sum256(doc))
	for _, name := range []string{"preferences", "mailbox"} {
		if _, e = db.Exec("INSERT INTO documents VALUES(?,?,?,123)", name, tag, doc); e != nil {
			t.Fatal(e)
		}
	}
	if e = db.Close(); e != nil {
		t.Fatal(e)
	}
	key := bytes.Repeat([]byte{23}, 32)
	s, e := openStorage(path, key)
	if e != nil {
		t.Fatal(e)
	}
	tx, e := s.db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"preferences", "mailbox"} {
		rev, b, err := s.readDoc(t.Context(), tx, name)
		if err != nil || rev != tag || !bytes.Equal(b, doc) {
			t.Fatal("migration lost data", err)
		}
	}
	tx.Rollback()
	if e = s.putMail("message", secret); e != nil {
		t.Fatal(e)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, e := os.ReadFile(path + suffix)
		if e != nil && !os.IsNotExist(e) {
			t.Fatal(e)
		}
		if bytes.Contains(data, secret) {
			t.Fatal("plaintext persisted", suffix)
		}
	}
	a, b := s.seal("item", secret), s.seal("item", secret)
	if bytes.Equal(a, b) {
		t.Fatal("repeated ciphertext")
	}
	if _, e = s.unseal("other", a); e == nil {
		t.Fatal("substituted item")
	}
	a[len(a)-1] ^= 1
	if _, e = s.unseal("item", a); e == nil {
		t.Fatal("undetected tampering")
	}
	if _, e = s.db.Exec("UPDATE documents SET content=? WHERE name='mailbox'", doc); e != nil {
		t.Fatal(e)
	}
	tx, e = s.db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	_, _, e = s.readDoc(t.Context(), tx, "mailbox")
	tx.Rollback()
	if e == nil {
		t.Fatal("accepted plaintext downgrade")
	}
	if e = s.db.Close(); e != nil {
		t.Fatal(e)
	}
	if _, e = openStorage(path, make([]byte, 32)); !errors.Is(e, errSealed) {
		t.Fatal("wrong key accepted", e)
	}
	s, e = openStorage(path, key)
	if e != nil {
		t.Fatal(e)
	}
	defer s.db.Close()
	data, e := s.getMail("message")
	if e != nil || !bytes.Equal(secret, data) {
		t.Fatal("restart failed", e)
	}
}
func TestKeyFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "test.key")
	t.Setenv("MAIL_KEY_FILE", file)
	if _, e := loadKey(""); e == nil {
		t.Fatal("missing key accepted")
	}
	for _, size := range []int{12, 64} {
		if e := os.WriteFile(file, []byte(strings.Repeat("a", size)+"\n"), 0600); e != nil {
			t.Fatal(e)
		}
		data, e := loadKey("")
		if (size == 64) != (e == nil && len(data) == 32) {
			t.Fatal("key validation", size, e)
		}
	}
}
func mailCall(t *testing.T, s *relay, path, body string, want int) []byte {
	t.Helper()
	method := "POST"
	if path == "status" {
		method = "GET"
	}
	req := httptest.NewRequest(method, s.origin+"/store/gmail-"+path, strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
	req.Header.Set("X-Personal-Mail", "1")
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != want || rec.Header().Get("X-Mail-Storage") != "aes-gcm-v1" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s %d expected %d", path, rec.Code, want)
	}
	return rec.Body.Bytes()
}

type auditConn struct {
	net.Conn
	log *audit
}
type audit struct{ examines, headers, bodies, writes atomic.Int32 }

func (a auditConn) Write(data []byte) (int, error) {
	line := string(data)
	switch {
	case strings.Contains(line, " EXAMINE "):
		a.log.examines.Add(1)
	case strings.Contains(line, "BODY.PEEK[HEADER.FIELDS"):
		a.log.headers.Add(1)
	case strings.Contains(line, "BODY.PEEK[]"):
		a.log.bodies.Add(1)
	case strings.Contains(line, " SELECT "), strings.Contains(line, " STORE "), strings.Contains(line, " EXPUNGE"), strings.Contains(line, "BODY["):
		a.log.writes.Add(1)
	}
	return a.Conn.Write(data)
}
func TestReadOnlySyncAndResume(t *testing.T) {
	s, _ := fixture(t)
	var log audit
	s.mailDial = func(_ context.Context, dst string) (net.Conn, error) {
		if dst != s.imap {
			return nil, errInbox
		}
		a, b := net.Pipe()
		go fake(b, true)
		return auditConn{a, &log}, nil
	}
	const email = "{\"Email\":\"test@example.org\"}"
	const auth = "{\"Email\":\"test@example.org\",\"Password\":\"abcdefghijklmnop\"}"
	const item = "{\"Email\":\"test@example.org\",\"Validity\":42,\"UID\":72}"
	mailCall(t, s, "index", email, 204)
	data := mailCall(t, s, "start", auth, 200)
	var idx index
	if e := json.Unmarshal(data, &idx); e != nil || idx.Validity != 42 || len(idx.Rows) != 1 || !bytes.Contains(idx.Rows[0].Header, []byte("Friday meeting")) {
		t.Fatal("invalid index", e)
	}
	until := time.Now().Add(3 * time.Second)
	for !bytes.Contains(mailCall(t, s, "status", "", 200), []byte("Up to date")) {
		if time.Now().After(until) {
			t.Fatal("worker did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	mailCall(t, s, "start", auth, 200)
	if log.examines.Load() != 2 || log.headers.Load() != 1 || log.bodies.Load() != 1 || log.writes.Load() != 0 {
		t.Fatal("second refresh must recheck flags only", log.examines.Load(), log.headers.Load(), log.bodies.Load(), log.writes.Load())
	}
	mailCall(t, s, "stop", "", 204)
	if !bytes.Equal(bytes.TrimSpace(data), mailCall(t, s, "index", email, 200)) {
		t.Fatal("index reload failed")
	}
	if !bytes.Contains(mailCall(t, s, "message", item, 200), []byte("Can you join")) {
		t.Fatal("message reload failed")
	}
	mailCall(t, s, "message", strings.Replace(item, "42", "43", 1), 409)
	mailCall(t, s, "index", strings.Replace(email, "test", "other", 1), 204)
}
func TestStopInterruptsGreeting(t *testing.T) {
	s, _ := fixture(t)
	arrived := make(chan struct{})
	s.mailDial = func(_ context.Context, _ string) (net.Conn, error) {
		a, b := net.Pipe()
		close(arrived)
		go func() { defer b.Close(); _, _ = b.Read(make([]byte, 1)) }()
		return a, nil
	}
	w, _ := s.startGmail(login{"test@example.org", "unused"})
	<-arrived
	go s.gmail.stop()
	select {
	case <-w.finished:
	case <-time.After(2 * time.Second):
		t.Fatal("stop stuck")
	}
}

// Several metadata pages, header batches, and a foreground refresh while the
// downloader is rate-limited. A larger synthetic mailbox is available for soak tests.
func TestPagedInbox(t *testing.T) {
	n := 1001
	if os.Getenv("MAIL_SOAK") == "1" {
		n = 9100
	}
	s, _ := fixture(t)
	var headerCalls, bodyCalls atomic.Int32
	s.mailDial = func(_ context.Context, dst string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			input := bufio.NewScanner(b)
			out := bufio.NewWriter(b)
			b.SetDeadline(time.Now().Add(60 * time.Second))
			fmt.Fprint(b, "* OK Fake IMAP ready\r\n")
			for input.Scan() {
				fields := strings.Fields(input.Text())
				if len(fields) < 2 {
					return
				}
				switch fields[1] {
				case "LOGIN":
				case "CAPABILITY":
					fmt.Fprint(out, "* CAPABILITY IMAP4rev1\r\n")
				case "EXAMINE":
					fmt.Fprintf(out, "* %d EXISTS\r\n* OK [UIDVALIDITY 7] epoch\r\n", n)
				case "FETCH":
					var lo, hi int
					fmt.Sscanf(fields[2], "%d:%d", &lo, &hi)
					if hi == 0 {
						hi = lo
					}
					for i := lo; i <= hi; i++ {
						fmt.Fprintf(out, "* %d FETCH (UID %d FLAGS (\\Seen) RFC822.SIZE 8)\r\n", i, i)
					}
				case "UID":
					if len(fields) < 5 || fields[2] != "FETCH" {
						return
					}
					var lo, hi int
					fmt.Sscanf(fields[3], "%d:%d", &lo, &hi)
					if hi == 0 {
						hi = lo
					}
					if strings.Contains(input.Text(), "BODY.PEEK[HEADER.FIELDS") {
						headerCalls.Add(1)
						for i := lo; i <= hi; i++ {
							h := fmt.Sprintf("Subject: Example %d\r\nMessage-ID: <%d@example.org>\r\n\r\n", i, i)
							fmt.Fprintf(out, "* %d FETCH (UID %d BODY[HEADER.FIELDS (SUBJECT MESSAGE-ID)] {%d}\r\n%s)\r\n", i, i, len(h), h)
						}
					} else if strings.Contains(input.Text(), "BODY.PEEK[]") {
						bodyCalls.Add(1)
						fmt.Fprintf(out, "* %d FETCH (UID %d BODY[] {8}\r\nexample!)\r\n", lo, lo)
					} else {
						return
					}
				default:
					return
				}
				fmt.Fprintf(out, "%s OK completed\r\n", fields[0])
				if out.Flush() != nil {
					return
				}
			}
		}()
		return a, nil
	}
	const auth = "{\"Email\":\"test@example.org\",\"Password\":\"abcdefghijklmnop\"}"
	data := mailCall(t, s, "start", auth, 200)
	var idx index
	if e := json.Unmarshal(data, &idx); e != nil || len(idx.Rows) != n || int(idx.Rows[0].UID) != n || idx.Rows[n-1].UID != 1 {
		t.Fatal("incomplete index", e)
	}
	if !bytes.Contains(idx.Rows[0].Header, []byte(fmt.Sprintf("Example %d\r\n", n))) {
		t.Fatal("mismatched UID and headers")
	}
	mailCall(t, s, "start", auth, 200)
	if headerCalls.Load() != int32((n+199)/200) || bodyCalls.Load() != 1 {
		t.Fatal("refresh bypassed cache or throttle", headerCalls.Load(), bodyCalls.Load())
	}
	item := fmt.Sprintf("{\"Email\":\"test@example.org\",\"Validity\":7,\"UID\":1}")
	if string(mailCall(t, s, "message", item, 200)) != "example!" || bodyCalls.Load() != 2 {
		t.Fatal("foreground retrieval unavailable")
	}
	mailCall(t, s, "stop", "", 204)
}
