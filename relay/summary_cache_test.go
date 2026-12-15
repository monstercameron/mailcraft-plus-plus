// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

func summaryPost(s *relay, path string, body any, prefsTag string) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", s.origin+path, bytes.NewReader(raw))
	r.Header.Set("Origin", s.origin)
	r.Header.Set("Content-Type", "application/json")
	if prefsTag != "" {
		r.Header.Set("X-Mail-Preferences", prefsTag)
	}
	r.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	return rec
}

func decodeChoiceContent(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var out struct {
		Choices []struct {
			Message struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Choices) != 1 || out.Choices[0].Message.Role != "assistant" {
		t.Fatalf("unexpected summary envelope (%d): %s", rec.Code, rec.Body.String())
	}
	return out.Choices[0].Message.Content
}

func assertNoCacheMetadata(t *testing.T, raw []byte) {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Errorf("upstream body not valid JSON: %v", err)
		return
	}
	for _, forbidden := range []string{"purpose", "summary_key", "uid_validity", "uid", "digest", "mailbox"} {
		if _, ok := m[forbidden]; ok {
			t.Errorf("cache metadata leaked upstream: %s", forbidden)
		}
	}
}

func summarySnapshot(t *testing.T, s *relay, email string, epoch uint32, uids ...imap.UID) {
	t.Helper()
	rows := make([]entry, 0, len(uids))
	for _, uid := range uids {
		rows = append(rows, snapshotRow(uid))
	}
	raw, err := json.Marshal(&index{Validity: epoch, Rows: rows})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.putMail(accountID(email), raw); err != nil {
		t.Fatal(err)
	}
}

func TestSummaryCacheResponsesAndReopenDB(t *testing.T) {
	s, _ := fixture(t)
	s.responsesAPI = true
	s.llmModel = defaultMailModel

	multilineAnswer := "Friday release review moved to 3pm.\n" +
		"- Confirm rollout checklist by Thursday 5pm.\n" +
		"- Share migration notes with ops before the call.\n" +
		"- Bring updated capacity numbers for the Q2 staging cluster and failover rehearsal."
	if len(multilineAnswer) <= 180 {
		t.Fatalf("test fixture should exceed 180 chars")
	}

	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		assertNoCacheMetadata(t, body)
		text, _ := json.Marshal(fmt.Sprintf("%s (#%d)", multilineAnswer, n))
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%s}]}]}`, text)
	}))
	defer provider.Close()
	s.llm = endpoint{provider.URL, "fixture-key"}

	summarySnapshot(t, s, "owner@example.org", 42424242, 72727272)
	imapKey := map[string]any{
		"kind":         "imap",
		"email":        "  Owner@Example.ORG ",
		"mailbox":      "inbox",
		"uid_validity": 42424242,
		"uid":          72727272,
	}
	lookupReq := map[string]any{"purpose": "list-summary", "summary_key": imapKey}
	wantSummary := multilineAnswer + " (#1)"

	// Lookup miss before generation: 204, zero provider calls.
	if rec := summaryPost(s, "/tunnel/summary-cache", lookupReq, ""); rec.Code != 204 || calls.Load() != 0 {
		t.Fatalf("expected 204 miss, got %d (calls=%d)", rec.Code, calls.Load())
	}

	genReq := map[string]any{
		"purpose":     "list-summary",
		"summary_key": imapKey,
		"stream":      false,
		"messages": []mailPrompt{
			{Role: "system", Content: "Summarize briefly."},
			{Role: "user", Content: "Subject: Friday\n\nMeeting at 3pm."},
		},
	}
	rec := summaryPost(s, "/tunnel/llm", genReq, "")
	if rec.Code != 200 || decodeChoiceContent(t, rec) != wantSummary || calls.Load() != 1 {
		t.Fatalf("expected first generation preserving line breaks, got %d %q calls=%d", rec.Code, rec.Body.String(), calls.Load())
	}

	// Verify DB stores opaque hashed key and encrypted ciphertext (no plaintext leakage).
	var storedID string
	var storedContent []byte
	if err := s.store.db.QueryRow("SELECT id, content FROM summary_cache").Scan(&storedID, &storedContent); err != nil {
		t.Fatalf("expected persisted cache row: %v", err)
	}
	if !isLowerHex64(storedID) {
		t.Fatalf("expected opaque 64-hex key, got %q", storedID)
	}
	if !bytes.HasPrefix(storedContent, []byte("PME1")) {
		t.Fatalf("expected sealed PME1 ciphertext")
	}
	for _, secret := range []string{"owner@example.org", "Owner@Example.ORG", "Friday release review", "rollout checklist", "failover rehearsal"} {
		if strings.Contains(storedID, secret) || bytes.Contains(storedContent, []byte(secret)) {
			t.Fatalf("private data leaked into sqlite row: %s", secret)
		}
	}

	// Lookup hit with differently normalized email/mailbox: 200, full multi-line text preserved, no provider call.
	normalizedLookup := map[string]any{
		"purpose": "list-summary",
		"summary_key": map[string]any{
			"kind":         "imap",
			"email":        "owner@example.org",
			"mailbox":      "INBOX",
			"uid_validity": 42424242,
			"uid":          72727272,
		},
	}
	if rec := summaryPost(s, "/tunnel/summary-cache", normalizedLookup, ""); rec.Code != 200 || decodeChoiceContent(t, rec) != wantSummary || calls.Load() != 1 {
		t.Fatalf("expected normalized lookup hit, got %d %q calls=%d", rec.Code, rec.Body.String(), calls.Load())
	}

	// Direct /tunnel/llm call for same key hits server cache without calling provider.
	if rec := summaryPost(s, "/tunnel/llm", genReq, ""); rec.Code != 200 || decodeChoiceContent(t, rec) != wantSummary || calls.Load() != 1 {
		t.Fatalf("expected /tunnel/llm cache hit, got %d %q calls=%d", rec.Code, rec.Body.String(), calls.Load())
	}

	// Reopen DB on a fresh relay with a new counting provider: must persist and hit cache.
	dbPath := filepath.Join(s.root, "data", "test.sqlite")
	if err := s.store.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openStorage(dbPath, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s.store = reopened

	var callsAfterReopen atomic.Int32
	provider2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsAfterReopen.Add(1)
		w.WriteHeader(500)
	}))
	defer provider2.Close()
	s2, err := newRelay(s.root, s.origin, "")
	if err != nil {
		t.Fatal(err)
	}
	s2.store = reopened
	s2.responsesAPI = true
	s2.llmModel = defaultMailModel
	s2.llm = endpoint{provider2.URL, "fixture-key"}

	if rec := summaryPost(s2, "/tunnel/summary-cache", normalizedLookup, ""); rec.Code != 200 || decodeChoiceContent(t, rec) != wantSummary || callsAfterReopen.Load() != 0 {
		t.Fatalf("expected persistent hit after reopen on lookup, got %d calls=%d", rec.Code, callsAfterReopen.Load())
	}
	if rec := summaryPost(s2, "/tunnel/llm", genReq, ""); rec.Code != 200 || decodeChoiceContent(t, rec) != wantSummary || callsAfterReopen.Load() != 0 {
		t.Fatalf("expected persistent hit after reopen on /tunnel/llm, got %d calls=%d", rec.Code, callsAfterReopen.Load())
	}

	// Tampered ciphertext must fail closed (503).
	tampered := append([]byte(nil), storedContent...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := s2.store.db.Exec("UPDATE summary_cache SET content=? WHERE id=?", tampered, storedID); err != nil {
		t.Fatal(err)
	}
	if rec := summaryPost(s2, "/tunnel/summary-cache", normalizedLookup, ""); rec.Code != 503 {
		t.Fatalf("expected 503 on tampered ciphertext, got %d", rec.Code)
	}
}

func TestSummaryCacheChatCompletions(t *testing.T) {
	s, _ := fixture(t)
	s.responsesAPI = false
	s.llmModel = "chat-fixture"

	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		assertNoCacheMetadata(t, body)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"  Chat summary #%d  "}}]}`, n)
	}))
	defer provider.Close()
	s.llm = endpoint{provider.URL, "chat-key"}

	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("local-message-content")))
	key := map[string]any{"kind": "content", "digest": digest}

	if rec := summaryPost(s, "/tunnel/summary-cache", map[string]any{"purpose": "list-summary", "summary_key": key}, ""); rec.Code != 204 {
		t.Fatalf("expected 204 miss, got %d", rec.Code)
	}

	listReq := map[string]any{
		"purpose":     "list-summary",
		"summary_key": key,
		"stream":      false,
		"messages": []mailPrompt{
			{Role: "system", Content: "Summarize briefly."},
			{Role: "user", Content: "Local draft notes."},
		},
	}
	rec := summaryPost(s, "/tunnel/llm", listReq, "")
	if rec.Code != 200 || decodeChoiceContent(t, rec) != "Chat summary #1" || calls.Load() != 1 {
		t.Fatalf("chat list summary failed: %d %q calls=%d", rec.Code, rec.Body.String(), calls.Load())
	}

	// Hit on lookup and /tunnel/llm.
	if rec := summaryPost(s, "/tunnel/summary-cache", map[string]any{"purpose": "list-summary", "summary_key": key}, ""); rec.Code != 200 || decodeChoiceContent(t, rec) != "Chat summary #1" || calls.Load() != 1 {
		t.Fatalf("chat lookup hit failed: %d calls=%d", rec.Code, calls.Load())
	}
	if rec := summaryPost(s, "/tunnel/llm", listReq, ""); rec.Code != 200 || decodeChoiceContent(t, rec) != "Chat summary #1" || calls.Load() != 1 {
		t.Fatalf("chat /tunnel/llm hit failed: %d calls=%d", rec.Code, calls.Load())
	}

	// Manual summary also works on Chat Completions and caches by exact prompt digest.
	manualReq := map[string]any{
		"purpose": "manual-summary",
		"stream":  false,
		"messages": []mailPrompt{
			{Role: "system", Content: "Summarize in bullets."},
			{Role: "user", Content: "Subject: Update\n\nShip by Monday."},
		},
	}
	if rec := summaryPost(s, "/tunnel/llm", manualReq, ""); rec.Code != 200 || decodeChoiceContent(t, rec) != "Chat summary #2" || calls.Load() != 2 {
		t.Fatalf("chat manual summary miss failed: %d calls=%d", rec.Code, calls.Load())
	}
	if rec := summaryPost(s, "/tunnel/llm", manualReq, ""); rec.Code != 200 || decodeChoiceContent(t, rec) != "Chat summary #2" || calls.Load() != 2 {
		t.Fatalf("chat manual summary hit failed: %d calls=%d", rec.Code, calls.Load())
	}
}

func TestSummaryCacheIdentityIsolation(t *testing.T) {
	s, _ := fixture(t)
	s.responsesAPI = true
	s.llmModel = defaultMailModel

	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Answer #%d"}]}]}`, n)
	}))
	defer provider.Close()
	s.llm = endpoint{provider.URL, "fixture-key"}

	msgs := []mailPrompt{
		{Role: "system", Content: "Summarize."},
		{Role: "user", Content: "Identical text."},
	}
	callList := func(key map[string]any) string {
		t.Helper()
		rec := summaryPost(s, "/tunnel/llm", map[string]any{
			"purpose":     "list-summary",
			"summary_key": key,
			"stream":      false,
			"messages":    msgs,
		}, "")
		if rec.Code != 200 {
			t.Fatalf("list-summary failed: %d", rec.Code)
		}
		return decodeChoiceContent(t, rec)
	}

	kA := map[string]any{"kind": "imap", "email": "alice@example.org", "mailbox": "INBOX", "uid_validity": 10, "uid": 5}
	kB := map[string]any{"kind": "imap", "email": "bob@example.org", "mailbox": "INBOX", "uid_validity": 10, "uid": 5}
	kEpoch := map[string]any{"kind": "imap", "email": "alice@example.org", "mailbox": "INBOX", "uid_validity": 11, "uid": 5}
	kUID := map[string]any{"kind": "imap", "email": "alice@example.org", "mailbox": "INBOX", "uid_validity": 10, "uid": 6}
	kContent1 := map[string]any{"kind": "content", "digest": fmt.Sprintf("%x", sha256.Sum256([]byte("doc-1")))}
	kContent2 := map[string]any{"kind": "content", "digest": fmt.Sprintf("%x", sha256.Sum256([]byte("doc-2")))}

	summarySnapshot(t, s, "alice@example.org", 10, 6, 5)
	summarySnapshot(t, s, "bob@example.org", 10, 5)
	a1 := callList(kA)
	b1 := callList(kB)
	u1 := callList(kUID)
	summarySnapshot(t, s, "alice@example.org", 11, 5)
	e1 := callList(kEpoch)
	c1 := callList(kContent1)
	c2 := callList(kContent2)

	if calls.Load() != 6 || a1 == b1 || a1 == e1 || a1 == u1 || c1 == c2 || a1 == c1 {
		t.Fatalf("identities collided: calls=%d got %q %q %q %q %q %q", calls.Load(), a1, b1, e1, u1, c1, c2)
	}
	// Repeat each key -> must hit cache, 0 new calls.
	if callList(kEpoch) != e1 || callList(kB) != b1 || callList(kContent1) != c1 || calls.Load() != 6 {
		t.Fatalf("repeat calls did not hit isolated entries: calls=%d", calls.Load())
	}

	// Manual summary with identical messages must be cached SEPARATELY from list-summary.
	manual1 := summaryPost(s, "/tunnel/llm", map[string]any{"purpose": "manual-summary", "stream": false, "messages": msgs}, "")
	if manual1.Code != 200 || decodeChoiceContent(t, manual1) != "Answer #7" || calls.Load() != 7 {
		t.Fatalf("manual summary should be isolated from list summary: %d calls=%d", manual1.Code, calls.Load())
	}
	// Same exact manual prompt hits cache.
	manual1Hit := summaryPost(s, "/tunnel/llm", map[string]any{"purpose": "manual-summary", "stream": false, "messages": msgs}, "")
	if manual1Hit.Code != 200 || decodeChoiceContent(t, manual1Hit) != "Answer #7" || calls.Load() != 7 {
		t.Fatalf("identical manual prompt should hit cache: %d calls=%d", manual1Hit.Code, calls.Load())
	}
	// Edited manual prompt invalidates cache.
	editedMsgs := []mailPrompt{
		{Role: "system", Content: "Summarize."},
		{Role: "user", Content: "Identical text. (edited)"},
	}
	manual2 := summaryPost(s, "/tunnel/llm", map[string]any{"purpose": "manual-summary", "stream": false, "messages": editedMsgs}, "")
	if manual2.Code != 200 || decodeChoiceContent(t, manual2) != "Answer #8" || calls.Load() != 8 {
		t.Fatalf("edited manual prompt should miss cache: %d calls=%d", manual2.Code, calls.Load())
	}

	// Rewrite / reply (no purpose) and junk-review must NEVER cache.
	for i := 0; i < 2; i++ {
		if rec := summaryPost(s, "/tunnel/llm", map[string]any{"stream": false, "messages": msgs}, ""); rec.Code != 200 {
			t.Fatalf("non-cached call failed: %d", rec.Code)
		}
	}
	if calls.Load() != 10 {
		t.Fatalf("rewrite/reply calls were cached: calls=%d", calls.Load())
	}
	for i := 0; i < 2; i++ {
		if rec := summaryPost(s, "/tunnel/llm", map[string]any{"purpose": "junk-review", "stream": false, "messages": msgs}, ""); rec.Code != 200 {
			t.Fatalf("junk-review failed: %d", rec.Code)
		}
	}
	if calls.Load() != 12 {
		t.Fatalf("junk-review calls were cached: calls=%d", calls.Load())
	}

	// Malformed / invalid cache inputs rejected with 400.
	badReqs := []map[string]any{
		{"purpose": "list-summary", "stream": false, "messages": msgs},                      // missing summary_key
		{"purpose": "list-summary", "summary_key": kA, "stream": true, "messages": msgs},    // stream true
		{"purpose": "manual-summary", "summary_key": kA, "stream": false, "messages": msgs}, // manual forbids summary_key
		{"purpose": "manual-summary", "stream": true, "messages": msgs},                     // stream true
		{"purpose": "unknown-purpose", "stream": false, "messages": msgs},                   // unknown purpose
		{"summary_key": kA, "stream": false, "messages": msgs},                              // summary_key without purpose
		{"purpose": "list-summary", "summary_key": map[string]any{"kind": "imap", "email": "a@b.c", "mailbox": "Sent", "uid_validity": 1, "uid": 1}, "stream": false, "messages": msgs},
		{"purpose": "list-summary", "summary_key": map[string]any{"kind": "imap", "email": "a@b.c", "mailbox": "INBOX", "uid_validity": 0, "uid": 1}, "stream": false, "messages": msgs},
		{"purpose": "list-summary", "summary_key": map[string]any{"kind": "content", "digest": "not-hex"}, "stream": false, "messages": msgs},
	}
	for i, bad := range badReqs {
		if rec := summaryPost(s, "/tunnel/llm", bad, ""); rec.Code != 400 {
			t.Fatalf("bad request #%d expected 400 got %d", i, rec.Code)
		}
	}
	if rec := summaryPost(s, "/tunnel/summary-cache", map[string]any{"purpose": "manual-summary", "summary_key": kA}, ""); rec.Code != 400 {
		t.Fatalf("lookup with wrong purpose expected 400 got %d", rec.Code)
	}
}

func waitForSummaryWaiters(t *testing.T, s *relay, key string, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.summaries.mu.Lock()
		call := s.summaries.active[key]
		got := 0
		if call != nil {
			got = call.waiters
		}
		s.summaries.mu.Unlock()
		if got >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d waiters (got %d)", want, got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSummaryCacheConcurrencyCoalescing(t *testing.T) {
	s, _ := fixture(t)
	s.responsesAPI = true
	s.llmModel = defaultMailModel

	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Coalesced answer #%d"}]}]}`, n)
	}))
	defer provider.Close()
	defer unblock()
	s.llm = endpoint{provider.URL, "fixture-key"}

	summarySnapshot(t, s, "team@example.org", 7, 99)
	listKey, ok := listSummaryCacheKey(&summaryKey{Kind: "imap", Email: "team@example.org", Mailbox: "INBOX", UIDValidity: 7, UID: 99})
	if !ok {
		t.Fatal("failed to derive list cache key")
	}
	reqBody := map[string]any{
		"purpose": "list-summary",
		"summary_key": map[string]any{
			"kind":         "imap",
			"email":        "team@example.org",
			"mailbox":      "INBOX",
			"uid_validity": 7,
			"uid":          99,
		},
		"stream": false,
		"messages": []mailPrompt{
			{Role: "system", Content: "Summarize."},
			{Role: "user", Content: "Quarterly report attached."},
		},
	}

	const clients = 5
	results := make([]string, clients)
	codes := make([]int, clients)
	var wg sync.WaitGroup
	wg.Add(clients)
	for i := 0; i < clients; i++ {
		go func(idx int) {
			defer wg.Done()
			rec := summaryPost(s, "/tunnel/llm", reqBody, "")
			codes[idx] = rec.Code
			if rec.Code == 200 {
				results[idx] = decodeChoiceContent(t, rec)
			}
		}(i)
	}

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("provider did not start")
	}
	waitForSummaryWaiters(t, s, listKey, clients)
	unblock()
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("expected 1 coalesced upstream call, got %d", calls.Load())
	}
	for i := 0; i < clients; i++ {
		if codes[i] != 200 || results[i] != "Coalesced answer #1" {
			t.Fatalf("client %d got status %d body %q", i, codes[i], results[i])
		}
	}

	// Leader cancels while a follower is still waiting: upstream must still finish and persist.
	started2 := make(chan struct{}, 1)
	release2 := make(chan struct{})
	var release2Once sync.Once
	unblock2 := func() { release2Once.Do(func() { close(release2) }) }
	var calls2 atomic.Int32
	provider2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls2.Add(1)
		select {
		case started2 <- struct{}{}:
		default:
		}
		select {
		case <-release2:
		case <-r.Context().Done():
			return
		}
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Survived leader cancel #%d"}]}]}`, n)
	}))
	defer provider2.Close()
	defer unblock2()
	s.llm = endpoint{provider2.URL, "fixture-key"}

	manualMsgs := []mailPrompt{
		{Role: "system", Content: "Summarize."},
		{Role: "user", Content: "Leader cancel test."},
	}
	manualKey := manualSummaryCacheKey(manualMsgs)
	manualBody, _ := json.Marshal(map[string]any{
		"purpose":  "manual-summary",
		"stream":   false,
		"messages": manualMsgs,
	})

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		r := httptest.NewRequest("POST", s.origin+"/tunnel/llm", bytes.NewReader(manualBody)).WithContext(leaderCtx)
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
		s.ServeHTTP(httptest.NewRecorder(), r)
	}()

	select {
	case <-started2:
	case <-time.After(3 * time.Second):
		t.Fatal("second provider did not start")
	}
	followerRec := httptest.NewRecorder()
	followerDone := make(chan struct{})
	go func() {
		defer close(followerDone)
		r := httptest.NewRequest("POST", s.origin+"/tunnel/llm", bytes.NewReader(manualBody))
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
		s.ServeHTTP(followerRec, r)
	}()

	waitForSummaryWaiters(t, s, manualKey, 2)
	cancelLeader()
	<-leaderDone
	unblock2()
	<-followerDone

	if calls2.Load() != 1 || followerRec.Code != 200 || decodeChoiceContent(t, followerRec) != "Survived leader cancel #1" {
		t.Fatalf("follower failed after leader cancel: calls=%d status=%d body=%q", calls2.Load(), followerRec.Code, followerRec.Body.String())
	}
}

func TestSummaryCacheRetryErrorsAndInvalidAnswers(t *testing.T) {
	type step struct {
		status int
		body   string
		want   int
	}
	for _, tc := range []struct {
		name         string
		responsesAPI bool
		steps        []step
		successBody  string
		wantAnswer   string
	}{
		{
			name:         "responses",
			responsesAPI: true,
			steps: []step{
				{500, "upstream down", 502},
				{429, `{"error":{"code":"rate_limit_exceeded","message":"slow down"}}`, 429},
				{429, `{"error":{"code":"insufficient_quota","message":"quota"}}`, 402},
				{200, `{"status":"incomplete","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"cut off"}]}]}`, 502},
				{200, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"refusal","text":"nope"}]}]}`, 502},
				{200, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"   \n\t  "}]}]}`, 502},
				{200, fmt.Sprintf(`{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, strings.Repeat("a", maxListSummaryChars+1)), 502},
			},
			successBody: `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Recovered summary\nAction: confirm by Friday."}]}]}`,
			wantAnswer:  "Recovered summary\nAction: confirm by Friday.",
		},
		{
			name:         "chat",
			responsesAPI: false,
			steps: []step{
				{500, "upstream down", 502},
				{429, "slow down", 429},
				{200, `{"choices":[{"finish_reason":"length","message":{"role":"assistant","content":"truncated"}}]}`, 502},
				{200, `{"choices":[{"finish_reason":"content_filter","message":{"role":"assistant","content":"filtered"}}]}`, 502},
				{200, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"   "}}]}`, 502},
				{200, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":null}}]}`, 502},
				{200, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok","refusal":"refused"}}]}`, 502},
				{200, fmt.Sprintf(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":%q}}]}`, strings.Repeat("b", maxListSummaryChars+1)), 502},
				{200, `not-json`, 502},
			},
			successBody: `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"Recovered chat summary\r\nDeadline: Monday 10am."}}]}`,
			wantAnswer:  "Recovered chat summary\nDeadline: Monday 10am.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := fixture(t)
			s.responsesAPI = tc.responsesAPI
			s.llmModel = defaultMailModel

			var idx atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := int(idx.Add(1)) - 1
				if i < len(tc.steps) {
					w.WriteHeader(tc.steps[i].status)
					io.WriteString(w, tc.steps[i].body)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tc.successBody)
			}))
			defer provider.Close()
			s.llm = endpoint{provider.URL, "fixture-key"}

			summarySnapshot(t, s, "retry@example.org", 3, 8)
			key := map[string]any{"kind": "imap", "email": "retry@example.org", "mailbox": "INBOX", "uid_validity": 3, "uid": 8}
			req := map[string]any{
				"purpose":     "list-summary",
				"summary_key": key,
				"stream":      false,
				"messages": []mailPrompt{
					{Role: "system", Content: "Summarize."},
					{Role: "user", Content: "Retry test email."},
				},
			}
			for i, st := range tc.steps {
				rec := summaryPost(s, "/tunnel/llm", req, "")
				if rec.Code != st.want {
					t.Fatalf("step %d expected %d got %d (%q)", i, st.want, rec.Code, rec.Body.String())
				}
				if look := summaryPost(s, "/tunnel/summary-cache", map[string]any{"purpose": "list-summary", "summary_key": key}, ""); look.Code != 204 {
					t.Fatalf("step %d persisted invalid answer (lookup %d)", i, look.Code)
				}
			}

			// Final retry succeeds and persists.
			rec := summaryPost(s, "/tunnel/llm", req, "")
			if rec.Code != 200 || decodeChoiceContent(t, rec) != tc.wantAnswer {
				t.Fatalf("retry expected 200 %q, got %d %q", tc.wantAnswer, rec.Code, rec.Body.String())
			}
			wantCalls := int32(len(tc.steps) + 1)
			if idx.Load() != wantCalls {
				t.Fatalf("expected %d calls, got %d", wantCalls, idx.Load())
			}
			// Subsequent lookup and /tunnel/llm hit cache with zero additional provider calls.
			if look := summaryPost(s, "/tunnel/summary-cache", map[string]any{"purpose": "list-summary", "summary_key": key}, ""); look.Code != 200 || decodeChoiceContent(t, look) != tc.wantAnswer {
				t.Fatalf("expected cached lookup hit, got %d", look.Code)
			}
			if again := summaryPost(s, "/tunnel/llm", req, ""); again.Code != 200 || decodeChoiceContent(t, again) != tc.wantAnswer || idx.Load() != wantCalls {
				t.Fatalf("expected cached /tunnel/llm hit, got %d calls=%d", again.Code, idx.Load())
			}
		})
	}
}

func TestSummaryCacheAuthAndPreferencesChecks(t *testing.T) {
	s, _ := fixture(t)
	s.responsesAPI = true
	s.llmModel = defaultMailModel

	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Protected summary"}]}]}`)
	}))
	defer provider.Close()
	s.llm = endpoint{provider.URL, "fixture-key"}

	summarySnapshot(t, s, "auth@example.org", 5, 11)
	key := map[string]any{"kind": "imap", "email": "auth@example.org", "mailbox": "INBOX", "uid_validity": 5, "uid": 11}
	lookupBody, _ := json.Marshal(map[string]any{"purpose": "list-summary", "summary_key": key})
	genBody, _ := json.Marshal(map[string]any{
		"purpose":     "list-summary",
		"summary_key": key,
		"stream":      false,
		"messages": []mailPrompt{
			{Role: "system", Content: "Summarize."},
			{Role: "user", Content: "Auth check."},
		},
	})

	// Auth / origin / host / query checks for BOTH lookup and generation.
	for _, route := range []struct {
		path string
		body []byte
	}{
		{"/tunnel/summary-cache", lookupBody},
		{"/tunnel/llm", genBody},
	} {
		for _, bad := range []string{"session", "origin", "host", "query"} {
			target := s.origin + route.path
			if bad == "query" {
				target += "?x=1"
			}
			req := httptest.NewRequest("POST", target, bytes.NewReader(route.body))
			req.Header.Set("Origin", s.origin)
			req.Header.Set("Content-Type", "application/json")
			if bad != "session" {
				req.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
			}
			if bad == "origin" {
				req.Header.Set("Origin", "https://untrusted.example")
			}
			if bad == "host" {
				req.Host = "untrusted.example"
			}
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != 403 {
				t.Fatalf("%s %s expected 403 got %d", route.path, bad, rec.Code)
			}
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("unauthenticated requests reached provider: %d", calls.Load())
	}

	// Store preferences document so X-Mail-Preferences revision is enforced.
	p0 := httptest.NewRequest("GET", s.origin+"/store/preferences", nil)
	p0.Header.Set("X-Personal-Mail", "1")
	p0.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
	rec0 := httptest.NewRecorder()
	s.ServeHTTP(rec0, p0)
	if rec0.Code != 204 {
		t.Fatalf("expected empty preferences 204, got %d", rec0.Code)
	}
	patch := httptest.NewRequest("PATCH", s.origin+"/store/preferences", strings.NewReader(`{"neverScan":["secret@example.org"]}`))
	patch.Header.Set("X-Personal-Mail", "1")
	patch.Header.Set("Origin", s.origin)
	patch.Header.Set("Content-Type", "application/octet-stream")
	patch.Header.Set("If-Match", rec0.Header().Get("ETag"))
	patch.Header.Set("X-Prefix", "0")
	patch.Header.Set("X-Suffix", "0")
	patch.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
	recPatch := httptest.NewRecorder()
	s.ServeHTTP(recPatch, patch)
	if recPatch.Code != 204 {
		t.Fatalf("preferences save failed: %d", recPatch.Code)
	}
	prefsTag := recPatch.Header().Get("ETag")

	// Missing or stale preferences must return 409 on BOTH lookup and generation before any provider call.
	for _, stale := range []string{"", `"stale-tag"`} {
		if rec := summaryPost(s, "/tunnel/summary-cache", map[string]any{"purpose": "list-summary", "summary_key": key}, stale); rec.Code != 409 {
			t.Fatalf("lookup with stale prefs %q expected 409 got %d", stale, rec.Code)
		}
		if rec := summaryPost(s, "/tunnel/llm", map[string]any{"purpose": "list-summary", "summary_key": key, "stream": false, "messages": []mailPrompt{{Role: "user", Content: "Hi"}}}, stale); rec.Code != 409 {
			t.Fatalf("generation with stale prefs %q expected 409 got %d", stale, rec.Code)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("stale preferences reached provider: %d", calls.Load())
	}

	// Current preferences tag succeeds and populates cache.
	if rec := summaryPost(s, "/tunnel/summary-cache", map[string]any{"purpose": "list-summary", "summary_key": key}, prefsTag); rec.Code != 204 {
		t.Fatalf("current prefs lookup expected 204 got %d", rec.Code)
	}
	if rec := summaryPost(s, "/tunnel/llm", map[string]any{
		"purpose":     "list-summary",
		"summary_key": key,
		"stream":      false,
		"messages":    []mailPrompt{{Role: "system", Content: "Summarize."}, {Role: "user", Content: "Auth check."}},
	}, prefsTag); rec.Code != 200 || decodeChoiceContent(t, rec) != "Protected summary" || calls.Load() != 1 {
		t.Fatalf("current prefs generation failed: %d calls=%d", rec.Code, calls.Load())
	}

	// Even when cached, stale preferences are STILL rejected with 409 on both lookup and generation.
	if rec := summaryPost(s, "/tunnel/summary-cache", map[string]any{"purpose": "list-summary", "summary_key": key}, `"old"`); rec.Code != 409 {
		t.Fatalf("cached lookup with stale prefs expected 409 got %d", rec.Code)
	}
	if rec := summaryPost(s, "/tunnel/llm", map[string]any{
		"purpose":     "list-summary",
		"summary_key": key,
		"stream":      false,
		"messages":    []mailPrompt{{Role: "system", Content: "Summarize."}, {Role: "user", Content: "Auth check."}},
	}, `"old"`); rec.Code != 409 {
		t.Fatalf("cached generation with stale prefs expected 409 got %d", rec.Code)
	}
	if rec := summaryPost(s, "/tunnel/summary-cache", map[string]any{"purpose": "list-summary", "summary_key": key}, prefsTag); rec.Code != 200 || decodeChoiceContent(t, rec) != "Protected summary" || calls.Load() != 1 {
		t.Fatalf("cached lookup with current prefs failed: %d calls=%d", rec.Code, calls.Load())
	}
}

func TestSummaryCacheFollowsInbox(t *testing.T) {
	s, _ := fixture(t)
	s.responsesAPI = false
	const email = "inbox@example.org"
	key := summaryKey{Kind: "imap", Email: email, Mailbox: "INBOX", UIDValidity: 4, UID: 71}
	lookup := map[string]any{"purpose": purposeListSummary, "summary_key": key}
	generate := map[string]any{"purpose": purposeListSummary, "summary_key": key, "messages": []mailPrompt{{Role: "user", Content: "Review this."}}}
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"Confidential fixture"}}]}`)
	}))
	defer provider.Close()
	s.llm = endpoint{provider.URL, "fixture-key"}
	check := func(want int, wantCalls int32) {
		t.Helper()
		for _, tc := range []struct {
			path string
			data any
		}{{"/tunnel/summary-cache", lookup}, {"/tunnel/llm", generate}} {
			rec := summaryPost(s, tc.path, tc.data, "")
			if rec.Code != want || rec.Body.Len() != 0 || calls.Load() != wantCalls {
				t.Fatalf("%s: status %d, response bytes %d, provider calls %d", tc.path, rec.Code, rec.Body.Len(), calls.Load())
			}
		}
	}
	check(409, 0)
	summarySnapshot(t, s, email, 4, 71)
	if rec := summaryPost(s, "/tunnel/llm", generate, ""); rec.Code != 200 || calls.Load() != 1 {
		t.Fatalf("could not populate summary cache: %d", rec.Code)
	}
	summarySnapshot(t, s, email, 4, 72)
	check(404, 1)
	summarySnapshot(t, s, email, 5, 71)
	check(409, 1)
	if err := s.store.putMail(accountID(email), []byte("invalid index")); err != nil {
		t.Fatal(err)
	}
	check(503, 1)
}

func TestSummaryCacheRemovalDuringGeneration(t *testing.T) {
	s, _ := fixture(t)
	s.responsesAPI = false
	published(t, s, 4, []entry{snapshotRow(71)})
	key := summaryKey{Kind: "imap", Email: snapshotOwner, Mailbox: "INBOX", UIDValidity: 4, UID: 71}
	generate := map[string]any{"purpose": purposeListSummary, "summary_key": key, "messages": []mailPrompt{{Role: "user", Content: "Review this."}}}
	started := make(chan struct{})
	release := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"Stale response"}}]}`)
	}))
	defer provider.Close()
	var once sync.Once
	resume := func() { once.Do(func() { close(release) }) }
	defer resume()
	s.llm = endpoint{provider.URL, "fixture-key"}
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { result <- summaryPost(s, "/tunnel/llm", generate, "") }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("provider not reached")
	}
	published(t, s, 4, []entry{})
	resume()
	select {
	case rec := <-result:
		if rec.Code != 404 || rec.Body.Len() != 0 {
			t.Fatalf("stale provider response was delivered: %d", rec.Code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("summary not completed")
	}
	var n int
	if err := s.store.db.QueryRow("SELECT count(*) FROM summary_cache").Scan(&n); err != nil || n != 0 {
		t.Fatal("stale response reached cache", n, err)
	}
}
