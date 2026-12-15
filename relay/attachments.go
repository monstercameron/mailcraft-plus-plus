// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"net/textproto"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
)

// Logical quota on decoded file bytes. The encrypted original messages, AEAD
// overhead, file metadata, and SQLite's working files are accounted separately.
const attachmentLimit int64 = 1_000_000_000
const attachmentChunk = 128 << 10
const attachmentSchema = `
CREATE TABLE IF NOT EXISTS attachment_files(
    id TEXT PRIMARY KEY,source TEXT NOT NULL,part INTEGER NOT NULL,
    size INTEGER NOT NULL CHECK(size>=0),name BLOB NOT NULL,UNIQUE(source,part)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS attachment_chunks(
    id TEXT NOT NULL,seq INTEGER NOT NULL,content BLOB NOT NULL,PRIMARY KEY(id,seq)
) WITHOUT ROWID;`

type attachmentStatus struct{ Used, Limit int64 }
type attachmentFile struct {
	Name string
	Size int64
	URL  string
}
type attachmentList struct {
	attachmentStatus
	Files []attachmentFile
}

var errFull = errors.New("attachment quota exhausted")
var errPart = errors.New("invalid or unsupported attachment")

const usageSQL = "SELECT COALESCE(SUM(size),0) FROM attachment_files"

func (s *storage) attachmentUsage(ctx context.Context) (int64, error) {
	var used int64
	err := s.db.QueryRowContext(ctx, usageSQL).Scan(&used)
	return used, err
}

func attKey(id string) string              { return fmt.Sprintf("%x", sha256.Sum256([]byte(id))) }
func attAAD(id string, n int64) string     { return "attachment/" + id + "/" + strconv.FormatInt(n, 10) }
func nameAAD(id string, size int64) string { return attAAD(id, size) + "/name" }

func (s *relay) listAttachments(out http.ResponseWriter, r *http.Request, w *worker, email string, v uint32, uid imap.UID, id string) {
	ctx := r.Context()
	// An indexed file remains usable when the Gmail worker is offline.
	var exists bool
	if err := s.store.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM attachment_files WHERE source=?)", attKey(id)).Scan(&exists); err != nil {
		out.WriteHeader(503)
		return
	}
	var data []byte
	if !exists {
		var status int
		data, status = s.messageSource(ctx, w, email, v, uid, id, bodyLimit)
		if status != 200 {
			out.WriteHeader(status)
			return
		}
	}
	files, err := s.store.indexAttachments(ctx, id, data, attachmentLimit)
	switch {
	case errors.Is(err, errFull):
		out.WriteHeader(507)
	case errors.Is(err, errPart):
		out.WriteHeader(422)
	case err != nil:
		out.WriteHeader(503)
	default:
		// The Inbox scan may have advanced during a foreground IMAP fetch.
		if status := s.store.currentMessage(ctx, accountID(email), v, uid); status != 200 {
			out.WriteHeader(status)
			return
		}
		json.NewEncoder(out).Encode(files)
	}
}

// One transaction reserves capacity, indexes all parts, and publishes them
// together. Concurrent requests for the same message recheck the cache here.
func (s *storage) indexAttachments(ctx context.Context, id string, raw []byte, limit int64) (attachmentList, error) {
	result := attachmentList{attachmentStatus: attachmentStatus{Limit: limit}, Files: []attachmentFile{}}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, usageSQL).Scan(&result.Used); err != nil {
		return result, err
	}
	source := attKey(id)
	rows, err := tx.QueryContext(ctx, "SELECT id,part,size,name FROM attachment_files WHERE source=? ORDER BY part", source)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var file string
		var part int
		var size int64
		var sealed []byte
		if err = rows.Scan(&file, &part, &size, &sealed); err != nil {
			return result, err
		}
		if file != attKey(fmt.Sprintf("%s/%d", source, part)) {
			return result, errSealed
		}
		name, e := s.unseal(nameAAD(file, size), sealed)
		if e != nil {
			return result, e
		}
		result.Files = append(result.Files, attachmentFile{string(name), size, "/download/" + file})
	}
	if err = rows.Err(); err != nil {
		return result, err
	}
	if len(result.Files) > 0 {
		return result, nil
	}
	if len(raw) > bodyLimit {
		return result, errPart
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return result, errPart
	}
	buf := make([]byte, attachmentChunk)
	count := 0
	err = walkParts(textproto.MIMEHeader(msg.Header), msg.Body, 0, &count, func(name string, reader io.Reader) error {
		part := len(result.Files)
		file := attKey(fmt.Sprintf("%s/%d", source, part))
		var size int64
		for seq := int64(0); ; seq++ {
			// Keep a malformed Base64 tail distinct from a valid short chunk.
			n := 0
			var e error
			for n < len(buf) && e == nil {
				var got int
				got, e = reader.Read(buf[n:])
				if (e != nil && e != io.EOF) || (got == 0 && e == nil) {
					return errPart
				}
				n += got
			}
			if n > 0 {
				if int64(n) > limit-result.Used {
					return errFull
				}
				sealed := s.seal(attAAD(file, seq), buf[:n])
				if _, err := tx.ExecContext(ctx, "INSERT INTO attachment_chunks VALUES(?,?,?)", file, seq, sealed); err != nil {
					return err
				}
				result.Used += int64(n)
				size += int64(n)
			}
			if e != nil {
				break
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO attachment_files VALUES(?,?,?,?,?)", file, source, part, size, s.seal(nameAAD(file, size), []byte(name))); err != nil {
			return err
		}
		result.Files = append(result.Files, attachmentFile{name, size, "/download/" + file})
		return nil
	})
	if err != nil {
		return result, err
	}
	return result, tx.Commit()
}

func cleanAttachmentName(name string) string {
	if decoded, err := new(mime.WordDecoder).DecodeHeader(name); err == nil {
		name = decoded
	}
	name = strings.ReplaceAll(name, "\\", "/")
	name = name[strings.LastIndex(name, "/")+1:]
	var b strings.Builder
	for _, r := range name {
		if b.Len()+utf8.RuneLen(r) > 200 {
			break
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || strings.ContainsRune("<>:\"|?*", r) {
			continue
		}
		b.WriteRune(r)
	}
	name = strings.Trim(b.String(), " .")
	if name == "" {
		return "attachment.bin"
	}
	return name
}

func walkParts(h textproto.MIMEHeader, body io.Reader, depth int, count *int, save func(string, io.Reader) error) error {
	(*count)++
	if depth > 12 || *count > 512 {
		return errPart
	}
	ct, params, _ := mime.ParseMediaType(h.Get("Content-Type"))
	disposition, attributes, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
	name := attributes["filename"]
	if name == "" {
		name = params["name"]
	}
	if strings.HasPrefix(ct, "multipart/") && disposition != "attachment" {
		if params["boundary"] == "" || len(params["boundary"]) > 200 {
			return errPart
		}
		parts := multipart.NewReader(body, params["boundary"])
		for {
			child, err := parts.NextRawPart()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return errPart
			}
			if err = walkParts(child.Header, child, depth+1, count, save); err != nil {
				return err
			}
		}
	}
	if disposition != "attachment" && (name == "" || (disposition == "inline" && h.Get("Content-ID") != "")) {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(h.Get("Content-Transfer-Encoding"))) {
	case "base64":
		body = base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		body = quotedprintable.NewReader(body)
	case "", "binary", "7bit", "8bit":
	default:
		return errPart
	}
	return save(cleanAttachmentName(name), body)
}

// Authenticate one bounded chunk at a time. A slow client never holds the
// database connection while waiting for the network.
func (s *storage) downloadAttachment(w http.ResponseWriter, r *http.Request, id string) {
	if len(id) != 64 {
		w.WriteHeader(404)
		return
	}
	if _, err := hex.DecodeString(id); err != nil {
		w.WriteHeader(404)
		return
	}
	ctx := r.Context()
	var size int64
	var sealed []byte
	var source string
	var part int
	err := s.db.QueryRowContext(ctx, "SELECT source,part,size,name FROM attachment_files WHERE id=?", id).Scan(&source, &part, &size, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		w.WriteHeader(404)
		return
	}
	if err != nil || size < 0 || size > bodyLimit || id != attKey(fmt.Sprintf("%s/%d", source, part)) {
		w.WriteHeader(503)
		return
	}
	current, err := s.sourceCurrent(ctx, source)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if !current {
		w.WriteHeader(404)
		return
	}
	name, err := s.unseal(nameAAD(id, size), sealed)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": cleanAttachmentName(string(name))}))
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("X-Mail-Storage", "aes-gcm-v1")
	for seq, left := int64(0), size; left > 0; seq++ {
		var chunk []byte
		err = s.db.QueryRowContext(ctx, "SELECT content FROM attachment_chunks WHERE id=? AND seq=?", id, seq).Scan(&chunk)
		cleartext, e := s.unseal(attAAD(id, seq), chunk)
		if err != nil || e != nil || int64(len(cleartext)) != min(left, int64(attachmentChunk)) {
			if seq == 0 {
				h.Del("Content-Length")
				h.Del("Content-Disposition")
				w.WriteHeader(503)
			}
			// Content-Length prevents a partial download from appearing complete.
			return
		}
		if _, err = w.Write(cleartext); err != nil {
			return
		}
		left -= int64(len(cleartext))
	}
}
