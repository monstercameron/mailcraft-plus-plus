// SPDX-License-Identifier: MIT
package main

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/danieljoos/wincred"
	"path/filepath"
	"strings"
)

// One random key per database, held by the signed-in Windows user.
func platformKey(path string) ([]byte, error) {
	full, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("PersonalMail/SQLite/%x", sha256.Sum256([]byte(strings.ToLower(full))))
	c, err := wincred.GetGenericCredential(target)
	if errors.Is(err, wincred.ErrElementNotFound) {
		c = wincred.NewGenericCredential(target)
		c.Persist = wincred.PersistLocalMachine
		c.CredentialBlob = make([]byte, 32)
		rand.Read(c.CredentialBlob)
		if err = c.Write(); err != nil {
			return nil, err
		}
		c, err = wincred.GetGenericCredential(target)
	}
	if err != nil {
		return nil, err
	}
	return c.CredentialBlob, nil
}
