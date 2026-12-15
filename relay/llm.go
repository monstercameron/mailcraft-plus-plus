// SPDX-License-Identifier: MIT
package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	openAIResponsesURL  = "https://api.openai.com/v1/responses"
	defaultMailModel    = "gpt-6-luna"
	mailInputLimit      = 96 << 10
	mailAnswerLimit     = 1 << 20
	mailOutputTokens    = 2048
	purposeTranslate    = "translate"
	translateInputLimit = 32 << 10
	maxTranslateChars   = 16000
	maxTranslateBytes   = 48 << 10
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

type preparedMailRequest struct {
	payload       []byte
	cacheKey      string
	summaryBounds summaryBounds
}

// Rebuild using only bounded text messages. Never forward tools, file handles,
// image URLs, conversation identifiers, cache keys or model parameters from the client.
func (s *relay) mailModelRequest(b []byte) ([]byte, int) {
	prep, status := s.prepareMailModelRequest(b)
	return prep.payload, status
}

func (s *relay) prepareMailModelRequest(b []byte) (preparedMailRequest, int) {
	var in struct {
		Purpose    string       `json:"purpose"`
		Messages   []mailPrompt `json:"messages"`
		Stream     bool         `json:"stream"`
		SummaryKey *summaryKey  `json:"summary_key"`
	}
	if !utf8.Valid(b) || json.Unmarshal(b, &in) != nil || len(in.Messages) > 8 {
		return preparedMailRequest{}, 400
	}
	var cacheKey string
	var bounds summaryBounds
	switch in.Purpose {
	case "":
		if in.SummaryKey != nil {
			return preparedMailRequest{}, 400
		}
	case "junk-review":
		if in.SummaryKey != nil {
			return preparedMailRequest{}, 400
		}
	case purposeListSummary:
		if in.Stream {
			return preparedMailRequest{}, 400
		}
		var ok bool
		cacheKey, ok = listSummaryCacheKey(in.SummaryKey)
		if !ok {
			return preparedMailRequest{}, 400
		}
		bounds = listSummaryBounds
		bounds.source = in.SummaryKey
	case purposeManualSummary:
		if in.Stream || in.SummaryKey != nil {
			return preparedMailRequest{}, 400
		}
		bounds = manualSummaryBounds
	case purposeTranslate:
		if in.Stream || in.SummaryKey != nil {
			return preparedMailRequest{}, 400
		}
		if len(in.Messages) != 2 || in.Messages[0].Role != "system" || in.Messages[1].Role != "user" {
			return preparedMailRequest{}, 400
		}
		bounds = summaryBounds{chars: maxTranslateChars, bytes: maxTranslateBytes}
	default:
		return preparedMailRequest{}, 400
	}
	// Automated junk review is opt-in for Luna only. Never silently forward
	// mail to an alternate chat endpoint selected for interactive editing.
	review := in.Purpose == "junk-review"
	if review && (!s.responsesAPI || s.llmModel != defaultMailModel || in.Stream || len(in.Messages) != 2 ||
		in.Messages[0].Role != "system" || in.Messages[1].Role != "user") {
		return preparedMailRequest{}, 422
	}
	size := 0
	user := false
	for _, m := range in.Messages {
		switch m.Role {
		case "user":
			user = true
		case "system", "developer":
		default:
			return preparedMailRequest{}, 400
		}
		if strings.TrimSpace(m.Content) == "" {
			return preparedMailRequest{}, 400
		}
		size += len(m.Content)
		if size > mailInputLimit {
			return preparedMailRequest{}, 413
		}
	}
	translate := in.Purpose == purposeTranslate
	if translate && size > translateInputLimit {
		return preparedMailRequest{}, 413
	}
	summary := in.Purpose == purposeListSummary || in.Purpose == purposeManualSummary || translate
	if !user && (summary || s.responsesAPI || len(in.Messages) > 0) {
		return preparedMailRequest{}, 400
	}
	if in.Purpose == purposeManualSummary {
		cacheKey = manualSummaryCacheKey(in.Messages)
	} else if translate {
		cacheKey = translateCacheKey(s.llmModel, in.Messages)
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
				return preparedMailRequest{}, 413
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
		return preparedMailRequest{}, 400
	}
	return preparedMailRequest{payload: raw, cacheKey: cacheKey, summaryBounds: bounds}, 0
}

func translateCacheKey(model string, messages []mailPrompt) string {
	h := sha256.New()
	_, _ = h.Write([]byte("translation-cache-v1\x00" + purposeTranslate + "\x00"))
	_, _ = h.Write([]byte(strconv.Itoa(len(model))))
	_, _ = h.Write([]byte{':'})
	_, _ = h.Write([]byte(model))
	_, _ = h.Write([]byte{0})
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

// Return a text-only Chat Completions envelope the existing browser client understands.
// Reject a partial rewrite and strip provider metadata.
func writeMailAnswer(w http.ResponseWriter, r io.Reader) {
	text, ok := parseResponsesAnswer(r)
	if !ok || !safeModelText(text) {
		w.WriteHeader(502)
		return
	}
	writeMailText(w, text)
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
