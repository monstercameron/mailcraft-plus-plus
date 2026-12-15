// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"net/url"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/pquerna/otp/hotp"
	"github.com/pquerna/otp/totp"
)

// Kept outside the browser-accessible documents, encrypted with the vault key.
// The prior ciphertext is also a compare-and-swap guard on one-use codes.
type factorState struct {
	Handle      []byte
	Secret      string
	LastCounter int64
	Recovery    [][32]byte
	Passkeys    []ownerPasskey
	prior       []byte
}

type ownerPasskey struct {
	Name       string
	Credential webauthn.Credential
}

const factorAAD = "owner-factors/v1"

func (st *storage) readFactors(ctx context.Context) (*factorState, error) {
	if st == nil {
		return nil, errSealed
	}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var exists bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='owner_factors')").Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		if _, err = tx.ExecContext(ctx, "CREATE TABLE owner_factors (id INTEGER PRIMARY KEY CHECK (id=1), content BLOB NOT NULL)"); err != nil {
			return nil, err
		}
		fresh := factorState{Handle: make([]byte, 32)}
		rand.Read(fresh.Handle)
		b, err := json.Marshal(fresh)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO owner_factors VALUES(1,?)", st.seal(factorAAD, b)); err != nil {
			return nil, err
		}
	}
	var f factorState
	if err = tx.QueryRowContext(ctx, "SELECT content FROM owner_factors WHERE id=1").Scan(&f.prior); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	raw, err := st.unseal(factorAAD, f.prior)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	if json.Unmarshal(raw, &f) != nil || len(f.Handle) != 32 || (f.Secret == "" && (len(f.Recovery) > 0 || f.LastCounter != 0)) {
		return nil, errSealed
	}
	return &f, nil
}

func (st *storage) saveFactors(ctx context.Context, f *factorState) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	defer clear(raw)
	sealed := st.seal(factorAAD, raw)
	res, err := st.db.ExecContext(ctx, "UPDATE owner_factors SET content=? WHERE id=1 AND content=?", sealed, f.prior)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errSealed
	}
	f.prior = sealed
	return nil
}

func (f *factorState) rotateCodes() []string {
	f.Recovery = nil
	codes := make([]string, 8)
	for i := range codes {
		var raw [10]byte
		rand.Read(raw[:])
		code := base32.StdEncoding.EncodeToString(raw[:])
		codes[i] = code[:4] + "-" + code[4:8] + "-" + code[8:12] + "-" + code[12:]
		f.Recovery = append(f.Recovery, sha256.Sum256([]byte(code)))
	}
	return codes
}

// Google Authenticator's defaults: SHA-1, 6 digits, 30 seconds. Check one
// adjacent step for clock drift and never accept the same counter twice.
func (f *factorState) consume(code string, now time.Time) string {
	code = strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(code))
	if f.Secret == "" {
		return ""
	}
	switch len(code) {
	case 6:
		step := now.Unix() / 30
		for i := step + 1; i >= step-1; i-- {
			if i > f.LastCounter && hotp.Validate(code, uint64(i), f.Secret) {
				f.LastCounter = i
				return "totp"
			}
		}
	case 16:
		digest := sha256.Sum256([]byte(strings.ToUpper(code)))
		for i, hash := range f.Recovery {
			if subtle.ConstantTimeCompare(hash[:], digest[:]) == 1 {
				f.Recovery = append(f.Recovery[:i], f.Recovery[i+1:]...)
				return "recovery"
			}
		}
	}
	return ""
}

func (s *relay) passwordFactor(ctx context.Context, code string) (string, int) {
	st := s.readyStore()
	f, err := st.readFactors(ctx)
	if err != nil {
		return "", 503
	}
	if f.Secret == "" {
		return "password", 200
	}
	if code == "" {
		return "", 428
	}
	method := f.consume(code, time.Now())
	if method == "" {
		return "", 401
	}
	if st.saveFactors(ctx, f) != nil {
		return "", 503
	}
	return method, 200
}

func (s *relay) authenticatorSetup() (secret, qr string, err error) {
	u, err := url.Parse(s.origin)
	if err != nil {
		return "", "", err
	}
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "Personal Mail", AccountName: u.Hostname()})
	if err != nil {
		return "", "", err
	}
	img, err := key.Image(256, 256)
	if err != nil {
		return "", "", err
	}
	var b bytes.Buffer
	if err = png.Encode(&b, img); err != nil {
		return "", "", err
	}
	return key.Secret(), base64.StdEncoding.EncodeToString(b.Bytes()), nil
}
