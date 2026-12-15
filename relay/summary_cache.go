// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
)

const (
	summaryCacheSchema = `
CREATE TABLE IF NOT EXISTS summary_cache(
    id TEXT PRIMARY KEY,
    content BLOB NOT NULL,
    saved INTEGER NOT NULL
) WITHOUT ROWID;`
	purposeListSummary    = "list-summary"
	purposeManualSummary  = "manual-summary"
	maxListSummaryChars   = 4000
	maxListSummaryBytes   = 16 << 10
	maxManualSummaryChars = 16000
	maxManualSummaryBytes = 32 << 10
)

type summaryBounds struct {
	chars  int
	bytes  int
	source *summaryKey
}

var (
	listSummaryBounds   = summaryBounds{chars: maxListSummaryChars, bytes: maxListSummaryBytes}
	manualSummaryBounds = summaryBounds{chars: maxManualSummaryChars, bytes: maxManualSummaryBytes}
)

type summaryKey struct {
	Kind        string `json:"kind"`
	Email       string `json:"email"`
	Mailbox     string `json:"mailbox"`
	UIDValidity uint32 `json:"uid_validity"`
	UID         uint32 `json:"uid"`
	Digest      string `json:"digest"`
}

// Cached IMAP summaries follow the same complete-Inbox requirement as
// message bodies and attachments. Manual and local summaries have no UID.
func (s *relay) summarySourceStatus(ctx context.Context, key *summaryKey) int {
	if key == nil || key.Kind != "imap" {
		return http.StatusOK
	}
	if s.store == nil {
		return http.StatusServiceUnavailable
	}
	return s.store.currentMessage(ctx, accountID(strings.TrimSpace(key.Email)), key.UIDValidity, imap.UID(key.UID))
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func listSummaryCacheKey(k *summaryKey) (string, bool) {
	if k == nil {
		return "", false
	}
	switch k.Kind {
	case "imap":
		email := strings.ToLower(strings.TrimSpace(k.Email))
		if email == "" || len(email) > 320 || strings.ContainsAny(email, "\x00\r\n") {
			return "", false
		}
		if !strings.EqualFold(strings.TrimSpace(k.Mailbox), "INBOX") || k.UIDValidity == 0 || k.UID == 0 || k.Digest != "" {
			return "", false
		}
		preimage := "summary-cache-v1\x00" + purposeListSummary + "\x00imap\x00" + email + "\x00INBOX\x00" +
			strconv.FormatUint(uint64(k.UIDValidity), 10) + "\x00" + strconv.FormatUint(uint64(k.UID), 10)
		return fmt.Sprintf("%x", sha256.Sum256([]byte(preimage))), true
	case "content":
		if k.Email != "" || k.Mailbox != "" || k.UIDValidity != 0 || k.UID != 0 || !isLowerHex64(k.Digest) {
			return "", false
		}
		preimage := "summary-cache-v1\x00" + purposeListSummary + "\x00content\x00" + k.Digest
		return fmt.Sprintf("%x", sha256.Sum256([]byte(preimage))), true
	default:
		return "", false
	}
}

func manualSummaryCacheKey(messages []mailPrompt) string {
	h := sha256.New()
	_, _ = h.Write([]byte("summary-cache-v1\x00" + purposeManualSummary + "\x00prompt\x00"))
	for _, m := range messages {
		_, _ = h.Write([]byte(strconv.Itoa(len(m.Role))))
		_, _ = h.Write([]byte{':'})
		_, _ = h.Write([]byte(m.Role))
		_, _ = h.Write([]byte{':'})
		_, _ = h.Write([]byte(strconv.Itoa(len(m.Content))))
		_, _ = h.Write([]byte{':'})
		_, _ = h.Write([]byte(m.Content))
		_, _ = h.Write([]byte{0})
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// Model output is untrusted, including old entries in encrypted caches.
// Preserve natural RTL text and ordinary line breaks, reject directional
// overrides and controls that could disguise generated content.
func safeModelText(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
		case unicode.IsControl(r), r == '\ufffc', r >= '\u202a' && r <= '\u202e', r >= '\u2066' && r <= '\u2069':
			return false
		}
	}
	return true
}

func validSummaryText(text string, limit summaryBounds) (string, bool) {
	if !safeModelText(text) {
		return "", false
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	clean := strings.TrimSpace(normalized)
	if clean == "" || len(clean) > limit.bytes || utf8.RuneCountInString(clean) > limit.chars {
		return "", false
	}
	return clean, true
}

func (s *storage) getSummary(ctx context.Context, id string, limit summaryBounds) (string, bool, error) {
	var sealed []byte
	err := s.db.QueryRowContext(ctx, "SELECT content FROM summary_cache WHERE id=?", id).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	plain, err := s.unseal("summary/"+id, sealed)
	if err != nil {
		return "", false, err
	}
	clean, ok := validSummaryText(string(plain), limit)
	if !ok {
		return "", false, errSealed
	}
	return clean, true, nil
}

func (s *storage) putSummary(ctx context.Context, id, text string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO summary_cache(id,content,saved) VALUES(?,?,unixepoch())
		ON CONFLICT(id) DO UPDATE SET content=excluded.content,saved=excluded.saved`, id, s.seal("summary/"+id, []byte(text)))
	return err
}

func parseResponsesAnswer(r io.Reader) (string, bool) {
	var response struct {
		Status string
		Output []struct {
			Type, Role, Status string
			Content            []struct{ Type, Text string }
		}
	}
	b, err := io.ReadAll(io.LimitReader(r, mailAnswerLimit+1))
	if err != nil || len(b) > mailAnswerLimit || !utf8.Valid(b) || json.Unmarshal(b, &response) != nil || response.Status != "completed" {
		return "", false
	}
	var result strings.Builder
	for _, item := range response.Output {
		if item.Type != "message" || item.Role != "assistant" {
			continue
		}
		if item.Status != "" && item.Status != "completed" {
			return "", false
		}
		for _, part := range item.Content {
			if part.Type != "output_text" {
				return "", false
			}
			if result.Len() > 0 {
				result.WriteByte('\n')
			}
			result.WriteString(part.Text)
		}
	}
	if strings.TrimSpace(result.String()) == "" {
		return "", false
	}
	return result.String(), true
}

func parseChatAnswer(r io.Reader) (string, bool) {
	var response struct {
		Choices []struct {
			FinishReason *string `json:"finish_reason"`
			Message      struct {
				Role    string  `json:"role"`
				Content *string `json:"content"`
				Refusal string  `json:"refusal"`
			} `json:"message"`
		} `json:"choices"`
	}
	b, err := io.ReadAll(io.LimitReader(r, mailAnswerLimit+1))
	if err != nil || len(b) > mailAnswerLimit || !utf8.Valid(b) || json.Unmarshal(b, &response) != nil || len(response.Choices) == 0 {
		return "", false
	}
	c := response.Choices[0]
	if (c.Message.Role != "" && c.Message.Role != "assistant") || strings.TrimSpace(c.Message.Refusal) != "" {
		return "", false
	}
	if c.FinishReason != nil && *c.FinishReason != "stop" {
		return "", false
	}
	if c.Message.Content == nil || strings.TrimSpace(*c.Message.Content) == "" {
		return "", false
	}
	return *c.Message.Content, true
}

func writeMailText(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": mailPrompt{Role: "assistant", Content: text}}}})
}

type summaryCall struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	text    string
	status  int
	errMsg  string
}

type summaryFlight struct {
	mu     sync.Mutex
	active map[string]*summaryCall
}

func (f *summaryFlight) acquire(key string) (*summaryCall, context.Context, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.active == nil {
		f.active = make(map[string]*summaryCall)
	}
	if call := f.active[key]; call != nil {
		call.waiters++
		return call, nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	call := &summaryCall{done: make(chan struct{}), cancel: cancel, waiters: 1}
	f.active[key] = call
	return call, ctx, true
}

func (f *summaryFlight) leave(key string, call *summaryCall) {
	f.mu.Lock()
	if f.active[key] == call {
		call.waiters--
		if call.waiters <= 0 {
			call.cancel()
		}
	}
	f.mu.Unlock()
}

func (f *summaryFlight) finish(key string, call *summaryCall) {
	f.mu.Lock()
	if f.active[key] == call {
		delete(f.active, key)
	}
	f.mu.Unlock()
	call.cancel()
	close(call.done)
}

func (s *relay) summaryCacheLookup(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	if r.Header.Get("Content-Type") != "application/json" {
		w.WriteHeader(415)
		return
	}
	if s.store == nil {
		w.WriteHeader(503)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil {
		w.WriteHeader(413)
		return
	}
	var in struct {
		Purpose    string      `json:"purpose"`
		SummaryKey *summaryKey `json:"summary_key"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if !utf8.Valid(b) || dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || in.Purpose != purposeListSummary {
		w.WriteHeader(400)
		return
	}
	cacheKey, ok := listSummaryCacheKey(in.SummaryKey)
	if !ok {
		w.WriteHeader(400)
		return
	}
	if status := s.summarySourceStatus(r.Context(), in.SummaryKey); status != http.StatusOK {
		w.WriteHeader(status)
		return
	}
	text, found, err := s.store.getSummary(r.Context(), cacheKey, listSummaryBounds)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if !found {
		w.WriteHeader(204)
		return
	}
	if status := s.summarySourceStatus(r.Context(), in.SummaryKey); status != http.StatusOK {
		w.WriteHeader(status)
		return
	}
	writeMailText(w, text)
}

func (s *relay) fetchSummary(ctx context.Context, e endpoint, payload []byte, limit summaryBounds) (string, int, string) {
	if e.address == "" {
		return "", 503, "Provider not configured"
	}
	req, err := http.NewRequestWithContext(ctx, "POST", e.address, bytes.NewReader(payload))
	if err != nil {
		return "", 500, ""
	}
	req.Header.Set("Content-Type", "application/json")
	if e.key != "" {
		req.Header.Set("Authorization", "Bearer "+e.key)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", 502, "Provider unavailable"
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if (resp.StatusCode == 429 || resp.StatusCode == 402) && s.responsesAPI && quotaExhausted(resp.Body) {
			return "", http.StatusPaymentRequired, ""
		}
		if resp.StatusCode == 429 {
			return "", 429, ""
		}
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return "", 422, ""
		}
		return "", 502, "Provider rejected request"
	}
	var raw string
	var ok bool
	if s.responsesAPI {
		raw, ok = parseResponsesAnswer(resp.Body)
	} else {
		raw, ok = parseChatAnswer(resp.Body)
	}
	if !ok {
		return "", 502, ""
	}
	clean, ok := validSummaryText(raw, limit)
	if !ok {
		return "", 502, ""
	}
	return clean, 200, ""
}

func (s *relay) serveCachedSummary(w http.ResponseWriter, r *http.Request, e endpoint, payload []byte, cacheKey string, limit summaryBounds) {
	if status := s.summarySourceStatus(r.Context(), limit.source); status != http.StatusOK {
		w.WriteHeader(status)
		return
	}
	if s.store != nil {
		text, found, err := s.store.getSummary(r.Context(), cacheKey, limit)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		if found {
			if status := s.summarySourceStatus(r.Context(), limit.source); status != http.StatusOK {
				w.WriteHeader(status)
				return
			}
			writeMailText(w, text)
			return
		}
	}
	call, callCtx, leader := s.summaries.acquire(cacheKey)
	if leader {
		go func() {
			defer s.summaries.finish(cacheKey, call)
			// Recheck persistent cache after acquiring the single-flight slot.
			if s.store != nil {
				text, found, err := s.store.getSummary(callCtx, cacheKey, limit)
				if err != nil {
					call.status = 503
					return
				}
				if found {
					call.text = text
					call.status = 200
					return
				}
			}
			if status := s.summarySourceStatus(callCtx, limit.source); status != http.StatusOK {
				call.status = status
				return
			}
			text, status, errMsg := s.fetchSummary(callCtx, e, payload, limit)
			if status != 200 {
				call.status = status
				call.errMsg = errMsg
				return
			}
			if s.store != nil {
				// The message may have left the Inbox while the provider was busy.
				if status := s.summarySourceStatus(callCtx, limit.source); status != http.StatusOK {
					call.status = status
					return
				}
				if err := s.store.putSummary(callCtx, cacheKey, text); err != nil {
					call.status = 503
					return
				}
			}
			call.text = text
			call.status = 200
		}()
	}
	select {
	case <-call.done:
		if call.status == 200 {
			if status := s.summarySourceStatus(r.Context(), limit.source); status != http.StatusOK {
				w.WriteHeader(status)
				return
			}
			writeMailText(w, call.text)
		} else if call.errMsg != "" {
			http.Error(w, call.errMsg, call.status)
		} else {
			w.WriteHeader(call.status)
		}
	case <-r.Context().Done():
		s.summaries.leave(cacheKey, call)
	}
}
