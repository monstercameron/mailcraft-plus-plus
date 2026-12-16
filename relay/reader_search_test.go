// SPDX-License-Identifier: MIT
package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

func TestReaderSearchParserAndMatcher(t *testing.T) {
	jun09End := time.Date(2026, 6, 9, 23, 59, 59, 0, time.UTC).Unix()
	jun10Start := time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC).Unix()
	jun10Noon := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC).Unix()
	jun11Start := time.Date(2026, 6, 11, 0, 0, 0, 0, time.UTC).Unix()

	elenaUnread := readerRow{
		ID:         "1",
		Sender:     "Elena Park",
		Email:      "elena.park@example.org",
		Subject:    "Re: Revised vendor quote",
		Preview:    "Please review the revised invoice at 10:30 before Friday.",
		Summary:    "Confirm the budget before cutoff.",
		Folder:     "Inbox",
		Date:       jun10Noon,
		Read:       false,
		Categories: []string{"Finance", "Projects"},
	}
	harborRead := readerRow{
		ID:         "2",
		Sender:     "Harbor Travel",
		Email:      "bookings@harbor.example",
		Subject:    "Travel receipt",
		Preview:    "Flight confirmation for June.",
		Folder:     "Travel",
		Date:       jun09End,
		Read:       true,
		Categories: []string{"Travel"},
	}
	noDateRow := readerRow{
		ID:      "3",
		Sender:  "Archive Bot",
		Email:   "archive@example.org",
		Subject: "Undated notice",
		Date:    0,
		Read:    true,
	}

	cases := []struct {
		name string
		q    string
		row  readerRow
		want bool
	}{
		{"empty matches all", "", elenaUnread, true},
		{"plain substring preserved", "Travel receipt", harborRead, true},
		{"plain partial word substring", "voice", elenaUnread, true},
		{"plain unknown colon prefix Re:", "Re: Revised vendor quote", elenaUnread, true},
		{"plain time colon preserved", "10:30 before", elenaUnread, true},
		{"unknown has:attachment stays plain text", "has:attachment", elenaUnread, false},
		{"unknown is:starred stays plain text", "is:starred", elenaUnread, false},
		{"from matches display name", "from:elena", elenaUnread, true},
		{"from matches quoted full name", `from:"Elena Park"`, elenaUnread, true},
		{"from matches email address", "from:bookings@harbor.example", harborRead, true},
		{"from does not match subject", "from:receipt", harborRead, false},
		{"subject matches substring", "subject:quote", elenaUnread, true},
		{"subject matches quoted phrase", `subject:"Revised vendor quote"`, elenaUnread, true},
		{"subject does not match preview", "subject:invoice", elenaUnread, false},
		{"is:unread matches unread", "is:unread", elenaUnread, true},
		{"is:unread rejects read", "is:unread", harborRead, false},
		{"is:read matches read", "is:read", harborRead, true},
		{"is:read rejects unread", "is:read", elenaUnread, false},
		{"contradictory read and unread", "is:unread is:read", elenaUnread, false},
		{"after inclusive of start day", "after:2026-06-10", readerRow{Date: jun10Start}, true},
		{"after rejects previous second", "after:2026-06-10", readerRow{Date: jun09End}, false},
		{"after supports slash date", "after:2026/06/10", elenaUnread, true},
		{"before exclusive of boundary day", "before:2026-06-10", readerRow{Date: jun10Start}, false},
		{"before accepts previous second", "before:2026-06-10", readerRow{Date: jun09End}, true},
		{"before accepts same day with next boundary", "before:2026-06-11", elenaUnread, true},
		{"before rejects next day midnight", "before:2026-06-11", readerRow{Date: jun11Start}, false},
		{"combined date window matches inside", "after:2026-06-10 before:2026-06-11", elenaUnread, true},
		{"combined date window rejects outside", "after:2026-06-10 before:2026-06-11", harborRead, false},
		{"reversed date window matches nothing", "after:2026-06-11 before:2026-06-10", elenaUnread, false},
		{"same-day after and before matches nothing", "after:2026-06-10 before:2026-06-10", elenaUnread, false},
		{"invalid calendar date matches nothing", "after:2026-02-30", elenaUnread, false},
		{"malformed before date matches nothing", "before:yesterday", elenaUnread, false},
		{"missing date fails after filter", "after:2020-01-01", noDateRow, false},
		{"missing date fails before filter", "before:2030-01-01", noDateRow, false},
		{"empty filter value ignored while typing", "from: subject: is:unread", elenaUnread, true},
		{"quoted token starting with quote stays plain text", `"from:elena"`, elenaUnread, false},
		{"all six filters plus plain text", `from:"Elena Park" subject:"vendor quote" after:2026-06-01 before:2026-06-15 is:unread revised invoice`, elenaUnread, true},
		{"combined filters fail when one misses", `from:"Elena Park" subject:"vendor quote" after:2026-06-01 before:2026-06-15 is:read revised invoice`, elenaUnread, false},
		{"unclosed quote handled safely", `from:"Elena Park`, elenaUnread, true},
		{"trailing backslash inside quote handled safely", `from:"Elena\`, elenaUnread, false},
		{"empty quotes ignored", `"" is:unread`, elenaUnread, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseReaderSearch(tc.q).matches(tc.row)
			if got != tc.want {
				t.Fatalf("query %q on row %q: got %v, want %v", tc.q, tc.row.ID, got, tc.want)
			}
		})
	}
}

func TestReaderSearchPageFiltersAndPagination(t *testing.T) {
	s, creds := ownerFixture(t)
	key := accountID("demo@example.org")
	idx := index{Validity: 7}
	messages := map[int]any{}

	baseDay := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	addMessage := func(id int, folder int, uid int, name, email, subject, body, summary string, date time.Time, read bool, cats []string) {
		msg := map[string]any{
			"id":          id,
			"account":     1,
			"folder":      folder,
			"uid":         uid,
			"from":        map[string]string{"name": name, "email": email},
			"subject":     subject,
			"date":        date.Unix(),
			"received":    date.Unix(),
			"read":        read,
			"listSummary": summary,
			"listExcerpt": body,
			"categories":  cats,
		}
		messages[id] = msg
		raw := []byte("From: " + email + "\r\nSubject: " + subject + "\r\nDate: " + date.Format(time.RFC1123Z) + "\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body)
		idx.Rows = append(idx.Rows, entry{UID: imap.UID(id), Size: int64(len(raw)), Header: raw[:len(raw)-len(body)]})
		if err := s.store.putMail(bodyID(key, 7, imap.UID(id)), raw); err != nil {
			t.Fatal(err)
		}
	}

	// Seed 35 matching unread vendor invoices from Elena across June 10..June 14
	// to test search filtering before 30-row pagination.
	for i := 1; i <= 35; i++ {
		ts := time.Date(2026, 6, 10, 0, i, 0, 0, time.UTC).Add(time.Duration(i%5) * 24 * time.Hour)
		addMessage(
			i, 3, i,
			"Elena Park", "elena@example.org",
			fmt.Sprintf("Vendor quote #%02d", i),
			"Please review the revised invoice.",
			"Budget approval requested.",
			ts,
			false,
			[]string{"Projects"},
		)
	}
	// Read message from Elena on June 12 (should be excluded by is:unread, matched by is:read).
	addMessage(36, 3, 36, "Elena Park", "elena@example.org", "Vendor quote archived", "Already approved invoice.", "", time.Date(2026, 6, 12, 9, 0, 0, 0, time.UTC), true, []string{"Projects"})
	// Earlier unread message from Elena on June 5 (outside after:2026-06-10).
	addMessage(37, 3, 37, "Elena Park", "elena@example.org", "Vendor quote early", "Early June invoice.", "", time.Date(2026, 6, 5, 9, 0, 0, 0, time.UTC), false, []string{"Projects"})
	// Filed Travel receipt (read, moved to folder 4 via pending move).
	addMessage(38, 4, 0, "Harbor Travel", "bookings@harbor.example", "Travel receipt", "Flight confirmation for June.", "", baseDay, true, []string{"Travel"})
	// Excluded NeverScan sender whose summary must never match search.
	addMessage(39, 3, 39, "Private Clinic", "private@example.org", "Clinic visit", "Appointment reminder.", "DO NOT PROJECT SECRET", baseDay, false, []string{"Health"})

	mailbox := map[string]any{
		"accounts": []any{map[string]any{"id": 1, "email": "demo@example.org"}},
		"folders": []any{
			map[string]any{"id": 3, "account": 1, "name": "Inbox", "kind": "inbox", "uidValidity": 7},
			map[string]any{"id": 4, "account": 1, "name": "Travel", "kind": "custom"},
		},
		"pending":  []any{map[string]any{"move": map[string]any{"account": 1, "message": 38, "uid": 38, "from": "INBOX"}}},
		"messages": messages,
	}
	// Mark UID 35 read via a local phone action to ensure is:unread / is:read honor phone overrides.
	readTrue := true
	filing := filingBook{
		Key:     key,
		Epoch:   7,
		Actions: map[uint32]phoneChange{35: {Read: &readTrue}},
	}
	for name, item := range map[string]any{
		"mailbox":     mailbox,
		"preferences": map[string]any{"neverScan": []string{"PRIVATE@example.org"}},
		filingKey:     filing,
	} {
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		rev := fmt.Sprintf("%q", fingerprint(raw))
		if _, err = s.store.db.Exec("INSERT OR REPLACE INTO documents(name,rev,content,saved) VALUES(?,?,?,0)", name, rev, s.store.seal("doc/"+name+"/"+rev, raw)); err != nil {
			t.Fatal(err)
		}
	}
	slices.SortFunc(idx.Rows, func(a, b entry) int {
		if a.UID > b.UID {
			return -1
		}
		if a.UID < b.UID {
			return 1
		}
		return 0
	})
	idxBytes, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.putMail(key, idxBytes); err != nil {
		t.Fatal(err)
	}

	tok := readerCall(t, s, "login", "", creds, 204).Header().Get("X-Reader-Token")
	queryPage := func(query string, offset int, snapshot string) readerPage {
		t.Helper()
		b, err := json.Marshal(readerQuery{View: "search", Query: query, Offset: offset, Snapshot: snapshot})
		if err != nil {
			t.Fatal(err)
		}
		w := readerCall(t, s, "page", tok, string(b), 200)
		var p readerPage
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 1. Combinable filters across >30 rows: 35 seeded minus UID 35 (marked read locally) = 34 matches.
	q := `from:"Elena Park" subject:"Vendor quote" after:2026-06-10 before:2026-06-15 is:unread invoice`
	p1 := queryPage(q, 0, "")
	if len(p1.Rows) != 30 || p1.Next != 30 {
		t.Fatalf("page 1: got %d rows next=%d, want 30 next=30", len(p1.Rows), p1.Next)
	}
	p2 := queryPage(q, p1.Next, p1.Snapshot)
	if len(p2.Rows) != 4 || p2.Next != 0 {
		t.Fatalf("page 2: got %d rows next=%d, want 4 next=0", len(p2.Rows), p2.Next)
	}
	seen := map[string]bool{}
	var prevDate int64 = 1<<62 - 1
	for _, r := range append(p1.Rows, p2.Rows...) {
		if seen[r.ID] {
			t.Fatalf("duplicate row %s across search pages", r.ID)
		}
		seen[r.ID] = true
		if r.Read || r.Subject == "Vendor quote #35" || r.Subject == "Vendor quote early" {
			t.Fatalf("unexpected row in filtered search: %+v", r)
		}
		if r.Date > prevDate {
			t.Fatalf("search rows not sorted newest-first: %d > %d", r.Date, prevDate)
		}
		prevDate = r.Date
	}

	// 2. Local phone read override is matched by is:read.
	readElena := queryPage(`from:elena@example.org subject:"Vendor quote #35" is:read`, 0, "")
	if len(readElena.Rows) != 1 || !readElena.Rows[0].Read {
		t.Fatalf("expected phone-marked read row, got %+v", readElena.Rows)
	}

	// 3. Plain-text substring search across filed folders stays preserved.
	plain := queryPage("Travel receipt", 0, "")
	if len(plain.Rows) != 1 || plain.Rows[0].Folder != "Travel" {
		t.Fatalf("plain search failed: %+v", plain.Rows)
	}

	// 4. NeverScan excluded summary is never matched or projected.
	excluded := queryPage("from:private@example.org DO NOT PROJECT", 0, "")
	if len(excluded.Rows) != 0 {
		t.Fatalf("excluded summary matched search: %+v", excluded.Rows)
	}
	excludedVisible := queryPage("from:private@example.org subject:Clinic is:unread", 0, "")
	if len(excludedVisible.Rows) != 1 || excludedVisible.Rows[0].Summary != "" {
		t.Fatalf("expected excluded row without summary, got %+v", excludedVisible.Rows)
	}

	// 5. No false attachment filtering: has:attachment acts as plain text and matches nothing.
	attach := queryPage("from:elena has:attachment", 0, "")
	if len(attach.Rows) != 0 {
		t.Fatalf("has:attachment should not match synthetic rows: %+v", attach.Rows)
	}

	// 6. Contradictory read filters return empty cleanly with HTTP 200.
	both := queryPage("is:unread is:read", 0, "")
	if len(both.Rows) != 0 || both.Next != 0 {
		t.Fatalf("contradictory read filters returned %+v", both.Rows)
	}
}
