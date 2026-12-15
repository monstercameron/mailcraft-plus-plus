// SPDX-License-Identifier: MIT
//go:build !windows

package main

import "errors"

func platformKey(string) ([]byte, error) {
	return nil, errors.New("set MAIL_KEY_FILE to a private file containing 32 random bytes encoded as hex")
}
