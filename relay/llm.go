// SPDX-License-Identifier: MIT
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	openAIResponsesURL = "https://api.openai.com/v1/responses"
	defaultMailModel   = "gpt-6-luna"
	mailInputLimit     = 96 << 10
	mailAnswerLimit    = 1 << 20
	mailOutputTokens   = 2048
)

// Only an explicitly configured Chat Completions endpoint may replace OpenAI.
// Credentials do not cross between providers. Requests cannot override the route.
func (s *relay) configureMailModel() error {
	s.responsesAPI = false
	s.llmModel = strings.TrimSpace(os.Getenv("LLM_MODEL"))
	if addr := strings.TrimSpace(os.Getenv("LLM_ENDPOINT")); addr != "" {
		e, err := upstream(addr, os.Getenv("LLM_API_KEY"))
		s.llm = e
		return err
	}
	s.llm = endpoint{}
	if key := strings.TrimSpace(os.Getenv("OPENAI_API_KEY")); key != "" {
		s.llm = endpoint{openAIResponsesURL, key}
		s.responsesAPI = true
		s.llmModel = strings.TrimSpace(os.Getenv("OPENAI_MODEL"))
		if s.llmModel == "" {
			s.llmModel = defaultMailModel
		}
	}
	return nil
}

type mailPrompt struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Rebuild using only bounded text messages. Never forward tools, file handles,
// image URLs, conversation identifiers or model parameters from the client.
func (s *relay) mailModelRequest(b []byte) ([]byte, int) {
	var in struct {
		Purpose  string       `json:"purpose"`
		Messages []mailPrompt `json:"messages"`
		Stream   bool         `json:"stream"`
	}
	if !utf8.Valid(b) || json.Unmarshal(b, &in) != nil || len(in.Messages) > 8 {
		return nil, 400
	}
	// Automated junk review is opt-in for Luna only. Never silently forward
	// mail to an alternate chat endpoint selected for interactive editing.
	review := in.Purpose == "junk-review"
	if review && (!s.responsesAPI || s.llmModel != defaultMailModel || in.Stream || len(in.Messages) != 2 ||
		in.Messages[0].Role != "system" || in.Messages[1].Role != "user") {
		return nil, 422
	}
	size := 0
	user := false
	for _, m := range in.Messages {
		switch m.Role {
		case "user":
			user = true
		case "system", "developer":
		default:
			return nil, 400
		}
		if strings.TrimSpace(m.Content) == "" {
			return nil, 400
		}
		size += len(m.Content)
		if size > mailInputLimit {
			return nil, 413
		}
	}
	if !user && (s.responsesAPI || len(in.Messages) > 0) {
		return nil, 400
	}
	payload := map[string]any{}
	if s.llmModel != "" {
		payload["model"] = s.llmModel
	}
	if s.responsesAPI {
		payload["input"] = in.Messages
		payload["store"] = false
		payload["stream"] = false
		payload["max_output_tokens"] = mailOutputTokens
		if review {
			if size > 20<<10 {
				return nil, 413
			}
			payload["max_output_tokens"] = 32
		}
		if strings.HasPrefix(s.llmModel, defaultMailModel) {
			payload["reasoning"] = map[string]string{"effort": "none"}
		}
	} else {
		payload["messages"] = in.Messages
		payload["stream"] = in.Stream
		payload["max_tokens"] = mailOutputTokens
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, 400
	}
	return raw, 0
}

// Return a text-only Chat Completions envelope the existing browser client understands.
// Reject a partial rewrite and strip provider metadata.
func writeMailAnswer(w http.ResponseWriter, r io.Reader) {
	var response struct {
		Status string
		Output []struct {
			Type, Role, Status string
			Content            []struct{ Type, Text string }
		}
	}
	b, err := io.ReadAll(io.LimitReader(r, mailAnswerLimit+1))
	if err != nil || len(b) > mailAnswerLimit || !utf8.Valid(b) || json.Unmarshal(b, &response) != nil || response.Status != "completed" {
		w.WriteHeader(502)
		return
	}
	var result strings.Builder
	for _, item := range response.Output {
		if item.Type != "message" || item.Role != "assistant" {
			continue
		}
		if item.Status != "" && item.Status != "completed" {
			w.WriteHeader(502)
			return
		}
		for _, part := range item.Content {
			if part.Type != "output_text" {
				w.WriteHeader(502)
				return
			}
			if result.Len() > 0 {
				result.WriteByte('\n')
			}
			result.WriteString(part.Text)
		}
	}
	if strings.TrimSpace(result.String()) == "" {
		w.WriteHeader(502)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": mailPrompt{Role: "assistant", Content: result.String()}}}})
}

// Only distinguish exhausted billing quota from transient throttling. Provider
// error text may contain private request data and must never reach the client.
func quotaExhausted(body io.Reader) bool {
	var e struct {
		Error struct{ Code, Type, Message string }
	}
	if json.NewDecoder(io.LimitReader(body, 16<<10)).Decode(&e) != nil {
		return false
	}
	switch e.Error.Code {
	case "credit_balance_exhausted", "insufficient_quota", "billing_hard_limit_reached":
		return true
	case "rate_limit_exceeded":
		return false
	}
	return e.Error.Type == "insufficient_quota" || e.Error.Type == "credit_balance_exhausted" || strings.Contains(strings.ToLower(e.Error.Message), "exceeded your current quota")
}
