// SPDX-License-Identifier: MIT
package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestMountedOwnerReset(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "owner.hash")
	for _, invalid := range []string{"", "pbkdf2-sha256:1:abc:def", ownerScheme + "00:ff", rand.Text()} {
		if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadOwner(path, ""); err == nil {
			t.Fatal("invalid verifier opened the server")
		}
	}
	if _, err := loadOwner(path, rand.Text()); err == nil {
		t.Fatal("ambiguous owner configuration")
	}
	record := func(pass string) {
		t.Helper()
		v, err := environmentVerifier(pass)
		if err != nil {
			t.Fatal(err)
		}
		raw := ownerScheme + hex.EncodeToString(v.salt[:]) + ":" + hex.EncodeToString(v.key[:]) + "\n"
		if err = os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	start := func() *relay {
		v, err := loadOwner(path, "")
		if err != nil {
			t.Fatal(err)
		}
		s, err := protectedRelay(dir, "https://mail.example.org", v)
		if err != nil {
			t.Fatal(err)
		}
		testFactorDB(t, s)
		return s
	}
	jsonPass := func(s string) string { return fmt.Sprintf(`{"password":%q}`, s) }
	first, next := rand.Text(), rand.Text()
	record(first)
	s := start()
	cookie := ownerRequest(t, s, "/session/login", nil, jsonPass(first), s.origin, "", 204).Result().Cookies()[0]
	record(next)
	other := start()
	ownerRequest(t, other, "/session/status", cookie, "", other.origin, "", 401)
	ownerRequest(t, other, "/session/login", nil, jsonPass(first), other.origin, "", 401)
	ownerRequest(t, other, "/session/login", nil, jsonPass(next), other.origin, "", 204)
}
