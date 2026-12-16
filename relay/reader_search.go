// SPDX-License-Identifier: MIT
package main

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type readerSearch struct {
	from       []string
	subject    []string
	text       []string
	hasAfter   bool
	afterUnix  int64
	hasBefore  bool
	beforeUnix int64
	wantUnread bool
	wantRead   bool
	impossible bool
}

// parseReaderSearch parses combinable mobile search filters (from:, subject:,
// after:, before:, is:unread, is:read) while preserving plain-text substring
// runs and treating unknown colon prefixes as plain text.
func parseReaderSearch(raw string) readerSearch {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return readerSearch{}
	}

	var out readerSearch
	plainStart, plainEnd := -1, -1
	flushPlain := func() {
		if plainStart >= 0 && plainEnd > plainStart {
			if part := strings.ToLower(strings.TrimSpace(trimmed[plainStart:plainEnd])); part != "" {
				out.text = append(out.text, part)
			}
		}
		plainStart, plainEnd = -1, -1
	}

	i := 0
	for i < len(trimmed) {
		r, size := utf8.DecodeRuneInString(trimmed[i:])
		if unicode.IsSpace(r) {
			i += size
			continue
		}

		tokStart := i
		inQuotes := false
		for i < len(trimmed) {
			ch := trimmed[i]
			if inQuotes {
				if ch == '\\' && i+1 < len(trimmed) && (trimmed[i+1] == '"' || trimmed[i+1] == '\\') {
					i += 2
					continue
				}
				if ch == '"' {
					inQuotes = false
					i++
					continue
				}
				i++
				continue
			}
			if ch == '"' {
				inQuotes = true
				i++
				continue
			}
			rr, sz := utf8.DecodeRuneInString(trimmed[i:])
			if unicode.IsSpace(rr) {
				break
			}
			i += sz
		}
		tokEnd := i
		tok := trimmed[tokStart:tokEnd]

		if tok[0] == '"' {
			flushPlain()
			if phrase := strings.ToLower(strings.TrimSpace(unquoteSearchValue(tok))); phrase != "" {
				out.text = append(out.text, phrase)
			}
			continue
		}

		if out.applyFilterToken(tok) {
			flushPlain()
			continue
		}

		if plainStart < 0 {
			plainStart = tokStart
		}
		plainEnd = tokEnd
	}
	flushPlain()

	if out.wantUnread && out.wantRead {
		out.impossible = true
	}
	if out.hasAfter && out.hasBefore && out.afterUnix >= out.beforeUnix {
		out.impossible = true
	}
	return out
}

func (q *readerSearch) applyFilterToken(tok string) bool {
	colon := strings.IndexByte(tok, ':')
	if colon <= 0 {
		return false
	}
	key := strings.ToLower(tok[:colon])
	rawVal := tok[colon+1:]
	val := strings.TrimSpace(unquoteSearchValue(rawVal))

	switch key {
	case "from":
		if val != "" {
			q.from = append(q.from, strings.ToLower(val))
		}
		return true
	case "subject":
		if val != "" {
			q.subject = append(q.subject, strings.ToLower(val))
		}
		return true
	case "after":
		if val == "" {
			return true
		}
		ts, ok := parseSearchDate(val)
		if !ok {
			q.impossible = true
			return true
		}
		if !q.hasAfter || ts > q.afterUnix {
			q.afterUnix = ts
			q.hasAfter = true
		}
		return true
	case "before":
		if val == "" {
			return true
		}
		ts, ok := parseSearchDate(val)
		if !ok {
			q.impossible = true
			return true
		}
		if !q.hasBefore || ts < q.beforeUnix {
			q.beforeUnix = ts
			q.hasBefore = true
		}
		return true
	case "is":
		switch strings.ToLower(val) {
		case "unread":
			q.wantUnread = true
			return true
		case "read":
			q.wantRead = true
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func unquoteSearchValue(s string) string {
	if s == "" || s[0] != '"' {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 1; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\') {
			b.WriteByte(s[i+1])
			i++
			continue
		}
		if s[i] == '"' {
			break
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func parseSearchDate(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	for _, layout := range []string{time.DateOnly, "2006/01/02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Unix(), true
		}
	}
	return 0, false
}

func (q readerSearch) matches(r readerRow) bool {
	if q.impossible {
		return false
	}
	if q.wantUnread && r.Read {
		return false
	}
	if q.wantRead && !r.Read {
		return false
	}
	if q.hasAfter && (r.Date <= 0 || r.Date < q.afterUnix) {
		return false
	}
	if q.hasBefore && (r.Date <= 0 || r.Date >= q.beforeUnix) {
		return false
	}
	if len(q.from) > 0 {
		sender := strings.ToLower(r.Sender)
		email := strings.ToLower(r.Email)
		for _, want := range q.from {
			if !strings.Contains(sender, want) && !strings.Contains(email, want) {
				return false
			}
		}
	}
	if len(q.subject) > 0 {
		subject := strings.ToLower(r.Subject)
		for _, want := range q.subject {
			if !strings.Contains(subject, want) {
				return false
			}
		}
	}
	if len(q.text) > 0 {
		haystack := strings.ToLower(strings.Join([]string{
			r.Sender,
			r.Email,
			r.Subject,
			r.Folder,
			strings.Join(r.Categories, " "),
			r.Preview,
			r.Summary,
		}, "\n"))
		for _, want := range q.text {
			if !strings.Contains(haystack, want) {
				return false
			}
		}
	}
	return true
}
