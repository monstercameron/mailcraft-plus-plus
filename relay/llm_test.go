// SPDX-License-Identifier: MIT
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const synthetic = `{"model":"ignore-me","tools":[{"type":"web_search"}],"messages":[{"role":"system","content":"Summarize."},{"role":"user","content":"The meeting is Friday."}],"stream":true,"store":true,"max_output_tokens":999999,"base_url":"https://example.org"}`

func mailModelCall(s *relay, text string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", s.origin+"/tunnel/llm", strings.NewReader(text))
	r.Header.Set("Origin", s.origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer untrusted")
	r.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	return rec
}
func mockMailRelay(t *testing.T) *relay {
	t.Helper()
	s, e := newRelay(".", "http://127.0.0.1:8772", "")
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("LLM_ENDPOINT", "")
	t.Setenv("OPENAI_API_KEY", "fixture-openai")
	t.Setenv("OPENAI_MODEL", "")
	t.Setenv("LLM_API_KEY", "fixture-custom")
	t.Setenv("LLM_MODEL", "fake-chat")
	if err := s.configureMailModel(); err != nil {
		t.Fatal(err)
	}
	if s.llm.address != "https://api.openai.com/v1/responses" || s.llmModel != "gpt-6-luna" || !s.responsesAPI {
		t.Fatal("wrong OpenAI setup")
	}
	return s
}
func TestMailResponses(t *testing.T) {
	s := mockMailRelay(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-openai" || r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != "" {
			t.Error("wrong provider headers")
		}
		var b map[string]any
		if json.NewDecoder(r.Body).Decode(&b) != nil || b["model"] != "gpt-6-luna" || b["store"] != false || b["stream"] != false || b["max_output_tokens"] != float64(mailOutputTokens) || b["tools"] != nil || b["base_url"] != nil || b["messages"] != nil {
			t.Error("unsafe provider input")
		}
		input, _ := json.Marshal(b["input"])
		if !strings.Contains(string(input), "The meeting is Friday.") {
			t.Error("missing input")
		}
		if reasoning, _ := b["reasoning"].(map[string]any); reasoning["effort"] != "none" {
			t.Error("unexpected reasoning configuration")
		}
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"reasoning","summary":"secret"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Friday meeting"}]}]}`)
	}))
	defer target.Close()
	s.llm.address = target.URL
	for _, in := range []string{synthetic, strings.Replace(synthetic, `"stream":true`, `"stream":false`, 1)} {
		rec := mailModelCall(s, in)
		if rec.Code != 200 || rec.Body.String() != `{"choices":[{"message":{"role":"assistant","content":"Friday meeting"}}]}`+"\n" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("unexpected answer", rec.Code)
		}
	}
}
func TestMailProviderIsolation(t *testing.T) {
	s := mockMailRelay(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-custom" {
			t.Error("credential crossed providers")
		}
		var b map[string]any
		if json.NewDecoder(r.Body).Decode(&b) != nil || b["model"] != "fake-chat" || b["tools"] != nil || b["messages"] == nil || b["stream"] != true {
			t.Error("unsafe custom chat input")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer target.Close()
	t.Setenv("LLM_ENDPOINT", target.URL)
	if e := s.configureMailModel(); e != nil {
		t.Fatal(e)
	}
	if got := mailModelCall(s, synthetic); got.Code != 200 || got.Body.String() != "data: [DONE]\n\n" {
		t.Fatal("custom failed", got.Code)
	}
	t.Setenv("LLM_ENDPOINT", "http://public.example")
	if e := s.configureMailModel(); e == nil {
		t.Error("permitted cleartext endpoint")
	}
	t.Setenv("LLM_ENDPOINT", "")
	t.Setenv("OPENAI_API_KEY", "")
	if e := s.configureMailModel(); e != nil || mailModelCall(s, synthetic).Code != 503 {
		t.Error("missing API key should disable model")
	}
}
func TestMailProviderErrors(t *testing.T) {
	s := mockMailRelay(t)
	for _, tc := range []struct {
		code int
		body string
		want int
	}{
		{429, `{"error":{"code":"credit_balance_exhausted","message":"private"}}`, 402},
		{429, `{"error":{"code":"rate_limit_exceeded","message":"see billing private"}}`, 429},
		{429, `{"error":{"code":"insufficient_quota","message":"private"}}`, 402}, {401, "private", 422}, {429, "private", 429}, {500, "private", 502}, {302, "private", 502},
		{200, "private", 502}, {200, strings.Repeat("x", mailAnswerLimit+1), 502},
		{200, `{"status":"incomplete","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"private"}]}]}`, 502},
		{200, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"refusal","text":"private"}]}]}`, 502},
	} {
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/elsewhere" {
				t.Error("redirect followed")
			}
			if tc.code == 302 {
				w.Header().Set("Location", "/elsewhere")
			}
			w.WriteHeader(tc.code)
			fmt.Fprint(w, tc.body)
		}))
		s.llm.address = target.URL
		got := mailModelCall(s, synthetic)
		target.Close()
		if got.Code != tc.want || strings.Contains(got.Body.String(), "private") {
			t.Fatalf("unsafe provider error, status %d", got.Code)
		}
	}
	for _, in := range []string{"{}", `{"messages":[{"role":"tool","content":"tools"}]}`, `{"messages":[{"role":"user","content":[{"type":"image_url"}]}]}`} {
		if mailModelCall(s, in).Code != 400 {
			t.Error("invalid messages accepted")
		}
	}
	if mailModelCall(s, strings.Replace(synthetic, "The meeting is Friday.", strings.Repeat("x", mailInputLimit+1), 1)).Code != 413 {
		t.Error("oversized input accepted")
	}
}
