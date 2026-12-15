// SPDX-License-Identifier: MIT
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTranslateActionUsesLunaModelAndReusesEncryptedCache(t *testing.T) {
	s, _ := fixture(t)
	s.responsesAPI = true
	s.llmModel = defaultMailModel

	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer fixture-openai" || r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != "" {
			t.Error("wrong provider headers")
		}
		raw, _ := io.ReadAll(r.Body)
		assertNoCacheMetadata(t, raw)
		var body map[string]any
		if json.Unmarshal(raw, &body) != nil || body["model"] != defaultMailModel || body["store"] != false || body["stream"] != false || body["tools"] != nil {
			t.Error("unsafe translation provider payload")
		}
		if reasoning, _ := body["reasoning"].(map[string]any); reasoning["effort"] != "none" {
			t.Error("unexpected reasoning configuration")
		}
		answer, _ := json.Marshal(`{"language":"Spanish","subject":"Meeting tomorrow","body":"Hello team, please review the report."}`)
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%s}]}]}`, answer)
	}))
	defer provider.Close()
	s.llm = endpoint{provider.URL, "fixture-openai"}

	req := map[string]any{
		"purpose": purposeTranslate,
		"model":   "ignore-me",
		"tools":   []map[string]string{{"type": "web_search"}},
		"stream":  false,
		"messages": []mailPrompt{
			{Role: "system", Content: "Translate the supplied email to English."},
			{Role: "user", Content: `{"subject":"Reunión mañana","body":"Hola equipo, por favor revisen el informe."}`},
		},
	}

	first := summaryPost(s, "/tunnel/llm", req, "")
	if first.Code != 200 || calls.Load() != 1 || first.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("first translate call failed: status=%d calls=%d", first.Code, calls.Load())
	}
	want := `{"language":"Spanish","subject":"Meeting tomorrow","body":"Hello team, please review the report."}`
	if got := decodeChoiceContent(t, first); got != want {
		t.Fatalf("unexpected translation content: %q", got)
	}

	// Second identical request reuses the encrypted SQLite cache without calling the provider again.
	second := summaryPost(s, "/tunnel/llm", req, "")
	if second.Code != 200 || calls.Load() != 1 || decodeChoiceContent(t, second) != want {
		t.Fatalf("expected encrypted cache reuse: status=%d calls=%d", second.Code, calls.Load())
	}

	// Verify translation cache key is domain-separated from manual summary cache key.
	msgs := []mailPrompt{
		{Role: "system", Content: "Same text"},
		{Role: "user", Content: "Same body"},
	}
	if translateCacheKey(defaultMailModel, msgs) == manualSummaryCacheKey(msgs) {
		t.Fatal("translation cache key collided with manual summary cache key")
	}
}

func TestTranslateActionEnforcesBoundsAndValidation(t *testing.T) {
	s := mockMailRelay(t)
	validMsgs := []mailPrompt{
		{Role: "system", Content: "Translate to English."},
		{Role: "user", Content: "Bonjour le monde."},
	}
	badRequests := []map[string]any{
		{"purpose": purposeTranslate, "stream": true, "messages": validMsgs},
		{"purpose": purposeTranslate, "stream": false, "summary_key": map[string]any{"kind": "content", "digest": strings.Repeat("a", 64)}, "messages": validMsgs},
		{"purpose": purposeTranslate, "stream": false, "messages": []mailPrompt{{Role: "user", Content: "Only user"}}},
		{"purpose": purposeTranslate, "stream": false, "messages": []mailPrompt{{Role: "user", Content: "Reversed"}, {Role: "system", Content: "Order"}}},
		{"purpose": purposeTranslate, "stream": false, "messages": []mailPrompt{{Role: "system", Content: "S"}, {Role: "user", Content: "U"}, {Role: "user", Content: "Extra"}}},
		{"purpose": purposeTranslate, "stream": false, "messages": []mailPrompt{{Role: "system", Content: "   "}, {Role: "user", Content: "U"}}},
	}
	for i, req := range badRequests {
		raw, _ := json.Marshal(req)
		if got := mailModelCall(s, string(raw)); got.Code != 400 {
			t.Fatalf("case %d: expected 400 got %d", i, got.Code)
		}
	}

	oversized, _ := json.Marshal(map[string]any{
		"purpose": purposeTranslate,
		"stream":  false,
		"messages": []mailPrompt{
			{Role: "system", Content: "Translate to English."},
			{Role: "user", Content: strings.Repeat("a", translateInputLimit+1)},
		},
	})
	if got := mailModelCall(s, string(oversized)); got.Code != 413 {
		t.Fatalf("expected 413 for oversized translate input, got %d", got.Code)
	}
}
