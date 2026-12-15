// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func writeVerifierFile(t *testing.T, dir, pass string) (string, *passwordVerifier) {
	t.Helper()
	v, err := environmentVerifier(pass)
	if err != nil {
		t.Fatal(err)
	}
	raw := ownerScheme + hex.EncodeToString(v.salt[:]) + ":" + hex.EncodeToString(v.key[:]) + "\n"
	path := filepath.Join(dir, "owner.hash")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	return path, v
}

func makeRawVault(t *testing.T, password string, salt [16]byte, nonce [12]byte, aad string, plain []byte) []byte {
	t.Helper()
	kek, err := pbkdf2.Key(sha256.New, password, salt[:], 600000, 32)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	sealed := append(append([]byte{}, nonce[:]...), gcm.Seal(nil, nonce[:], plain, []byte(aad))...)
	out, err := json.Marshal(map[string]any{
		"version":    1,
		"salt":       hex.EncodeToString(salt[:]),
		"ciphertext": hex.EncodeToString(sealed),
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestSealedVaultCryptoAndFormat(t *testing.T) {
	// UTF-8 password with non-ASCII bytes.
	password := "héllo-owner-pásswörd-synthetic-0123456789"
	mailKey := bytes.Repeat([]byte{0x5a}, 32)
	var salt [16]byte
	var nonce [12]byte
	rand.Read(salt[:])
	rand.Read(nonce[:])

	inner := fmt.Sprintf(`{"mailKey":%q,"providers":{"OPENAI_API_KEY":"sk-synth-openai","TYPESAFE_API_KEY":"ts-synth-key","GMAIL_CLIENT_SECRET":"gsec-synth-secret","LLM_API_KEY":"llm-synth-key"}}`, hex.EncodeToString(mailKey))
	raw := makeRawVault(t, password, salt, nonce, "mailcraft/vault/1", []byte(inner))

	env, err := parseVaultEnvelope(raw)
	if err != nil {
		t.Fatalf("parseVaultEnvelope failed: %v", err)
	}
	st := &sealedState{salt: env.salt, nonce: env.nonce, ciphertext: env.ciphertext}
	secrets, err := decryptVault(st, password)
	if err != nil {
		t.Fatalf("decryptVault failed: %v", err)
	}
	if !bytes.Equal(secrets.mailKey, mailKey) {
		t.Fatal("mailKey mismatch")
	}
	wantProv := map[string]string{
		"OPENAI_API_KEY":      "sk-synth-openai",
		"TYPESAFE_API_KEY":    "ts-synth-key",
		"GMAIL_CLIENT_SECRET": "gsec-synth-secret",
		"LLM_API_KEY":         "llm-synth-key",
	}
	for k, want := range wantProv {
		if secrets.providers[k] != want {
			t.Fatalf("provider %s = %q, want %q", k, secrets.providers[k], want)
		}
	}

	// Wrong password rejected.
	if _, err := decryptVault(st, password+"x"); err == nil {
		t.Fatal("wrong password decrypted vault")
	}

	// Wrong AAD rejected.
	badAAD := makeRawVault(t, password, salt, nonce, "mailcraft/vault/2", []byte(inner))
	badEnv, err := parseVaultEnvelope(badAAD)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decryptVault(&sealedState{salt: badEnv.salt, nonce: badEnv.nonce, ciphertext: badEnv.ciphertext}, password); err == nil {
		t.Fatal("wrong AAD accepted")
	}

	// Tampered ciphertext rejected.
	tampered := append([]byte(nil), env.ciphertext...)
	tampered[len(tampered)-1] ^= 1
	if _, err := decryptVault(&sealedState{salt: env.salt, nonce: env.nonce, ciphertext: tampered}, password); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}

	// sealVault round-trip + lowercase hex format verification.
	sealedJSON, err := sealVault(password, mailKey, wantProv)
	if err != nil {
		t.Fatalf("sealVault failed: %v", err)
	}
	var wire struct {
		Version    int    `json:"version"`
		Salt       string `json:"salt"`
		Ciphertext string `json:"ciphertext"`
	}
	if err := json.Unmarshal(sealedJSON, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Version != 1 || len(wire.Salt) != 32 || wire.Salt != strings.ToLower(wire.Salt) || wire.Ciphertext != strings.ToLower(wire.Ciphertext) {
		t.Fatalf("unexpected envelope format: version=%d saltLen=%d", wire.Version, len(wire.Salt))
	}
	parsed, err := parseVaultEnvelope(sealedJSON)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decryptVault(&sealedState{salt: parsed.salt, nonce: parsed.nonce, ciphertext: parsed.ciphertext}, password)
	if err != nil || !bytes.Equal(got.mailKey, mailKey) || got.providers["OPENAI_API_KEY"] != "sk-synth-openai" {
		t.Fatalf("round-trip failed: %v", err)
	}
}

func TestSealedVaultValidation(t *testing.T) {
	validSalt := strings.Repeat("a1", 16)
	validCT := strings.Repeat("b2", 32)
	badEnvelopes := []struct {
		name string
		raw  []byte
	}{
		{"empty", nil},
		{"oversized", bytes.Repeat([]byte("a"), maxVaultFileBytes+1)},
		{"non_utf8", []byte{0xff, 0xfe}},
		{"array", []byte(`[]`)},
		{"null", []byte(`null`)},
		{"trailing", []byte(fmt.Sprintf(`{"version":1,"salt":%q,"ciphertext":%q}{}`, validSalt, validCT))},
		{"extra_field", []byte(fmt.Sprintf(`{"version":1,"salt":%q,"ciphertext":%q,"extra":1}`, validSalt, validCT))},
		{"wrong_case_key", []byte(fmt.Sprintf(`{"Version":1,"salt":%q,"ciphertext":%q}`, validSalt, validCT))},
		{"version_2", []byte(fmt.Sprintf(`{"version":2,"salt":%q,"ciphertext":%q}`, validSalt, validCT))},
		{"version_float", []byte(fmt.Sprintf(`{"version":1.0,"salt":%q,"ciphertext":%q}`, validSalt, validCT))},
		{"version_string", []byte(fmt.Sprintf(`{"version":"1","salt":%q,"ciphertext":%q}`, validSalt, validCT))},
		{"uppercase_salt", []byte(fmt.Sprintf(`{"version":1,"salt":%q,"ciphertext":%q}`, strings.ToUpper(validSalt), validCT))},
		{"short_salt", []byte(fmt.Sprintf(`{"version":1,"salt":%q,"ciphertext":%q}`, strings.Repeat("a1", 15), validCT))},
		{"uppercase_ct", []byte(fmt.Sprintf(`{"version":1,"salt":%q,"ciphertext":%q}`, validSalt, strings.ToUpper(validCT)))},
		{"odd_ct", []byte(fmt.Sprintf(`{"version":1,"salt":%q,"ciphertext":%q}`, validSalt, validCT+"a"))},
		{"short_ct", []byte(fmt.Sprintf(`{"version":1,"salt":%q,"ciphertext":%q}`, validSalt, strings.Repeat("b2", 27)))},
		{"null_salt", []byte(fmt.Sprintf(`{"version":1,"salt":null,"ciphertext":%q}`, validCT))},
	}
	for _, tc := range badEnvelopes {
		if _, err := parseVaultEnvelope(tc.raw); err == nil {
			t.Errorf("envelope %s accepted", tc.name)
		}
	}

	validKey := strings.Repeat("0f", 32)
	badPayloads := []struct {
		name string
		raw  string
	}{
		{"empty", ``},
		{"null", `null`},
		{"missing_mailKey", `{"providers":{}}`},
		{"wrong_case_mailKey", fmt.Sprintf(`{"MailKey":%q}`, validKey)},
		{"short_mailKey", `{"mailKey":"abcd"}`},
		{"nonhex_mailKey", fmt.Sprintf(`{"mailKey":%q}`, strings.Repeat("zz", 32))},
		{"unknown_top_field", fmt.Sprintf(`{"mailKey":%q,"extra":true}`, validKey)},
		{"trailing", fmt.Sprintf(`{"mailKey":%q} trailing`, validKey)},
		{"providers_null", fmt.Sprintf(`{"mailKey":%q,"providers":null}`, validKey)},
		{"providers_array", fmt.Sprintf(`{"mailKey":%q,"providers":[]}`, validKey)},
		{"unknown_provider", fmt.Sprintf(`{"mailKey":%q,"providers":{"AWS_SECRET_KEY":"x"}}`, validKey)},
		{"refresh_token_disallowed", fmt.Sprintf(`{"mailKey":%q,"providers":{"GMAIL_REFRESH_TOKEN":"rt"}}`, validKey)},
		{"lowercase_provider_key", fmt.Sprintf(`{"mailKey":%q,"providers":{"openai_api_key":"sk"}}`, validKey)},
		{"null_provider_val", fmt.Sprintf(`{"mailKey":%q,"providers":{"OPENAI_API_KEY":null}}`, validKey)},
		{"int_provider_val", fmt.Sprintf(`{"mailKey":%q,"providers":{"OPENAI_API_KEY":123}}`, validKey)},
		{"newline_provider_val", fmt.Sprintf(`{"mailKey":%q,"providers":{"OPENAI_API_KEY":"sk\nbad"}}`, validKey)},
		{"whitespace_provider_val", fmt.Sprintf(`{"mailKey":%q,"providers":{"OPENAI_API_KEY":"   "}}`, validKey)},
		{"bad_gmail_secret", fmt.Sprintf(`{"mailKey":%q,"providers":{"GMAIL_CLIENT_SECRET":"has space"}}`, validKey)},
	}
	for _, tc := range badPayloads {
		if _, err := parseVaultPayload([]byte(tc.raw)); err == nil {
			t.Errorf("payload %s accepted", tc.name)
		}
	}

	// Minimal valid payloads: omitted providers, empty providers, empty string value.
	for _, okPayload := range []string{
		fmt.Sprintf(`{"mailKey":%q}`, validKey),
		fmt.Sprintf(`{"mailKey":%q,"providers":{}}`, validKey),
		fmt.Sprintf(`{"mailKey":%q,"providers":{"OPENAI_API_KEY":""}}`, validKey),
	} {
		got, err := parseVaultPayload([]byte(okPayload))
		if err != nil || len(got.mailKey) != 32 || len(got.providers) != 0 {
			t.Errorf("valid payload %s failed: %v", okPayload, err)
		}
	}
}

func TestSealedStartupPreconditions(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "web")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}

	pass := "synthetic-owner-password-for-preconditions-2026"
	hashFile, verifier := writeVerifierFile(t, dir, pass)
	mailKey := bytes.Repeat([]byte{0x33}, 32)
	vaultBytes, err := sealVault(pass, mailKey, map[string]string{"OPENAI_API_KEY": "sk-synth"})
	if err != nil {
		t.Fatal(err)
	}
	vaultFile := filepath.Join(dir, "vault.json")
	if err := os.WriteFile(vaultFile, vaultBytes, 0600); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, "sub", "inbox.sqlite")
	assertNoDB := func(t *testing.T) {
		t.Helper()
		if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
			t.Fatalf("database file was created on invalid sealed startup: %v", err)
		}
		if _, err := os.Stat(filepath.Dir(dbPath)); !os.IsNotExist(err) {
			t.Fatalf("database directory was created on invalid sealed startup: %v", err)
		}
	}

	// 1. Non-HTTPS loopback origin rejected even with verifier.
	if _, err := initRelay(root, "http://127.0.0.1:8772", dbPath, envMap(map[string]string{
		"RELAY_PASSWORD_HASH_FILE": hashFile,
		"MAIL_VAULT_FILE":          vaultFile,
	})); err == nil {
		t.Fatal("non-HTTPS origin accepted in sealed mode")
	}
	assertNoDB(t)

	// 2. Missing verifier rejected.
	if _, err := initRelay(root, "https://mail.example.org", dbPath, envMap(map[string]string{
		"MAIL_VAULT_FILE": vaultFile,
	})); err == nil {
		t.Fatal("missing password verifier accepted in sealed mode")
	}
	assertNoDB(t)

	// 3. Forbidden env vars rejected.
	for _, forbidden := range sealedForbiddenEnv {
		env := map[string]string{
			"RELAY_PASSWORD_HASH_FILE": hashFile,
			"MAIL_VAULT_FILE":          vaultFile,
			forbidden:                  "synthetic-plaintext-secret",
		}
		if _, err := initRelay(root, "https://mail.example.org", dbPath, envMap(env)); err == nil {
			t.Errorf("sealed mode accepted forbidden env %s", forbidden)
		}
	}
	assertNoDB(t)

	// 4. Missing or invalid vault path rejected, no DB created.
	for _, badPath := range []string{filepath.Join(dir, "missing.json"), "   "} {
		if _, err := initRelay(root, "https://mail.example.org", dbPath, envMap(map[string]string{
			"RELAY_PASSWORD_HASH_FILE": hashFile,
			"MAIL_VAULT_FILE":          badPath,
		})); err == nil {
			t.Errorf("invalid vault path %q accepted", badPath)
		}
	}
	badVaultFile := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badVaultFile, []byte(`{"version":99}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := initRelay(root, "https://mail.example.org", dbPath, envMap(map[string]string{
		"RELAY_PASSWORD_HASH_FILE": hashFile,
		"MAIL_VAULT_FILE":          badVaultFile,
	})); err == nil {
		t.Fatal("malformed vault file accepted")
	}
	assertNoDB(t)

	// 5. Vault reusing verifier salt rejected.
	var nonce [12]byte
	rand.Read(nonce[:])
	sameSaltBytes := makeRawVault(t, pass, verifier.salt, nonce, vaultAAD, []byte(fmt.Sprintf(`{"mailKey":%q}`, hex.EncodeToString(mailKey))))
	sameSaltFile := filepath.Join(dir, "samesalt.json")
	if err := os.WriteFile(sameSaltFile, sameSaltBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := initRelay(root, "https://mail.example.org", dbPath, envMap(map[string]string{
		"RELAY_PASSWORD_HASH_FILE": hashFile,
		"MAIL_VAULT_FILE":          sameSaltFile,
	})); err == nil {
		t.Fatal("vault reusing verifier salt accepted")
	}
	assertNoDB(t)

	// 6. Invalid LLM_ENDPOINT or partial Gmail env rejected at startup.
	if _, err := initRelay(root, "https://mail.example.org", dbPath, envMap(map[string]string{
		"RELAY_PASSWORD_HASH_FILE": hashFile,
		"MAIL_VAULT_FILE":          vaultFile,
		"LLM_ENDPOINT":             "http://public.example/v1",
	})); err == nil {
		t.Fatal("insecure LLM_ENDPOINT accepted in sealed mode")
	}
	if _, err := initRelay(root, "https://mail.example.org", dbPath, envMap(map[string]string{
		"RELAY_PASSWORD_HASH_FILE": hashFile,
		"MAIL_VAULT_FILE":          vaultFile,
		"GMAIL_CLIENT_ID":          "client-id.apps.googleusercontent.com",
	})); err == nil {
		t.Fatal("partial Gmail config accepted in sealed mode")
	}
	assertNoDB(t)

	// 7. Plain dev mode still works without MAIL_VAULT_FILE.
	keyFile := filepath.Join(dir, "dev.key")
	if err := os.WriteFile(keyFile, []byte(hex.EncodeToString(mailKey)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAIL_KEY_FILE", keyFile)
	devDB := filepath.Join(dir, "dev.sqlite")
	devRelay, err := initRelay(root, "http://127.0.0.1:8772", devDB, envMap(map[string]string{}))
	if err != nil {
		t.Fatalf("plain dev mode broken: %v", err)
	}
	defer devRelay.close()
	if devRelay.sealed != nil || devRelay.store == nil {
		t.Fatal("plain dev mode did not open storage")
	}
}

func TestSealedLazyUnlockLifecycle(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "web")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("<html>app</html>"), 0600); err != nil {
		t.Fatal(err)
	}

	pass := "synthetic-owner-password-lifecycle-2026-test"
	hashFile, _ := writeVerifierFile(t, dir, pass)
	mailKey := bytes.Repeat([]byte{0x7c}, 32)

	const (
		openaiSecret = "sk-synthetic-openai-secret-999"
		jevSecret    = "ts-synthetic-typesafe-secret-888"
		gmailSecret  = "gsec-synthetic-client-secret-777"
		gmailClient  = "synth-client.apps.googleusercontent.com"
		gmailSender  = "owner@example.org"
		gmailRefresh = "1//synthetic-refresh-token-666"
	)

	// Pre-populate encrypted SQLite DB with a mailbox document and a stored Gmail refresh token.
	dbPath := filepath.Join(dir, "inbox.sqlite")
	preStore, err := openStorage(dbPath, mailKey)
	if err != nil {
		t.Fatal(err)
	}
	doc := []byte(`{"subject":"sealed-hello"}`)
	rev := fmt.Sprintf(`"%x"`, sha256.Sum256(doc))
	if _, err := preStore.db.Exec("INSERT INTO documents(name,rev,content,saved) VALUES(?,?,?,1)", "mailbox", rev, preStore.seal("doc/mailbox/"+rev, doc)); err != nil {
		t.Fatal(err)
	}
	if err := preStore.putGmailRefreshToken(t.Context(), gmailConsentConfig{
		clientID:     gmailClient,
		clientSecret: gmailSecret,
		sender:       gmailSender,
		redirectURI:  "https://mail.example.org/gmail/callback",
	}, gmailRefresh); err != nil {
		t.Fatal(err)
	}
	if err := preStore.db.Close(); err != nil {
		t.Fatal(err)
	}

	vaultBytes, err := sealVault(pass, mailKey, map[string]string{
		"OPENAI_API_KEY":      openaiSecret,
		"TYPESAFE_API_KEY":    jevSecret,
		"GMAIL_CLIENT_SECRET": gmailSecret,
	})
	if err != nil {
		t.Fatal(err)
	}
	vaultFile := filepath.Join(dir, "vault.json")
	if err := os.WriteFile(vaultFile, vaultBytes, 0600); err != nil {
		t.Fatal(err)
	}

	s, err := initRelay(root, "https://mail.example.org", dbPath, envMap(map[string]string{
		"RELAY_PASSWORD_HASH_FILE": hashFile,
		"MAIL_VAULT_FILE":          vaultFile,
		"GMAIL_CLIENT_ID":          gmailClient,
		"GMAIL_SENDER":             gmailSender,
		"MAIL_RECEIVE_ONLY":        "1",
	}))
	if err != nil {
		t.Fatalf("initRelay sealed failed: %v", err)
	}
	defer s.close()

	out, errOut, _ := attachTestLogger(s)
	s.log().startup(s.llm.address != "", s.jev.address != "", s.receiveOnly)
	if !strings.Contains(out.String(), "llm=false") || !strings.Contains(out.String(), "jev=false") || !strings.Contains(out.String(), "receive_only=true") {
		t.Fatalf("unexpected startup log: %s", out.String())
	}
	assertNoSensitiveData(t, out.String()+errOut.String(), pass, hex.EncodeToString(mailKey), openaiSecret, jevSecret, gmailSecret, gmailRefresh)

	// Before first correct login: nothing opened or populated.
	if s.store != nil || s.llm.address != "" || s.jev.address != "" || s.gmailSendConfigured() {
		t.Fatal("sealed relay initialized state before owner login")
	}
	for _, k := range []string{"OPENAI_API_KEY", "TYPESAFE_API_KEY", "GMAIL_CLIENT_SECRET", "LLM_API_KEY"} {
		if s.configEnv(k) != "" {
			t.Fatalf("configEnv(%s) leaked before unlock", k)
		}
	}

	// Unauthenticated routes behave safely before unlock.
	ownerRequest(t, s, "/health", nil, "", "", "", 204)
	ownerRequest(t, s, "/", nil, "", "", "", 401)
	ownerRequest(t, s, "/store/mailbox", nil, "", s.origin, "", 403)
	ownerRequest(t, s, "/gmail/callback", nil, "", "", "", 503)

	// Wrong password fails with 401 and does not unlock.
	ownerRequest(t, s, "/session/login", nil, `{"password":"wrong-password-1234567890"}`, s.origin, "", 401)
	if s.store != nil || s.sealedReady() {
		t.Fatal("wrong password unlocked relay")
	}

	// Correct password unlocks once and issues a hardened session cookie.
	loginBody := fmt.Sprintf(`{"password":%q}`, pass)
	resp := ownerRequest(t, s, "/session/login", nil, loginBody, s.origin, "", 204)
	cookies := resp.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "__Host-inbox_session" || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("unexpected cookie: %+v", cookies)
	}
	cookie := cookies[0]

	if s.store == nil || !s.sealedReady() {
		t.Fatal("relay did not unlock on verified login")
	}
	if s.llm.address != openAIResponsesURL || s.llm.key != openaiSecret || !s.responsesAPI || s.llmModel != defaultMailModel {
		t.Fatalf("unexpected llm config: %+v model=%q responses=%v", s.llm, s.llmModel, s.responsesAPI)
	}
	if s.jev.address != "https://api.typesafe.ai/v1/systemone" || s.jev.key != jevSecret {
		t.Fatalf("unexpected jev config: %+v", s.jev)
	}
	if !s.gmailSendConfigured() || s.activeSender().clientSecret != gmailSecret || s.activeSender().refreshToken != gmailRefresh {
		t.Fatal("gmail sender not restored from vault + encrypted DB")
	}
	if s.configEnv("GMAIL_CLIENT_SECRET") != gmailSecret {
		t.Fatal("configEnv did not retain GMAIL_CLIENT_SECRET")
	}
	// Process environment must NOT be mutated via os.Setenv.
	for _, k := range []string{"OPENAI_API_KEY", "TYPESAFE_API_KEY", "GMAIL_CLIENT_SECRET", "LLM_API_KEY"} {
		if os.Getenv(k) != "" {
			t.Fatalf("os.Getenv(%s) was mutated", k)
		}
	}

	// Authenticated storage request returns decrypted document and Gmail API header.
	mb := ownerRequest(t, s, "/store/mailbox", cookie, "", s.origin, "", 200)
	if mb.Body.String() != string(doc) || mb.Header().Get("X-Mail-Storage") != "aes-gcm-v1" || mb.Header().Get("X-Mail-Gmail-API") != "1" {
		t.Fatalf("unexpected mailbox response: code=%d body=%q gmail=%q", mb.Code, mb.Body.String(), mb.Header().Get("X-Mail-Gmail-API"))
	}

	// Lock session: cookie is revoked, but storage and credentials stay retained in process.
	firstStore := s.store
	ownerRequest(t, s, "/session/lock", cookie, "", s.origin, "", 204)
	ownerRequest(t, s, "/session/status", cookie, "", s.origin, "", 401)
	ownerRequest(t, s, "/store/mailbox", cookie, "", s.origin, "", 403)
	if s.store != firstStore || !s.gmailSendConfigured() || s.configEnv("GMAIL_CLIENT_SECRET") != gmailSecret {
		t.Fatal("unlocked state was dropped on session lock")
	}

	// Re-login after lock reuses unlocked store and issues a fresh session.
	cookie2 := ownerRequest(t, s, "/session/login", nil, loginBody, s.origin, "", 204).Result().Cookies()[0]
	if cookie2.Value == cookie.Value || s.store != firstStore {
		t.Fatal("re-login did not preserve store or rotate session")
	}
	ownerRequest(t, s, "/store/mailbox", cookie2, "", s.origin, "", 200)

	// Clean shutdown clears in-memory secrets and is idempotent.
	s.close()
	s.close()
	if s.configEnv("OPENAI_API_KEY") != "" || s.configEnv("GMAIL_CLIENT_SECRET") != "" {
		t.Fatal("secrets survived close")
	}
	assertNoSensitiveData(t, out.String()+errOut.String(), pass, hex.EncodeToString(mailKey), openaiSecret, jevSecret, gmailSecret, gmailRefresh)
}

func TestSealedCustomLLMEndpointAndFreshDB(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "web")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}

	var gotAuth string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer llmSrv.Close()

	pass := "synthetic-owner-password-custom-llm-2026"
	hashFile, _ := writeVerifierFile(t, dir, pass)
	mailKey := bytes.Repeat([]byte{0x42}, 32)
	vaultBytes, err := sealVault(pass, mailKey, map[string]string{
		"LLM_API_KEY": "llm-custom-synthetic-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	vaultFile := filepath.Join(dir, "vault.json")
	if err := os.WriteFile(vaultFile, vaultBytes, 0600); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, "fresh", "inbox.sqlite")
	s, err := initRelay(root, "https://mail.example.org", dbPath, envMap(map[string]string{
		"RELAY_PASSWORD_HASH_FILE": hashFile,
		"MAIL_VAULT_FILE":          vaultFile,
		"LLM_ENDPOINT":             llmSrv.URL,
		"LLM_MODEL":                "synthetic-local-model",
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()

	// Fresh DB must not exist until unlock.
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatal("fresh DB created before unlock")
	}

	cookie := ownerRequest(t, s, "/session/login", nil, fmt.Sprintf(`{"password":%q}`, pass), s.origin, "", 204).Result().Cookies()[0]
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("DB not created after unlock: %v", err)
	}

	req := httptest.NewRequest("POST", s.origin+"/tunnel/llm", strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 200 || gotAuth != "Bearer llm-custom-synthetic-token" {
		t.Fatalf("custom LLM call failed: code=%d auth=%q", rec.Code, gotAuth)
	}
}

func TestSealedShutdownBeforeUnlock(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "web")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	pass := "synthetic-owner-password-shutdown-2026"
	hashFile, _ := writeVerifierFile(t, dir, pass)
	vaultBytes, err := sealVault(pass, bytes.Repeat([]byte{0x11}, 32), nil)
	if err != nil {
		t.Fatal(err)
	}
	vaultFile := filepath.Join(dir, "vault.json")
	if err := os.WriteFile(vaultFile, vaultBytes, 0600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "never", "inbox.sqlite")
	s, err := initRelay(root, "https://mail.example.org", dbPath, envMap(map[string]string{
		"RELAY_PASSWORD_HASH_FILE": hashFile,
		"MAIL_VAULT_FILE":          vaultFile,
	}))
	if err != nil {
		t.Fatal(err)
	}
	s.close()
	s.close()
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatal("DB created on shutdown without unlock")
	}
}

func TestSealedMismatchedVaultRefused(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "web")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}

	ownerPass := "synthetic-owner-password-verifier-2026"
	otherPass := "synthetic-different-vault-password-2026"
	hashFile, _ := writeVerifierFile(t, dir, ownerPass)

	// Case 1: Vault encrypted with a different password than the owner verifier.
	vaultBytes, err := sealVault(otherPass, bytes.Repeat([]byte{0x22}, 32), map[string]string{"OPENAI_API_KEY": "sk-other"})
	if err != nil {
		t.Fatal(err)
	}
	vaultFile := filepath.Join(dir, "mismatch.json")
	if err := os.WriteFile(vaultFile, vaultBytes, 0600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "never-created", "inbox.sqlite")
	s, err := initRelay(root, "https://mail.example.org", dbPath, envMap(map[string]string{
		"RELAY_PASSWORD_HASH_FILE": hashFile,
		"MAIL_VAULT_FILE":          vaultFile,
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()

	res := ownerRequest(t, s, "/session/login", nil, fmt.Sprintf(`{"password":%q}`, ownerPass), s.origin, "", 503)
	if len(res.Result().Cookies()) != 0 {
		t.Fatal("mismatched vault issued a session cookie")
	}
	// Form login also fails with 503 sign-in page and no cookie.
	formReq := httptest.NewRequest("POST", s.origin+"/session/login", strings.NewReader("password="+ownerPass))
	formReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	formReq.Header.Set("Origin", s.origin)
	formRec := httptest.NewRecorder()
	s.ServeHTTP(formRec, formReq)
	if formRec.Code != 503 || len(formRec.Result().Cookies()) != 0 || !strings.Contains(formRec.Body.String(), "Could not unlock mailbox storage.") {
		t.Fatalf("unexpected form mismatch response: code=%d cookies=%d", formRec.Code, len(formRec.Result().Cookies()))
	}
	if s.store != nil || s.sealedReady() || s.llm.address != "" || s.configEnv("OPENAI_API_KEY") != "" {
		t.Fatal("mismatched vault left partial state")
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatal("mismatched vault created an empty database")
	}

	// Case 2: Vault decrypts with owner password, but existing DB was encrypted with another mailKey.
	existingDB := filepath.Join(dir, "existing.sqlite")
	st, err := openStorage(existingDB, bytes.Repeat([]byte{0xaa}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.db.Close(); err != nil {
		t.Fatal(err)
	}
	wrongKeyVault, err := sealVault(ownerPass, bytes.Repeat([]byte{0xbb}, 32), map[string]string{"OPENAI_API_KEY": "sk-rollback"})
	if err != nil {
		t.Fatal(err)
	}
	wrongKeyFile := filepath.Join(dir, "wrongkey.json")
	if err := os.WriteFile(wrongKeyFile, wrongKeyVault, 0600); err != nil {
		t.Fatal(err)
	}
	s2, err := initRelay(root, "https://mail.example.org", existingDB, envMap(map[string]string{
		"RELAY_PASSWORD_HASH_FILE": hashFile,
		"MAIL_VAULT_FILE":          wrongKeyFile,
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.close()

	res2 := ownerRequest(t, s2, "/session/login", nil, fmt.Sprintf(`{"password":%q}`, ownerPass), s2.origin, "", 503)
	if len(res2.Result().Cookies()) != 0 || s2.store != nil || s2.sealedReady() || s2.llm.address != "" || s2.configEnv("OPENAI_API_KEY") != "" {
		t.Fatal("mismatched database key issued session or leaked credentials")
	}
}

func TestSealedConcurrentUnlockNoRace(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "web")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	pass := "synthetic-owner-password-race-check-2026"
	hashFile, _ := writeVerifierFile(t, dir, pass)
	vaultBytes, err := sealVault(pass, bytes.Repeat([]byte{0x66}, 32), map[string]string{
		"OPENAI_API_KEY":      "sk-race-openai",
		"TYPESAFE_API_KEY":    "ts-race-jev",
		"GMAIL_CLIENT_SECRET": "gsec-race-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	vaultFile := filepath.Join(dir, "vault.json")
	if err := os.WriteFile(vaultFile, vaultBytes, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := initRelay(root, "https://mail.example.org", filepath.Join(dir, "race.sqlite"), envMap(map[string]string{
		"RELAY_PASSWORD_HASH_FILE": hashFile,
		"MAIL_VAULT_FILE":          vaultFile,
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()

	loginBody := fmt.Sprintf(`{"password":%q}`, pass)
	var wg sync.WaitGroup
	var successCount int
	var mu sync.Mutex
	var gotCookie *http.Cookie

	// Concurrent logins, callbacks, store probes, and configEnv reads during unlock.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest("POST", s.origin+"/session/login", strings.NewReader(loginBody))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", s.origin)
			req.Header.Set("X-Personal-Mail", "1")
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code == 204 {
				mu.Lock()
				successCount++
				if gotCookie == nil && len(rec.Result().Cookies()) > 0 {
					gotCookie = rec.Result().Cookies()[0]
				}
				mu.Unlock()
			} else if rec.Code != 429 {
				t.Errorf("unexpected login status during contention: %d", rec.Code)
			}
		}()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest("GET", s.origin+"/gmail/callback", nil)
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			_ = s.configEnv("OPENAI_API_KEY")
			_ = s.configEnv("GMAIL_CLIENT_SECRET")
		}()
	}
	wg.Wait()

	if successCount < 1 || gotCookie == nil || !s.sealedReady() || s.store == nil {
		t.Fatalf("concurrent unlock failed: successes=%d ready=%v", successCount, s.sealedReady())
	}
	ownerRequest(t, s, "/store/mailbox", gotCookie, "", s.origin, "", 204)

	// Direct concurrent unlockSealed calls on a fresh sealed relay open storage once.
	s2, err := initRelay(root, "https://mail.example.org", filepath.Join(dir, "direct.sqlite"), envMap(map[string]string{
		"RELAY_PASSWORD_HASH_FILE": hashFile,
		"MAIL_VAULT_FILE":          vaultFile,
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.close()
	var wg2 sync.WaitGroup
	for range 4 {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			if err := s2.unlockSealed(pass); err != nil {
				t.Errorf("direct concurrent unlock failed: %v", err)
			}
		}()
	}
	wg2.Wait()
	if !s2.sealedReady() || s2.store == nil {
		t.Fatal("direct concurrent unlock left relay locked")
	}
}
