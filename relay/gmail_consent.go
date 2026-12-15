// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	googleAuthURL     = "https://accounts.google.com/o/oauth2/v2/auth"
	googleTokenURL    = "https://oauth2.googleapis.com/token"
	googleUserinfoURL = "https://openidconnect.googleapis.com/v1/userinfo"

	gmailUserinfoEmailScope  = "https://www.googleapis.com/auth/userinfo.email"
	gmailOAuthScope          = "openid email " + gmailSendScope
	gmailConsentCookieName   = "__Host-gmail_oauth_state"
	gmailConsentTTL          = 10 * time.Minute
	gmailOAuthDefaultTimeout = 20 * time.Second
	maxGmailConsentPending   = 8
	maxGmailOAuthBody        = 64 << 10
	gmailTokenRowID          = "gmail-send"
	gmailConsentSchema       = `
CREATE TABLE IF NOT EXISTS gmail_oauth_tokens(
    id TEXT PRIMARY KEY,
    content BLOB NOT NULL,
    saved INTEGER NOT NULL
) WITHOUT ROWID;`
)

type gmailConsentPending struct {
	drive         bool
	bindingDigest [32]byte
	codeVerifier  string
	ownerLifetime context.Context
	sender        string
	clientID      string
	redirectURI   string
	expiresAt     time.Time
}

type gmailConsentState struct {
	mu          sync.Mutex
	pending     map[[32]byte]*gmailConsentPending
	client      *http.Client
	now         func() time.Time
	timeout     time.Duration
	authURL     string
	tokenURL    string
	userinfoURL string
}

type gmailConsentConfig struct {
	clientID     string
	clientSecret string
	sender       string
	redirectURI  string
}

type gmailStoredToken struct {
	RefreshToken string `json:"refresh_token"`
	Sender       string `json:"sender"`
	ClientID     string `json:"client_id"`
	Scope        string `json:"scope"`
}

type googleTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	Scope        string `json:"scope"`
}

type googleUserinfoResponse struct {
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
}

func isHTTPSOrigin(origin string) (string, bool) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Scheme+"://"+u.Host != origin {
		return "", false
	}
	return u.Host, true
}

func validFixedHTTPSURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

func parseOAuthEnv(raw string) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" || len(v) > 512 || strings.ContainsAny(v, "\x00\r\n") {
		return "", false
	}
	return v, true
}

func parseSenderEmail(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 320 || strings.ContainsAny(trimmed, "\x00\r\n \t<>") {
		return "", false
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Name != "" || !strings.EqualFold(addr.Address, trimmed) {
		return "", false
	}
	local, domain, ok := strings.Cut(addr.Address, "@")
	if !ok || local == "" || domain == "" || !strings.Contains(domain, ".") {
		return "", false
	}
	return strings.ToLower(addr.Address), true
}

func gmailTokenAAD(sender, clientID string) string {
	return "gmail-oauth-refresh-v1\x00" + sender + "\x00" + clientID
}

func randomOAuthSecret() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	defer clear(raw[:])
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func pkceS256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func newGmailConsentCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     gmailConsentCookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
}

func (s *relay) consentNow() time.Time {
	if s != nil && s.consent.now != nil {
		return s.consent.now()
	}
	return time.Now()
}

func (s *relay) consentTimeout() time.Duration {
	if s != nil && s.consent.timeout > 0 {
		return s.consent.timeout
	}
	return gmailOAuthDefaultTimeout
}

func (s *relay) consentEndpoints() (authURL, tokenURL, userinfoURL string) {
	authURL, tokenURL, userinfoURL = googleAuthURL, googleTokenURL, googleUserinfoURL
	if s == nil {
		return authURL, tokenURL, userinfoURL
	}
	if s.consent.authURL != "" {
		authURL = s.consent.authURL
	}
	if s.consent.tokenURL != "" {
		tokenURL = s.consent.tokenURL
	}
	if s.consent.userinfoURL != "" {
		userinfoURL = s.consent.userinfoURL
	}
	return authURL, tokenURL, userinfoURL
}

func (s *relay) gmailConsentEnvConfig() (gmailConsentConfig, bool) {
	if s == nil || s.verifier == nil || s.readyStore() == nil || s.store.db == nil || s.store.box == nil {
		return gmailConsentConfig{}, false
	}
	if _, ok := isHTTPSOrigin(s.origin); !ok {
		return gmailConsentConfig{}, false
	}
	clientID, ok := parseOAuthEnv(s.configEnv("GMAIL_CLIENT_ID"))
	if !ok {
		return gmailConsentConfig{}, false
	}
	clientSecret, ok := parseOAuthEnv(s.configEnv("GMAIL_CLIENT_SECRET"))
	if !ok {
		return gmailConsentConfig{}, false
	}
	sender, ok := parseSenderEmail(s.configEnv("GMAIL_SENDER"))
	if !ok {
		return gmailConsentConfig{}, false
	}
	return gmailConsentConfig{
		clientID:     clientID,
		clientSecret: clientSecret,
		sender:       sender,
		redirectURI:  s.origin + "/gmail/callback",
	}, true
}

func (s *relay) gmailOAuthClient() *http.Client {
	timeout := s.consentTimeout()
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	s.consent.mu.Lock()
	custom := s.consent.client
	s.consent.mu.Unlock()
	if custom != nil {
		return &http.Client{
			Transport:     custom.Transport,
			Timeout:       timeout,
			CheckRedirect: noRedirect,
		}
	}

	s.consent.mu.Lock()
	defer s.consent.mu.Unlock()
	if s.consent.client == nil {
		var tr *http.Transport
		if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
			tr = base.Clone()
		} else {
			tr = &http.Transport{}
		}
		tr.Proxy = nil
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
		tr.TLSHandshakeTimeout = 10 * time.Second
		tr.ResponseHeaderTimeout = min(15*time.Second, timeout)
		s.consent.client = &http.Client{
			Transport:     tr,
			Timeout:       timeout,
			CheckRedirect: noRedirect,
		}
	}
	return &http.Client{
		Transport:     s.consent.client.Transport,
		Timeout:       timeout,
		CheckRedirect: noRedirect,
	}
}

func (s *relay) ownerLifetimeActive(lifetime context.Context) bool {
	if s == nil || s.verifier == nil || lifetime == nil || lifetime.Err() != nil {
		return false
	}
	a := &s.owners
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for k, v := range a.active {
		if v != nil && v.ctx == lifetime {
			if !now.Before(v.until) || !now.Before(v.hardStop) {
				a.revoke(k)
				return false
			}
			return true
		}
	}
	return false
}

func (s *storage) putGmailRefreshToken(ctx context.Context, cfg gmailConsentConfig, refreshToken string) error {
	if s == nil || s.db == nil || s.box == nil || refreshToken == "" || strings.ContainsAny(refreshToken, "\x00\r\n") {
		return errors.New("invalid storage or refresh token")
	}
	plain, err := json.Marshal(gmailStoredToken{
		RefreshToken: refreshToken,
		Sender:       cfg.sender,
		ClientID:     cfg.clientID,
		Scope:        gmailSendScope,
	})
	if err != nil {
		return err
	}
	defer clear(plain)
	sealed := s.seal(gmailTokenAAD(cfg.sender, cfg.clientID), plain)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, gmailConsentSchema); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO gmail_oauth_tokens(id,content,saved) VALUES(?,?,unixepoch())
		ON CONFLICT(id) DO UPDATE SET content=excluded.content,saved=excluded.saved`, gmailTokenRowID, sealed); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *storage) getGmailRefreshToken(ctx context.Context, cfg gmailConsentConfig) string {
	if s == nil || s.db == nil || s.box == nil {
		return ""
	}
	var sealed []byte
	err := s.db.QueryRowContext(ctx, "SELECT content FROM gmail_oauth_tokens WHERE id=?", gmailTokenRowID).Scan(&sealed)
	if err != nil {
		return ""
	}
	plain, err := s.unseal(gmailTokenAAD(cfg.sender, cfg.clientID), sealed)
	if err != nil {
		return ""
	}
	defer clear(plain)
	var tok gmailStoredToken
	if json.Unmarshal(plain, &tok) != nil {
		return ""
	}
	if tok.RefreshToken == "" || len(tok.RefreshToken) > 4096 || strings.ContainsAny(tok.RefreshToken, "\x00\r\n") {
		return ""
	}
	if tok.Sender != cfg.sender || tok.ClientID != cfg.clientID || tok.Scope != gmailSendScope {
		return ""
	}
	return tok.RefreshToken
}

func (s *relay) gmailRefreshToken() string {
	cfg, ok := s.gmailConsentEnvConfig()
	if !ok {
		return ""
	}
	return s.store.getGmailRefreshToken(context.Background(), cfg)
}

func (s *relay) gmailConsent(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")

	host, ok := isHTTPSOrigin(s.origin)
	if !ok || s.verifier == nil || r.Host != host {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}

	switch r.URL.Path {
	case "/drive/connect":
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		s.handleGmailConnect(w, r)
	case "/gmail/connect":
		s.handleGmailConnect(w, r)
	case "/gmail/callback":
		s.handleGmailCallback(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *relay) handleGmailConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.URL.RawQuery != "" {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	site := r.Header.Get("Sec-Fetch-Site")
	if r.Method == http.MethodGet {
		if (site != "" && site != "same-origin" && site != "none") || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != s.origin) {
			http.Error(w, "Access denied", http.StatusForbidden)
			return
		}
	} else {
		if (site != "" && site != "same-origin") || r.Header.Get("Origin") != s.origin {
			http.Error(w, "Access denied", http.StatusForbidden)
			return
		}
		ct := r.Header.Get("Content-Type")
		if ct != "" {
			kind, _, err := mime.ParseMediaType(ct)
			if err != nil || kind != "application/x-www-form-urlencoded" {
				w.WriteHeader(http.StatusUnsupportedMediaType)
				return
			}
		}
		if r.Body != nil {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
			if err != nil {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			if ct == "" && len(body) > 0 {
				w.WriteHeader(http.StatusUnsupportedMediaType)
				return
			}
		}
	}

	valid, handled, lifetime := s.authorize(w, r)
	if handled {
		return
	}
	if !valid || !s.ownerLifetimeActive(lifetime) {
		if r.Method == http.MethodGet {
			s.signInPage(w, http.StatusUnauthorized, "")
		} else {
			http.Error(w, "Locked", http.StatusUnauthorized)
		}
		return
	}

	cfg, ok := s.gmailConsentEnvConfig()
	if !ok {
		gmailConsentStatusPage(w, http.StatusServiceUnavailable, "Gmail sending unavailable", "Gmail authorization is not configured on this server.")
		return
	}

	if r.Method == http.MethodGet {
		connected := s.store.getGmailRefreshToken(r.Context(), cfg) != ""
		gmailConnectFormPage(w, cfg.sender, connected)
		return
	}

	authBase, _, _ := s.consentEndpoints()
	if !validFixedHTTPSURL(authBase) {
		gmailConsentStatusPage(w, http.StatusServiceUnavailable, "Gmail sending unavailable", "Gmail authorization is not configured on this server.")
		return
	}

	state, err := randomOAuthSecret()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	binding, err := randomOAuthSecret()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	verifier, err := randomOAuthSecret()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	now := s.consentNow()
	stateKey := sha256.Sum256([]byte(state))
	scope := gmailOAuthScope
	drive := r.URL.Path == "/drive/connect"
	if drive {
		scope = "openid email " + driveBackupScope
	}
	entry := &gmailConsentPending{
		drive:         drive,
		bindingDigest: sha256.Sum256([]byte(binding)),
		codeVerifier:  verifier,
		ownerLifetime: lifetime,
		sender:        cfg.sender,
		clientID:      cfg.clientID,
		redirectURI:   cfg.redirectURI,
		expiresAt:     now.Add(gmailConsentTTL),
	}

	s.consent.mu.Lock()
	if s.consent.pending == nil {
		s.consent.pending = make(map[[32]byte]*gmailConsentPending)
	}
	for k, v := range s.consent.pending {
		if v == nil || !now.Before(v.expiresAt) || v.ownerLifetime == nil || v.ownerLifetime.Err() != nil {
			delete(s.consent.pending, k)
		}
	}
	for len(s.consent.pending) >= maxGmailConsentPending {
		var oldestKey [32]byte
		var oldestExp time.Time
		first := true
		for k, v := range s.consent.pending {
			if first || v.expiresAt.Before(oldestExp) {
				oldestKey, oldestExp, first = k, v.expiresAt, false
			}
		}
		delete(s.consent.pending, oldestKey)
	}
	s.consent.pending[stateKey] = entry
	s.consent.mu.Unlock()

	params := url.Values{
		"client_id":             {cfg.clientID},
		"redirect_uri":          {cfg.redirectURI},
		"response_type":         {"code"},
		"scope":                 {scope},
		"access_type":           {"offline"},
		"prompt":                {"consent"},
		"code_challenge":        {pkceS256Challenge(verifier)},
		"code_challenge_method": {"S256"},
		"state":                 {state},
	}
	http.SetCookie(w, newGmailConsentCookie(binding, int(gmailConsentTTL/time.Second)))
	http.Redirect(w, r, authBase+"?"+params.Encode(), http.StatusSeeOther)
}

func (s *relay) consumeGmailConsent(state, cookieValue string, cfg gmailConsentConfig) (*gmailConsentPending, int, string) {
	now := s.consentNow()
	stateKey := sha256.Sum256([]byte(state))
	cookieDigest := sha256.Sum256([]byte(cookieValue))

	s.consent.mu.Lock()
	for k, v := range s.consent.pending {
		if v == nil || !now.Before(v.expiresAt) {
			delete(s.consent.pending, k)
		}
	}
	entry := s.consent.pending[stateKey]
	if entry == nil {
		s.consent.mu.Unlock()
		return nil, http.StatusForbidden, "Authorization request is invalid or has expired."
	}
	if subtle.ConstantTimeCompare(entry.bindingDigest[:], cookieDigest[:]) != 1 {
		s.consent.mu.Unlock()
		return nil, http.StatusForbidden, "Authorization must complete in the browser that started it."
	}
	delete(s.consent.pending, stateKey)
	s.consent.mu.Unlock()

	if !now.Before(entry.expiresAt) {
		return nil, http.StatusForbidden, "Authorization request has expired. Start again."
	}
	if !s.ownerLifetimeActive(entry.ownerLifetime) {
		return nil, http.StatusUnauthorized, "Owner session ended. Sign in again and retry."
	}
	if entry.sender != cfg.sender || entry.clientID != cfg.clientID || entry.redirectURI != cfg.redirectURI {
		return nil, http.StatusConflict, "Gmail configuration changed. Start again."
	}
	return entry, 0, ""
}

func (s *relay) handleGmailCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" && mode != "navigate" {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	if dest := r.Header.Get("Sec-Fetch-Dest"); dest != "" && dest != "document" {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}

	cookie, cookieErr := r.Cookie(gmailConsentCookieName)
	http.SetCookie(w, newGmailConsentCookie("", -1))

	cfg, ok := s.gmailConsentEnvConfig()
	if !ok {
		gmailConsentStatusPage(w, http.StatusServiceUnavailable, "Gmail sending unavailable", "Gmail authorization is not configured on this server.")
		return
	}

	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query["state"]) != 1 || len(query["error"]) > 1 || len(query["code"]) > 1 || (len(query["error"]) > 0 && len(query["code"]) > 0) {
		gmailConsentStatusPage(w, http.StatusBadRequest, "Authorization failed", "Invalid authorization response.")
		return
	}
	state := query.Get("state")
	if state == "" || len(state) > 256 || strings.ContainsAny(state, "\x00\r\n") {
		gmailConsentStatusPage(w, http.StatusBadRequest, "Authorization failed", "Invalid authorization response.")
		return
	}
	if cookieErr != nil || cookie == nil || cookie.Value == "" || len(cookie.Value) > 256 {
		gmailConsentStatusPage(w, http.StatusForbidden, "Authorization denied", "Missing browser authorization cookie.")
		return
	}

	pending, status, msg := s.consumeGmailConsent(state, cookie.Value, cfg)
	if status != 0 {
		gmailConsentStatusPage(w, status, "Authorization failed", msg)
		return
	}

	if len(query["error"]) == 1 {
		gmailConsentStatusPage(w, http.StatusBadRequest, "Authorization cancelled", "Google did not grant access.")
		return
	}
	if len(query["code"]) != 1 {
		gmailConsentStatusPage(w, http.StatusBadRequest, "Authorization failed", "Missing authorization code.")
		return
	}
	code := query.Get("code")
	if code == "" || len(code) > 2048 || strings.ContainsAny(code, "\x00\r\n") {
		gmailConsentStatusPage(w, http.StatusBadRequest, "Authorization failed", "Invalid authorization code.")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.consentTimeout())
	defer cancel()
	stopOwner := context.AfterFunc(pending.ownerLifetime, cancel)
	defer stopOwner()

	tok, status, msg := s.exchangeGoogleCode(ctx, cfg, code, pending.codeVerifier, pending.redirectURI, pending.drive)
	if status != 0 {
		gmailConsentStatusPage(w, status, "Authorization failed", msg)
		return
	}

	status, msg = s.verifyGoogleSender(ctx, tok.AccessToken, cfg.sender)
	if status != 0 {
		gmailConsentStatusPage(w, status, "Authorization failed", msg)
		return
	}

	if !s.ownerLifetimeActive(pending.ownerLifetime) {
		gmailConsentStatusPage(w, http.StatusUnauthorized, "Authorization failed", "Owner session ended. Sign in again and retry.")
		return
	}

	if pending.drive {
		if err := s.connectBackup(ctx, cfg, tok.RefreshToken); err != nil {
			gmailConsentStatusPage(w, 503, "Authorization failed", "Could not save Drive settings.")
			return
		}
		s.recordSecurity("backup_connected", r)
		gmailConsentStatusPage(w, 200, "Google Drive connected", "Encrypted daily backups are enabled. Check Security for the first upload.")
		return
	}
	if err := s.store.putGmailRefreshToken(ctx, cfg, tok.RefreshToken); err != nil {
		gmailConsentStatusPage(w, http.StatusServiceUnavailable, "Authorization failed", "Could not save Gmail authorization.")
		return
	}

	if err := s.configureGmailSend(); err != nil || !s.gmailSendConfigured() {
		gmailConsentStatusPage(w, http.StatusServiceUnavailable, "Authorization saved", "Sending is unavailable. Check the relay configuration.")
		return
	}
	gmailConsentStatusPage(w, http.StatusOK, "Gmail sending connected", "Return to MailCraft and reload to enable sending.")
}

func validGrantedGmailScope(scope string) bool {
	return validGoogleScope(scope, gmailSendScope)
}
func validGoogleScope(scope, required string) bool {
	fields := strings.Fields(scope)
	if len(fields) == 0 {
		return false
	}
	hasSend := false
	for _, sc := range fields {
		switch sc {
		case required:
			hasSend = true
		case "openid", "email", gmailUserinfoEmailScope:
		default:
			return false
		}
	}
	return hasSend
}

func (s *relay) exchangeGoogleCode(ctx context.Context, cfg gmailConsentConfig, code, codeVerifier, redirectURI string, drive ...bool) (googleTokenResponse, int, string) {
	_, tokenURL, _ := s.consentEndpoints()
	if !validFixedHTTPSURL(tokenURL) {
		return googleTokenResponse{}, http.StatusServiceUnavailable, "Gmail authorization is not configured on this server."
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {cfg.clientID},
		"client_secret": {cfg.clientSecret},
		"redirect_uri":  {redirectURI},
		"code_verifier": {codeVerifier},
	}
	encoded := []byte(form.Encode())
	defer clear(encoded)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, bytes.NewReader(encoded))
	if err != nil {
		return googleTokenResponse{}, http.StatusInternalServerError, "Could not prepare token exchange."
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := s.gmailOAuthClient().Do(req)
	if err != nil {
		return googleTokenResponse{}, http.StatusBadGateway, "Could not reach Google token service."
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGmailOAuthBody+1))
	defer clear(body)
	if err != nil || len(body) > maxGmailOAuthBody || resp.StatusCode != http.StatusOK {
		return googleTokenResponse{}, http.StatusBadGateway, "Google rejected the authorization exchange."
	}

	var tok googleTokenResponse
	if json.Unmarshal(body, &tok) != nil {
		return googleTokenResponse{}, http.StatusBadGateway, "Invalid response from Google token service."
	}
	if tok.AccessToken == "" || len(tok.AccessToken) > 4096 || strings.ContainsAny(tok.AccessToken, "\x00\r\n") {
		return googleTokenResponse{}, http.StatusBadGateway, "Google did not return an access token."
	}
	if tok.TokenType != "" && !strings.EqualFold(tok.TokenType, "Bearer") {
		return googleTokenResponse{}, http.StatusBadGateway, "Unsupported token type from Google."
	}
	if tok.RefreshToken == "" || len(tok.RefreshToken) > 4096 || strings.ContainsAny(tok.RefreshToken, "\x00\r\n") {
		return googleTokenResponse{}, http.StatusBadGateway, "Google did not return an offline refresh token."
	}
	required := gmailSendScope
	if len(drive) > 0 && drive[0] {
		required = driveBackupScope
	}
	if !validGoogleScope(tok.Scope, required) {
		return googleTokenResponse{}, http.StatusForbidden, "Granted Google scopes do not match Gmail send-only authorization."
	}
	return tok, 0, ""
}

func (s *relay) verifyGoogleSender(ctx context.Context, accessToken, expectedSender string) (int, string) {
	_, _, userinfoURL := s.consentEndpoints()
	if !validFixedHTTPSURL(userinfoURL) {
		return http.StatusServiceUnavailable, "Gmail authorization is not configured on this server."
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userinfoURL, nil)
	if err != nil {
		return http.StatusInternalServerError, "Could not prepare Google account verification."
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := s.gmailOAuthClient().Do(req)
	if err != nil {
		return http.StatusBadGateway, "Could not verify the authorized Google account."
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGmailOAuthBody+1))
	defer clear(body)
	if err != nil || len(body) > maxGmailOAuthBody || resp.StatusCode != http.StatusOK {
		return http.StatusBadGateway, "Google account verification failed."
	}

	var info googleUserinfoResponse
	if json.Unmarshal(body, &info) != nil {
		return http.StatusBadGateway, "Invalid response from Google account verification."
	}
	email, ok := parseSenderEmail(info.Email)
	if !info.EmailVerified || !ok || email != expectedSender {
		return http.StatusForbidden, "The authorized Google account does not match the configured sender."
	}
	return 0, ""
}

func gmailConnectFormPage(w http.ResponseWriter, sender string, connected bool) {
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self' https://accounts.google.com")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	page, err := template.New("gmail_connect").Parse(gmailConnectHTML)
	if err == nil {
		_ = page.Execute(w, struct {
			Sender    string
			Connected bool
		}{Sender: sender, Connected: connected})
	}
}

func gmailConsentStatusPage(w http.ResponseWriter, status int, heading, message string) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	page, err := template.New("gmail_status").Parse(gmailStatusHTML)
	if err == nil {
		_ = page.Execute(w, struct {
			Heading string
			Message string
			OK      bool
		}{Heading: heading, Message: message, OK: status == http.StatusOK})
	}
}

const gmailConnectHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Connect Gmail Sending</title>
<style>
:root{color-scheme:light dark;--bg:#f3f5f8;--surface:white;--ink:#1a2029;--muted:#525d6d;--border:#ccd3df;--blue:#195ba7;--btn:white}
@media(prefers-color-scheme:dark){:root{--bg:#17181c;--surface:#25262b;--ink:#f1f2f6;--muted:#a8b0bd;--border:#454953;--blue:#8fc0ff;--btn:#0d2039}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--ink);display:grid;place-items:center;min-height:100dvh;font:14px/1.5 system-ui,sans-serif;padding:18px}
main{width:min(100%,420px);padding:28px;border:1px solid var(--border);border-radius:14px;background:var(--surface)}
h1{font-size:20px;margin:0 0 12px;font-weight:600}p{margin:0 0 14px;color:var(--muted)}
strong{color:var(--ink)}
button{font:inherit;display:block;width:100%;border-radius:7px;padding:11px 13px;background:var(--blue);color:var(--btn);border:0;font-weight:600;cursor:pointer}
button:hover{filter:brightness(1.07)}
a{display:inline-block;margin-top:14px;color:var(--blue);text-decoration:none}
</style></head><body><main>
<h1>Connect Gmail Sending</h1>
<p>Authorize send-only Gmail access (<code>gmail.send</code>) for <strong>{{.Sender}}</strong>.</p>
{{if .Connected}}<p>A Gmail send authorization is already saved. Continuing will replace it.</p>{{end}}
<p>Google shares your verified email for account matching. This server encrypts the authorization so it can send submitted messages and replies through Gmail. Check your Outbox before connecting.</p>
<p><a href="https://github.com/monstercameron/mailcraft-plus-plus/blob/main/PERSONAL-MAIL-PRIVACY.md" rel="noopener noreferrer" target="_blank">Privacy policy</a></p>
<form method="post" action="/gmail/connect">
<button type="submit">Continue to Google</button>
</form>
<a href="/">Back to Personal Mail</a>
</main></body></html>`

const gmailStatusHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Heading}}</title>
<style>
:root{color-scheme:light dark;--bg:#f3f5f8;--surface:white;--ink:#1a2029;--muted:#525d6d;--border:#ccd3df;--blue:#195ba7;--error:#aa2424}
@media(prefers-color-scheme:dark){:root{--bg:#17181c;--surface:#25262b;--ink:#f1f2f6;--muted:#a8b0bd;--border:#454953;--blue:#8fc0ff;--error:#ffaaa5}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--ink);display:grid;place-items:center;min-height:100dvh;font:14px/1.5 system-ui,sans-serif;padding:18px}
main{width:min(100%,420px);padding:28px;border:1px solid var(--border);border-radius:14px;background:var(--surface)}
h1{font-size:20px;margin:0 0 12px;font-weight:600}p{margin:0 0 16px;color:var(--muted)}p.err{color:var(--error)}
a{color:var(--blue);text-decoration:none;font-weight:500}
</style></head><body><main>
<h1>{{.Heading}}</h1>
<p{{if not .OK}} class="err" role="alert"{{end}}>{{.Message}}</p>
<a href="/">Return to Personal Mail</a>
</main></body></html>`
