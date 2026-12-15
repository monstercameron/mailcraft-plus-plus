// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

const (
	vaultVersion      = 1
	vaultPBKDF2Rounds = ownerRounds
	vaultSaltSize     = 16
	vaultKeySize      = 32
	vaultNonceSize    = 12
	vaultTagSize      = 16
	vaultAAD          = "mailcraft/vault/1"
	maxVaultFileBytes = 64 << 10
	maxVaultSecretLen = 8192
)

var (
	errVaultInvalid = errors.New("invalid MAIL_VAULT_FILE")
	errVaultUnlock  = errors.New("cannot unlock vault")
	errRelayClosed  = errors.New("relay closed")
)

var sealedForbiddenEnv = []string{
	"MAIL_KEY_FILE",
	"OPENAI_API_KEY",
	"TYPESAFE_API_KEY",
	"GMAIL_CLIENT_SECRET",
	"LLM_API_KEY",
	"GMAIL_REFRESH_TOKEN",
}

func isAllowedVaultProvider(name string) bool {
	switch name {
	case "OPENAI_API_KEY", "TYPESAFE_API_KEY", "GMAIL_CLIENT_SECRET", "LLM_API_KEY":
		return true
	default:
		return false
	}
}

type vaultEnvelope struct {
	salt       [vaultSaltSize]byte
	nonce      [vaultNonceSize]byte
	ciphertext []byte
}

type vaultSecrets struct {
	mailKey   []byte
	providers map[string]string
}

type sealedState struct {
	unlocked atomic.Bool

	mu         sync.Mutex
	closed     bool
	dbClosed   bool
	dbPath     string
	salt       [vaultSaltSize]byte
	nonce      [vaultNonceSize]byte
	ciphertext []byte
	providers  map[string]string
}

func (s *relay) rawEnv(name string) string {
	if s != nil && s.getenv != nil {
		return s.getenv(name)
	}
	return os.Getenv(name)
}

// configEnv returns relay configuration, serving unlocked vault provider
// credentials in sealed mode without mutating process environment variables.
func (s *relay) configEnv(name string) string {
	if s != nil && s.sealed != nil {
		if isAllowedVaultProvider(name) {
			return s.sealed.provider(name)
		}
		if name == "MAIL_KEY_FILE" || name == "GMAIL_REFRESH_TOKEN" {
			return ""
		}
	}
	return s.rawEnv(name)
}

func (s *relay) readyStore() *storage {
	if s == nil || !s.sealedReady() {
		return nil
	}
	return s.store
}

func (s *relay) sealedReady() bool {
	return s == nil || s.sealed == nil || s.sealed.unlocked.Load()
}

func (st *sealedState) provider(name string) string {
	if !st.unlocked.Load() {
		return ""
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed || !st.unlocked.Load() {
		return ""
	}
	return st.providers[name]
}

func (st *sealedState) close(s *relay) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.closed = true
	st.unlocked.Store(false)
	clear(st.salt[:])
	clear(st.nonce[:])
	clear(st.ciphertext)
	st.ciphertext = nil
	clear(st.providers)
	st.providers = nil
	if !st.dbClosed && s.store != nil && s.store.db != nil {
		st.dbClosed = true
		_ = s.store.db.Close()
	}
}

func decodeLowerHex(s string) ([]byte, error) {
	if len(s) == 0 || len(s)%2 != 0 {
		return nil, errVaultInvalid
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return nil, errVaultInvalid
		}
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil, errVaultInvalid
	}
	return b, nil
}

func parseVaultEnvelope(raw []byte) (vaultEnvelope, error) {
	if len(raw) == 0 || len(raw) > maxVaultFileBytes || !utf8.Valid(raw) {
		return vaultEnvelope{}, errVaultInvalid
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return vaultEnvelope{}, errVaultInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var fields map[string]json.RawMessage
	if dec.Decode(&fields) != nil || dec.Decode(new(any)) != io.EOF {
		return vaultEnvelope{}, errVaultInvalid
	}
	if len(fields) != 3 {
		return vaultEnvelope{}, errVaultInvalid
	}
	rawVer, okVer := fields["version"]
	rawSalt, okSalt := fields["salt"]
	rawCT, okCT := fields["ciphertext"]
	if !okVer || !okSalt || !okCT {
		return vaultEnvelope{}, errVaultInvalid
	}
	if string(bytes.TrimSpace(rawVer)) != "1" {
		return vaultEnvelope{}, errVaultInvalid
	}
	if trimmedSalt := bytes.TrimSpace(rawSalt); len(trimmedSalt) < 2 || trimmedSalt[0] != '"' {
		return vaultEnvelope{}, errVaultInvalid
	}
	if trimmedCT := bytes.TrimSpace(rawCT); len(trimmedCT) < 2 || trimmedCT[0] != '"' {
		return vaultEnvelope{}, errVaultInvalid
	}
	var saltHex, ctHex string
	if json.Unmarshal(rawSalt, &saltHex) != nil || json.Unmarshal(rawCT, &ctHex) != nil {
		return vaultEnvelope{}, errVaultInvalid
	}
	saltBytes, err := decodeLowerHex(saltHex)
	if err != nil || len(saltBytes) != vaultSaltSize {
		clear(saltBytes)
		return vaultEnvelope{}, errVaultInvalid
	}
	defer clear(saltBytes)
	ctBytes, err := decodeLowerHex(ctHex)
	if err != nil || len(ctBytes) < vaultNonceSize+vaultTagSize {
		clear(ctBytes)
		return vaultEnvelope{}, errVaultInvalid
	}
	defer clear(ctBytes)

	var env vaultEnvelope
	copy(env.salt[:], saltBytes)
	copy(env.nonce[:], ctBytes[:vaultNonceSize])
	env.ciphertext = make([]byte, len(ctBytes)-vaultNonceSize)
	copy(env.ciphertext, ctBytes[vaultNonceSize:])
	return env, nil
}

func loadVaultFile(path string) (vaultEnvelope, error) {
	if strings.TrimSpace(path) == "" {
		return vaultEnvelope{}, errVaultInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return vaultEnvelope{}, fmt.Errorf("cannot open MAIL_VAULT_FILE: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxVaultFileBytes+1))
	defer clear(raw)
	if err != nil {
		return vaultEnvelope{}, fmt.Errorf("cannot read MAIL_VAULT_FILE: %w", err)
	}
	if len(raw) > maxVaultFileBytes {
		return vaultEnvelope{}, errVaultInvalid
	}
	return parseVaultEnvelope(raw)
}

func parseVaultPayload(plain []byte) (vaultSecrets, error) {
	if len(plain) == 0 || len(plain) > maxVaultFileBytes || !utf8.Valid(plain) {
		return vaultSecrets{}, errVaultUnlock
	}
	trimmed := bytes.TrimSpace(plain)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return vaultSecrets{}, errVaultUnlock
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var fields map[string]json.RawMessage
	if dec.Decode(&fields) != nil || dec.Decode(new(any)) != io.EOF {
		return vaultSecrets{}, errVaultUnlock
	}
	for k := range fields {
		if k != "mailKey" && k != "providers" {
			return vaultSecrets{}, errVaultUnlock
		}
	}
	rawKey, ok := fields["mailKey"]
	if !ok {
		return vaultSecrets{}, errVaultUnlock
	}
	if tk := bytes.TrimSpace(rawKey); len(tk) < 2 || tk[0] != '"' {
		return vaultSecrets{}, errVaultUnlock
	}
	var keyHex string
	if json.Unmarshal(rawKey, &keyHex) != nil || len(keyHex) != vaultKeySize*2 {
		return vaultSecrets{}, errVaultUnlock
	}
	mailKey, err := hex.DecodeString(keyHex)
	if err != nil || len(mailKey) != vaultKeySize {
		clear(mailKey)
		return vaultSecrets{}, errVaultUnlock
	}

	providers := make(map[string]string)
	if rawProv, hasProv := fields["providers"]; hasProv {
		tp := bytes.TrimSpace(rawProv)
		if len(tp) == 0 || tp[0] != '{' {
			clear(mailKey)
			return vaultSecrets{}, errVaultUnlock
		}
		var provMap map[string]*string
		if json.Unmarshal(tp, &provMap) != nil {
			clear(mailKey)
			return vaultSecrets{}, errVaultUnlock
		}
		for k, ptr := range provMap {
			if !isAllowedVaultProvider(k) || ptr == nil {
				clear(mailKey)
				return vaultSecrets{}, errVaultUnlock
			}
			v := *ptr
			if len(v) > maxVaultSecretLen || strings.ContainsAny(v, "\x00\r\n") {
				clear(mailKey)
				return vaultSecrets{}, errVaultUnlock
			}
			if v == "" {
				continue
			}
			if strings.TrimSpace(v) == "" {
				clear(mailKey)
				return vaultSecrets{}, errVaultUnlock
			}
			if k == "GMAIL_CLIENT_SECRET" && !validOAuthValue(strings.TrimSpace(v)) {
				clear(mailKey)
				return vaultSecrets{}, errVaultUnlock
			}
			providers[k] = v
		}
	}
	return vaultSecrets{mailKey: mailKey, providers: providers}, nil
}

func decryptVault(st *sealedState, password string) (vaultSecrets, error) {
	if !utf8.ValidString(password) || password == "" || len(password) > 1024 {
		return vaultSecrets{}, errVaultUnlock
	}
	kek, err := pbkdf2.Key(sha256.New, password, st.salt[:], vaultPBKDF2Rounds, vaultKeySize)
	if err != nil {
		return vaultSecrets{}, errVaultUnlock
	}
	defer clear(kek)
	block, err := aes.NewCipher(kek)
	if err != nil {
		return vaultSecrets{}, errVaultUnlock
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return vaultSecrets{}, errVaultUnlock
	}
	plain, err := gcm.Open(nil, st.nonce[:], st.ciphertext, []byte(vaultAAD))
	if err != nil {
		return vaultSecrets{}, errVaultUnlock
	}
	defer clear(plain)
	return parseVaultPayload(plain)
}

func sealVault(password string, mailKey []byte, providers map[string]string) ([]byte, error) {
	if !utf8.ValidString(password) || password == "" || len(password) > 1024 {
		return nil, errors.New("invalid vault password")
	}
	if len(mailKey) != vaultKeySize {
		return nil, errors.New("mail key must be 32 bytes")
	}
	cleanProv := make(map[string]string, len(providers))
	for k, v := range providers {
		if !isAllowedVaultProvider(k) {
			return nil, errors.New("unsupported vault provider")
		}
		if len(v) > maxVaultSecretLen || strings.ContainsAny(v, "\x00\r\n") {
			return nil, errors.New("invalid vault provider credential")
		}
		if v != "" {
			if strings.TrimSpace(v) == "" {
				return nil, errors.New("invalid vault provider credential")
			}
			if k == "GMAIL_CLIENT_SECRET" && !validOAuthValue(strings.TrimSpace(v)) {
				return nil, errors.New("invalid GMAIL_CLIENT_SECRET")
			}
			cleanProv[k] = v
		}
	}
	payload := struct {
		MailKey   string            `json:"mailKey"`
		Providers map[string]string `json:"providers,omitempty"`
	}{
		MailKey:   hex.EncodeToString(mailKey),
		Providers: cleanProv,
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	defer clear(plain)

	var salt [vaultSaltSize]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return nil, err
	}
	var nonce [vaultNonceSize]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	kek, err := pbkdf2.Key(sha256.New, password, salt[:], vaultPBKDF2Rounds, vaultKeySize)
	if err != nil {
		return nil, err
	}
	defer clear(kek)
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	sealed := make([]byte, vaultNonceSize, vaultNonceSize+len(plain)+gcm.Overhead())
	copy(sealed, nonce[:])
	sealed = gcm.Seal(sealed, nonce[:], plain, []byte(vaultAAD))

	return json.Marshal(struct {
		Version    int    `json:"version"`
		Salt       string `json:"salt"`
		Ciphertext string `json:"ciphertext"`
	}{
		Version:    vaultVersion,
		Salt:       hex.EncodeToString(salt[:]),
		Ciphertext: hex.EncodeToString(sealed),
	})
}

func resolveMailModel(getenv func(string) string) (ep endpoint, model string, responsesAPI bool, err error) {
	model = strings.TrimSpace(getenv("LLM_MODEL"))
	if addr := strings.TrimSpace(getenv("LLM_ENDPOINT")); addr != "" {
		ep, err = upstream(addr, getenv("LLM_API_KEY"))
		return ep, model, false, err
	}
	if key := strings.TrimSpace(getenv("OPENAI_API_KEY")); key != "" {
		model = strings.TrimSpace(getenv("OPENAI_MODEL"))
		if model == "" {
			model = defaultMailModel
		}
		return endpoint{openAIResponsesURL, key}, model, true, nil
	}
	return endpoint{}, model, false, nil
}

func resolveGmailSealedConfig(origin string, getenv func(string) string) (gmailConsentConfig, bool, error) {
	rawID := getenv("GMAIL_CLIENT_ID")
	rawSender := getenv("GMAIL_SENDER")
	if rawID == "" && rawSender == "" {
		return gmailConsentConfig{}, false, nil
	}
	clientID, ok := parseOAuthEnv(rawID)
	if !ok || !validOAuthValue(clientID) {
		return gmailConsentConfig{}, false, errors.New("invalid GMAIL_CLIENT_ID")
	}
	sender, ok := parseSenderEmail(rawSender)
	if !ok || canonicalEmailAddress(sender) == "" {
		return gmailConsentConfig{}, false, errors.New("invalid GMAIL_SENDER")
	}
	clientSecret, ok := parseOAuthEnv(getenv("GMAIL_CLIENT_SECRET"))
	if !ok || !validOAuthValue(clientSecret) {
		return gmailConsentConfig{}, false, errors.New("incomplete Gmail API configuration: GMAIL_CLIENT_SECRET missing from vault")
	}
	return gmailConsentConfig{
		clientID:     clientID,
		clientSecret: clientSecret,
		sender:       sender,
		redirectURI:  origin + "/gmail/callback",
	}, true, nil
}

func (s *relay) enableSealed(vaultPath, dbPath string) error {
	if _, ok := isHTTPSOrigin(s.origin); !ok {
		return errors.New("sealed mode requires an HTTPS origin")
	}
	if s.verifier == nil {
		return errors.New("sealed mode requires an owner password verifier")
	}
	if strings.TrimSpace(dbPath) == "" {
		return errors.New("sealed mode requires a database path")
	}
	for _, name := range sealedForbiddenEnv {
		if s.rawEnv(name) != "" {
			return errors.New("sealed mode forbids " + name)
		}
	}
	if addr := strings.TrimSpace(s.rawEnv("LLM_ENDPOINT")); addr != "" {
		if _, err := upstream(addr, ""); err != nil {
			return err
		}
	}
	rawID := s.rawEnv("GMAIL_CLIENT_ID")
	rawSender := s.rawEnv("GMAIL_SENDER")
	if rawID != "" || rawSender != "" {
		if id, ok := parseOAuthEnv(rawID); !ok || !validOAuthValue(id) {
			return errors.New("invalid GMAIL_CLIENT_ID")
		}
		if sender, ok := parseSenderEmail(rawSender); !ok || canonicalEmailAddress(sender) == "" {
			return errors.New("invalid GMAIL_SENDER")
		}
	}
	env, err := loadVaultFile(vaultPath)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(env.salt[:], s.verifier.salt[:]) == 1 {
		clear(env.salt[:])
		clear(env.nonce[:])
		clear(env.ciphertext)
		return errors.New("vault salt must differ from owner password verifier salt")
	}
	s.sealed = &sealedState{
		dbPath:     dbPath,
		salt:       env.salt,
		nonce:      env.nonce,
		ciphertext: env.ciphertext,
	}
	return nil
}

func (s *relay) unlockSealed(password string) error {
	st := s.sealed
	if st == nil {
		return nil
	}
	if st.unlocked.Load() {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return errRelayClosed
	}
	if st.unlocked.Load() {
		return nil
	}

	secrets, err := decryptVault(st, password)
	if err != nil {
		return err
	}
	defer clear(secrets.mailKey)

	lookup := func(name string) string {
		if isAllowedVaultProvider(name) {
			return secrets.providers[name]
		}
		if name == "MAIL_KEY_FILE" || name == "GMAIL_REFRESH_TOKEN" {
			return ""
		}
		return s.rawEnv(name)
	}

	llmEp, llmModel, responsesAPI, err := resolveMailModel(lookup)
	if err != nil {
		return err
	}
	var jevEp endpoint
	if key := lookup("TYPESAFE_API_KEY"); key != "" {
		jevEp = endpoint{"https://api.typesafe.ai/v1/systemone", key}
	}
	gmailCfg, gmailEnabled, err := resolveGmailSealedConfig(s.origin, lookup)
	if err != nil {
		return err
	}

	store, err := openStorage(st.dbPath, secrets.mailKey)
	if err != nil {
		return err
	}

	var gSender *gmailSender
	if gmailEnabled {
		if token := store.getGmailRefreshToken(context.Background(), gmailCfg); token != "" {
			gSender, err = gmailSenderFromEnv(func(name string) string {
				if name == "GMAIL_REFRESH_TOKEN" {
					return token
				}
				return lookup(name)
			})
			if err != nil {
				_ = store.db.Close()
				return err
			}
		}
	}

	s.store = store
	s.llm = llmEp
	s.llmModel = llmModel
	s.responsesAPI = responsesAPI
	s.jev = jevEp
	s.consent.mu.Lock()
	s.gmailSend = gSender
	s.consent.mu.Unlock()

	st.providers = secrets.providers
	clear(st.salt[:])
	clear(st.nonce[:])
	clear(st.ciphertext)
	st.ciphertext = nil

	s.prepareBackups(st.dbPath, secrets.mailKey)
	st.unlocked.Store(true)
	s.resumeGmail()
	s.startBackups()
	return nil
}

func (s *relay) serveSealedGmailCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	gmailConsentStatusPage(w, http.StatusServiceUnavailable, "Gmail sending unavailable", "Gmail authorization is not configured on this server.")
}
