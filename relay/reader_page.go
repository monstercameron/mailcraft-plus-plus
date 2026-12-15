// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"mime"
	"net/mail"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type readerRow struct {
	ID         string   `json:"id"`
	Sender     string   `json:"sender"`
	Email      string   `json:"email"`
	Subject    string   `json:"subject"`
	Preview    string   `json:"preview"`
	Summary    string   `json:"summary"`
	Folder     string   `json:"folder"`
	Date       int64    `json:"date"`
	Important  bool     `json:"important"`
	Read       bool     `json:"read"`
	Due        string   `json:"due"`
	Excluded   bool     `json:"excluded"`
	Categories []string `json:"categories"`
	Raw        []byte   `json:"raw,omitempty"`
	Body       string   `json:"body,omitempty"`
	key        string
	size       int64
}
type readerFolderCount struct {
	Unread int `json:"unread"`
	Read   int `json:"read"`
}
type readerPage struct {
	// Present only for the folder list, in the same order as Folders.
	FolderCounts []readerFolderCount `json:"folderCounts,omitempty"`
	Snapshot     string              `json:"snapshot"`
	Next         int                 `json:"next"`
	Folders      []string            `json:"folders"`
	Rows         []readerRow         `json:"rows"`
}
type readerAddress struct{ Name, Email string }
type readerMessage struct {
	MessageID string
	mailboxMessage
	From                              readerAddress
	To, Cc, Bcc, ReplyTo              []readerAddress
	Subject, ListSummary, ListExcerpt string
	Body                              struct {
		Text string
		HTML *string
	}
	Categories []string
}
type readerMailbox struct {
	filing   filingBook
	Accounts []struct {
		ID    uint64
		Email string
	}
	Folders []struct {
		inboxFolder
		Name string
	}
	Messages          map[uint64]*readerMessage
	Pending           []struct{ Move, Delete *source }
	LearnedImportance struct {
		Marks map[uint64]struct{ Important bool }
		Rules []readerRule
	}
	MailDateReminders []struct {
		Message   uint64
		Day       string
		Dismissed bool
	}
}

func readerClip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
func (s *storage) readerDocs(ctx context.Context) (readerMailbox, map[string]bool, string, error) {
	var m readerMailbox
	var pref struct{ NeverScan []string }
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return m, nil, "", e
	}
	defer tx.Rollback()
	a, doc, e := s.readDoc(ctx, tx, "mailbox")
	if e != nil {
		return m, nil, "", e
	}
	b, p, e := s.readDoc(ctx, tx, "preferences")
	if e != nil {
		return m, nil, "", e
	}
	if json.Unmarshal(doc, &m) != nil || m.Messages == nil || (len(p) > 0 && json.Unmarshal(p, &pref) != nil) {
		return m, nil, "", errPage
	}
	blocked := map[string]bool{}
	for _, address := range pref.NeverScan {
		blocked[strings.ToLower(strings.TrimSpace(address))] = true
	}
	c, raw, e := s.readDoc(ctx, tx, filingKey)
	if e != nil {
		return m, nil, "", e
	}
	if len(raw) > 0 && json.Unmarshal(raw, &m.filing) != nil {
		return m, nil, "", errPage
	}
	return m, blocked, a + "/" + b + "/" + c, nil
}
func readerHeader(h []byte, uid uint32, folder uint64) *readerMessage {
	m := &readerMessage{}
	m.Folder = folder
	m.UID = uid
	msg, e := mail.ReadMessage(bytes.NewReader(h))
	if e != nil {
		return m
	}
	if dt, err := msg.Header.Date(); err == nil {
		m.Date = dt.Unix()
	}
	m.Subject = msg.Header.Get("Subject")
	if sub, err := new(mime.WordDecoder).DecodeHeader(m.Subject); err == nil {
		m.Subject = sub
	}
	if from, err := msg.Header.AddressList("From"); err == nil && len(from) == 1 {
		m.From = readerAddress{from[0].Name, from[0].Address}
	}
	for _, name := range []string{"To", "Cc", "Bcc", "Reply-To"} {
		list, _ := msg.Header.AddressList(name)
		for _, v := range list {
			m.To = append(m.To, readerAddress{v.Name, v.Address})
		}
	}
	return m
}
func readerExcluded(m *readerMessage, blocked map[string]bool) bool {
	if len(blocked) == 0 {
		return false
	}
	if m.From.Email == "" {
		return true
	}
	for _, group := range [][]readerAddress{{m.From}, m.To, m.Cc, m.Bcc, m.ReplyTo} {
		for _, v := range group {
			if blocked[strings.ToLower(strings.TrimSpace(v.Email))] {
				return true
			}
		}
	}
	return false
}

// Only release sources present in the latest committed Gmail scan, including
// a pending local move's original UID. Never serialize the general mailbox.
func (s *storage) readerPage(ctx context.Context, q readerQuery, helper string) (readerPage, int) {
	p := readerPage{Folders: []string{}, Rows: []readerRow{}}
	m, blocked, rev, e := s.readerDocs(ctx)
	if e != nil || len(m.Accounts) != 1 || m.Accounts[0].Email == "" {
		return p, 409
	}
	account := m.Accounts[0]
	key := accountID(account.Email)
	idx, e := s.completeIndex(ctx, key)
	if e != nil {
		return p, 503
	}
	p.Snapshot = readerSnapshot(rev, key, idx.revision)
	if q.Snapshot != "" && q.Snapshot != p.Snapshot {
		return p, 409
	}
	folders := map[uint64]string{}
	seen := map[string]bool{}
	var inbox uint64
	for _, f := range m.Folders {
		if f.Account != account.ID || f.ID == 0 {
			continue
		}
		switch f.Kind {
		case "inbox":
			if f.UIDValidity != idx.Validity || inbox != 0 {
				return p, 409
			}
			inbox = f.ID
		case "custom", "archive":
		default:
			continue
		}
		if f.Name == "" || len(f.Name) > 512 || seen[f.Name] {
			continue
		}
		seen[f.Name] = true
		folders[f.ID] = f.Name
		p.Folders = append(p.Folders, f.Name)
	}
	if inbox == 0 || folders[inbox] == "" || len(p.Folders) > 512 {
		return p, 409
	}
	sort.Strings(p.Folders)
	byUID := map[uint32]*readerMessage{}
	for id, msg := range m.Messages {
		if msg == nil || msg.ID != id {
			return p, 409
		}
		if msg.Account == account.ID && msg.Folder == inbox && msg.UID > 0 {
			byUID[msg.UID] = msg
		}
	}
	for _, op := range m.Pending {
		for _, v := range []*source{op.Move, op.Delete} {
			if v == nil || v.Account != account.ID || !strings.EqualFold(v.From, "INBOX") {
				continue
			}
			msg := m.Messages[v.Message]
			if msg == nil || msg.Account != account.ID || op.Delete != nil {
				byUID[v.UID] = nil
			} else {
				byUID[v.UID] = msg
			}
		}
	}
	// The folder list shares the same visibility checks as message pages,
	// but needs no headers, body lookups, model scoring or pagination.
	var counts map[string]*readerFolderCount
	if q.View == "folders" {
		p.FolderCounts = make([]readerFolderCount, len(p.Folders))
		counts = make(map[string]*readerFolderCount, len(p.Folders))
		for i, name := range p.Folders {
			counts[name] = &p.FolderCounts[i]
		}
	}
	now := time.Now().UTC()
	due := map[uint64]string{}
	for _, r := range m.MailDateReminders {
		if d, err := time.Parse(time.DateOnly, r.Day); err == nil && !r.Dismissed && d.After(now.Add(-48*time.Hour)) && (due[r.Message] == "" || due[r.Message] > r.Day) {
			due[r.Message] = r.Day
		}
	}
	search := strings.ToLower(strings.TrimSpace(q.Query))
	var rows []readerRow
	batch := newImportanceBatch(m.LearnedImportance.Rules, account.ID, idx.Validity)
	for _, src := range idx.Rows {
		if ctx.Err() != nil {
			return p, 503
		}
		if hasDraftFlag(src.Flags) {
			continue
		}
		uid := uint32(src.UID)
		msg, known := byUID[uid]
		if known && (msg == nil || msg.Draft || folders[msg.Folder] == "") {
			continue
		}
		// A locally edited flag stays authoritative until Gmail acknowledges it.
		// For a clean Inbox message the newest committed scan wins, even off-page.
		var saved mailboxMessage
		if known {
			saved = msg.mailboxMessage
		}
		read := saved.effectiveRead(inbox, src)
		var change phoneChange
		if m.filing.Key == key && m.filing.Epoch == idx.Validity {
			change = m.filing.Actions[uid]
			if change.Trash {
				continue
			}
			if change.Read != nil {
				read = *change.Read
			}
		}
		if choice, ok := m.filing.Choices[uid]; ok && !choice.Done && m.filing.Key == key && m.filing.Epoch == idx.Validity {
			if !known {
				msg = readerHeader(src.Header, uid, inbox)
				known = true
			}
			projectChoice(choice, msg, inbox, folders)
		}
		folder := inbox
		if known {
			folder = msg.Folder
		}
		// Use the same flag as the count and filter before slicing a page.
		if q.View == "folder" && (folders[folder] != q.Folder || (q.UnreadOnly && read)) {
			continue
		}
		if counts != nil {
			count := counts[folders[folder]]
			if read {
				count.Read++
			} else {
				count.Unread++
			}
			continue
		}
		k := bodyID(key, idx.Validity, src.UID)
		id := fingerprint([]byte("reader/" + k))
		if q.View == "detail" && id != q.ID {
			continue
		}
		if !known {
			msg = readerHeader(src.Header, uid, inbox)
		}
		r := readerRow{ID: id, key: k, size: src.Size, Sender: readerClip(msg.From.Name, 256), Email: readerClip(msg.From.Email, 320), Subject: readerClip(msg.Subject, 1024),
			Folder: folders[msg.Folder], Date: msg.Received, Read: read, Important: m.LearnedImportance.Marks[msg.ID].Important, Excluded: readerExcluded(msg, blocked), Categories: []string{}}
		if r.Date <= 0 {
			r.Date = msg.Date
		}
		r.Date = max(int64(0), min(r.Date, int64(253402300799)))
		if r.Sender == "" {
			r.Sender = r.Email
		}
		if !r.Excluded {
			r.Due = due[msg.ID]
			r.Summary = readerClip(msg.ListSummary, 4096)
		}
		r.Preview = readerClip(msg.ListExcerpt, 512)
		if r.Preview == "" && msg.Body.HTML == nil {
			r.Preview = readerClip(msg.Body.Text, 512)
		}
		for _, name := range msg.Categories[:min(len(msg.Categories), 24)] {
			r.Categories = append(r.Categories, readerClip(name, 96))
		}
		switch q.View {
		case "unread":
			if r.Read || msg.Folder != inbox {
				continue
			}
		case "inbox":
			if msg.Folder != inbox {
				continue
			}
		case "codes":
			if r.Excluded || r.Date < now.Unix()-3600 || r.Date > now.Unix()+300 {
				continue
			}
		case "search":
			if search != "" && !strings.Contains(strings.ToLower(strings.Join([]string{r.Sender, r.Email, r.Subject, r.Folder, strings.Join(r.Categories, " "), r.Preview, r.Summary}, "\n")), search) {
				continue
			}
		case "detail":
			if msg.Body.HTML == nil {
				r.Body = readerClip(msg.Body.Text, 128<<10)
			}
		}
		// For arrivals not yet loaded by the web client, estimate priority
		// from the subject alone. A saved mark (including false) always wins.
		if change.Important != nil {
			r.Important = *change.Important
		}
		if change.Important == nil && helper != "" && !known && !r.Excluded && !r.Important && len(msg.Subject) <= 1024 {
			batch.add(len(rows), uid, msg.From.Email, msg.Subject, src)
		}
		rows = append(rows, r)
	}
	if counts != nil {
		if s.readerRevision(ctx) != p.Snapshot {
			return p, 409
		}
		return p, 200
	}
	if q.View == "detail" && len(rows) != 1 {
		return p, 404
	}
	if !batch.apply(ctx, helper, rows) {
		return p, 503
	}
	if q.View == "important" {
		selected := rows[:0]
		for _, row := range rows {
			if row.Important {
				selected = append(selected, row)
			}
		}
		rows = selected
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if q.View != "codes" && q.View != "search" && q.View != "all" {
			if a.Due != b.Due {
				return a.Due != "" && (b.Due == "" || a.Due < b.Due)
			}
			if a.Important != b.Important {
				return a.Important
			}
		}
		return a.Date > b.Date
	})
	if q.Offset > len(rows) {
		return p, 409
	}
	end := min(len(rows), q.Offset+30)
	if end < len(rows) {
		p.Next = end
	}
	p.Rows = rows[q.Offset:end]
	if p.Rows == nil {
		p.Rows = []readerRow{}
	}
	for i := range p.Rows {
		r := &p.Rows[i]
		detail := q.View == "detail"
		recent := !r.Excluded && r.Date >= now.Unix()-3600 && r.Date <= now.Unix()+300 && r.size > 0 && r.size <= 64<<10
		if (detail && r.Body == "" && r.size <= browserLimit) || recent {
			raw, err := s.getMail(r.key)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return p, 503
			}
			if err == nil && len(raw) <= browserLimit && (detail || len(raw) <= 64<<10) {
				r.Raw = raw
			}
		}
		if detail && len(r.Raw) == 0 && r.Body == "" {
			r.Body = "Full message unavailable in the relay cache."
		}
	}
	latest, e := s.completeIndex(ctx, key)
	if e != nil || latest != idx {
		return p, 409
	}
	if s.readerRevision(ctx) != p.Snapshot {
		return p, 409
	}
	return p, 200
}
