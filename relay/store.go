// SPDX-License-Identifier: MIT
package main

import (
	"compress/gzip"
	"context"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	_ "modernc.org/sqlite"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"unicode/utf8"
)

// The browser's native mailbox format includes the outbox, labels, contacts,
// calendar and attachments. Keep the whole revision atomic and opaque to Go.
type storage struct {
	inbox    lastScan
	db       *sql.DB
	box      cipher.AEAD
	pageMu   sync.Mutex
	lastView *pageView
	readView *pageView
}

func openStorage(path string, master []byte) (*storage, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = file.Close(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;
    CREATE TABLE IF NOT EXISTS documents(name TEXT PRIMARY KEY, rev TEXT NOT NULL, content BLOB NOT NULL, saved INTEGER NOT NULL);`)
	if err != nil {
		db.Close()
		return nil, err
	}
	s, err := protect(db, master)
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// The client owns the exclusion list. Reject stale clients before any provider
// call, using only the revision of the encrypted preferences document.
func (s *storage) preferencesCurrent(ctx context.Context, tag string) bool {
	var current string
	err := s.db.QueryRowContext(ctx, "SELECT rev FROM documents WHERE name='preferences'").Scan(&current)
	if err == sql.ErrNoRows {
		return tag == "" || tag == `"empty"`
	}
	return err == nil && tag != "" && tag == current
}

func (s *storage) readDoc(ctx context.Context, tx *sql.Tx, key string) (string, []byte, error) {
	var rev string
	var body []byte
	err := tx.QueryRowContext(ctx, "SELECT rev,content FROM documents WHERE name=?", key).Scan(&rev, &body)
	if err == sql.ErrNoRows {
		return `"empty"`, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	plain, err := s.unseal("doc/"+key+"/"+rev, body)
	return rev, plain, err
}

// PATCH retains the specified number of bytes from each end of the base.
// A stale client cannot overwrite another device, even after a relay restart.
func (s *storage) serve(w http.ResponseWriter, r *http.Request, key string) {
	bad := func(code int) { http.Error(w, http.StatusText(code), code) }
	maxBytes := int64(64 << 20)
	switch key {
	case "mailbox":
	case "preferences":
		maxBytes = 2 << 20
	default:
		bad(404)
		return
	}
	page := -1
	if values := r.Header.Values("X-Inbox-Page"); len(values) != 0 {
		n, err := strconv.ParseUint(values[0], 10, 31)
		if err != nil || len(values) != 1 || key != "mailbox" {
			bad(400)
			return
		}
		page = int(n)
		w.Header().Set("X-Inbox-Page", strconv.Itoa(page))
	}
	var change []byte
	var pre, post int
	var err error
	if r.Method == "PATCH" {
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			bad(415)
			return
		}
		if r.Header.Get("If-Match") == "" {
			bad(428)
			return
		}
		pre, err = strconv.Atoi(r.Header.Get("X-Prefix"))
		if err != nil || pre < 0 {
			bad(400)
			return
		}
		post, err = strconv.Atoi(r.Header.Get("X-Suffix"))
		if err != nil || post < 0 {
			bad(400)
			return
		}
		if page >= 0 && (pre != 0 || post != 0) {
			bad(400)
			return
		}
		var reader io.Reader = http.MaxBytesReader(w, r.Body, maxBytes)
		if packed := r.Header.Get("X-Mail-Packed"); packed != "" {
			if packed != "gzip" || key != "mailbox" {
				bad(415)
				return
			}
			zipped, e := gzip.NewReader(reader)
			if e != nil {
				bad(400)
				return
			}
			defer zipped.Close()
			reader = io.LimitReader(zipped, maxBytes+1)
		}
		change, err = io.ReadAll(reader)
		if err != nil {
			bad(413)
			return
		}
	} else if r.Method != "GET" {
		bad(405)
		return
	}
	if key == "mailbox" {
		s.pageMu.Lock()
		defer s.pageMu.Unlock()
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		bad(503)
		return
	}
	defer tx.Rollback()
	rev, base, err := s.readDoc(ctx, tx, key)
	if err != nil {
		bad(503)
		return
	}
	var view *pageView
	if page >= 0 {
		var idx *index
		if r.Method == "GET" {
			// The document is immutable here. Release SQLite before looking
			// up the last complete scan (the connection pool may have size 1).
			_ = tx.Rollback()
			if account := mailboxAccount(base); account != "" {
				idx, _ = s.completeIndex(ctx, account)
			}
		}
		view, err = projectIndex(base, rev, page, idx)
		if err != nil {
			bad(422)
			return
		}
		w.Header().Set("X-Inbox-Total", strconv.Itoa(view.total))
		if r.Method == "GET" {
			// Remember IDs only. An intervening Gmail refresh must never
			// grant the browser write access to a row it did not receive.
			s.readView = &pageView{page: page, rev: rev, tag: view.tag, visible: view.visible}
		} else {
			for _, baseView := range []*pageView{s.lastView, s.readView} {
				if baseView != nil && baseView.page == page && baseView.rev == rev && r.Header.Get("If-Match") == baseView.tag {
					view.tag, view.visible = baseView.tag, baseView.visible
					break
				}
			}
		}
		rev = view.tag
		base = view.body
	}
	w.Header().Set("ETag", rev)
	if r.Method == "GET" {
		_ = tx.Rollback()
		if r.Header.Get("If-None-Match") == rev {
			w.WriteHeader(304)
			return
		}
		if base == nil {
			w.WriteHeader(204)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(base)
		return
	}
	if r.Header.Get("If-Match") != rev {
		bad(412)
		return
	}
	if pre > len(base) || post > len(base)-pre || int64(len(change))+int64(pre)+int64(post) > maxBytes {
		bad(400)
		return
	}
	next := make([]byte, 0, pre+len(change)+post)
	next = append(next, base[:pre]...)
	next = append(next, change...)
	next = append(next, base[len(base)-post:]...)
	if !utf8.Valid(next) || !json.Valid(next) || len(next) == 0 || next[0] != '{' {
		bad(422)
		return
	}
	var saved *pageView
	if page >= 0 {
		filing, e := s.filingForEdit(ctx, tx, view)
		if e != nil {
			bad(503)
			return
		}
		saved, next, err = view.merge(next)
		if err != nil {
			bad(412)
			return
		}
		if err := s.settleFiling(ctx, tx, filing, next); err != nil {
			bad(503)
			return
		}
		if int64(len(next)) > maxBytes {
			bad(413)
			return
		}
	}
	newRev := fmt.Sprintf(`"%x"`, sha256.Sum256(next))
	_, err = tx.ExecContext(ctx, `INSERT INTO documents(name,rev,content,saved) VALUES(?,?,?,unixepoch())
       ON CONFLICT(name) DO UPDATE SET rev=excluded.rev,content=excluded.content,saved=excluded.saved`, key, newRev, s.seal("doc/"+key+"/"+newRev, next))
	if err != nil || tx.Commit() != nil {
		bad(503)
		return
	}
	if key == "mailbox" {
		s.lastView = saved
		if saved != nil {
			w.Header().Set("X-Inbox-Total", strconv.Itoa(saved.total))
			newRev = saved.tag
			if len(saved.rescan) > 0 && r.Header.Get("X-Mail-Rescan") == "1" {
				w.Header().Set("ETag", newRev)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(saved.rescan)
				saved.rescan = nil
				return
			}
			saved.rescan = nil
		}
	}
	w.Header().Set("ETag", newRev)
	w.WriteHeader(204)
}
