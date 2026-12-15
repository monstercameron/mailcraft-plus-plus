// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

func loadKey(path string) ([]byte, error) {
	file := os.Getenv("MAIL_KEY_FILE")
	if file == "" {
		return platformKey(path)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	key, err := hex.DecodeString(string(bytes.TrimSpace(raw)))
	if err != nil || len(key) != 32 {
		return nil, errors.New("invalid MAIL_KEY_FILE")
	}
	return key, nil
}

var errSealed = errors.New("cannot authenticate storage, check the database and its encryption key")

func (s *storage) seal(aad string, b []byte) []byte {
	return s.box.Seal([]byte("PME1"), nil, b, []byte(aad))
}
func (s *storage) unseal(aad string, b []byte) ([]byte, error) {
	if !bytes.HasPrefix(b, []byte("PME1")) {
		return nil, errSealed
	}
	return s.box.Open(nil, nil, b[4:], []byte(aad))
}

// Authenticate the key before serving. A versioned database never falls back to JSON.
// Version 1 still needs compaction, including after an interrupted migration.
func protect(db *sql.DB, key []byte) (*storage, error) {
	if len(key) != 32 {
		return nil, errSealed
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	s := &storage{db: db, box: box}
	if _, err = db.Exec("PRAGMA secure_delete=ON; PRAGMA temp_store=MEMORY"); err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return nil, err
	}
	if version == 0 {
		if _, err = tx.Exec("CREATE TABLE vault(check_key BLOB NOT NULL); PRAGMA user_version=1"); err != nil {
			return nil, err
		}
		if _, err = tx.Exec("INSERT INTO vault VALUES(?)", s.seal("key-check", []byte("ok"))); err != nil {
			return nil, err
		}
		rows, e := tx.Query("SELECT name,rev,content FROM documents")
		if e != nil {
			return nil, e
		}
		defer rows.Close()
		type legacy struct {
			name, rev string
			body      []byte
		}
		var old []legacy
		for rows.Next() {
			var d legacy
			if err = rows.Scan(&d.name, &d.rev, &d.body); err != nil {
				return nil, err
			}
			if !json.Valid(d.body) || d.rev != fmt.Sprintf("\"%x\"", sha256.Sum256(d.body)) {
				return nil, errSealed
			}
			old = append(old, d)
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
		for _, d := range old {
			if _, err = tx.Exec("UPDATE documents SET content=? WHERE name=?", s.seal("doc/"+d.name+"/"+d.rev, d.body), d.name); err != nil {
				return nil, err
			}
		}
	} else if version != 1 && version != 2 {
		return nil, errSealed
	}
	var test []byte
	if err = tx.QueryRow("SELECT check_key FROM vault").Scan(&test); err != nil {
		return nil, err
	}
	if v, e := s.unseal("key-check", test); e != nil || string(v) != "ok" {
		return nil, errSealed
	}
	if _, err = tx.Exec("CREATE TABLE IF NOT EXISTS gmail(id TEXT PRIMARY KEY,content BLOB NOT NULL) WITHOUT ROWID"); err != nil {
		return nil, err
	}
	if _, err = tx.Exec("CREATE TABLE IF NOT EXISTS gmail_signin(id INTEGER PRIMARY KEY CHECK(id=1),content BLOB NOT NULL)"); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(attachmentSchema); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(summaryCacheSchema); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if version < 2 {
		if _, err = db.Exec("VACUUM"); err != nil {
			return nil, err
		}
		var busy, frames, done int
		if err = db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &done); err != nil {
			return nil, err
		}
		if busy != 0 {
			return nil, errors.New("close other database readers to complete encrypted migration")
		}
		if _, err = db.Exec("PRAGMA user_version=2"); err != nil {
			return nil, err
		}
	}
	return s, nil
}
