// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"net/mail"
	"os/exec"
	"strings"
	"time"
	"unicode"
)

type readerRule struct {
	Account               uint64
	Epoch, After          uint32
	Sender                string
	SenderOnly, Important bool
	Terms                 []string
}

type importanceBatch struct {
	senders   map[string][]readerRule
	positions []int
	input     bytes.Buffer
}

func newImportanceBatch(rules []readerRule, account uint64, epoch uint32) importanceBatch {
	b := importanceBatch{senders: make(map[string][]readerRule)}
	if account == 0 || epoch == 0 || len(rules) > 128 {
		return b
	}
	for _, r := range rules {
		if r.Account != account || r.Epoch != epoch || r.Sender == "" || len(r.Sender) > 320 {
			continue
		}
		if !r.SenderOnly && (len(r.Terms) < 2 || len(r.Terms) > 8) {
			continue
		}
		for _, term := range r.Terms {
			if len(term) == 0 || len(term) > 100 || strings.IndexFunc(term, func(c rune) bool { return !unicode.IsLetter(c) }) != -1 {
				return importanceBatch{}
			}
		}
		k := strings.ToLower(strings.TrimSpace(r.Sender))
		b.senders[k] = append(b.senders[k], r)
	}
	return b
}

func (b *importanceBatch) add(pos int, uid uint32, sender, subject string, src entry) {
	rules := b.senders[strings.ToLower(strings.TrimSpace(sender))]
	if len(rules) == 0 || uid == 0 || len(b.positions) >= 2048 || b.input.Len() >= 4<<20 || strings.ContainsAny(subject, "\r\n\t\x00") {
		return
	}
	for _, flag := range src.Flags {
		switch strings.ToLower(string(flag)) {
		case "\\deleted", "$junk", "\\junk", "$phishing":
			return
		}
	}
	h, err := mail.ReadMessage(bytes.NewReader(src.Header))
	if err != nil || len(h.Header["From"]) != 1 || strings.EqualFold(h.Header.Get("X-Spam-Flag"), "YES") {
		return
	}
	typ := strings.ToLower(h.Header.Get("Content-Type"))
	if strings.Contains(typ, "encrypted") || strings.Contains(typ, "pkcs7") || strings.Contains(typ, "pgp") {
		return
	}
	// One subject and tab-separated signed rules. No addresses, IDs,
	// explanations, credentials or message bodies are added to the pipe.
	var line strings.Builder
	line.WriteString(subject)
	for _, r := range rules {
		if uid <= r.After || !strings.EqualFold(strings.TrimSpace(sender), r.Sender) {
			continue
		}
		if r.Important {
			line.WriteString("\t+")
		} else {
			line.WriteString("\t-")
		}
		if r.SenderOnly {
			line.WriteByte('*')
		} else {
			line.WriteString(strings.Join(r.Terms, " "))
		}
	}
	if line.Len() == len(subject) || b.input.Len()+line.Len()+1 > 4<<20 {
		return
	}
	b.positions = append(b.positions, pos)
	b.input.WriteString(line.String())
	b.input.WriteByte('\n')
}

func (b *importanceBatch) apply(ctx context.Context, helper string, rows []readerRow) bool {
	if len(b.positions) == 0 {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, helper)
	cmd.Env = []string{}
	cmd.Stdin = &b.input
	result, err := cmd.Output()
	if err != nil || len(result) != len(b.positions) {
		return false
	}
	for i, pos := range b.positions {
		if result[i] > 1 {
			return false
		}
		rows[pos].Important = result[i] == 1
	}
	return true
}
