// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/pquerna/otp/totp"
)

func testFactorDB(t *testing.T, s *relay) {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	st, err := openStorage(filepath.Join(t.TempDir(), "test.db"), key)
	if err != nil {
		t.Fatal(err)
	}
	s.store = st
	t.Cleanup(func() { st.db.Close() })
}

type factorTest struct {
	*testing.T
	s        *relay
	cookie   *http.Cookie
	password string
}

func newFactorTest(t *testing.T) *factorTest {
	t.Helper()
	s, body := ownerFixture(t)
	if s.readyStore() == nil {
		testFactorDB(t, s)
	}
	c := ownerRequest(t, s, "/session/login", nil, body, s.origin, "", 204).Result().Cookies()[0]
	var data factorInput
	if err := json.Unmarshal([]byte(body), &data); err != nil {
		t.Fatal(err)
	}
	return &factorTest{t, s, c, data.Password}
}
func (f *factorTest) post(path string, c *http.Cookie, data any, want int) (*httptest.ResponseRecorder, map[string]any) {
	f.Helper()
	if path == "/session/login" {
		c := data.(factorInput)
		data = map[string]string{"password": c.Password, "code": c.Code}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		f.Fatal(err)
	}
	r := httptest.NewRequest("POST", f.s.origin+path, bytes.NewReader(raw))
	r.Header.Set("Origin", f.s.origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Personal-Mail", "1")
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, r)
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		f.Fatalf("%s got %d want %d", path, w.Code, want)
	}
	out := map[string]any{}
	if w.Header().Get("Content-Type") == "application/json" {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			f.Fatal(err)
		}
	}
	return w, out
}
func (f *factorTest) settings(path string, input any, want int) map[string]any {
	f.Helper()
	_, out := f.post("/auth/factors/"+path, f.cookie, input, want)
	return out
}
func TestFactorAuthenticator(t *testing.T) {
	f := newFactorTest(t)
	c := factorInput{Password: f.password}
	f.post("/auth/factors/start", nil, c, 401)
	f.settings("start", factorInput{}, 401)
	setup := f.settings("start", c, 200)
	seed := setup["secret"].(string)
	if !strings.HasPrefix(setup["qr"].(string), "iVBOR") {
		t.Fatal("missing QR")
	}
	if f.settings("status", factorInput{}, 200)["totp"] != false {
		t.Fatal("unconfirmed enrollment")
	}
	code, err := totp.GenerateCode(seed, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c.Code = code
	_, _ = f.post("/session/login", nil, c, 204)
	f.settings("confirm", factorInput{Code: "invalid"}, 401)
	codes := f.settings("confirm", factorInput{Code: code}, 200)["recovery"].([]any)
	if len(codes) != 8 {
		t.Fatal("wrong recovery code count")
	}
	f.settings("confirm", factorInput{Code: code}, 409)
	_, _ = f.post("/session/login", nil, c, 401)
	c.Code = ""
	f.post("/session/login", nil, c, 428)
	form := func(code string, want int) {
		body := url.Values{"password": {f.password}, "code": {code}}
		r := httptest.NewRequest("POST", f.s.origin+"/session/login", strings.NewReader(body.Encode()))
		r.Header.Set("Origin", f.s.origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("form got %d want %d", w.Code, want)
		}
		if want == 428 && !strings.Contains(w.Body.String(), `class="code-box" open`) {
			t.Fatal("code was not requested")
		}
	}
	form("", 428)
	form(codes[0].(string), 303)
	form(codes[0].(string), 401)
	c.Code = codes[1].(string)
	f.post("/session/login", nil, c, 204)
	f.post("/session/login", nil, c, 401)
	state := f.settings("status", factorInput{}, 200)
	if state["remaining"] != float64(6) || state["totp"] != true {
		t.Fatal("code consumption not persisted")
	}
	var raw []byte
	st := f.s.readyStore()
	if err = st.db.QueryRow("SELECT content FROM owner_factors").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, []byte("PME1")) || bytes.Contains(raw, []byte(seed)) || bytes.Contains(raw, []byte(codes[5].(string))) {
		t.Fatal("sensitive data persisted unencrypted")
	}
	c.Code = codes[2].(string)
	f.settings("disable", factorInput{Password: "invalid", Code: c.Code}, 401)
	f.settings("register", factorInput{Password: f.password, Name: "test"}, 401)
	fresh := f.settings("recover", c, 200)["recovery"].([]any)
	c.Code = codes[3].(string)
	f.post("/session/login", nil, c, 401)
	c.Code = fresh[0].(string)
	if f.settings("disable", c, 200)["totp"] != false {
		t.Fatal("did not disable authenticator")
	}
	f.post("/session/login", nil, factorInput{Password: f.password}, 204)
	if _, err = st.db.Exec("UPDATE owner_factors SET content=X'01'"); err != nil {
		t.Fatal(err)
	}
	f.post("/session/login", nil, c, 503)
}

func TestFactorEnrollmentScope(t *testing.T) {
	f := newFactorTest(t)
	c := factorInput{Password: f.password}
	login, _ := f.post("/session/login", nil, c, 204)
	other := login.Result().Cookies()[0]
	f.settings("start", c, 200)
	f.post("/auth/factors/confirm", other, c, 409)
	f.s.factors.setup.expires = time.Now().Add(-time.Second)
	f.settings("confirm", c, 409)
	f.s.origin = "https://other.example.org"
	req := httptest.NewRequest("POST", f.s.origin+"/auth/factors/start", bytes.NewReader([]byte("{}")))
	req.Header.Set("Origin", "https://example.org")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Personal-Mail", "1")
	req.AddCookie(f.cookie)
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatal("wrong origin accepted")
	}
}

func TestFactorPasskey(t *testing.T) {
	f := newFactorTest(t)
	c := factorInput{Name: "Synthetic", Password: f.password}
	f.settings("register", factorInput{Name: "missing password"}, 401)
	options := f.settings("register", c, 200)["publicKey"].(map[string]any)
	auth := options["authenticatorSelection"].(map[string]any)
	if auth["userVerification"] != "required" || auth["residentKey"] != "required" {
		t.Fatal("weak user verification")
	}
	handle := options["user"].(map[string]any)["id"].(string)
	id := make([]byte, 32)
	rand.Read(id)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	coord := func(i *big.Int) []byte { return i.FillBytes(make([]byte, 32)) }
	enc := base64.RawURLEncoding.EncodeToString
	cose, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: coord(key.X), -3: coord(key.Y)})
	if err != nil {
		t.Fatal(err)
	}
	rp := sha256.Sum256([]byte("mail.example.org"))
	data := append(rp[:], 0x45, 0, 0, 0, 0)
	data = append(data, make([]byte, 16)...)
	data = binary.BigEndian.AppendUint16(data, uint16(len(id)))
	data = append(data, id...)
	data = append(data, cose...)
	att, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": data})
	if err != nil {
		t.Fatal(err)
	}
	client := func(typ, origin string, challenge any) []byte {
		return []byte(fmt.Sprintf(`{"type":"webauthn.%s","origin":%q,"challenge":%q}`, typ, origin, challenge))
	}
	credential := func(response map[string]any) map[string]any {
		return map[string]any{"type": "public-key", "id": enc(id), "rawId": enc(id), "response": response}
	}
	registration := credential(map[string]any{"clientDataJSON": enc(client("create", f.s.origin, options["challenge"])), "attestationObject": enc(att)})
	f.settings("registered", registration, 200)
	f.settings("registered", registration, 409)
	sign := func(origin string, flags byte, want int) {
		t.Helper()
		begin, body := f.post("/auth/passkeys/begin", nil, struct{}{}, 200)
		flow := begin.Result().Cookies()[0]
		if !flow.Secure || !flow.HttpOnly || flow.SameSite != http.SameSiteStrictMode {
			t.Fatal("unsafe challenge cookie")
		}
		opts := body["publicKey"].(map[string]any)
		if opts["userVerification"] != "required" {
			t.Fatal("login does not require UV")
		}
		clientData := client("get", origin, opts["challenge"])
		hash := sha256.Sum256(clientData)
		authData := append(rp[:], flags, 0, 0, 0, 1)
		digest := sha256.Sum256(append(authData, hash[:]...))
		sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		assertion := credential(map[string]any{"userHandle": handle, "authenticatorData": enc(authData), "clientDataJSON": enc(clientData), "signature": enc(sig)})
		finish, _ := f.post("/auth/passkeys/finish", flow, assertion, want)
		f.post("/auth/passkeys/finish", flow, assertion, 401)
		if want == 204 {
			cookies := finish.Result().Cookies()
			ownerRequest(t, f.s, "/session/status", cookies[len(cookies)-1], "", f.s.origin, "", 200)
		}
	}
	sign("https://other.example.org", 5, 401)
	sign(f.s.origin, 1, 401)
	sign(f.s.origin, 5, 204)
	c.ID = enc(id)
	f.settings("remove", factorInput{ID: c.ID}, 401)
	f.settings("remove", c, 200)
	f.post("/auth/passkeys/begin", nil, struct{}{}, 409)
}

func TestFactorStoreReopenAndReplay(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "isolated.db")
	key := make([]byte, 32)
	rand.Read(key)
	open := func() *storage {
		db, err := openStorage(path, key)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	st := open()
	f, err := st.readFactors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := totp.Generate(totp.GenerateOpts{Issuer: "Personal Mail", AccountName: "example.org"})
	if err != nil {
		t.Fatal(err)
	}
	f.Secret = auth.Secret()
	codes := f.rotateCodes()
	if err = st.saveFactors(ctx, f); err != nil {
		t.Fatal(err)
	}
	if err = st.db.Close(); err != nil {
		t.Fatal(err)
	}
	st = open()
	defer st.db.Close()
	f, err = st.readFactors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := st.readFactors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1797200015, 0)
	code, err := totp.GenerateCode(f.Secret, now)
	if err != nil {
		t.Fatal(err)
	}
	if f.consume(code, now) != "totp" || f.consume(codes[0], now) != "recovery" {
		t.Fatal("valid code failed")
	}
	if err = st.saveFactors(ctx, f); err != nil {
		t.Fatal(err)
	}
	if err = st.saveFactors(ctx, stale); err == nil {
		t.Fatal("stale write accepted")
	}
	loaded, err := st.readFactors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.consume(code, now) != "" || loaded.consume(codes[0], now) != "" {
		t.Fatal("consumed code accepted again")
	}
	if _, err = st.db.Exec("DELETE FROM owner_factors"); err != nil {
		t.Fatal(err)
	}
	if _, err = st.readFactors(ctx); err == nil {
		t.Fatal("missing owner record became empty settings")
	}
}

func TestFactorScripts(t *testing.T) {
	f := newFactorTest(t)
	ownerRequest(t, f.s, "/auth/factors/settings.js", nil, "", f.s.origin, "", 401)
	w := ownerRequest(t, f.s, "/auth/factors/settings.js", f.cookie, "", f.s.origin, "", 200)
	if w.Body.String() != factorSettingsJS {
		t.Fatal("wrong settings script")
	}
	w = ownerRequest(t, f.s, "/auth/passkeys/login.js", nil, "", f.s.origin, "", 200)
	if w.Body.String() != factorLoginJS {
		t.Fatal("wrong login script")
	}
}
