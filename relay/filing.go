// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
)

// Learned filing is an encrypted side document, separate from the owner's
// rules and prompts. The web writer commits actual moves with MailCraft.
const filingKey = "learned-filing"

type routeTarget struct {
	Name         string
	Rule, Folder uint64
	Keep         bool
}
type routePattern struct {
	ID, Scope, Sender, Phrase string
	Links                     []string
	After                     uint32
	Target                    routeTarget
}
type routeChoice struct {
	Batch           string
	Target          routeTarget
	Had, Undo, Done bool
	Local           uint64
	Identity        string
}
type filingBook struct {
	Actions     map[uint32]phoneChange `json:"Actions,omitempty"`
	Key         string
	Epoch       uint32
	Patterns    []routePattern
	Choices     map[uint32]routeChoice
	Last, Nonce string
}
type filingInput struct {
	Action, ID, Scope, Category, Phrase, Sender, Stamp, Known string
	UID, Epoch                                                uint32
	Local                                                     uint64
	Existing, Future, Keep                                    bool
}
type filingExample struct{ Sender, Subject string }
type filingResponse struct {
	Stamp              string
	Categories         []string
	Patterns           []routePattern
	Suggestions        []string
	Matches, Protected int
	Examples           []filingExample
	Undo               bool
	Sender, Subject    string
	Folder             string `json:",omitempty"`
}
type filingOp struct {
	Change  *phoneChange
	UID     uint32
	Choice  routeChoice
	Message json.RawMessage
}
type filingSync struct {
	Stamp    string
	Epoch    uint32
	Patterns []routePattern
	Locked   []uint32
	Ops      []filingOp
	Index    struct {
		Validity uint32
		Total    int
		Rows     []entry
	}
	Undo bool
}

func loadBook(raw []byte, key string, epoch uint32) (filingBook, error) {
	var b filingBook
	if len(raw) > 0 && json.Unmarshal(raw, &b) != nil {
		return b, errPage
	}
	if b.Key != key || b.Epoch != epoch {
		b = filingBook{Key: key, Epoch: epoch}
	}
	if b.Choices == nil {
		b.Choices = map[uint32]routeChoice{}
	}
	return b, nil
}
func (s *storage) saveBook(ctx context.Context, tx *sql.Tx, b filingBook) error {
	raw, e := asJSON(b)
	if e != nil || len(raw) > 16<<20 {
		return errPage
	}
	rev := fmt.Sprintf("%q", fingerprint(raw))
	_, e = tx.ExecContext(ctx, "INSERT OR REPLACE INTO documents(name,rev,content,saved) VALUES(?,?,?,unixepoch())", filingKey, rev, s.seal("doc/"+filingKey+"/"+rev, raw))
	return e
}
func (t routeTarget) valid(labels []filingLabel) bool {
	if t.Keep {
		return true
	}
	for _, l := range labels {
		if l.Name == t.Name && l.Rule == t.Rule && l.Folder == t.Folder {
			return true
		}
	}
	return false
}
func hasFilingCategory(categories []string, name string) bool {
	return slices.ContainsFunc(categories, func(n string) bool { return rescanSameCategory(n, name) })
}
func filedTargetFor(m *readerMessage, labels []filingLabel, prev routeChoice, hasPrev bool) (routeTarget, bool) {
	if hasPrev && !prev.Undo && !prev.Target.Keep && prev.Target.Folder == m.Folder && prev.Target.valid(labels) && hasFilingCategory(m.Categories, prev.Target.Name) {
		return prev.Target, true
	}
	for _, l := range labels {
		if l.Folder == m.Folder && hasFilingCategory(m.Categories, l.Name) {
			return routeTarget{Name: l.Name, Rule: l.Rule, Folder: l.Folder}, true
		}
	}
	return routeTarget{}, false
}
func filingLinks(h []byte) []string {
	msg, e := mail.ReadMessage(bytes.NewReader(h))
	if e != nil {
		return nil
	}
	var ids []string
	for _, field := range []string{"Message-Id", "In-Reply-To", "References"} {
		for _, v := range strings.Fields(msg.Header.Get(field)) {
			if len(v) > 3 && len(v) <= 512 && strings.HasPrefix(v, "<") && strings.HasSuffix(v, ">") && strings.Contains(v, "@") && !slices.Contains(ids, v) {
				ids = append(ids, v)
				if len(ids) == 32 {
					return ids
				}
			}
		}
	}
	return ids
}
func (p routePattern) matches(m *readerMessage, src entry) bool {
	switch p.Scope {
	case "thread":
		for _, link := range filingLinks(src.Header) {
			if slices.Contains(p.Links, link) {
				return true
			}
		}
		return false
	case "sender", "similar":
		return strings.EqualFold(strings.TrimSpace(m.From.Email), p.Sender) && (p.Scope == "sender" || strings.Contains(strings.ToLower(m.Subject), strings.ToLower(p.Phrase)))
	}
	return false
}
func (s *relay) filing(out http.ResponseWriter, r *http.Request, device *readerDevice) {
	if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" || s.store == nil || !s.sealedReady() {
		out.WriteHeader(400)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(out, r.Body, 8192))
	var in filingInput
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err != nil || d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF {
		out.WriteHeader(400)
		return
	}
	if device != nil {
		if in.Action == "sync" || in.Local != 0 || in.UID != 0 {
			out.WriteHeader(403)
			return
		}
		if in.Action != "options" && in.Action != "preview" {
			sig, err := base64.StdEncoding.Strict().DecodeString(r.Header.Get("X-Filing-Signature"))
			digest := sha256.Sum256([]byte("MailCraft filing v1\n" + s.origin + "\n" + device.id + "\n" + string(raw)))
			if err != nil || !ecdsa.VerifyASN1(device.key, digest[:], sig) {
				out.WriteHeader(403)
				return
			}
		}
	}
	select {
	case s.documentSlots <- struct{}{}:
		defer func() { <-s.documentSlots }()
	default:
		out.WriteHeader(429)
		return
	}
	data, status := s.store.filingRequest(r.Context(), in)
	out.Header().Set("Content-Type", "application/json")
	out.WriteHeader(status)
	if status == 200 {
		json.NewEncoder(out).Encode(data)
	}
}

func (s *storage) filingRequest(ctx context.Context, in filingInput) (any, int) {
	s.pageMu.Lock()
	defer s.pageMu.Unlock()
	if in.Action == "sync" && in.Known != "" && in.Known == s.readerRevision(ctx) {
		return nil, 204
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, 503
	}
	defer tx.Rollback()
	rev, body, e := s.readDoc(ctx, tx, "mailbox")
	if e != nil {
		return nil, 503
	}
	prefs, config, e := s.readDoc(ctx, tx, "preferences")
	if e != nil {
		return nil, 503
	}
	bookRev, raw, e := s.readDoc(ctx, tx, filingKey)
	if e != nil {
		return nil, 503
	}
	tx.Rollback()
	doc, e := parseDoc(body)
	if e != nil || len(doc.inbox) != 1 {
		return nil, 409
	}
	key := mailboxAccount(body)
	if key == "" {
		return nil, 409
	}
	idx, e := s.completeIndex(ctx, key)
	if e != nil {
		return nil, 409
	}
	var box inboxFolder
	for _, v := range doc.inbox {
		box = v
	}
	if box.UIDValidity == 0 || box.UIDValidity != idx.Validity {
		return nil, 409
	}
	stamp := readerSnapshot(rev+"/"+prefs+"/"+bookRev, key, idx.revision)
	b, e := loadBook(raw, key, idx.Validity)
	if e != nil {
		return nil, 503
	}
	meta := parseRescanSnapshot(doc)
	labels := meta.filingLabels(box.Account)
	labels = slices.DeleteFunc(labels, func(l filingLabel) bool { return meta.folders[l.Folder].Remote != "" })
	if in.Action == "sync" {
		return filingChanges(doc, idx, b, box, stamp, labels), 200
	}
	var pref struct{ NeverScan []string }
	if len(config) > 0 && json.Unmarshal(config, &pref) != nil {
		return nil, 409
	}
	blocked := map[string]bool{}
	for _, v := range pref.NeverScan {
		blocked[strings.ToLower(strings.TrimSpace(v))] = true
	}
	// Finishing a move changes the mailbox revision, but not which
	// batch the user chose to undo. A new decision always rotates Nonce.
	decision := fingerprint([]byte(fmt.Sprintf("choices/%s/%d/%s", key, idx.Validity, b.Nonce)))
	reply := filingResponse{Stamp: decision, Undo: b.Last != "", Patterns: b.Patterns}
	var target routeTarget
	for _, l := range labels {
		reply.Categories = append(reply.Categories, l.Name)
		if l.Name == in.Category {
			target = routeTarget{l.Name, l.Rule, l.Folder, false}
		}
	}
	if in.Keep {
		target = routeTarget{Keep: true}
	}
	if in.Action == "undo" || in.Action == "forget" {
		if in.Stamp != decision {
			return nil, 409
		}
		if in.Action == "undo" {
			if b.Last == "" {
				return nil, 409
			}
			for uid, v := range b.Choices {
				if v.Batch != b.Last {
					continue
				}
				// The web writer might already hold this operation. Keep an
				// inverse until its next commit so even a late move is undone.
				if !v.Target.Keep {
					v.Undo = true
					v.Done = false
					b.Choices[uid] = v
				} else {
					delete(b.Choices, uid)
				}
			}
			b.Patterns = slices.DeleteFunc(b.Patterns, func(p routePattern) bool { return p.ID == b.Last })
			b.Last = ""
		} else {
			n := len(b.Patterns)
			b.Patterns = slices.DeleteFunc(b.Patterns, func(p routePattern) bool { return p.ID == in.ID })
			if n == len(b.Patterns) {
				return nil, 409
			}
		}
		return s.commitBook(ctx, b, stamp, idx, key)
	}
	if in.Action != "options" && in.Action != "preview" && in.Action != "apply" {
		return nil, 400
	}
	if in.Action == "apply" && in.Stamp == "" {
		return nil, 409
	}
	source := in.UID
	if in.ID != "" {
		if len(in.ID) != 64 {
			return nil, 400
		}
		source = 0
		for _, src := range idx.Rows {
			if in.ID == fingerprint([]byte("reader/"+bodyID(key, idx.Validity, src.UID))) {
				source = uint32(src.UID)
				break
			}
		}
		if source == 0 {
			return nil, 409
		}
	} else if source != 0 && (in.Epoch != idx.Validity || in.Local == 0 || doc.byUID[source].ID != in.Local) {
		return nil, 409
	}
	if in.Action == "options" && source == 0 && in.Category == "" {
		return reply, 200
	}
	type row struct {
		m   *readerMessage
		src entry
	}
	var candidates []row
	var seed *readerMessage
	var seedSource entry
	var links []string
	var filedTarget routeTarget
	var filedHad bool
	prior := map[string]int{}
	for _, src := range idx.Rows {
		if ctx.Err() != nil {
			return nil, 503
		}
		uid := uint32(src.UID)
		if b.Actions[uid].Trash {
			continue
		}
		known, exists := doc.byUID[uid]
		if hasDraftFlag(src.Flags) || exists && (known.ID == 0 || known.Draft || known.Account != box.Account) {
			continue
		}
		var m *readerMessage
		if exists {
			m = &readerMessage{}
			if json.Unmarshal(doc.messages[known.ID], m) != nil {
				return nil, 409
			}
		} else {
			m = readerHeader(src.Header, uid, box.ID)
		}
		if readerExcluded(m, blocked) || m.From.Email == "" {
			continue
		}
		sender := strings.ToLower(strings.TrimSpace(m.From.Email))
		if m.Folder != box.ID {
			if target.Folder == m.Folder && hasFilingCategory(m.Categories, target.Name) {
				prior[sender]++
			}
			if uid == source && m.UID == 0 {
				prev, hasPrev := b.Choices[uid]
				if !(hasPrev && prev.Undo && !prev.Done) {
					if matched, ok := filedTargetFor(m, labels, prev, hasPrev); ok && meta.folders[matched.Folder].Name != "" {
						filedTarget = matched
						seed = m
						seedSource = src
						reply.Sender = sender
						reply.Subject = readerClip(m.Subject, 240)
						reply.Folder = readerClip(meta.folders[matched.Folder].Name, 240)
					}
				}
			}
			continue
		}
		if c, exists := b.Choices[uid]; exists && !c.Undo {
			if uid == source && !c.Done && !c.Target.Keep && c.Target.valid(labels) &&
				(c.Local == 0 || m.ID == c.Local) && (c.Identity == "" || c.Identity == m.MessageID) &&
				meta.folders[c.Target.Folder].Name != "" {
				filedTarget = c.Target
				filedHad = c.Had
				seed = m
				seedSource = src
				reply.Sender = sender
				reply.Subject = readerClip(m.Subject, 240)
				reply.Folder = readerClip(meta.folders[c.Target.Folder].Name, 240)
				continue
			}
			reply.Protected++
			continue
		}
		if uid == source {
			seed = m
			seedSource = src
			links = filingLinks(src.Header)
			reply.Sender = sender
			reply.Subject = readerClip(m.Subject, 240)
		}
		candidates = append(candidates, row{m, src})
	}
	if source != 0 && seed == nil {
		return nil, 409
	}
	if in.Action == "options" {
		if filedTarget.Rule != 0 {
			reply.Protected = 0
			return reply, 200
		}
		seen := map[string]bool{}
		for _, r := range candidates {
			sender := strings.ToLower(strings.TrimSpace(r.m.From.Email))
			if !seen[sender] && prior[sender] > 0 {
				reply.Suggestions = append(reply.Suggestions, sender)
				seen[sender] = true
			}
		}
		sort.SliceStable(reply.Suggestions, func(i, j int) bool { return prior[reply.Suggestions[i]] > prior[reply.Suggestions[j]] })
		reply.Suggestions = reply.Suggestions[:min(len(reply.Suggestions), 12)]
		return reply, 200
	}
	if filedTarget.Rule != 0 {
		if !in.Keep || in.Category != "" {
			return nil, 409
		}
		if in.Scope != "one" || in.Existing || in.Future || in.Phrase != "" || in.Sender != "" {
			return nil, 400
		}
		applying := in.Action == "apply"
		in.Action = "preview"
		supplied := in.Stamp
		in.Stamp = ""
		payload, _ := asJSON(in)
		reply.Stamp = fingerprint(append([]byte(stamp), payload...))
		reply.Matches = 1
		reply.Protected = 0
		reply.Examples = []filingExample{{readerClip(seed.From.Email, 160), readerClip(seed.Subject, 180)}}
		if !applying {
			return reply, 200
		}
		if supplied != reply.Stamp {
			return nil, 409
		}
		b.Choices[source] = routeChoice{
			Target:   filedTarget,
			Had:      filedHad,
			Undo:     true,
			Done:     false,
			Local:    seed.ID,
			Identity: seed.MessageID,
		}
		return s.commitBook(ctx, b, stamp, idx, key)
	}
	if !target.valid(labels) || !in.Keep && target.Rule == 0 {
		return nil, 409
	}
	p := routePattern{Target: target, Sender: strings.ToLower(strings.TrimSpace(in.Sender)), Scope: in.Scope, Phrase: strings.TrimSpace(in.Phrase)}
	if seed != nil {
		p.Sender = reply.Sender
	}
	if len(idx.Rows) > 0 {
		p.After = uint32(idx.Rows[0].UID)
	}
	switch p.Scope {
	case "one":
		if seed == nil || in.Future {
			return nil, 400
		}
	case "thread":
		if seed == nil || len(links) == 0 {
			return nil, 422
		}
		p.Links = links
	case "similar", "sender":
		addr, err := mail.ParseAddress(p.Sender)
		if err != nil || addr.Address != p.Sender || len(p.Sender) > 320 || blocked[p.Sender] || p.Scope == "similar" && (utf8.RuneCountInString(p.Phrase) < 3 || len(p.Phrase) > 512) {
			return nil, 422
		}
	default:
		return nil, 400
	}
	if source == 0 && !in.Existing {
		return nil, 422
	}
	if seed != nil && p.Scope != "one" && !p.matches(seed, seedSource) {
		return nil, 422
	}
	applying := in.Action == "apply"
	in.Action = "preview"
	supplied := in.Stamp
	in.Stamp = ""
	payload, _ := asJSON(in)
	reply.Stamp = fingerprint(append([]byte(stamp), payload...))
	var matched []row
	for _, r := range candidates {
		if uint32(r.src.UID) != source && (!in.Existing || !p.matches(r.m, r.src)) {
			continue
		}
		matched = append(matched, r)
		if len(reply.Examples) < 5 {
			reply.Examples = append(reply.Examples, filingExample{readerClip(r.m.From.Email, 160), readerClip(r.m.Subject, 180)})
		}
	}
	reply.Matches = len(matched)
	if !applying {
		return reply, 200
	}
	if supplied != reply.Stamp || len(matched) == 0 {
		return nil, 409
	}
	if len(matched) > 500 || len(b.Patterns) >= 128 && in.Future {
		return nil, 422
	}
	p.ID = reply.Stamp
	if in.Future {
		b.Patterns = append(b.Patterns, p)
	}
	b.Last = p.ID
	for _, r := range matched {
		uid := uint32(r.src.UID)
		b.Choices[uid] = routeChoice{Batch: p.ID, Target: target, Had: hasFilingCategory(r.m.Categories, target.Name), Local: r.m.ID, Identity: r.m.MessageID, Done: target.Keep}
	}
	return s.commitBook(ctx, b, stamp, idx, key)
}

func (s *storage) commitBook(ctx context.Context, b filingBook, stamp string, idx *index, key string) (any, int) {
	if ctx.Err() != nil {
		return nil, 409
	}
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	if idx.revision != s.inbox.revision || s.inbox.account != key {
		return nil, 409
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, 503
	}
	defer tx.Rollback()
	var rev string
	if tx.QueryRowContext(ctx, readerVersionSQL).Scan(&rev) != nil || readerSnapshot(rev, key, idx.revision) != stamp {
		return nil, 409
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	b.Nonce = hex.EncodeToString(nonce[:])
	if s.saveBook(ctx, tx, b) != nil || tx.Commit() != nil {
		return nil, 503
	}
	return map[string]any{"Undo": b.Last != ""}, 200
}

func filingChanges(doc *mailboxDoc, idx *index, b filingBook, box inboxFolder, stamp string, labels []filingLabel) filingSync {
	out := filingSync{Stamp: stamp, Epoch: idx.Validity, Patterns: b.Patterns, Undo: b.Last != "", Locked: []uint32{}, Ops: []filingOp{}}
	out.Index.Validity = idx.Validity
	out.Index.Rows = []entry{}
	out.Index.Total = len(idx.Rows)
	size := 0
	for uid, change := range b.Actions {
		if len(out.Ops) >= 16 {
			break
		}
		old, exists := doc.byUID[uid]
		src, live := idx.find(imap.UID(uid))
		if !live && !change.Trash {
			continue
		}
		op := filingOp{UID: uid, Change: &change}
		if exists {
			if old.ID == 0 || old.Draft || old.Account != box.Account || change.Local != 0 && old.ID != change.Local {
				continue
			}
			if old.Folder == box.ID {
				op.Message = doc.messages[old.ID]
				if size+len(op.Message) > 8<<20 {
					continue
				}
				size += len(op.Message)
			}
		} else {
			if change.Trash || change.Local != 0 || len(src.Header) == 0 {
				continue
			}
			out.Index.Rows = append(out.Index.Rows, src)
		}
		out.Ops = append(out.Ops, op)
	}
	for _, src := range idx.Rows {
		uid := uint32(src.UID)
		c, ok := b.Choices[uid]
		if !ok {
			continue
		}
		if !c.Undo || doc.byUID[uid].Folder == c.Target.Folder {
			out.Locked = append(out.Locked, uid)
		}
		if _, updating := b.Actions[uid]; updating {
			continue
		}
		if c.Done || c.Target.Keep || len(out.Ops) >= 16 || !c.Target.valid(labels) {
			continue
		}
		m, exists := doc.byUID[uid]
		op := filingOp{UID: uid, Choice: c}
		if exists {
			if m.ID == 0 || m.Draft || m.Account != box.Account || c.Local != 0 && c.Local != m.ID {
				continue
			}
			if c.Undo {
				if m.Folder != c.Target.Folder {
					continue
				}
			} else {
				if m.Folder != box.ID {
					continue
				}
				op.Message = doc.messages[m.ID]
				if size+len(op.Message) > 5<<20 {
					continue
				}
				size += len(op.Message)
			}
		} else {
			if c.Local != 0 || c.Undo || len(src.Header) == 0 {
				continue
			}
			out.Index.Rows = append(out.Index.Rows, src)
		}
		out.Ops = append(out.Ops, op)
	}
	return out
}

// The ordinary mailbox writer may bring a confirmed off-page row into its
// editable projection. Only grant the exact stable IDs of pending choices.
func (s *storage) filingForEdit(ctx context.Context, tx *sql.Tx, v *pageView) (*filingBook, error) {
	_, raw, e := s.readDoc(ctx, tx, filingKey)
	if e != nil || len(raw) == 0 {
		return nil, e
	}
	if len(v.full.inbox) != 1 {
		return nil, nil
	}
	var account []struct{ Email string }
	if json.Unmarshal(v.full.fields["accounts"], &account) != nil || len(account) != 1 {
		return nil, nil
	}
	for _, f := range v.full.inbox {
		b, e := loadBook(raw, accountID(account[0].Email), f.UIDValidity)
		if e != nil {
			return nil, e
		}
		v.approved = map[uint64]bool{}
		for uid, c := range b.Actions {
			if c.Local != 0 && v.full.byUID[uid].ID == c.Local && v.full.byUID[uid].Folder == f.ID {
				v.approved[c.Local] = true
			}
		}
		for uid, c := range b.Choices {
			if !c.Done && c.Local != 0 && v.full.byUID[uid].ID == c.Local && v.full.byUID[uid].Folder == f.ID {
				v.approved[c.Local] = true
			}
		}
		return &b, nil
	}
	return nil, nil
}
func (s *storage) settleFiling(ctx context.Context, tx *sql.Tx, b *filingBook, data []byte) error {
	if b == nil {
		return nil
	}
	pending := len(b.Actions) > 0
	for _, c := range b.Choices {
		if !c.Done {
			pending = true
			break
		}
	}
	if !pending {
		return nil
	}
	after, e := parseDoc(data)
	if e != nil {
		return e
	}
	changed := false
	var importance struct {
		Marks map[uint64]struct{ Important, Manual bool }
	}
	if len(b.Actions) > 0 && len(after.fields["learnedImportance"]) > 0 {
		if json.Unmarshal(after.fields["learnedImportance"], &importance) != nil {
			return errPage
		}
	}
	for uid, c := range b.Actions {
		m := after.byUID[uid]
		if c.Trash {
			if m.ID == 0 {
				delete(b.Actions, uid)
				changed = true
			}
			continue
		}
		if m.ID == 0 || c.Local != 0 && c.Local != m.ID {
			continue
		}
		if c.Important != nil {
			mark := importance.Marks[m.ID]
			if !mark.Manual || mark.Important != *c.Important {
				continue
			}
		}
		if c.Read != nil && m.Read != *c.Read {
			continue
		}
		delete(b.Actions, uid)
		changed = true
	}
	for uid, c := range b.Choices {
		if c.Done {
			continue
		}
		m := after.byUID[uid]
		if m.ID == 0 || c.Local != 0 && m.ID != c.Local {
			continue
		}
		if _, inbox := after.inbox[m.Folder]; c.Undo && inbox {
			delete(b.Choices, uid)
			changed = true
		} else if (!c.Undo && !inbox && m.Folder != c.Target.Folder) || (c.Undo && m.Folder != c.Target.Folder) {
			delete(b.Choices, uid)
			changed = true
		} else if m.Folder == c.Target.Folder && (!c.Undo || c.Local == 0) {
			var info readerMessage
			if json.Unmarshal(after.messages[m.ID], &info) == nil && hasFilingCategory(info.Categories, c.Target.Name) {
				c.Done = !c.Undo
				c.Local = m.ID
				c.Identity = info.MessageID
				b.Choices[uid] = c
				changed = true
			}
		}
	}
	if changed {
		return s.saveBook(ctx, tx, *b)
	}
	return nil
}

// Until the web writer acknowledges the operation, Android shows its intended
// result. Never project over a move to a different folder.
func projectChoice(c routeChoice, m *readerMessage, inbox uint64, folders map[uint64]string) {
	if c.Done || c.Target.Keep || c.Local != 0 && m.ID != c.Local || c.Identity != "" && c.Identity != m.MessageID || folders[c.Target.Folder] == "" {
		return
	}
	if c.Undo {
		if m.Folder != c.Target.Folder {
			return
		}
		m.Folder = inbox
		if !c.Had {
			m.Categories = slices.DeleteFunc(m.Categories, func(n string) bool { return rescanSameCategory(n, c.Target.Name) })
		}
	} else if m.Folder == inbox {
		m.Folder = c.Target.Folder
		if !hasFilingCategory(m.Categories, c.Target.Name) {
			m.Categories = append(m.Categories, c.Target.Name)
		}
	}
}
