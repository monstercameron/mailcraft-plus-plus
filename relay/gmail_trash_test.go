// SPDX-License-Identifier: MIT
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

type syntheticMsg struct {
	uid   imap.UID
	flags []string
	raw   string
}

type syntheticMailbox struct {
	name  string
	attrs string
}

type syntheticIMAP struct {
	mu          sync.Mutex
	validity    uint32
	caps        string
	mailboxes   []syntheticMailbox
	inbox       []syntheticMsg
	trash       []syntheticMsg
	commands    []string
	rejectLogin bool
	rejectMove  bool
	failAfter   int
	dials       int
}

func newSyntheticIMAP() *syntheticIMAP {
	return &syntheticIMAP{
		validity: 77,
		caps:     "IMAP4rev1 MOVE SPECIAL-USE LIST-EXTENDED UIDPLUS",
		mailboxes: []syntheticMailbox{
			{name: "INBOX", attrs: `\HasNoChildren`},
			{name: "[Gmail]", attrs: `\Noselect \HasChildren`},
			{name: "[Gmail]/All Mail", attrs: `\HasNoChildren \All`},
			{name: "[Gmail]/Bin", attrs: `\HasNoChildren \Trash`},
		},
		inbox: []syntheticMsg{
			{
				uid:   101,
				flags: []string{`\Seen`},
				raw:   "From: Alice <alice@example.org>\r\nTo: Owner <owner@example.org>\r\nSubject: Keep One\r\nMessage-ID: <keep1@example.org>\r\nDate: Mon, 14 Dec 2026 10:00:00 +0000\r\n\r\nFirst body\r\n",
			},
			{
				uid:   202,
				flags: []string{`\Flagged`},
				raw:   "From: Bob <bob@example.org>\r\nTo: Owner <owner@example.org>\r\nSubject: Trash Target\r\nMessage-ID: <target@example.org>\r\nDate: Mon, 14 Dec 2026 11:00:00 +0000\r\n\r\nSecond body\r\n",
			},
			{
				uid:   303,
				flags: nil,
				raw:   "From: Carol <carol@example.org>\r\nTo: Owner <owner@example.org>\r\nSubject: Keep Two\r\nMessage-ID: <keep2@example.org>\r\nDate: Mon, 14 Dec 2026 12:00:00 +0000\r\n\r\nThird body\r\n",
			},
		},
	}
}

func (f *syntheticIMAP) dial(_ context.Context, _ string) (net.Conn, error) {
	f.mu.Lock()
	f.dials++
	fail := f.failAfter > 0 && f.dials > f.failAfter
	f.mu.Unlock()
	if fail {
		return nil, errors.New("synthetic dial unavailable")
	}
	a, b := net.Pipe()
	go f.serve(b)
	return a, nil
}

func (f *syntheticIMAP) recordedCommands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.commands))
	copy(out, f.commands)
	return out
}

func (f *syntheticIMAP) serve(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	say := func(line string) { _, _ = fmt.Fprintf(c, "%s\r\n", line) }
	say("* OK Synthetic IMAP ready")
	scan := bufio.NewScanner(c)
	selectedRW := false
	for scan.Scan() {
		line := scan.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return
		}
		tag := fields[0]
		cmd := strings.ToUpper(fields[1])
		f.mu.Lock()
		f.commands = append(f.commands, line)
		f.mu.Unlock()
		switch cmd {
		case "CAPABILITY":
			f.mu.Lock()
			caps := f.caps
			f.mu.Unlock()
			say("* CAPABILITY " + caps)
			say(tag + " OK CAPABILITY completed")
		case "LOGIN":
			f.mu.Lock()
			reject := f.rejectLogin
			f.mu.Unlock()
			if reject {
				say(tag + " NO [AUTHENTICATIONFAILED] Invalid credentials")
			} else {
				say(tag + " OK LOGIN completed")
			}
		case "LIST":
			f.mu.Lock()
			boxes := append([]syntheticMailbox(nil), f.mailboxes...)
			f.mu.Unlock()
			for _, b := range boxes {
				say(fmt.Sprintf(`* LIST (%s) "/" %q`, b.attrs, b.name))
			}
			say(tag + " OK LIST completed")
		case "EXAMINE", "SELECT":
			selectedRW = cmd == "SELECT"
			f.mu.Lock()
			count := len(f.inbox)
			val := f.validity
			f.mu.Unlock()
			say(fmt.Sprintf("* %d EXISTS", count))
			say(fmt.Sprintf("* OK [UIDVALIDITY %d] UIDs valid", val))
			say(tag + " OK completed")
		case "FETCH":
			f.mu.Lock()
			msgs := append([]syntheticMsg(nil), f.inbox...)
			f.mu.Unlock()
			sort.Slice(msgs, func(i, j int) bool { return msgs[i].uid < msgs[j].uid })
			for i, m := range msgs {
				say(fmt.Sprintf("* %d FETCH (UID %d FLAGS (%s) RFC822.SIZE %d)", i+1, m.uid, strings.Join(m.flags, " "), len(m.raw)))
			}
			say(tag + " OK FETCH completed")
		case "UID":
			if len(fields) < 4 {
				say(tag + " BAD invalid UID command")
				continue
			}
			sub := strings.ToUpper(fields[2])
			switch sub {
			case "FETCH":
				setSpec := fields[3]
				wanted := parseUIDList(setSpec)
				f.mu.Lock()
				msgs := append([]syntheticMsg(nil), f.inbox...)
				f.mu.Unlock()
				sort.Slice(msgs, func(i, j int) bool { return msgs[i].uid < msgs[j].uid })
				wantsHeader := strings.Contains(strings.ToUpper(line), "HEADER.FIELDS")
				wantsBody := strings.Contains(strings.ToUpper(line), "BODY.PEEK[]") || strings.Contains(strings.ToUpper(line), "BODY[]")
				for i, m := range msgs {
					if !wanted[m.uid] {
						continue
					}
					if wantsHeader {
						h, _, _ := strings.Cut(m.raw, "\r\n\r\n")
						h += "\r\n\r\n"
						say(fmt.Sprintf("* %d FETCH (UID %d BODY[HEADER.FIELDS (FROM TO CC DATE SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES CONTENT-TYPE REPLY-TO AUTO-SUBMITTED PRECEDENCE LIST-ID LIST-UNSUBSCRIBE X-AUTO-RESPONSE-SUPPRESS)] {%d}", i+1, m.uid, len(h)))
						say(h + ")")
					} else if wantsBody {
						say(fmt.Sprintf("* %d FETCH (UID %d BODY[] {%d}", i+1, m.uid, len(m.raw)))
						say(m.raw + ")")
					} else {
						say(fmt.Sprintf("* %d FETCH (UID %d)", i+1, m.uid))
					}
				}
				say(tag + " OK UID FETCH completed")
			case "STORE":
				if !selectedRW || len(fields) < 6 {
					say(tag + " BAD invalid store")
					continue
				}
				uid, _ := strconv.Atoi(fields[3])
				f.mu.Lock()
				for i := range f.inbox {
					if int(f.inbox[i].uid) == uid && strings.Contains(line, `\Seen`) {
						if strings.HasPrefix(fields[4], "+") {
							f.inbox[i].flags = []string{`\Seen`}
						} else {
							f.inbox[i].flags = nil
						}
					}
				}
				f.mu.Unlock()
				say(tag + " OK UID STORE completed")
			case "MOVE":
				if !selectedRW {
					say(tag + " NO mailbox is read-only")
					continue
				}
				f.mu.Lock()
				reject := f.rejectMove
				f.mu.Unlock()
				if reject {
					say(tag + " NO move refused")
					continue
				}
				uidNum, err := strconv.ParseUint(fields[3], 10, 32)
				if err != nil {
					say(tag + " BAD expected single UID")
					continue
				}
				targetUID := imap.UID(uidNum)
				dest := strings.TrimSpace(line[strings.Index(line, fields[3])+len(fields[3]):])
				dest = strings.Trim(dest, `"`)
				f.mu.Lock()
				validDest := false
				for _, b := range f.mailboxes {
					if b.name == dest {
						validDest = true
						break
					}
				}
				moved := false
				if validDest {
					next := make([]syntheticMsg, 0, len(f.inbox))
					for _, m := range f.inbox {
						if m.uid == targetUID {
							f.trash = append(f.trash, m)
							moved = true
							continue
						}
						next = append(next, m)
					}
					f.inbox = next
				}
				f.mu.Unlock()
				if !validDest || !moved {
					say(tag + " NO destination or UID missing")
					continue
				}
				say(fmt.Sprintf("* OK [COPYUID 88 %d 9001] Moved", targetUID))
				say(tag + " OK UID MOVE completed")
			default:
				say(tag + " BAD unsupported UID subcommand")
			}
		case "LOGOUT":
			say("* BYE logging out")
			say(tag + " OK LOGOUT completed")
			return
		default:
			say(tag + " BAD unsupported command")
		}
	}
}

func parseUIDList(spec string) map[imap.UID]bool {
	out := make(map[imap.UID]bool)
	for _, part := range strings.Split(spec, ",") {
		if a, b, ok := strings.Cut(part, ":"); ok {
			start, err1 := strconv.ParseUint(a, 10, 32)
			end, err2 := strconv.ParseUint(b, 10, 32)
			if err1 == nil && err2 == nil {
				for u := start; u <= end; u++ {
					out[imap.UID(u)] = true
				}
			}
			continue
		}
		if n, err := strconv.ParseUint(part, 10, 32); err == nil {
			out[imap.UID(n)] = true
		}
	}
	return out
}

func startSyntheticGmail(t *testing.T, s *relay, srv *syntheticIMAP, email string) {
	t.Helper()
	s.mailDial = srv.dial
	s.gmail.startTimeout = 5 * time.Second
	body, _ := json.Marshal(map[string]any{
		"Email":    email,
		"Password": "abcdefghijklmnop",
		"Page":     0,
	})
	mailCall(t, s, "start", string(body), 200)
}

func TestGmailTrashSuccessAndRefresh(t *testing.T) {
	s, _ := fixture(t)
	srv := newSyntheticIMAP()
	const email = "owner@example.org"

	// Store a local mailbox document with Jev categories/views and verify trash never mutates it.
	localMailbox := []byte(`{"accounts":[{"id":1,"email":"owner@example.org"}],"folders":[{"id":2,"account":1,"kind":"inbox","uidValidity":77}],"categories":[{"name":"Travel","color":[1,2,3]}],"messages":{},"nextId":3}`)
	if _, err := s.store.db.Exec("INSERT INTO documents VALUES(?,?,?,1)", "mailbox", `"rev1"`, s.store.seal(`doc/mailbox/"rev1"`, localMailbox)); err != nil {
		t.Fatal(err)
	}

	startSyntheticGmail(t, s, srv, email)
	if err := s.store.putMail(bodyID(accountID(email), 77, 202), []byte(srv.inbox[1].raw)); err != nil {
		t.Fatal(err)
	}

	// Clear recorded commands before the explicit trash call so we assert exact IMAP behavior.
	srv.mu.Lock()
	srv.commands = nil
	srv.mu.Unlock()

	raw := mailCall(t, s, "trash", `{"Email":"owner@example.org","Validity":77,"UID":202}`, 200)
	var res trashResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("decode trash result: %v (%s)", err, string(raw))
	}
	if res.Validity != 77 || res.UID != 202 || !res.Refreshed || res.Total != 2 || res.Revision == "" {
		t.Fatalf("unexpected trash result: %+v", res)
	}

	// Verify only UID 202 moved to the localized special-use \Trash mailbox ([Gmail]/Bin).
	srv.mu.Lock()
	if len(srv.trash) != 1 || srv.trash[0].uid != 202 {
		t.Fatalf("expected only UID 202 in trash, got %+v", srv.trash)
	}
	if len(srv.inbox) != 2 || srv.inbox[0].uid != 101 || srv.inbox[1].uid != 303 {
		t.Fatalf("unrelated inbox messages changed: %+v", srv.inbox)
	}
	if len(srv.inbox[0].flags) != 1 || srv.inbox[0].flags[0] != `\Seen` || len(srv.inbox[1].flags) != 0 {
		t.Fatalf("unrelated flags changed: %+v", srv.inbox)
	}
	srv.mu.Unlock()

	// Verify IMAP protocol invariants: UID MOVE to [Gmail]/Bin only; never EXPUNGE, STORE, COPY, or DELETE.
	cmds := srv.recordedCommands()
	sawSelectRW := false
	sawUIDMove := false
	for _, cmd := range cmds {
		upper := strings.ToUpper(cmd)
		if strings.Contains(upper, "EXPUNGE") || strings.Contains(upper, " STORE ") || strings.Contains(upper, " COPY ") || strings.Contains(upper, " DELETE ") {
			t.Fatalf("forbidden IMAP command sent: %q", cmd)
		}
		if strings.Contains(upper, " SELECT ") && strings.Contains(upper, "INBOX") {
			sawSelectRW = true
		}
		if strings.Contains(upper, "UID MOVE 202") && strings.Contains(cmd, "[Gmail]/Bin") {
			sawUIDMove = true
		}
	}
	if !sawSelectRW || !sawUIDMove {
		t.Fatalf("expected SELECT INBOX and UID MOVE 202 [Gmail]/Bin, got commands: %v", cmds)
	}

	// Authoritative index was refreshed: message endpoint now returns 404 and reconcile reports Removed: [202].
	mailCall(t, s, "message", `{"Email":"owner@example.org","Validity":77,"UID":202}`, 404)
	reconcileRaw := mailCall(t, s, "reconcile", `{"Email":"owner@example.org","Validity":77,"Page":0,"KnownUIDs":[303,202,101]}`, 200)
	var report reconciliation
	if err := json.Unmarshal(reconcileRaw, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Removed) != 1 || report.Removed[0] != 202 || len(report.Flags) != 2 {
		t.Fatalf("unexpected reconciliation after trash: %+v", report)
	}

	// Local mailbox document (including Jev views/categories) was never modified by relay.
	tx, err := s.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	rev, doc, err := s.store.readDoc(t.Context(), tx, "mailbox")
	if err != nil || rev != `"rev1"` || !bytes.Equal(doc, localMailbox) {
		t.Fatalf("relay mutated local mailbox document: rev=%q err=%v", rev, err)
	}
}

func TestGmailTrashValidationAndAuthErrors(t *testing.T) {
	s, _ := fixture(t)
	srv := newSyntheticIMAP()
	const email = "owner@example.org"

	// Non-POST rejected with 405.
	req := httptest.NewRequest("GET", s.origin+"/store/gmail-trash", nil)
	req.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
	req.Header.Set("X-Personal-Mail", "1")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 405 {
		t.Fatalf("GET /store/gmail-trash expected 405 got %d", rec.Code)
	}

	// Paused worker (no active Gmail session) rejected with 409 even if disk has a snapshot.
	published(t, s, 77, []entry{snapshotRow(202)})
	mailCall(t, s, "trash", `{"Email":"test@example.org","Validity":77,"UID":202}`, 409)

	startSyntheticGmail(t, s, srv, email)

	// Invalid inputs -> 400.
	for _, body := range []string{
		`{`,
		`{"Email":"","Validity":77,"UID":202}`,
		`{"Email":"owner@example.org","Validity":0,"UID":202}`,
		`{"Email":"owner@example.org","Validity":77,"UID":0}`,
		`{"Email":"owner@example.org\r\n","Validity":77,"UID":202}`,
	} {
		mailCall(t, s, "trash", body, 400)
	}

	// Wrong account (including different case) -> 409.
	mailCall(t, s, "trash", `{"Email":"other@example.org","Validity":77,"UID":202}`, 409)
	mailCall(t, s, "trash", `{"Email":"Owner@example.org","Validity":77,"UID":202}`, 409)

	// Wrong epoch -> 409.
	mailCall(t, s, "trash", `{"Email":"owner@example.org","Validity":76,"UID":202}`, 409)

	// Missing UID in authoritative index -> 404.
	mailCall(t, s, "trash", `{"Email":"owner@example.org","Validity":77,"UID":999}`, 404)

	// Live IMAP server changed UIDVALIDITY after scan -> 409 and nothing moved.
	srv.mu.Lock()
	srv.validity = 78
	srv.mu.Unlock()
	mailCall(t, s, "trash", `{"Email":"owner@example.org","Validity":77,"UID":202}`, 409)
	srv.mu.Lock()
	if len(srv.trash) != 0 || len(srv.inbox) != 3 {
		t.Fatalf("moved message despite live epoch change: inbox=%d trash=%d", len(srv.inbox), len(srv.trash))
	}
	srv.validity = 77

	// Live IMAP server no longer has UID 202 (already moved elsewhere) -> 404 and no UID MOVE sent.
	srv.inbox = []syntheticMsg{srv.inbox[0], srv.inbox[2]}
	srv.commands = nil
	srv.mu.Unlock()
	mailCall(t, s, "trash", `{"Email":"owner@example.org","Validity":77,"UID":202}`, 404)
	for _, cmd := range srv.recordedCommands() {
		if strings.Contains(strings.ToUpper(cmd), "MOVE") {
			t.Fatalf("UID MOVE should not be sent when live UID is absent: %q", cmd)
		}
	}
}

func TestGmailTrashSafetyRefusals(t *testing.T) {
	cases := []struct {
		name      string
		mutate    func(*syntheticIMAP)
		wantCode  int
		forbidCmd string
	}{
		{
			name: "missing MOVE capability never falls back to COPY STORE EXPUNGE",
			mutate: func(srv *syntheticIMAP) {
				srv.caps = "IMAP4rev1 SPECIAL-USE UIDPLUS"
			},
			wantCode:  502,
			forbidCmd: "MOVE",
		},
		{
			name: "missing special-use Trash never guesses Gmail Trash name",
			mutate: func(srv *syntheticIMAP) {
				srv.mailboxes = []syntheticMailbox{
					{name: "INBOX", attrs: `\HasNoChildren`},
					{name: "[Gmail]/Trash", attrs: `\HasNoChildren`}, // no \Trash special-use attribute!
				}
			},
			wantCode:  502,
			forbidCmd: "MOVE",
		},
		{
			name: "noselect Trash mailbox refused",
			mutate: func(srv *syntheticIMAP) {
				srv.mailboxes = []syntheticMailbox{
					{name: "INBOX", attrs: `\HasNoChildren`},
					{name: "[Gmail]/Trash", attrs: `\Noselect \Trash`},
				}
			},
			wantCode:  502,
			forbidCmd: "MOVE",
		},
		{
			name: "ambiguous multiple special-use Trash mailboxes refused",
			mutate: func(srv *syntheticIMAP) {
				srv.mailboxes = []syntheticMailbox{
					{name: "INBOX", attrs: `\HasNoChildren`},
					{name: "[Gmail]/Trash", attrs: `\HasNoChildren \Trash`},
					{name: "Trash", attrs: `\HasNoChildren \Trash`},
				}
			},
			wantCode:  502,
			forbidCmd: "MOVE",
		},
		{
			name: "INBOX marked Trash refused",
			mutate: func(srv *syntheticIMAP) {
				srv.mailboxes = []syntheticMailbox{
					{name: "INBOX", attrs: `\HasNoChildren \Trash`},
				}
			},
			wantCode:  502,
			forbidCmd: "MOVE",
		},
		{
			name: "IMAP login refused returns 409",
			mutate: func(srv *syntheticIMAP) {
				srv.rejectLogin = true
			},
			wantCode:  409,
			forbidCmd: "MOVE",
		},
		{
			name: "server declines UID MOVE returns 502",
			mutate: func(srv *syntheticIMAP) {
				srv.rejectMove = true
			},
			wantCode: 502,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := fixture(t)
			srv := newSyntheticIMAP()
			const email = "owner@example.org"
			startSyntheticGmail(t, s, srv, email)

			srv.mu.Lock()
			tc.mutate(srv)
			srv.commands = nil
			srv.mu.Unlock()

			mailCall(t, s, "trash", `{"Email":"owner@example.org","Validity":77,"UID":202}`, tc.wantCode)

			srv.mu.Lock()
			inboxLen := len(srv.inbox)
			trashLen := len(srv.trash)
			srv.mu.Unlock()
			if inboxLen != 3 || trashLen != 0 {
				t.Fatalf("unexpected mailbox mutation: inbox=%d trash=%d", inboxLen, trashLen)
			}
			for _, cmd := range srv.recordedCommands() {
				upper := strings.ToUpper(cmd)
				if strings.Contains(upper, "EXPUNGE") || strings.Contains(upper, " STORE ") || strings.Contains(upper, " COPY ") {
					t.Fatalf("forbidden fallback command sent: %q", cmd)
				}
				if tc.forbidCmd != "" && strings.Contains(upper, tc.forbidCmd) {
					t.Fatalf("command %q should not have been sent", cmd)
				}
			}
		})
	}
}

func TestGmailTrashRefreshFailureStillReportsMoved(t *testing.T) {
	s, _ := fixture(t)
	srv := newSyntheticIMAP()
	const email = "owner@example.org"
	startSyntheticGmail(t, s, srv, email)
	s.gmail.startTimeout = 250 * time.Millisecond

	// Allow the trash dial itself, then fail the follow-up refresh dial.
	srv.mu.Lock()
	srv.failAfter = srv.dials + 1
	srv.mu.Unlock()

	raw := mailCall(t, s, "trash", `{"Email":"owner@example.org","Validity":77,"UID":202}`, 200)
	var res trashResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if res.Validity != 77 || res.UID != 202 || res.Refreshed {
		t.Fatalf("expected moved with Refreshed=false, got %+v", res)
	}
	srv.mu.Lock()
	if len(srv.trash) != 1 || srv.trash[0].uid != 202 {
		t.Fatalf("expected UID 202 in trash")
	}
	srv.mu.Unlock()
}
