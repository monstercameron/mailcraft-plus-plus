// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const rescanMaxAffected = 256

type rescanMailboxFolder struct {
	ID          uint64  `json:"id"`
	Account     uint64  `json:"account"`
	Parent      *uint64 `json:"parent"`
	Name        string  `json:"name"`
	Kind        string  `json:"kind"`
	Remote      string  `json:"remote"`
	UIDValidity uint32  `json:"uidValidity"`
}

type rescanAccount struct {
	ID       uint64 `json:"id"`
	Email    string `json:"email"`
	Incoming struct{ Host string }
	SharedOf *uint64 `json:"sharedOf"`
}

type rescanCategory struct {
	Name string `json:"name"`
}

type rescanGuidance struct {
	Account     uint64 `json:"account"`
	Rule        uint64 `json:"rule"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Include     string `json:"include"`
	Exclude     string `json:"exclude"`
}

type rescanRulePart struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

type rescanRule struct {
	ID         uint64            `json:"id"`
	Name       string            `json:"name"`
	Enabled    bool              `json:"enabled"`
	Conditions []rescanRulePart  `json:"conditions"`
	Exceptions []json.RawMessage `json:"exceptions"`
	Actions    []rescanRulePart  `json:"actions"`
	Account    uint64            `json:"account"`
	Keep       string            `json:"keep"`
	Server     json.RawMessage   `json:"server"`
}

type rescanMessageMeta struct {
	ID         uint64   `json:"id"`
	Account    uint64   `json:"account"`
	Folder     uint64   `json:"folder"`
	UID        uint32   `json:"uid"`
	Received   int64    `json:"received"`
	Date       int64    `json:"date"`
	Draft      bool     `json:"draft"`
	MessageID  string   `json:"messageId"`
	Categories []string `json:"categories"`
}

type rescanPendingOp struct {
	Move *struct {
		Account uint64          `json:"account"`
		Message uint64          `json:"message"`
		From    string          `json:"from"`
		UID     uint32          `json:"uid"`
		Synced  json.RawMessage `json:"synced,omitempty"`
		To      uint64          `json:"to"`
	} `json:"move,omitempty"`
	Delete json.RawMessage `json:"delete,omitempty"`
}

type filingLabel struct {
	Name    string
	Key     string
	Rule    uint64
	Folder  uint64
	Hint    string
	Include string
	Exclude string
	Order   int
}

type filingDiff struct {
	affectedPrior   map[string]string   // lower key -> canonical prior name
	affectedTargets map[string][]string // lower prior key -> affected names (prior + renamed target)
	affectedCurrent map[string]string   // lower key -> canonical name (includes renamed targets)
	deletedKeys     map[string]bool
	priorManaged    map[uint64]bool
	currentManaged  map[uint64]bool
}

func (d *filingDiff) empty() bool {
	return len(d.affectedPrior) == 0
}

func rescanCategoryKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func rescanSameCategory(a, b string) bool {
	return rescanCategoryKey(a) == rescanCategoryKey(b)
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func parseCategoryWords(raw json.RawMessage) ([]string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}, true
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil && len(many) > 0 {
		return many, true
	}
	return nil, false
}

func safeFilingFolder(byID map[uint64]rescanMailboxFolder, account, folderID uint64) bool {
	cur := folderID
	for step := 0; step < 64; step++ {
		f, ok := byID[cur]
		if !ok || f.Account != account {
			return false
		}
		kind := strings.ToLower(f.Kind)
		if kind != "custom" && kind != "archive" && kind != "inbox" {
			return false
		}
		if cur == folderID && kind == "inbox" {
			return false
		}
		if f.Parent == nil {
			return true
		}
		cur = *f.Parent
	}
	return false
}

func isRescannableFolder(byID map[uint64]rescanMailboxFolder, account, folderID uint64) bool {
	cur := folderID
	for step := 0; step < 64; step++ {
		f, ok := byID[cur]
		if !ok || f.Account != account {
			return false
		}
		kind := strings.ToLower(f.Kind)
		if kind != "custom" && kind != "archive" && kind != "inbox" {
			return false
		}
		if f.Parent == nil {
			return true
		}
		cur = *f.Parent
	}
	return false
}

type parsedMailboxSnapshot struct {
	doc          *mailboxDoc
	accounts     []rescanAccount
	folders      map[uint64]rescanMailboxFolder
	inboxByAcct  map[uint64]rescanMailboxFolder
	sharedCats   []rescanCategory
	accountCats  map[uint64][]rescanCategory
	rules        []rescanRule
	guidance     []rescanGuidance
	pendingMoves map[uint64]uint32 // messageID -> original INBOX UID
}

func parseRescanSnapshot(doc *mailboxDoc) *parsedMailboxSnapshot {
	snap := &parsedMailboxSnapshot{
		doc:          doc,
		folders:      make(map[uint64]rescanMailboxFolder),
		inboxByAcct:  make(map[uint64]rescanMailboxFolder),
		accountCats:  make(map[uint64][]rescanCategory),
		pendingMoves: make(map[uint64]uint32),
	}
	if b := doc.fields["accounts"]; len(b) > 0 {
		_ = json.Unmarshal(b, &snap.accounts)
	}
	var folders []rescanMailboxFolder
	if b := doc.fields["folders"]; len(b) > 0 {
		_ = json.Unmarshal(b, &folders)
	}
	for _, f := range folders {
		snap.folders[f.ID] = f
		if strings.EqualFold(f.Kind, "inbox") {
			snap.inboxByAcct[f.Account] = f
		}
	}
	if b := doc.fields["categories"]; len(b) > 0 {
		_ = json.Unmarshal(b, &snap.sharedCats)
	}
	if b := doc.fields["accountCategories"]; len(b) > 0 {
		var rawMap map[string][]rescanCategory
		if json.Unmarshal(b, &rawMap) == nil {
			for k, list := range rawMap {
				if id, err := strconv.ParseUint(k, 10, 64); err == nil {
					snap.accountCats[id] = list
				}
			}
		}
	}
	if b := doc.fields["rules"]; len(b) > 0 {
		_ = json.Unmarshal(b, &snap.rules)
	}
	if b := doc.fields["neuralGuidance"]; len(b) > 0 {
		_ = json.Unmarshal(b, &snap.guidance)
	}
	if b := doc.fields["pending"]; len(b) > 0 {
		var ops []rescanPendingOp
		if json.Unmarshal(b, &ops) == nil {
			for _, op := range ops {
				if op.Move != nil && op.Move.UID > 0 && strings.EqualFold(op.Move.From, "inbox") && snap.folders[op.Move.To].Account == op.Move.Account {
					snap.pendingMoves[op.Move.Message] = op.Move.UID
				}
			}
		}
	}
	return snap
}

func (snap *parsedMailboxSnapshot) categoryOf(account uint64, name string) (string, bool) {
	list := snap.sharedCats
	if own, ok := snap.accountCats[account]; ok {
		list = own
	}
	for _, c := range list {
		if rescanSameCategory(c.Name, name) {
			return c.Name, true
		}
	}
	return "", false
}

func (snap *parsedMailboxSnapshot) filingLabels(account uint64) []filingLabel {
	for _, a := range snap.accounts {
		if a.ID == account && a.SharedOf != nil {
			return nil
		}
	}
	var out []filingLabel
	seen := make(map[string]bool)
	for _, r := range snap.rules {
		if !r.Enabled {
			continue
		}
		if r.Account != 0 && r.Account != account {
			continue
		}
		if len(r.Server) > 0 && string(bytes.TrimSpace(r.Server)) != "null" {
			continue
		}
		if r.Keep != "" && !strings.EqualFold(r.Keep, "here") {
			continue
		}
		if len(r.Exceptions) > 0 || len(r.Actions) != 1 || len(r.Conditions) != 1 {
			continue
		}
		if !strings.EqualFold(r.Actions[0].Type, "moveTo") || !strings.EqualFold(r.Conditions[0].Type, "category") {
			continue
		}
		var folderID uint64
		if json.Unmarshal(r.Actions[0].Value, &folderID) != nil || !safeFilingFolder(snap.folders, account, folderID) {
			continue
		}
		names, ok := parseCategoryWords(r.Conditions[0].Value)
		if !ok {
			continue
		}
		for _, rawName := range names {
			catName, exists := snap.categoryOf(account, rawName)
			if !exists {
				continue
			}
			key := rescanCategoryKey(catName)
			if seen[key] {
				continue
			}
			seen[key] = true
			var saved *rescanGuidance
			for i := range snap.guidance {
				g := &snap.guidance[i]
				if g.Account == account && g.Rule == r.ID && rescanSameCategory(g.Category, catName) {
					saved = g
					break
				}
			}
			fallback := strings.TrimPrefix(r.Name, catName+" — ")
			hint := fallback
			var inc, exc string
			if saved != nil {
				if saved.Description != "" {
					hint = saved.Description
				}
				inc = saved.Include
				exc = saved.Exclude
			}
			out = append(out, filingLabel{
				Name:    catName,
				Key:     key,
				Rule:    r.ID,
				Folder:  folderID,
				Hint:    truncateRunes(hint, 240),
				Include: truncateRunes(inc, 240),
				Exclude: truncateRunes(exc, 240),
				Order:   len(out),
			})
		}
	}
	return out
}

func diffFilingLabels(before, after []filingLabel) *filingDiff {
	d := &filingDiff{
		affectedPrior:   make(map[string]string),
		affectedTargets: make(map[string][]string),
		affectedCurrent: make(map[string]string),
		deletedKeys:     make(map[string]bool),
		priorManaged:    make(map[uint64]bool),
		currentManaged:  make(map[uint64]bool),
	}
	priorKeys := map[string]bool{}
	for _, b := range before {
		priorKeys[b.Key] = true
		d.priorManaged[b.Folder] = true
	}
	for _, a := range after {
		d.currentManaged[a.Folder] = true
	}
	afterByRuleKey := make(map[string]filingLabel, len(after))
	afterByRule := make(map[uint64][]filingLabel, len(after))
	afterByKey := make(map[string]filingLabel, len(after))
	for _, a := range after {
		afterByRuleKey[fmt.Sprintf("%d/%s", a.Rule, a.Key)] = a
		afterByRule[a.Rule] = append(afterByRule[a.Rule], a)
		afterByKey[a.Key] = a
	}

	// Detect priority inversions among surviving (same rule + same key) filters.
	type pair struct {
		rule   uint64
		key    string
		bOrder int
		aOrder int
	}
	var surviving []pair
	for _, b := range before {
		if a, ok := afterByRuleKey[fmt.Sprintf("%d/%s", b.Rule, b.Key)]; ok {
			surviving = append(surviving, pair{rule: b.Rule, key: b.Key, bOrder: b.Order, aOrder: a.Order})
		}
	}
	reordered := make(map[string]bool)
	for i := 0; i < len(surviving); i++ {
		for j := i + 1; j < len(surviving); j++ {
			if (surviving[i].bOrder < surviving[j].bOrder) != (surviving[i].aOrder < surviving[j].aOrder) {
				reordered[fmt.Sprintf("%d/%s", surviving[i].rule, surviving[i].key)] = true
				reordered[fmt.Sprintf("%d/%s", surviving[j].rule, surviving[j].key)] = true
			}
		}
	}

	for _, b := range before {
		rk := fmt.Sprintf("%d/%s", b.Rule, b.Key)
		if a, ok := afterByRuleKey[rk]; ok {
			if a.Name != b.Name || a.Folder != b.Folder || reordered[rk] {
				d.affectedPrior[b.Key] = b.Name
				d.affectedTargets[b.Key] = mergeAffectedNames(d.affectedTargets[b.Key], []string{b.Name, a.Name})
				d.affectedCurrent[a.Key] = a.Name
			}
			continue
		}
		// Same rule ID with a new category name -> rename or category reassignment.
		if sameRule := afterByRule[b.Rule]; len(sameRule) == 1 && !priorKeys[sameRule[0].Key] {
			d.affectedPrior[b.Key] = b.Name
			d.affectedCurrent[b.Key] = b.Name
			targets := []string{b.Name}
			for _, a := range sameRule {
				d.affectedCurrent[a.Key] = a.Name
				targets = append(targets, a.Name)
			}
			d.affectedTargets[b.Key] = mergeAffectedNames(d.affectedTargets[b.Key], targets)
			continue
		}
		// Same category name moved to a different rule ID in one save.
		if a, ok := afterByKey[b.Key]; ok {
			if a.Name != b.Name || a.Folder != b.Folder {
				d.affectedPrior[b.Key] = b.Name
				d.affectedTargets[b.Key] = mergeAffectedNames(d.affectedTargets[b.Key], []string{b.Name, a.Name})
				d.affectedCurrent[a.Key] = a.Name
			}
			continue
		}
		// Deleted or disabled or no longer a local filing filter.
		d.affectedPrior[b.Key] = b.Name
		d.affectedTargets[b.Key] = mergeAffectedNames(d.affectedTargets[b.Key], []string{b.Name})
		d.affectedCurrent[b.Key] = b.Name
		d.deletedKeys[b.Key] = true
	}
	return d
}

func mergeAffectedNames(existing []string, extra []string) []string {
	seen := make(map[string]bool, len(existing)+len(extra))
	out := make([]string, 0, len(existing)+len(extra))
	for _, list := range [][]string{existing, extra} {
		for _, name := range list {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			k := rescanCategoryKey(name)
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, name)
			if len(out) >= rescanMaxAffected {
				return out
			}
		}
	}
	return out
}

// Keep the complete membership snapshot inside the encrypted mailbox. Only
// this small window is sent to the browser, together with its editable rows.
const rescanWindow = 16

type rescanItem struct {
	Folder  uint64
	UID     uint32
	Tags    []string
	Managed bool
}
type rescanQueue struct {
	Account, Generation uint64
	Epoch               uint32
	Due                 int64
	Total               int
	Items               map[uint64]rescanItem
}
type rescanReceipt struct {
	All, Account, Generation uint64
	Done                     []uint64
}

func readQueue(doc *mailboxDoc) (q rescanQueue) {
	if raw := doc.fields["rescanJobs"]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &q)
	}
	return
}
func readReceipt(doc *mailboxDoc) (r rescanReceipt) {
	if raw := doc.fields["rescanReceipt"]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &r)
	}
	return
}
func (q rescanQueue) window() []uint64 {
	ids := make([]uint64, 0, len(q.Items))
	for id := range q.Items {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids[:min(len(ids), rescanWindow)]
}
func (q rescanQueue) batch(doc *mailboxDoc, visible map[uint64]bool) []byte {
	type row struct {
		ID uint64
		rescanItem
		Message json.RawMessage `json:",omitempty"`
	}
	rows := []row{}
	for _, id := range q.window() {
		r := row{ID: id, rescanItem: q.Items[id]}
		if !visible[id] {
			r.Message = doc.messages[id]
		}
		rows = append(rows, r)
	}
	b, _ := asJSON(map[string]any{"account": q.Account, "generation": q.Generation, "epoch": q.Epoch, "due": q.Due, "remaining": len(q.Items), "total": q.Total, "rows": rows})
	return b
}

// Apply receipts in the same transaction as the message changes. A lost
// reply cannot discard work. Never infer membership from a folder alone.
func updateRescan(before, after *mailboxDoc, q rescanQueue, now int64) rescanQueue {
	if q.Account != 0 {
		valid := false
		for _, f := range after.inbox {
			if f.Account == q.Account && f.UIDValidity == q.Epoch {
				valid = true
			}
		}
		if !valid {
			q = rescanQueue{}
		}
	}
	prior, receipt := readReceipt(before), readReceipt(after)
	all := receipt.All != 0 && receipt.All != prior.All
	changed := all
	for _, k := range []string{"rules", "categories", "accountCategories", "neuralGuidance"} {
		if !bytes.Equal(before.fields[k], after.fields[k]) {
			changed = true
			break
		}
	}
	if receipt.Generation == q.Generation && receipt.Account == q.Account {
		for _, id := range receipt.Done {
			delete(q.Items, id)
		}
	}
	if !changed || len(before.messages) == 0 {
		return q
	}
	old, next := parseRescanSnapshot(before), parseRescanSnapshot(after)
	for _, a := range old.accounts {
		if !strings.EqualFold(a.Incoming.Host, "imap.gmail.com") {
			continue
		}
		account := a.ID
		epoch := old.inboxByAcct[account].UIDValidity
		if epoch == 0 || next.inboxByAcct[account].UIDValidity != epoch {
			return rescanQueue{}
		}
		if q.Epoch != epoch || q.Account != account {
			q = rescanQueue{Account: account, Epoch: epoch}
		}
		b, n := old.filingLabels(account), next.filingLabels(account)
		full := all && receipt.Account == account
		// Guidance describes future matches. Only structural changes
		// or an explicit rescan should reconsider earlier filing.
		if !full && slices.EqualFunc(b, n, func(x, y filingLabel) bool {
			return x.Key == y.Key && x.Rule == y.Rule && x.Name == y.Name && x.Folder == y.Folder
		}) {
			if len(q.Items) > 0 && (!reflect.DeepEqual(old.sharedCats, next.sharedCats) || !reflect.DeepEqual(old.accountCats, next.accountCats)) {
				q.Due = now + 60_000
				q.Generation = max(q.Generation+1, uint64(now))
			}
			return q
		}
		diff := diffFilingLabels(b, n)
		if full || len(q.Items) == 0 {
			q.Items = make(map[uint64]rescanItem)
			q.Total = 0
		}
		q.Generation = max(q.Generation+1, uint64(now))
		q.Due = now + 60_000
		if full {
			q.Due = 0
		}
		if !full && diff.empty() {
			return q
		}
		for id, raw := range before.messages {
			var m, res rescanMessageMeta
			if json.Unmarshal(raw, &m) != nil || m.Account != account || m.Draft || !isRescannableFolder(old.folders, account, m.Folder) {
				continue
			}
			if json.Unmarshal(after.messages[id], &res) != nil || res.Account != account || m.MessageID != res.MessageID || res.Folder != m.Folder || res.Draft {
				continue
			}
			inbox := m.Folder == old.inboxByAcct[account].ID
			uid := m.UID
			if !inbox {
				uid = old.pendingMoves[id]
			}
			if uid == 0 || (full && inbox) || (inbox && m.UID != res.UID) || (!inbox && next.pendingMoves[id] != uid) {
				continue
			}
			var tags []string
			managed := false
			for _, cat := range m.Categories {
				if full {
					for _, l := range b {
						if rescanSameCategory(l.Name, cat) {
							tags = append(tags, cat)
							managed = managed || l.Folder == m.Folder
						}
					}
				} else if names, ok := diff.affectedTargets[rescanCategoryKey(cat)]; ok {
					tags = append(tags, names...)
					for _, l := range b {
						if l.Folder == m.Folder && rescanSameCategory(l.Name, cat) {
							managed = true
						}
					}
				}
			}
			if !full && len(tags) == 0 {
				continue
			}
			prev, exists := q.Items[id]
			if !exists {
				q.Total++
			}
			q.Items[id] = rescanItem{Folder: m.Folder, UID: uid, Tags: mergeAffectedNames(prev.Tags, tags), Managed: managed || prev.Managed}
		}
		return q
	}
	return rescanQueue{}
}

func projectRescan(doc *mailboxDoc, visible map[uint64]bool) func() {
	raw := doc.fields["rescanJobs"]
	if raw == nil {
		return func() {}
	}
	q := readQueue(doc)
	delete(doc.fields, "rescanJobs")
	doc.fields["rescanBatch"] = q.batch(doc, visible)
	return func() { delete(doc.fields, "rescanBatch"); doc.fields["rescanJobs"] = raw }
}

func persistRescan(before, after *mailboxDoc, q rescanQueue, visible map[uint64]bool) []byte {
	delete(after.fields, "rescanJobs")
	delete(after.fields, "rescanBatch")
	wasPending := len(q.Items) > 0
	updated := updateRescan(before, after, q, time.Now().UnixMilli())
	if len(updated.Items) > 0 {
		after.fields["rescanJobs"], _ = asJSON(updated)
	}
	if wasPending || len(updated.Items) > 0 {
		return updated.batch(after, visible)
	}
	return nil
}
