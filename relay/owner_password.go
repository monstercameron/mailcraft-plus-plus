// SPDX-License-Identifier: MIT
package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
)

const ownerRounds = 600000
const ownerScheme = "pbkdf2-sha256:600000:"

type passwordVerifier struct {
	salt [16]byte
	key  [32]byte
}

func (v *passwordVerifier) matches(pass string) bool {
	if len(pass) > 1024 {
		return false
	}
	derived, err := pbkdf2.Key(sha256.New, pass, v.salt[:], ownerRounds, len(v.key))
	if err != nil {
		return false
	}
	defer clear(derived)
	return subtle.ConstantTimeCompare(derived, v.key[:]) == 1
}

func environmentVerifier(pass string) (*passwordVerifier, error) {
	if pass == "" {
		return nil, nil
	}
	if len(pass) < 24 || len(pass) > 1024 || strings.TrimSpace(pass) != pass || strings.ContainsAny(pass, "\r\n") {
		return nil, errors.New("RELAY_PASSWORD must contain 24 to 1024 bytes without outer whitespace or line breaks")
	}
	v := new(passwordVerifier)
	rand.Read(v.salt[:])
	key, err := pbkdf2.Key(sha256.New, pass, v.salt[:], ownerRounds, len(v.key))
	if err != nil {
		return nil, err
	}
	copy(v.key[:], key)
	clear(key)
	return v, nil
}

// A mounted verifier is independent of the mailbox encryption key.
// Invalid files must never turn a password-protected preview into open access.
func loadOwner(path, pass string) (*passwordVerifier, error) {
	if path == "" {
		return environmentVerifier(pass)
	}
	if pass != "" {
		return nil, errors.New("configure either RELAY_PASSWORD_HASH_FILE or RELAY_PASSWORD")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 257))
	if err != nil {
		return nil, err
	}
	invalid := errors.New("invalid owner password verifier")
	rest, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), ownerScheme)
	if !ok || len(raw) > 256 {
		return nil, invalid
	}
	salt, digest, ok := strings.Cut(rest, ":")
	v := new(passwordVerifier)
	if !ok || len(salt) != len(v.salt)*2 || len(digest) != len(v.key)*2 {
		return nil, invalid
	}
	if _, err = hex.Decode(v.salt[:], []byte(salt)); err != nil {
		return nil, invalid
	}
	if _, err = hex.Decode(v.key[:], []byte(digest)); err != nil {
		return nil, invalid
	}
	return v, nil
}
