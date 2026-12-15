// SPDX-License-Identifier: MIT
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

const snapshotOwner = "test@example.org"

func published(t *testing.T, s *relay, epoch uint32, rows []entry) string {
	t.Helper()
	b, e := json.Marshal(&index{Validity: epoch, Rows: rows})
	if e != nil {
		t.Fatal(e)
	}
	if err := s.store.putMail(accountID(snapshotOwner), b); err != nil {
		t.Fatal(err)
	}
	return fingerprint(b)
}
func snapshotRow(uid imap.UID, flags ...imap.Flag) entry {
	return entry{UID: uid, Flags: flags, Size: 8, Header: []byte(fmt.Sprintf("Subject: Agenda %d\r\n\r\n", uid))}
}
func checkReport(t *testing.T, s *relay, validity uint32, page int, known ...uint32) reconciliation {
	t.Helper()
	req, _ := json.Marshal(map[string]any{"Email": snapshotOwner, "Page": page, "Validity": validity, "KnownUIDs": known})
	raw := mailCall(t, s, "reconcile", string(req), 200)
	var report reconciliation
	if err := json.Unmarshal(raw, &report); err != nil || report.Flags == nil || report.Removed == nil || report.Rows == nil || report.Revision == "" {
		t.Fatal("incomplete report", err)
	}
	return report
}

func TestReconcileWhenPausedAndSameCount(t *testing.T) {
	s, _ := fixture(t)
	const req = "{\"Email\":\"test@example.org\",\"Validity\":1,\"Page\":0}"
	const msg = "{\"Email\":\"test@example.org\",\"Validity\":1,\"UID\":3}"
	mailCall(t, s, "reconcile", req, 204)
	old := published(t, s, 1, []entry{snapshotRow(3), snapshotRow(2), snapshotRow(1)})
	if err := s.store.putMail(bodyID(accountID(snapshotOwner), 1, 3), []byte("example!")); err != nil {
		t.Fatal(err)
	}
	mailCall(t, s, "message", msg, 200)
	first := checkReport(t, s, 1, 0, 3, 2)
	if first.Revision != old || len(first.Rows) != 1 || first.Rows[0].UID != 1 || len(first.Flags) != 2 || len(first.Removed) != 0 {
		t.Fatal(first)
	}
	fresh := published(t, s, 1, []entry{snapshotRow(4), snapshotRow(2, "\\Seen"), snapshotRow(1)})
	second := checkReport(t, s, 1, 0, 3, 2, 1)
	if fresh == old || second.Total != first.Total || second.Revision != fresh || len(second.Rows) != 1 || second.Rows[0].UID != 4 ||
		len(second.Removed) != 1 || second.Removed[0] != 3 || len(second.Flags) != 2 || second.Flags[0].UID != 2 || len(second.Flags[0].Flags) != 1 ||
		second.Flags[0].Flags[0] != "\\Seen" {
		t.Fatal(second)
	}
	mailCall(t, s, "message", msg, 404)
	changed := published(t, s, 1, []entry{snapshotRow(4), snapshotRow(2, "\\Flagged"), snapshotRow(1)})
	if changed == fresh || checkReport(t, s, 1, 0, 4, 2, 1).Revision != changed {
		t.Fatal("missed flags-only update")
	}
	published(t, s, 2, []entry{snapshotRow(3)})
	reset := checkReport(t, s, 1, 0, 3, 2, 1)
	if !reset.Reset || reset.Validity != 2 || len(reset.Removed)+len(reset.Flags)+len(reset.Rows) != 0 {
		t.Fatal("matched UIDs across epochs", reset)
	}
	mailCall(t, s, "message", msg, 409)
	published(t, s, 2, []entry{})
	gone := checkReport(t, s, 2, 0, 3)
	if gone.Total != 0 || len(gone.Removed) != 1 || gone.Removed[0] != 3 {
		t.Fatal(gone)
	}
	if b, err := s.store.getMail(bodyID(accountID(snapshotOwner), 1, 3)); err != nil || string(b) != "example!" {
		t.Fatal("reconciliation erased prior content")
	}
}

func TestReconcileAllPagesAndLocalMoves(t *testing.T) {
	s, _ := fixture(t)
	local := []byte("{\"accounts\":[{\"id\":1,\"email\":\"test@example.org\"}],\"folders\":[{\"id\":2,\"account\":1,\"kind\":\"inbox\",\"uidValidity\":7}]," +
		"\"messages\":{\"9\":{\"id\":9,\"folder\":3,\"account\":1},\"8\":{\"id\":8,\"folder\":2,\"account\":1,\"uid\":200}}," +
		"\"pending\":[{\"move\":{\"account\":1,\"message\":9,\"uid\":201,\"from\":\"INBOX\",\"to\":3}}],\"nextId\":10}")
	if _, err := s.store.db.Exec("INSERT INTO documents VALUES(?,?,?,1)", "mailbox", "keep", s.store.seal("doc/mailbox/keep", local)); err != nil {
		t.Fatal(err)
	}
	var rows []entry
	for i := 202; i > 0; i-- {
		rows = append(rows, snapshotRow(imap.UID(i)))
	}
	published(t, s, 7, rows)
	out := checkReport(t, s, 7, 0, 1)
	if len(out.Rows) != 198 || out.Rows[0].UID != 202 || out.Rows[1].UID != 199 || len(out.Removed) != 0 || len(out.Flags) != 1 || out.Flags[0].UID != 1 {
		t.Fatal("lost off-page flags or duplicated local overlay")
	}
	tail := checkReport(t, s, 7, 1, 202, 201)
	if len(tail.Rows) != 2 || len(tail.Flags) != 2 || len(tail.Removed) != 0 {
		t.Fatal("unsafe page boundaries")
	}
	published(t, s, 8, rows)
	if !checkReport(t, s, 8, 0).Reset {
		t.Fatal("did not notice old stored epoch")
	}
	tx, err := s.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	rev, b, err := s.store.readDoc(t.Context(), tx, "mailbox")
	if err != nil || rev != "keep" || !bytes.Equal(b, local) {
		t.Fatal("cache update changed local state")
	}
}

func TestReconcileIncompleteReadKeepsCompleteSnapshot(t *testing.T) {
	s, _ := fixture(t)
	before := published(t, s, 9, []entry{snapshotRow(2), snapshotRow(1)})
	s.mailDial = func(context.Context, string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			b.SetDeadline(time.Now().Add(4 * time.Second))
			fmt.Fprint(b, "* OK test mailbox ready\r\n")
			input := bufio.NewScanner(b)
			for input.Scan() {
				f := strings.Fields(input.Text())
				if len(f) < 2 {
					return
				}
				switch f[1] {
				case "LOGIN":
				case "CAPABILITY":
					fmt.Fprint(b, "* CAPABILITY IMAP4rev1\r\n")
				case "EXAMINE":
					fmt.Fprint(b, "* 2 EXISTS\r\n* OK [UIDVALIDITY 9] epoch\r\n")
				case "FETCH":
					fmt.Fprint(b, "* 1 FETCH (UID 1 FLAGS (\\Seen) RFC822.SIZE 8)\r\n")
				default:
					return
				}
				fmt.Fprintf(b, "%s OK completed\r\n", f[0])
			}
		}()
		return a, nil
	}
	mailCall(t, s, "start", "{\"Email\":\"test@example.org\",\"Password\":\"abcdefghijklmnop\"}", 503)
	result := checkReport(t, s, 9, 0, 2, 1)
	if result.Revision != before || len(result.Removed) != 0 || len(result.Flags) != 2 || len(result.Flags[1].Flags) != 0 {
		t.Fatal("published incomplete snapshot")
	}
}
func TestReconcileValidationAndBoundedPages(t *testing.T) {
	s, _ := fixture(t)
	var rows []entry
	for i := 23; i > 0; i-- {
		m := snapshotRow(imap.UID(i))
		m.Header = bytes.Repeat([]byte("h"), 256<<10)
		rows = append(rows, m)
	}
	published(t, s, 4, rows)
	first := checkReport(t, s, 4, 0)
	if len(first.Rows) != 20 || !first.More {
		t.Fatal("header byte limit")
	}
	var seen []uint32
	for _, m := range first.Rows {
		seen = append(seen, uint32(m.UID))
	}
	rest := checkReport(t, s, 4, 0, seen...)
	if rest.More || len(rest.Rows) != 3 || rest.Rows[0].UID != 3 {
		t.Fatal("header continuation lost rows")
	}
	for _, known := range [][]uint32{{4, 4}, {0}, make([]uint32, 1025)} {
		b, _ := json.Marshal(map[string]any{"Email": snapshotOwner, "Page": 0, "Validity": 4, "KnownUIDs": known})
		mailCall(t, s, "reconcile", string(b), 400)
	}
	for _, rows := range [][]entry{nil, {snapshotRow(3), snapshotRow(3)}, {snapshotRow(2), snapshotRow(3)}} {
		published(t, s, 4, rows)
		mailCall(t, s, "reconcile", "{\"Email\":\"test@example.org\",\"Validity\":4,\"Page\":0}", 503)
	}
}
