// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fileMail(data []byte) []byte {
	return []byte("Subject: Files\r\nContent-Type: multipart/mixed; boundary=outer\r\n\r\n" +
		"--outer\r\nContent-Type: text/plain\r\n\r\nSee attachment\r\n" +
		"--outer\r\nContent-Type: multipart/related; boundary=inner\r\n\r\n" +
		"--inner\r\nContent-Disposition: inline; filename=inline.png\r\nContent-ID: <image>\r\n\r\nunused\r\n" +
		"--inner\r\nContent-Disposition: attachment; filename=\"../private-filename.txt\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		base64.StdEncoding.EncodeToString(data) + "\r\n--inner--\r\n" +
		"--outer\r\nContent-Disposition: attachment; filename=note.txt\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\na=20b\r\n--outer--\r\n")
}

func attachmentFixture(t *testing.T) *relay {
	t.Helper()
	s, _ := fixture(t)
	if err := s.store.putMail(accountID("test@example.org"), []byte(`{"Validity":55,"Rows":[{"UID":13,"Size":8,"Flags":[],"Header":"QTpiDQoNCg=="}]}`)); err != nil {
		t.Fatal(err)
	}
	return s
}
func TestAttachmentStoreAndDownload(t *testing.T) {
	s := attachmentFixture(t)
	secret := bytes.Repeat([]byte("unique-attachment-text"), 16000)
	mid := bodyID(accountID("test@example.org"), 55, 13)
	if err := s.store.putMail(mid, fileMail(secret)); err != nil {
		t.Fatal(err)
	}
	const item = `{"Email":"test@example.org","Validity":55,"UID":13}`
	mailCall(t, s, "attachments", strings.Replace(item, "test@", "other@", 1), 409)
	mailCall(t, s, "attachments", strings.Replace(item, "55", "54", 1), 409)
	mailCall(t, s, "attachments", strings.Replace(item, "13", "14", 1), 404)
	mailCall(t, s, "attachments", strings.Replace(item, "13", "0", 1), 400)
	var list attachmentList
	for i := 0; i < 2; i++ {
		b := mailCall(t, s, "attachments", item, 200)
		if err := json.Unmarshal(b, &list); err != nil || list.Limit != 1_000_000_000 || len(list.Files) != 2 || list.Files[0].Name != "private-filename.txt" || list.Files[0].Size != int64(len(secret)) || list.Used != int64(len(secret)+3) {
			t.Fatal("incorrect manifest", err, string(b))
		}
	}
	get := func(path string, auth bool, origin string, want int) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", s.origin+path, nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		req.Header.Set("X-Personal-Mail", "1")
		if auth {
			req.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s status %v, want %v", path, rec.Code, want)
		}
		return rec
	}
	url := list.Files[0].URL
	get(url, false, "", 403)
	get(url, true, "https://other.example.org", 403)
	get(url+"?x", true, "", 403)
	get("/download/bad", true, "", 404)
	get("/download/"+strings.Repeat("1", 64), true, "", 404)
	var status attachmentStatus
	if err := json.Unmarshal(get("/store/gmail-attachment-status", true, "", 200).Body.Bytes(), &status); err != nil || status.Used != list.Used || status.Limit != attachmentLimit {
		t.Fatal(err, status)
	}
	if string(get(list.Files[1].URL, true, "", 200).Body.Bytes()) != "a b" {
		t.Fatal("quoted printable")
	}
	dbPath := filepath.Join(s.root, "data", "test.sqlite")
	if err := s.store.db.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	s.store, err = openStorage(dbPath, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	disk, err := os.ReadFile(dbPath)
	if err != nil || bytes.Contains(disk, secret[:80]) || bytes.Contains(disk, []byte("private-filename")) {
		t.Fatal("plaintext in storage", err)
	}
	rec := get(url, true, "", 200)
	if !bytes.Equal(rec.Body.Bytes(), secret) || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "application/octet-stream" || rec.Header().Get("Content-Disposition") != "attachment; filename=private-filename.txt" {
		t.Fatal("invalid download")
	}
	if _, err = s.store.db.Exec("UPDATE attachment_chunks SET content=(SELECT content FROM attachment_chunks WHERE id=? AND seq=1) WHERE id=? AND seq=0", strings.TrimPrefix(url, "/download/"), strings.TrimPrefix(url, "/download/")); err != nil {
		t.Fatal(err)
	}
	if get(url, true, "", 503).Body.Len() != 0 {
		t.Fatal("substituted chunk exposed")
	}
	if err := s.store.putMail(accountID("test@example.org"), []byte(`{"Validity":55,"Rows":[]}`)); err != nil {
		t.Fatal(err)
	}
	get(list.Files[1].URL, true, "", 404)
	mailCall(t, s, "attachments", item, 404)
}
func TestAttachmentQuotaAndRollback(t *testing.T) {
	s := attachmentFixture(t)
	src := fileMail([]byte("first"))
	_, err := s.store.indexAttachments(t.Context(), "file", src, 7)
	if !errors.Is(err, errFull) {
		t.Fatal(err)
	}
	for _, table := range []string{"attachment_chunks", "attachment_files"} {
		var n int
		if e := s.store.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); e != nil || n != 0 {
			t.Fatal("orphaned rows", e)
		}
	}
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() { _, e := s.store.indexAttachments(t.Context(), fmt.Sprint(i), src, 8); errs <- e }()
	}
	committed := 0
	for i := 0; i < 4; i++ {
		e := <-errs
		if e == nil {
			committed++
		} else if !errors.Is(e, errFull) {
			t.Fatal(e)
		}
	}
	if committed != 1 {
		t.Fatal("concurrent quota", committed)
	}
	used, err := s.store.attachmentUsage(t.Context())
	if err != nil || used != 8 {
		t.Fatal("quota boundary", used, err)
	}
	broken := []byte("Content-Disposition: attachment\r\nContent-Transfer-Encoding: base64\r\n\r\nYWFhY")
	if _, err = s.store.indexAttachments(t.Context(), "bad", broken, attachmentLimit); !errors.Is(err, errPart) {
		t.Fatal("truncated base64 accepted", err)
	}
	// Simulate a full cache without creating a gigabyte of test data.
	if _, err = s.store.db.Exec("UPDATE attachment_files SET size=? WHERE part=0", attachmentLimit-3); err != nil {
		t.Fatal(err)
	}
	if err = s.store.putMail(bodyID(accountID("test@example.org"), 55, 13), src); err != nil {
		t.Fatal(err)
	}
	mailCall(t, s, "attachments", `{"Email":"test@example.org","Validity":55,"UID":13}`, 507)
}

func TestAttachmentBeyondBrowserLimit(t *testing.T) {
	s := attachmentFixture(t)
	data := bytes.Repeat([]byte("Z"), browserLimit+1)
	if err := s.store.putMail(bodyID(accountID("test@example.org"), 55, 13), fileMail(data)); err != nil {
		t.Fatal(err)
	}
	const item = `{"Email":"test@example.org","Validity":55,"UID":13}`
	mailCall(t, s, "message", item, 413)
	var manifest attachmentList
	if err := json.Unmarshal(mailCall(t, s, "attachments", item, 200), &manifest); err != nil || len(manifest.Files) != 2 || manifest.Files[0].Size != int64(len(data)) {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", s.origin+manifest.Files[0].URL, nil)
	request.AddCookie(&http.Cookie{Name: "inbox_session", Value: s.session})
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, request)
	if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), data) {
		t.Fatal("large download")
	}
}

func TestAttachmentNamesAndGuards(t *testing.T) {
	s := attachmentFixture(t)
	for name, want := range map[string]string{
		"../../file.txt": "file.txt", "C:\\path\\report.pdf": "report.pdf", "....": "attachment.bin",
		"a\r\n\u0000\u202e.txt": "a.txt",
	} {
		if got := cleanAttachmentName(name); got != want {
			t.Fatalf("name %q got %q", name, got)
		}
	}
	req := httptest.NewRequest("POST", s.origin+"/store/gmail-attachments", strings.NewReader(`{"Email":"test@example.org","Validity":55,"UID":13}`))
	req.Header.Set("X-Personal-Mail", "1")
	req.Header.Set("Origin", s.origin)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatal("missing session", rec.Code)
	}
	for _, message := range []string{
		"Content-Type: multipart/mixed; boundary=demo\r\n\r\n--demo\r\nContent-Disposition: attachment\r\n\r\nno boundary",
		"Content-Type: multipart/mixed; boundary=demo\r\n\r\n" + strings.Repeat("--demo\r\nContent-Type: text/plain\r\n\r\ntext\r\n", 513) + "--demo--\r\n",
	} {
		if _, err := s.store.indexAttachments(t.Context(), "bad", []byte(message), attachmentLimit); !errors.Is(err, errPart) {
			t.Fatal("malformed or unbounded multipart accepted", err)
		}
	}
}
