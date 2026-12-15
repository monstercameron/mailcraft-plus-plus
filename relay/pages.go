// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/emersion/go-imap/v2"
	"net/http"
	"net/mail"
	"sort"
	"strings"
	"time"
)

const inboxPageSize = 200

func bounds(page, total int) (int, int) {
	if page < 0 || page > total/inboxPageSize {
		return total, total
	}
	first := page * inboxPageSize
	return first, min(total, first+inboxPageSize)
}

// Gmail assigns fresh UIDs when old mail is restored to Inbox. Keep the
// worker snapshot UID-sorted for binary search and order a separate view by Date.
func sortedHeaders(rows []entry) []entry {
	type dated struct {
		i int
		t int64
	}
	order := make([]dated, len(rows))
	for i, m := range rows {
		order[i].i = i
		msg, e := mail.ReadMessage(bytes.NewReader(m.Header))
		if e == nil {
			if date, e := msg.Header.Date(); e == nil {
				order[i].t = date.Unix()
			}
		}
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if a.t != b.t {
			return a.t > b.t
		}
		return rows[a.i].UID > rows[b.i].UID
	})
	result := make([]entry, len(order))
	for i, v := range order {
		result[i] = rows[v.i]
	}
	return result
}

// Match the complete stored account, including off-page and locally filed
// UIDs. The browser's page is not evidence that a UID is new.
func (s *storage) knownUIDs(ctx context.Context, email string, epoch uint32) (map[imap.UID]bool, error) {
	return s.knownSources(ctx, email, epoch, nil)
}
func (s *storage) knownSources(ctx context.Context, email string, epoch uint32, doc **mailboxDoc) (map[imap.UID]bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	_, raw, err := s.readDoc(ctx, tx, "mailbox")
	tx.Rollback()
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	d, err := parseDoc(raw)
	if err != nil {
		return nil, err
	}
	var accounts []struct {
		ID    uint64
		Email string
	}
	if data := d.fields["accounts"]; data != nil {
		if json.Unmarshal(data, &accounts) != nil {
			return nil, errPage
		}
	}
	var id uint64
	for _, a := range accounts {
		if strings.EqualFold(a.Email, email) {
			id = a.ID
			break
		}
	}
	if id == 0 && len(accounts) > 0 {
		return nil, nil
	}
	for _, f := range d.inbox {
		if (id == 0 || f.Account == id) && f.UIDValidity != 0 && f.UIDValidity != epoch {
			return nil, errEpoch
		}
	}
	uids := make(map[imap.UID]bool)
	for _, m := range d.slots {
		if id == 0 || m.account == id {
			uids[imap.UID(m.uid)] = true
		}
	}
	if doc != nil {
		*doc = d
	}
	return uids, nil
}

func (s *storage) writeIndex(ctx context.Context, out http.ResponseWriter, idx *index, page *int, email string, known []imap.UID) {
	if page == nil {
		json.NewEncoder(out).Encode(idx)
		return
	}
	sorted := sortedHeaders(idx.Rows)
	a, b := bounds(*page, len(sorted))
	rows := sorted[a:b]
	if known != nil {
		all, err := s.knownUIDs(ctx, email, idx.Validity)
		if err != nil {
			out.WriteHeader(409)
			return
		}
		visible := make(map[imap.UID]bool)
		for _, uid := range known {
			visible[uid] = true
		}
		// A new message may displace the last row. Keep the new arrival,
		// then use spare capacity for flag updates to rows still on screen.
		free := inboxPageSize
		for _, m := range rows {
			if !all[m.UID] && !visible[m.UID] {
				free--
			}
		}
		rows = make([]entry, 0, inboxPageSize)
		for i, m := range sorted {
			if visible[m.UID] && free > 0 {
				rows = append(rows, m)
				free--
			} else if i >= a && i < b && !all[m.UID] && !visible[m.UID] {
				rows = append(rows, m)
			}
		}
	}
	json.NewEncoder(out).Encode(struct {
		Validity uint32
		Total    int
		Rows     []entry
	}{idx.Validity, len(idx.Rows), rows})
}

type pageView struct {
	approved    map[uint64]bool
	page, total int
	rev, tag    string
	visible     map[uint64]bool
	body        []byte
	rescan      []byte
	full        *mailboxDoc
}
type mailboxDoc struct {
	fields         map[string]json.RawMessage
	messages       map[uint64]json.RawMessage
	byUID          map[uint32]mailboxMessage
	visibleFolders map[uint64]bool
	slots          []slot
	inbox          map[uint64]inboxFolder
	next           uint64
}
type inboxFolder struct {
	ID, Account uint64
	Kind        string
	UIDValidity uint32
}
type mailboxMessage struct {
	ID, Account, Folder uint64
	Received, Date      int64
	UID                 uint32
	Read, Draft         bool
	Synced              *struct {
		UID  uint32
		Read bool
	}
}
type source struct {
	Message uint64
	Account uint64
	UID     uint32
	From    string
}
type slot struct {
	when, date  int64
	account, id uint64
	uid         uint32
}

var errPage = errors.New("invalid mailbox page")

// MailCraft stores messages in a map keyed by local ID. Use RawMessage to keep
// message data, 64-bit IDs and all unrelated or unknown fields intact.
func parseDoc(raw []byte) (*mailboxDoc, error) {
	d := &mailboxDoc{inbox: make(map[uint64]inboxFolder), byUID: make(map[uint32]mailboxMessage), visibleFolders: make(map[uint64]bool)}
	if len(raw) == 0 {
		return d, nil
	}
	var folders []inboxFolder
	if json.Unmarshal(raw, &d.fields) != nil ||
		json.Unmarshal(d.fields["folders"], &folders) != nil || folders == nil ||
		json.Unmarshal(d.fields["messages"], &d.messages) != nil || d.messages == nil {
		return nil, errPage
	}
	if n := d.fields["nextId"]; n != nil && json.Unmarshal(n, &d.next) != nil {
		return nil, errPage
	}
	for _, f := range folders {
		if f.Kind == "inbox" || f.Kind == "custom" || f.Kind == "archive" {
			d.visibleFolders[f.ID] = true
		}
		if strings.EqualFold(f.Kind, "inbox") {
			d.inbox[f.ID] = f
		}
	}
	used := make(map[slot]bool)
	times := make(map[uint64]mailboxMessage)
	for id, b := range d.messages {
		var m mailboxMessage
		if json.Unmarshal(b, &m) != nil || m.ID != id || id == 0 {
			return nil, errPage
		}
		if m.Received == 0 {
			m.Received = m.Date
		}
		times[id] = m
		if _, ok := d.inbox[m.Folder]; !ok || m.UID == 0 {
			continue
		}
		key := slot{account: m.Account, uid: m.UID}
		if used[key] {
			return nil, errPage
		}
		used[key] = true
		d.byUID[m.UID] = m
		d.slots = append(d.slots, slot{m.Received, m.Date, m.Account, id, m.UID})
	}
	// Pending moves keep their old UID in the queue, not the moved message.
	// Count those positions so a local filing action never shifts page boundaries.
	// Its destination message, like every non-Inbox record, is always present.
	if queued := d.fields["pending"]; queued != nil {
		var ops []struct{ Move, Delete *source }
		if json.Unmarshal(queued, &ops) != nil {
			return nil, errPage
		}
		for _, op := range ops {
			for _, src := range []*source{op.Move, op.Delete} {
				if src == nil || src.UID == 0 || !strings.EqualFold(src.From, "inbox") {
					continue
				}
				key := slot{account: src.Account, uid: src.UID}
				if !used[key] {
					used[key] = true
					msg := times[src.Message]
					key.when, key.date = msg.Received, msg.Date
					if op.Delete != nil {
						msg = mailboxMessage{}
					}
					d.byUID[src.UID] = msg
					d.slots = append(d.slots, key)
				}
			}
		}
	}
	sort.Slice(d.slots, func(i, j int) bool {
		a, b := d.slots[i], d.slots[j]
		if a.when != b.when {
			return a.when > b.when
		}
		if a.date != b.date {
			return a.date > b.date
		}
		if a.uid == b.uid {
			return a.account < b.account
		}
		return a.uid > b.uid
	})
	return d, nil
}

func asJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}
func (d *mailboxDoc) encode(messages map[uint64]json.RawMessage) ([]byte, error) {
	data, e := asJSON(messages)
	if e != nil {
		return nil, e
	}
	d.fields["messages"] = data
	return asJSON(d.fields)
}
func pageTag(rev string, page int, raw []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "mail-page-v1/%s/%d/", rev, page)
	h.Write(raw)
	return fmt.Sprintf("\"%x\"", h.Sum(nil))
}

// Preserve the normal 200-position window. A bounded number of older
// messages with reminders can travel with page zero. MailCraft decides
// which are due in its local timezone and how they should be displayed.
func reminderPins(doc *mailboxDoc, pins map[uint64]bool, now time.Time) {
	raw := doc.fields["mailDateReminders"]
	if len(raw) == 0 {
		return
	}
	type reminder struct {
		Message   uint64
		Day       string
		Dismissed bool
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return
	}
	lower := now.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	upper := now.UTC().AddDate(0, 0, 2).Format(time.DateOnly)
	days := map[uint64]string{}
	for n := 0; dec.More() && n < 4096; n++ {
		var r reminder
		if err := dec.Decode(&r); err != nil {
			return
		}
		if r.Dismissed || r.Message == 0 || len(r.Day) != 10 || r.Day < lower || r.Day > upper {
			continue
		}
		if _, err := time.Parse(time.DateOnly, r.Day); err != nil {
			continue
		}
		if previous, ok := days[r.Message]; !ok || r.Day < previous {
			days[r.Message] = r.Day
		}
	}
	type due struct {
		id  uint64
		day string
	}
	candidates := make([]due, 0, len(days))
	for _, slot := range doc.slots[min(inboxPageSize, len(doc.slots)):] {
		if day, ok := days[slot.id]; ok && !pins[slot.id] {
			candidates = append(candidates, due{slot.id, day})
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].day < candidates[j].day })
	for _, row := range candidates[:min(len(candidates), 32)] {
		pins[row.id] = true
	}
}

// Include a bounded number of off-page priority messages in the first view.
// Keep their canonical slots so unmarking restores the regular page on reload.
func importantPins(doc *mailboxDoc, pins map[uint64]bool) {
	raw := doc.fields["learnedImportance"]
	if len(raw) == 0 {
		return
	}
	var data struct {
		Marks map[uint64]struct{ Important bool }
	}
	if json.Unmarshal(raw, &data) != nil || len(data.Marks) > 32768 {
		return
	}
	left := 32
	for _, slot := range doc.slots[min(inboxPageSize, len(doc.slots)):] {
		if slot.id != 0 && !pins[slot.id] && data.Marks[slot.id].Important {
			pins[slot.id] = true
			left--
			if left == 0 {
				break
			}
		}
	}
}

func project(base []byte, rev string, page int) (*pageView, error) {
	return projectIndex(base, rev, page, nil)
}
func projectIndex(base []byte, rev string, page int, idx *index) (*pageView, error) {
	doc, e := parseDoc(base)
	if e != nil {
		return nil, e
	}
	visible := make(map[uint64]bool)
	view := &pageView{page: page, total: len(doc.slots), rev: rev, full: doc, visible: visible}
	a, b := bounds(page, view.total)
	rows := make(map[uint64]json.RawMessage)
	for id, m := range doc.messages {
		rows[id] = m
	}
	// MailCraft may need to resume an unfinished UID on another page. Keep only those
	// headers and at most one extra arrival batch in the editable view.
	var watch struct {
		Account        uint64
		Epoch, Through uint32
		Pending        map[uint32]json.RawMessage
	}
	if raw := doc.fields["neuralQueue"]; raw != nil {
		if err := json.Unmarshal(raw, &watch); err != nil || len(watch.Pending) > 256 {
			return nil, errPage
		}
	}
	pins := make(map[uint64]bool)
	if idx != nil {
		if window := doc.mailWindow(idx, page); window != nil {
			for _, ids := range [][]imap.UID{window.All, window.Inbox, window.Unread} {
				for _, uid := range ids {
					if id := doc.byUID[uint32(uid)].ID; id != 0 {
						pins[id] = true
					}
				}
			}
		}
	}
	if watch.Account != 0 && watch.Epoch != 0 {
		fresh := make([]slot, 0)
		for _, m := range doc.slots {
			if m.id == 0 || m.account != watch.Account {
				continue
			}
			if _, ok := watch.Pending[m.uid]; ok {
				pins[m.id] = true
			}
			if m.uid > watch.Through {
				fresh = append(fresh, m)
			}
		}
		sort.Slice(fresh, func(i, j int) bool { return fresh[i].uid < fresh[j].uid })
		for _, m := range fresh[:min(len(fresh), 32)] {
			pins[m.id] = true
		}
	}
	var history struct {
		Account uint64
		Epoch   uint32
		Pending map[uint32]json.RawMessage
	}
	if raw := doc.fields["neuralHistory"]; raw != nil {
		if err := json.Unmarshal(raw, &history); err != nil || len(history.Pending) > 64 {
			return nil, errPage
		}
	}
	if history.Account != 0 && history.Epoch != 0 && len(history.Pending) > 0 {
		for _, m := range doc.slots {
			if m.id == 0 || m.account != history.Account {
				continue
			}
			if _, ok := history.Pending[m.uid]; ok {
				pins[m.id] = true
			}
		}
	}
	if page == 0 {
		reminderPins(doc, pins, time.Now())
		importantPins(doc, pins)
	}
	for i, m := range doc.slots {
		if (i < a || i >= b) && !pins[m.id] {
			delete(rows, m.id)
		}
	}
	for id := range rows {
		visible[id] = true
	}
	if len(base) > 0 {
		restore := projectRescan(doc, visible)
		view.body, e = doc.encode(rows)
		restore()
		if e != nil {
			return nil, e
		}
	}
	view.tag = pageTag(rev, page, view.body)
	return view, nil
}

// Reinsert only the records the browser never received. A later PATCH uses
// exactly the set it last submitted, even when a subsequent GET would show a
// different slice. The remembered view holds IDs and hashes only.
func (v *pageView) merge(body []byte) (*pageView, []byte, error) {
	next, e := parseDoc(body)
	if e != nil || next.next < v.full.next {
		return nil, nil, errPage
	}
	edited := make(map[uint64]bool)
	for id := range next.messages {
		edited[id] = true
	}
	q := readQueue(v.full)
	exposed := map[uint64]bool{}
	for _, id := range q.window() {
		exposed[id] = true
	}
	for id, old := range v.full.messages {
		if v.visible[id] {
			continue
		}
		if edited[id] {
			if exposed[id] || v.approved[id] {
				continue
			}
			return nil, nil, errPage
		}
		next.messages[id] = old
	}
	if len(next.messages) > len(edited) {
		// A partial editor cannot implicitly orphan an off-page folder or
		// reset the UID epoch of messages it cannot see.
		for id, old := range v.full.inbox {
			if next.inbox[id] != old {
				return nil, nil, errPage
			}
		}
	}
	batch := persistRescan(v.full, next, q, edited)
	merged, e := next.encode(next.messages)
	if e != nil {
		return nil, nil, e
	}
	// Refuse duplicate remote UIDs even if a stale page used fresh local IDs.
	full, e := parseDoc(merged)
	if e != nil {
		return nil, nil, e
	}
	rev := fmt.Sprintf("\"%x\"", sha256.Sum256(merged))
	return &pageView{page: v.page, total: len(full.slots), rev: rev, tag: pageTag(rev, v.page, body), visible: edited, rescan: batch}, merged, nil
}
