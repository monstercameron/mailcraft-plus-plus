// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	gmailTokenEndpoint    = "https://oauth2.googleapis.com/token"
	gmailUserInfoEndpoint = "https://www.googleapis.com/oauth2/v2/userinfo"
	gmailSendEndpoint     = "https://gmail.googleapis.com/gmail/v1/users/me/messages/send"

	gmailSendScope      = "https://www.googleapis.com/auth/gmail.send"
	gmailUserEmailScope = "https://www.googleapis.com/auth/userinfo.email"

	gmailSendRawLimit      = 8 << 20
	gmailSendReqBodyLimit  = 12 << 20
	gmailSendHeaderLimit   = 256 << 10
	gmailSendMaxHeaders    = 256
	gmailSendMaxFieldLen   = 64 << 10
	gmailSendMaxRecipients = 100
	gmailSendRespLimit     = 64 << 10

	gmailTokenTimeout    = 15 * time.Second
	gmailUserInfoTimeout = 15 * time.Second
	gmailSendTimeout     = 45 * time.Second
)

var (
	errGmailRedirectDenied  = errors.New("redirect refused")
	errGmailAuthRefused     = errors.New("oauth refused")
	errGmailAuthUnavailable = errors.New("oauth unavailable")
	errGmailScopeMismatch   = errors.New("oauth scope mismatch")
	errGmailAccountMismatch = errors.New("oauth account mismatch")
	errGmailSenderMismatch  = errors.New("sender mismatch")
	errGmailInvalidMIME     = errors.New("invalid mime")
)

type gmailSendOutcome int

const (
	gmailOutcomeAmbiguous gmailSendOutcome = iota
	gmailOutcomeSent
	gmailOutcomeRejected
	gmailOutcomeRateLimited
	gmailOutcomeAuthRefused
)

type gmailSender struct {
	clientID     string
	clientSecret string
	refreshToken string
	sender       string

	tokenURL    string
	userInfoURL string
	sendURL     string

	tokenTimeout    time.Duration
	userInfoTimeout time.Duration
	sendTimeout     time.Duration

	client *http.Client
}

type gmailSendResponse struct {
	Status string `json:"status"`
	Code   string `json:"code,omitempty"`
	Error  string `json:"error,omitempty"`
}

func gmailRedirectPolicy(*http.Request, []*http.Request) error {
	return errGmailRedirectDenied
}

func newGmailHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	tr.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{
		Transport:     tr,
		Timeout:       gmailSendTimeout,
		CheckRedirect: gmailRedirectPolicy,
	}
}

func validateGmailEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("Gmail API endpoint must be a fixed HTTPS URL")
	}
	return nil
}

func validOAuthValue(v string) bool {
	if v == "" || len(v) > 8192 {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] <= 0x20 || v[i] >= 0x7f {
			return false
		}
	}
	return true
}

func isLocalPartByte(b byte) bool {
	if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '.', '!', '#', '$', '%', '&', '\'', '*', '+', '-', '/', '=', '?', '^', '_', '`', '{', '|', '}', '~':
		return true
	default:
		return false
	}
}

func canonicalEmailAddress(raw string) string {
	if raw == "" || len(raw) > 254 || strings.TrimSpace(raw) != raw {
		return ""
	}
	at := strings.IndexByte(raw, '@')
	if at <= 0 || at > 64 || at == len(raw)-1 || strings.IndexByte(raw[at+1:], '@') >= 0 {
		return ""
	}
	local := raw[:at]
	domain := raw[at+1:]
	if strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return ""
	}
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return ""
	}
	for i := 0; i < len(local); i++ {
		if !isLocalPartByte(local[i]) {
			return ""
		}
	}
	for i := 0; i < len(domain); i++ {
		b := domain[i]
		if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '.') {
			return ""
		}
	}
	for _, label := range strings.Split(domain, ".") {
		if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return ""
		}
	}
	parsed, err := mail.ParseAddress(raw)
	if err != nil || parsed.Name != "" || !strings.EqualFold(parsed.Address, raw) {
		return ""
	}
	return strings.ToLower(raw)
}

func gmailSenderFromEnv(getenv func(string) string) (*gmailSender, error) {
	rawID := getenv("GMAIL_CLIENT_ID")
	rawSecret := getenv("GMAIL_CLIENT_SECRET")
	rawRefresh := getenv("GMAIL_REFRESH_TOKEN")
	rawSender := getenv("GMAIL_SENDER")
	if rawID == "" && rawSecret == "" && rawRefresh == "" && rawSender == "" {
		return nil, nil
	}
	if strings.ContainsAny(rawID, "\x00\r\n") ||
		strings.ContainsAny(rawSecret, "\x00\r\n") ||
		strings.ContainsAny(rawRefresh, "\x00\r\n") ||
		strings.ContainsAny(rawSender, "\x00\r\n") {
		return nil, errors.New("invalid Gmail OAuth configuration")
	}
	clientID := strings.TrimSpace(rawID)
	clientSecret := strings.TrimSpace(rawSecret)
	refreshToken := strings.TrimSpace(rawRefresh)
	sender := strings.TrimSpace(rawSender)
	if clientID == "" || clientSecret == "" || refreshToken == "" || sender == "" {
		return nil, errors.New("incomplete Gmail API configuration: GMAIL_CLIENT_ID, GMAIL_CLIENT_SECRET, GMAIL_REFRESH_TOKEN and GMAIL_SENDER must all be set")
	}
	if !validOAuthValue(clientID) || !validOAuthValue(clientSecret) || !validOAuthValue(refreshToken) {
		return nil, errors.New("invalid Gmail OAuth configuration")
	}
	canonical := canonicalEmailAddress(sender)
	if canonical == "" {
		return nil, errors.New("invalid GMAIL_SENDER address")
	}
	g := &gmailSender{
		clientID:        clientID,
		clientSecret:    clientSecret,
		refreshToken:    refreshToken,
		sender:          canonical,
		tokenURL:        gmailTokenEndpoint,
		userInfoURL:     gmailUserInfoEndpoint,
		sendURL:         gmailSendEndpoint,
		tokenTimeout:    gmailTokenTimeout,
		userInfoTimeout: gmailUserInfoTimeout,
		sendTimeout:     gmailSendTimeout,
		client:          newGmailHTTPClient(),
	}
	if !g.complete() {
		return nil, errors.New("invalid Gmail API configuration")
	}
	return g, nil
}

func (s *relay) configureGmailSend() error {
	lookup := s.configEnv
	if _, ok := s.gmailConsentEnvConfig(); ok {
		token := s.gmailRefreshToken()
		if token != "" {
			lookup = func(name string) string {
				if name == "GMAIL_REFRESH_TOKEN" {
					return token
				}
				return s.configEnv(name)
			}
		} else if s.configEnv("GMAIL_REFRESH_TOKEN") == "" {
			// The owner has not yet authorized this client.
			return nil
		}
	}
	g, err := gmailSenderFromEnv(lookup)
	if err != nil {
		return err
	}
	if g != nil && (s.verifier == nil || !strings.HasPrefix(s.origin, "https://")) {
		return errors.New("Gmail API sending requires an owner password and HTTPS")
	}
	s.consent.mu.Lock()
	s.gmailSend = g
	s.consent.mu.Unlock()
	return nil
}

func (s *relay) gmailSendConfigured() bool {
	return s != nil && s.activeSender().complete()
}

func (s *relay) activeSender() *gmailSender {
	s.consent.mu.Lock()
	defer s.consent.mu.Unlock()
	return s.gmailSend
}

func (g *gmailSender) complete() bool {
	if g == nil {
		return false
	}
	return validOAuthValue(g.clientID) &&
		validOAuthValue(g.clientSecret) &&
		validOAuthValue(g.refreshToken) &&
		canonicalEmailAddress(g.sender) != "" &&
		validateGmailEndpoint(g.tokenURL) == nil &&
		validateGmailEndpoint(g.userInfoURL) == nil &&
		validateGmailEndpoint(g.sendURL) == nil
}

func (g *gmailSender) httpClient() *http.Client {
	if g.client != nil {
		return g.client
	}
	return newGmailHTTPClient()
}

func (g *gmailSender) getTokenTimeout() time.Duration {
	if g.tokenTimeout > 0 {
		return g.tokenTimeout
	}
	return gmailTokenTimeout
}

func (g *gmailSender) getUserInfoTimeout() time.Duration {
	if g.userInfoTimeout > 0 {
		return g.userInfoTimeout
	}
	return gmailUserInfoTimeout
}

func (g *gmailSender) getSendTimeout() time.Duration {
	if g.sendTimeout > 0 {
		return g.sendTimeout
	}
	return gmailSendTimeout
}

func writeGmailSendJSON(w http.ResponseWriter, status int, body gmailSendResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func isStrictBase64URL(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		ok := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
		if !ok {
			return false
		}
	}
	return true
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func hasUnquotedGroupSyntax(s string) bool {
	inQuote := false
	escaped := false
	for i := 0; i < len(s); i++ {
		b := s[i]
		if inQuote {
			if escaped {
				escaped = false
				continue
			}
			if b == '\\' {
				escaped = true
			} else if b == '"' {
				inQuote = false
			}
			continue
		}
		switch b {
		case '"':
			inQuote = true
		case ':', ';':
			return true
		}
	}
	return inQuote
}

func parseStrictAddressList(value string) ([]string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || hasControlChar(trimmed) || hasUnquotedGroupSyntax(trimmed) {
		return nil, errGmailInvalidMIME
	}
	addrs, err := mail.ParseAddressList(trimmed)
	if err != nil || len(addrs) == 0 {
		return nil, errGmailInvalidMIME
	}
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if a == nil || hasControlChar(a.Name) {
			return nil, errGmailInvalidMIME
		}
		canonical := canonicalEmailAddress(a.Address)
		if canonical == "" {
			return nil, errGmailInvalidMIME
		}
		out = append(out, canonical)
	}
	return out, nil
}

func validateGmailSendMIME(raw []byte, boundSender string) error {
	if len(raw) == 0 || len(raw) > gmailSendRawLimit {
		return errGmailInvalidMIME
	}
	sep := bytes.Index(raw, []byte("\r\n\r\n"))
	if sep <= 0 || sep > gmailSendHeaderLimit {
		return errGmailInvalidMIME
	}
	headerBlock := raw[:sep]
	if !utf8.Valid(headerBlock) {
		return errGmailInvalidMIME
	}
	for i := 0; i < len(headerBlock); i++ {
		b := headerBlock[i]
		switch b {
		case '\r':
			if i+1 >= len(headerBlock) || headerBlock[i+1] != '\n' {
				return errGmailInvalidMIME
			}
		case '\n':
			if i == 0 || headerBlock[i-1] != '\r' {
				return errGmailInvalidMIME
			}
		case '\t':
		default:
			if b < 0x20 || b == 0x7f {
				return errGmailInvalidMIME
			}
		}
	}
	lines := strings.Split(string(headerBlock), "\r\n")
	if len(lines) == 0 || lines[0] == "" || lines[0][0] == ' ' || lines[0][0] == '\t' {
		return errGmailInvalidMIME
	}
	type field struct {
		name  string
		value string
	}
	fields := make([]field, 0, len(lines))
	for _, line := range lines {
		if line == "" {
			return errGmailInvalidMIME
		}
		if line[0] == ' ' || line[0] == '\t' {
			if len(fields) == 0 || strings.TrimSpace(line) == "" {
				return errGmailInvalidMIME
			}
			prev := &fields[len(fields)-1]
			if len(prev.value)+1+len(line) > gmailSendMaxFieldLen {
				return errGmailInvalidMIME
			}
			prev.value += " " + strings.TrimSpace(line)
			continue
		}
		if len(fields) >= gmailSendMaxHeaders || len(line) > gmailSendMaxFieldLen {
			return errGmailInvalidMIME
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			return errGmailInvalidMIME
		}
		name := line[:colon]
		for i := 0; i < len(name); i++ {
			b := name[i]
			if b < 0x21 || b > 0x7e || b == ':' {
				return errGmailInvalidMIME
			}
		}
		fields = append(fields, field{name: strings.ToLower(name), value: strings.TrimSpace(line[colon+1:])})
	}

	var fromVals, toVals, ccVals, bccVals []string
	for _, f := range fields {
		switch f.name {
		case "from":
			fromVals = append(fromVals, f.value)
		case "to":
			toVals = append(toVals, f.value)
		case "cc":
			ccVals = append(ccVals, f.value)
		case "bcc":
			bccVals = append(bccVals, f.value)
		case "sender", "resent-from", "resent-sender", "resent-to", "resent-cc", "resent-bcc":
			return errGmailInvalidMIME
		}
	}
	if len(fromVals) != 1 || len(toVals) > 1 || len(ccVals) > 1 || len(bccVals) > 1 {
		return errGmailInvalidMIME
	}
	fromAddrs, err := parseStrictAddressList(fromVals[0])
	if err != nil || len(fromAddrs) != 1 {
		return errGmailInvalidMIME
	}
	if !strings.EqualFold(fromAddrs[0], boundSender) {
		return errGmailSenderMismatch
	}

	seen := make(map[string]struct{})
	totalEntries := 0
	for _, vals := range [][]string{toVals, ccVals, bccVals} {
		if len(vals) == 0 {
			continue
		}
		addrs, err := parseStrictAddressList(vals[0])
		if err != nil {
			return errGmailInvalidMIME
		}
		for _, a := range addrs {
			totalEntries++
			if totalEntries > gmailSendMaxRecipients {
				return errGmailInvalidMIME
			}
			seen[a] = struct{}{}
		}
	}
	if len(seen) == 0 || len(seen) > gmailSendMaxRecipients {
		return errGmailInvalidMIME
	}
	return nil
}

func hasRequiredGmailScopes(scope string) bool {
	var hasSend, hasEmail bool
	for _, s := range strings.Fields(scope) {
		switch s {
		case gmailSendScope:
			hasSend = true
		case gmailUserEmailScope:
			hasEmail = true
		}
	}
	return hasSend && hasEmail
}

func (g *gmailSender) fetchAccessToken(ctx context.Context) (string, error) {
	if err := validateGmailEndpoint(g.tokenURL); err != nil {
		return "", errGmailAuthUnavailable
	}
	tctx, cancel := context.WithTimeout(ctx, g.getTokenTimeout())
	defer cancel()
	form := url.Values{
		"client_id":     {g.clientID},
		"client_secret": {g.clientSecret},
		"refresh_token": {g.refreshToken},
		"grant_type":    {"refresh_token"},
	}
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, g.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", errGmailAuthUnavailable
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := g.httpClient().Do(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		return "", errGmailAuthUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, gmailSendRespLimit+1))
	if err != nil || len(body) > gmailSendRespLimit {
		return "", errGmailAuthUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return "", errGmailAuthRefused
		}
		return "", errGmailAuthUnavailable
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		Scope       string `json:"scope"`
	}
	if json.Unmarshal(body, &tok) != nil || !strings.EqualFold(strings.TrimSpace(tok.TokenType), "Bearer") || !validOAuthValue(tok.AccessToken) {
		return "", errGmailAuthUnavailable
	}
	if !hasRequiredGmailScopes(tok.Scope) {
		return "", errGmailScopeMismatch
	}
	return tok.AccessToken, nil
}

func (g *gmailSender) verifyAuthenticatedAccount(ctx context.Context, accessToken string) error {
	if err := validateGmailEndpoint(g.userInfoURL); err != nil {
		return errGmailAuthUnavailable
	}
	uctx, cancel := context.WithTimeout(ctx, g.getUserInfoTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(uctx, http.MethodGet, g.userInfoURL, nil)
	if err != nil {
		return errGmailAuthUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := g.httpClient().Do(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		return errGmailAuthUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, gmailSendRespLimit+1))
	if err != nil || len(body) > gmailSendRespLimit {
		return errGmailAuthUnavailable
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return errGmailAuthRefused
	}
	if resp.StatusCode != http.StatusOK {
		return errGmailAuthUnavailable
	}
	var info struct {
		Email         string `json:"email"`
		VerifiedEmail *bool  `json:"verified_email"`
		EmailVerified *bool  `json:"email_verified"`
	}
	if json.Unmarshal(body, &info) != nil {
		return errGmailAuthUnavailable
	}
	if (info.VerifiedEmail != nil && !*info.VerifiedEmail) || (info.EmailVerified != nil && !*info.EmailVerified) {
		return errGmailAccountMismatch
	}
	verified := (info.VerifiedEmail != nil && *info.VerifiedEmail) || (info.EmailVerified != nil && *info.EmailVerified)
	email := canonicalEmailAddress(info.Email)
	if !verified || email == "" || !strings.EqualFold(email, g.sender) {
		return errGmailAccountMismatch
	}
	return nil
}

func (g *gmailSender) dispatchSend(ctx context.Context, accessToken string, raw []byte) gmailSendOutcome {
	if err := validateGmailEndpoint(g.sendURL); err != nil {
		return gmailOutcomeAuthRefused
	}
	payload, err := json.Marshal(struct {
		Raw string `json:"raw"`
	}{
		Raw: base64.RawURLEncoding.EncodeToString(raw),
	})
	if err != nil {
		return gmailOutcomeRejected
	}
	sctx, cancel := context.WithTimeout(ctx, g.getSendTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(sctx, http.MethodPost, g.sendURL, bytes.NewReader(payload))
	if err != nil {
		return gmailOutcomeRejected
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	// Single attempt only: never retry after dispatch to avoid duplicate mail.
	resp, err := g.httpClient().Do(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		return gmailOutcomeAmbiguous
	}
	if resp.StatusCode == http.StatusOK {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, gmailSendRespLimit+1))
		if readErr != nil || len(body) > gmailSendRespLimit {
			return gmailOutcomeAmbiguous
		}
		var sent struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(body, &sent) != nil || strings.TrimSpace(sent.ID) == "" {
			return gmailOutcomeAmbiguous
		}
		return gmailOutcomeSent
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, gmailSendRespLimit))
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		return gmailOutcomeRateLimited
	case http.StatusUnauthorized, http.StatusForbidden:
		return gmailOutcomeAuthRefused
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return gmailOutcomeRejected
	default:
		return gmailOutcomeAmbiguous
	}
}

func (s *relay) serveGmailSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("X-Personal-Mail") != "1" || r.Header.Get("Origin") != s.origin {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" || (params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	if !s.gmailSendConfigured() {
		writeGmailSendJSON(w, http.StatusServiceUnavailable, gmailSendResponse{
			Status: "failed",
			Code:   "not_configured",
			Error:  "Gmail API sending is not configured on this relay.",
		})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, gmailSendReqBodyLimit))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeGmailSendJSON(w, http.StatusRequestEntityTooLarge, gmailSendResponse{
				Status: "rejected",
				Code:   "too_large",
				Error:  "Message exceeds the 8 MiB Gmail limit.",
			})
			return
		}
		writeGmailSendJSON(w, http.StatusBadRequest, gmailSendResponse{
			Status: "rejected",
			Code:   "invalid_message",
			Error:  "Invalid send request.",
		})
		return
	}
	var in struct {
		Email string `json:"email"`
		Raw   string `json:"raw"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
		writeGmailSendJSON(w, http.StatusBadRequest, gmailSendResponse{
			Status: "rejected",
			Code:   "invalid_message",
			Error:  "Invalid send request.",
		})
		return
	}
	g := s.activeSender()
	reqEmail := canonicalEmailAddress(in.Email)
	if reqEmail == "" {
		writeGmailSendJSON(w, http.StatusBadRequest, gmailSendResponse{
			Status: "rejected",
			Code:   "invalid_message",
			Error:  "Invalid sender address.",
		})
		return
	}
	if !strings.EqualFold(reqEmail, g.sender) {
		writeGmailSendJSON(w, http.StatusUnprocessableEntity, gmailSendResponse{
			Status: "rejected",
			Code:   "sender_mismatch",
			Error:  "The From address must match the configured Gmail account.",
		})
		return
	}
	if len(in.Raw) > base64.RawURLEncoding.EncodedLen(gmailSendRawLimit) {
		writeGmailSendJSON(w, http.StatusRequestEntityTooLarge, gmailSendResponse{
			Status: "rejected",
			Code:   "too_large",
			Error:  "Message exceeds the 8 MiB Gmail limit.",
		})
		return
	}
	if !isStrictBase64URL(in.Raw) {
		writeGmailSendJSON(w, http.StatusBadRequest, gmailSendResponse{
			Status: "rejected",
			Code:   "invalid_message",
			Error:  "Invalid message encoding.",
		})
		return
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(in.Raw)
	if err != nil || len(raw) == 0 {
		writeGmailSendJSON(w, http.StatusBadRequest, gmailSendResponse{
			Status: "rejected",
			Code:   "invalid_message",
			Error:  "Invalid message encoding.",
		})
		return
	}
	if len(raw) > gmailSendRawLimit {
		writeGmailSendJSON(w, http.StatusRequestEntityTooLarge, gmailSendResponse{
			Status: "rejected",
			Code:   "too_large",
			Error:  "Message exceeds the 8 MiB Gmail limit.",
		})
		return
	}
	if err := validateGmailSendMIME(raw, g.sender); err != nil {
		if errors.Is(err, errGmailSenderMismatch) {
			writeGmailSendJSON(w, http.StatusUnprocessableEntity, gmailSendResponse{
				Status: "rejected",
				Code:   "sender_mismatch",
				Error:  "The From address must match the configured Gmail account.",
			})
			return
		}
		writeGmailSendJSON(w, http.StatusBadRequest, gmailSendResponse{
			Status: "rejected",
			Code:   "invalid_message",
			Error:  "Invalid message headers or recipients.",
		})
		return
	}

	g.sendValidated(w, r, raw)
}

// Both clients use the same account verification and delivery outcome handling.
func (g *gmailSender) sendValidated(w http.ResponseWriter, r *http.Request, raw []byte) {
	accessToken, err := g.fetchAccessToken(r.Context())
	if err != nil {
		switch {
		case errors.Is(err, errGmailScopeMismatch):
			writeGmailSendJSON(w, http.StatusBadGateway, gmailSendResponse{
				Status: "failed",
				Code:   "scope_mismatch",
				Error:  "Gmail API token is missing required gmail.send or userinfo.email scopes.",
			})
		case errors.Is(err, errGmailAuthRefused):
			writeGmailSendJSON(w, http.StatusBadGateway, gmailSendResponse{
				Status: "failed",
				Code:   "oauth_refused",
				Error:  "Gmail API authorization was refused.",
			})
		default:
			writeGmailSendJSON(w, http.StatusBadGateway, gmailSendResponse{
				Status: "failed",
				Code:   "oauth_unavailable",
				Error:  "Google OAuth service is temporarily unavailable.",
			})
		}
		return
	}
	if err := g.verifyAuthenticatedAccount(r.Context(), accessToken); err != nil {
		switch {
		case errors.Is(err, errGmailAccountMismatch):
			writeGmailSendJSON(w, http.StatusBadGateway, gmailSendResponse{
				Status: "failed",
				Code:   "account_mismatch",
				Error:  "Gmail API token belongs to a different Google account.",
			})
		case errors.Is(err, errGmailAuthRefused):
			writeGmailSendJSON(w, http.StatusBadGateway, gmailSendResponse{
				Status: "failed",
				Code:   "oauth_refused",
				Error:  "Gmail API authorization was refused.",
			})
		default:
			writeGmailSendJSON(w, http.StatusBadGateway, gmailSendResponse{
				Status: "failed",
				Code:   "oauth_unavailable",
				Error:  "Google OAuth service is temporarily unavailable.",
			})
		}
		return
	}

	switch g.dispatchSend(r.Context(), accessToken, raw) {
	case gmailOutcomeSent:
		writeGmailSendJSON(w, http.StatusOK, gmailSendResponse{
			Status: "sent",
		})
	case gmailOutcomeRateLimited:
		writeGmailSendJSON(w, http.StatusTooManyRequests, gmailSendResponse{
			Status: "rejected",
			Code:   "rate_limited",
			Error:  "Gmail rate limit reached. Try again later.",
		})
	case gmailOutcomeAuthRefused:
		writeGmailSendJSON(w, http.StatusBadGateway, gmailSendResponse{
			Status: "failed",
			Code:   "gmail_auth_refused",
			Error:  "Gmail API rejected the sending credentials.",
		})
	case gmailOutcomeRejected:
		writeGmailSendJSON(w, http.StatusUnprocessableEntity, gmailSendResponse{
			Status: "rejected",
			Code:   "gmail_rejected",
			Error:  "Gmail rejected the message.",
		})
	default:
		writeGmailSendJSON(w, http.StatusGatewayTimeout, gmailSendResponse{
			Status: "ambiguous",
			Code:   "delivery_uncertain",
			Error:  "Gmail did not confirm delivery. Check Sent mail before sending again.",
		})
	}
}
