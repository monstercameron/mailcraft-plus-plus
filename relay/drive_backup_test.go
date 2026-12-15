// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testBackupKey(t *testing.T, seed byte) []byte {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = seed + byte(i)
	}
	return key
}

func openTestBackupRelay(t *testing.T) (*relay, []byte, string) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "inbox.sqlite")
	master := make([]byte, 32)
	if _, err := rand.Read(master); err != nil {
		t.Fatal(err)
	}
	st, err := openStorage(dbPath, master)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.db.Close() })

	// Seed synthetic sealed mailbox data (never plaintext in DB).
	doc := []byte(`{"messages":[{"id":"syn-1","from":"alice@example.org","subject":"Synthetic backup test","body":"Hello synthetic mailbox"}]}`)
	rev := fmt.Sprintf(`"%x"`, sha256.Sum256(doc))
	if _, err := st.db.Exec(`INSERT INTO documents(name,rev,content,saved) VALUES('mailbox',?,?,unixepoch())`, rev, st.seal("doc/mailbox/"+rev, doc)); err != nil {
		t.Fatal(err)
	}
	s := &relay{store: st}
	return s, master, dir
}

type fakeDriveFile struct {
	meta driveFileMetadata
	data []byte
}

type fakeDriveUploadSession struct {
	name          string
	total         int64
	appProperties map[string]string
	buf           []byte
	received      int64
}

type fakeDriveServer struct {
	mu              sync.Mutex
	files           map[string]*fakeDriveFile
	sessions        map[string]*fakeDriveUploadSession
	nextID          int
	expectedToken   string
	now             func() time.Time
	deleteCalls     atomic.Int32
	trashCalls      atomic.Int32
	uploadChunks    atomic.Int32
	listCalls       atomic.Int32
	verifyCalls     atomic.Int32
	corruptGetSHA   bool
	redirectOnOp    string
	poisonLocation  string
	returnBadID     string
	errorBodySecret string
	failStatusOnOp  string
}

func newFakeDriveServer(t *testing.T, token string) (*fakeDriveServer, *httptest.Server) {
	t.Helper()
	now := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	f := &fakeDriveServer{
		files:         map[string]*fakeDriveFile{},
		sessions:      map[string]*fakeDriveUploadSession{},
		expectedToken: token,
		now: func() time.Time {
			now = now.Add(time.Minute)
			return now
		},
	}
	var ts *httptest.Server
	ts = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			f.deleteCalls.Add(1)
			http.Error(w, "delete forbidden", http.StatusMethodNotAllowed)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+f.expectedToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "unauthorized "+f.errorBodySecret)
			return
		}

		// Resumable upload initiate or chunk PUT.
		if strings.HasPrefix(r.URL.Path, "/upload/drive/v3/files") {
			if r.Method == http.MethodPost && r.URL.Query().Get("uploadType") == "resumable" {
				if f.redirectOnOp == "init" {
					w.Header().Set("Location", ts.URL+"/redirected")
					w.WriteHeader(http.StatusFound)
					return
				}
				if f.failStatusOnOp == "init" {
					w.WriteHeader(http.StatusBadGateway)
					_, _ = io.WriteString(w, "upstream error body "+f.errorBodySecret)
					return
				}
				var req struct {
					Name          string            `json:"name"`
					MimeType      string            `json:"mimeType"`
					AppProperties map[string]string `json:"appProperties"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, "bad json", http.StatusBadRequest)
					return
				}
				total, err := strconv.ParseInt(r.Header.Get("X-Upload-Content-Length"), 10, 64)
				if err != nil || total <= 0 {
					http.Error(w, "bad length", http.StatusBadRequest)
					return
				}
				f.mu.Lock()
				f.nextID++
				sessID := fmt.Sprintf("sess-%d-secret-upload-token", f.nextID)
				f.sessions[sessID] = &fakeDriveUploadSession{
					name:          req.Name,
					total:         total,
					appProperties: req.AppProperties,
					buf:           make([]byte, total),
				}
				f.mu.Unlock()
				loc := ts.URL + "/upload/drive/v3/files?uploadType=resumable&upload_id=" + sessID
				if f.poisonLocation != "" {
					loc = f.poisonLocation
				}
				w.Header().Set("Location", loc)
				w.WriteHeader(http.StatusOK)
				return
			}
			if r.Method == http.MethodPut {
				f.uploadChunks.Add(1)
				if f.redirectOnOp == "chunk" {
					w.Header().Set("Location", ts.URL+"/redirected")
					w.WriteHeader(http.StatusTemporaryRedirect)
					return
				}
				if f.failStatusOnOp == "chunk" {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, "chunk error body "+f.errorBodySecret)
					return
				}
				sessID := r.URL.Query().Get("upload_id")
				f.mu.Lock()
				sess := f.sessions[sessID]
				f.mu.Unlock()
				if sess == nil {
					http.Error(w, "unknown session", http.StatusNotFound)
					return
				}
				chunk, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, "read error", http.StatusBadRequest)
					return
				}
				var start, end, total int64
				if _, err := fmt.Sscanf(r.Header.Get("Content-Range"), "bytes %d-%d/%d", &start, &end, &total); err != nil {
					http.Error(w, "bad content-range", http.StatusBadRequest)
					return
				}
				if total != sess.total || start < 0 || end >= total || int64(len(chunk)) != end-start+1 {
					http.Error(w, "range mismatch", http.StatusBadRequest)
					return
				}
				f.mu.Lock()
				copy(sess.buf[start:end+1], chunk)
				if end+1 > sess.received {
					sess.received = end + 1
				}
				done := sess.received == sess.total
				var meta driveFileMetadata
				if done {
					f.nextID++
					id := fmt.Sprintf("drv_file_%04d", f.nextID)
					if f.returnBadID != "" {
						id = f.returnBadID
					}
					sum := sha256.Sum256(sess.buf)
					propsCopy := make(map[string]string, len(sess.appProperties))
					for k, v := range sess.appProperties {
						propsCopy[k] = v
					}
					meta = driveFileMetadata{
						ID:             id,
						Name:           sess.name,
						Size:           strconv.FormatInt(sess.total, 10),
						SHA256Checksum: hex.EncodeToString(sum[:]),
						Trashed:        false,
						CreatedTime:    f.now().UTC().Format(time.RFC3339Nano),
						AppProperties:  propsCopy,
					}
					dataCopy := append([]byte(nil), sess.buf...)
					f.files[id] = &fakeDriveFile{meta: meta, data: dataCopy}
					delete(f.sessions, sessID)
				}
				f.mu.Unlock()
				if !done {
					w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", end))
					w.WriteHeader(http.StatusPermanentRedirect)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(meta)
				return
			}
		}

		// List files.
		if r.URL.Path == "/drive/v3/files" && r.Method == http.MethodGet {
			f.listCalls.Add(1)
			if f.redirectOnOp == "list" {
				w.Header().Set("Location", ts.URL+"/redirected")
				w.WriteHeader(http.StatusFound)
				return
			}
			f.mu.Lock()
			var list []driveFileMetadata
			for _, file := range f.files {
				if !file.meta.Trashed {
					list = append(list, file.meta)
				}
			}
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(driveFileListResponse{Files: list})
			return
		}

		// Get or Trash specific file.
		if id, ok := strings.CutPrefix(r.URL.Path, "/drive/v3/files/"); ok && id != "" {
			if r.Method == http.MethodGet {
				f.verifyCalls.Add(1)
				if f.redirectOnOp == "get" {
					w.Header().Set("Location", ts.URL+"/redirected")
					w.WriteHeader(http.StatusFound)
					return
				}
				f.mu.Lock()
				file := f.files[id]
				f.mu.Unlock()
				if file == nil {
					http.Error(w, "not found", http.StatusNotFound)
					return
				}
				meta := file.meta
				if f.corruptGetSHA {
					meta.SHA256Checksum = strings.Repeat("0", 64)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(meta)
				return
			}
			if r.Method == http.MethodPatch {
				f.trashCalls.Add(1)
				if f.redirectOnOp == "trash" {
					w.Header().Set("Location", ts.URL+"/redirected")
					w.WriteHeader(http.StatusFound)
					return
				}
				var patch struct {
					Trashed bool `json:"trashed"`
				}
				if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
					http.Error(w, "bad json", http.StatusBadRequest)
					return
				}
				f.mu.Lock()
				file := f.files[id]
				if file != nil && patch.Trashed {
					file.meta.Trashed = true
				}
				f.mu.Unlock()
				if file == nil {
					http.Error(w, "not found", http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "trashed": file.meta.Trashed})
				return
			}
		}

		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)
	return f, ts
}

func testDriveHTTPClient(ts *httptest.Server) *http.Client {
	tr := ts.Client().Transport.(*http.Transport).Clone()
	tr.Proxy = nil
	return &http.Client{
		Transport: tr,
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func TestDriveBackupStreamCryptoRoundTripAndTampering(t *testing.T) {
	key := testBackupKey(t, 0x11)
	wrongKey := testBackupKey(t, 0x22)

	sizes := []int{0, 1, 137, int(driveBackupChunkSize), int(driveBackupChunkSize)*2 + 12345}
	for _, sz := range sizes {
		plain := make([]byte, sz)
		if sz > 0 {
			if _, err := rand.Read(plain); err != nil {
				t.Fatal(err)
			}
		}

		var enc1, enc2 bytes.Buffer
		st1, err := encryptBackupStream(bytes.NewReader(plain), &enc1, key)
		if err != nil {
			t.Fatalf("size=%d encrypt1: %v", sz, err)
		}
		if st1.plainBytes != int64(sz) || st1.cipherBytes != int64(enc1.Len()) {
			t.Fatalf("size=%d stats mismatch: %+v len=%d", sz, st1, enc1.Len())
		}
		if _, err := encryptBackupStream(bytes.NewReader(plain), &enc2, key); err != nil {
			t.Fatalf("size=%d encrypt2: %v", sz, err)
		}
		if bytes.Equal(enc1.Bytes(), enc2.Bytes()) {
			t.Fatalf("size=%d fresh per-snapshot salt/subkey must produce distinct ciphertexts", sz)
		}

		var dec bytes.Buffer
		n, err := decryptBackupStream(bytes.NewReader(enc1.Bytes()), &dec, key)
		if err != nil || n != int64(sz) || !bytes.Equal(dec.Bytes(), plain) {
			t.Fatalf("size=%d decrypt mismatch: n=%d err=%v", sz, n, err)
		}

		// Wrong key must fail.
		if _, err := decryptBackupStream(bytes.NewReader(enc1.Bytes()), io.Discard, wrongKey); err == nil {
			t.Fatalf("size=%d expected error with wrong key", sz)
		}

		// Truncated stream must fail.
		raw := enc1.Bytes()
		if _, err := decryptBackupStream(bytes.NewReader(raw[:len(raw)-1]), io.Discard, key); err == nil {
			t.Fatalf("size=%d expected error on truncated stream", sz)
		}

		// Trailing byte after authenticated footer must fail.
		withTrail := append(append([]byte(nil), raw...), 0x00)
		if _, err := decryptBackupStream(bytes.NewReader(withTrail), io.Discard, key); err == nil {
			t.Fatalf("size=%d expected error on trailing byte", sz)
		}

		// Header tamper must fail.
		hdrTamper := append([]byte(nil), raw...)
		hdrTamper[20] ^= 0x01
		if _, err := decryptBackupStream(bytes.NewReader(hdrTamper), io.Discard, key); err == nil {
			t.Fatalf("size=%d expected error on header tamper", sz)
		}
	}

	// Verify swapping record 0 and record 1 fails (record index authentication).
	twoRecPlain := make([]byte, int(driveBackupChunkSize)*2)
	if _, err := rand.Read(twoRecPlain); err != nil {
		t.Fatal(err)
	}
	var enc bytes.Buffer
	if _, err := encryptBackupStream(bytes.NewReader(twoRecPlain), &enc, key); err != nil {
		t.Fatal(err)
	}
	swapped := append([]byte(nil), enc.Bytes()...)
	recLen := driveBackupFrameHdrSize + int(driveBackupChunkSize) + driveBackupGCMTagSize
	r0Start := driveBackupHeaderSize
	r1Start := r0Start + recLen
	rec0 := append([]byte(nil), swapped[r0Start:r1Start]...)
	copy(swapped[r0Start:r1Start], swapped[r1Start:r1Start+recLen])
	copy(swapped[r1Start:r1Start+recLen], rec0)
	if _, err := decryptBackupStream(bytes.NewReader(swapped), io.Discard, key); err == nil {
		t.Fatal("expected failure when data records 0 and 1 are swapped")
	}

	// Verify footer-length tamper fails.
	footTamper := append([]byte(nil), enc.Bytes()...)
	footStart := r1Start + recLen
	binary.BigEndian.PutUint32(footTamper[footStart+1:footStart+5], 47)
	if _, err := decryptBackupStream(bytes.NewReader(footTamper), io.Discard, key); err == nil {
		t.Fatal("expected failure on footer length tamper")
	}
}

func TestDriveBackupOfflineRestoreCLIAndREADME(t *testing.T) {
	s, master, tmpDir := openTestBackupRelay(t)
	backupKey := testBackupKey(t, 0x42)

	snapPath := filepath.Join(tmpDir, "snap.sqlite")
	encPath := filepath.Join(tmpDir, "snap.mcb1")
	if err := s.store.snapshotSQLite(context.Background(), snapPath); err != nil {
		t.Fatalf("snapshotSQLite: %v", err)
	}
	if _, err := encryptSnapshotFile(snapPath, encPath, backupKey); err != nil {
		t.Fatalf("encryptSnapshotFile: %v", err)
	}

	keyFile := filepath.Join(tmpDir, "backup.key")
	if err := os.WriteFile(keyFile, []byte(hex.EncodeToString(backupKey)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// 1. -readme prints binary format docs and Python recovery script.
	var readmeOut, errBuf bytes.Buffer
	if err := runDriveBackupRestoreCLI([]string{"-readme"}, &readmeOut, &errBuf); err != nil {
		t.Fatalf("-readme failed: %v", err)
	}
	doc := readmeOut.String()
	for _, want := range []string{driveBackupMagic, driveBackupHKDFInfo, "1048576", "AESGCM", "HKDF"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("README missing %q", want)
		}
	}

	// 2. -verify-only succeeds.
	var verifyOut bytes.Buffer
	if err := runDriveBackupRestoreCLI([]string{"-in", encPath, "-key-file", keyFile, "-verify-only"}, &verifyOut, &errBuf); err != nil {
		t.Fatalf("-verify-only failed: %v", err)
	}
	if !strings.Contains(verifyOut.String(), "verified") {
		t.Fatalf("unexpected verify output: %q", verifyOut.String())
	}

	// 3. Full offline restore produces a valid encrypted SQLite DB readable with vault master key.
	restoredPath := filepath.Join(tmpDir, "restored.sqlite")
	var restoreOut bytes.Buffer
	if err := runDriveBackupRestoreCLI([]string{"-in", encPath, "-out", restoredPath, "-key-file", keyFile}, &restoreOut, &errBuf); err != nil {
		t.Fatalf("restore failed: %v", err)
	}
	restoredStore, err := openStorage(restoredPath, master)
	if err != nil {
		t.Fatalf("openStorage on restored db failed: %v", err)
	}
	tx, err := restoredStore.db.Begin()
	if err != nil {
		_ = restoredStore.db.Close()
		t.Fatal(err)
	}
	_, body, err := restoredStore.readDoc(context.Background(), tx, "mailbox")
	_ = tx.Rollback()
	_ = restoredStore.db.Close()
	if err != nil || !strings.Contains(string(body), "Synthetic backup test") {
		t.Fatalf("restored mailbox mismatch: body=%q err=%v", string(body), err)
	}

	// 4. Refuses overwrite unless -force.
	if err := runDriveBackupRestoreCLI([]string{"-in", encPath, "-out", restoredPath, "-key-file", keyFile}, &restoreOut, &errBuf); err == nil {
		t.Fatal("expected error overwriting existing output without -force")
	}
	if err := runDriveBackupRestoreCLI([]string{"-in", encPath, "-out", restoredPath, "-key-file", keyFile, "-force"}, &restoreOut, &errBuf); err != nil {
		t.Fatalf("restore with -force failed: %v", err)
	}

	// 5. Corrupted backup leaves no output file behind.
	corruptPath := filepath.Join(tmpDir, "corrupt.mcb1")
	raw, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-10] ^= 0xff
	if err := os.WriteFile(corruptPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	badOut := filepath.Join(tmpDir, "should-not-exist.sqlite")
	if err := runDriveBackupRestoreCLI([]string{"-in", corruptPath, "-out", badOut, "-key-file", keyFile}, &restoreOut, &errBuf); err == nil {
		t.Fatal("expected error restoring corrupt backup")
	}
	if _, err := os.Stat(badOut); !os.IsNotExist(err) {
		t.Fatalf("corrupt restore must not leave destination file behind")
	}
}

func TestDriveBackupOnceMultiChunkRetentionAndIsolation(t *testing.T) {
	s, master, baseDir := openTestBackupRelay(t)
	backupKey := testBackupKey(t, 0x55)

	// Grow the sealed DB beyond 2 MiB so both encryption (1 MiB records) and
	// Drive resumable upload (1 MiB chunks) exercise multi-chunk streaming.
	blob := make([]byte, 2300<<10)
	if _, err := rand.Read(blob); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`INSERT INTO gmail(id,content) VALUES('syn-large',?)`, s.store.seal("gmail/syn-large", blob)); err != nil {
		t.Fatal(err)
	}

	token := "synthetic-drive-access-token-do-not-leak"
	fake, ts := newFakeDriveServer(t, token)

	// Pre-populate Drive with unrelated files that MUST NEVER be touched:
	// 1. A user file with no appProperties.
	// 2. A backup file from a DIFFERENT install fingerprint.
	// 3. An unverified (corrupted sha256) file from THIS install.
	installFP, err := s.store.driveInstallFingerprint(context.Background(), backupKey)
	if err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.files["user_file_keep"] = &fakeDriveFile{
		meta: driveFileMetadata{
			ID:          "user_file_keep",
			Name:        "notes.txt",
			Size:        "42",
			CreatedTime: "2026-01-01T00:00:00Z",
		},
	}
	fake.files["other_install_keep"] = &fakeDriveFile{
		meta: driveFileMetadata{
			ID:             "other_install_keep",
			Name:           "mailcraft-backup-other.mcb1",
			Size:           "1024",
			SHA256Checksum: strings.Repeat("a", 64),
			CreatedTime:    "2026-01-02T00:00:00Z",
			AppProperties: map[string]string{
				driveBackupAppPropApp:    driveBackupAppValue,
				driveBackupAppPropKind:   driveBackupKindValue,
				driveBackupAppPropFormat: driveBackupFormatValue,
				driveBackupAppPropInst:   strings.Repeat("b", 64),
				driveBackupAppPropSnap:   "other-snap",
				driveBackupAppPropSHA256: strings.Repeat("a", 64),
			},
		},
	}
	fake.files["unverified_same_install_keep"] = &fakeDriveFile{
		meta: driveFileMetadata{
			ID:             "unverified_same_install_keep",
			Name:           "mailcraft-backup-unverified.mcb1",
			Size:           "1024",
			SHA256Checksum: strings.Repeat("c", 64),
			CreatedTime:    "2026-01-03T00:00:00Z",
			AppProperties: map[string]string{
				driveBackupAppPropApp:    driveBackupAppValue,
				driveBackupAppPropKind:   driveBackupKindValue,
				driveBackupAppPropFormat: driveBackupFormatValue,
				driveBackupAppPropInst:   installFP,
				driveBackupAppPropSnap:   "unverified-snap",
				driveBackupAppPropSHA256: strings.Repeat("d", 64), // mismatch => unverified
			},
		},
	}
	fake.mu.Unlock()

	workRoot := filepath.Join(baseDir, "backup-tmp")
	tick := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	cleanup := setDriveBackupTestConfig(s, driveBackupConfig{
		apiBaseURL:    ts.URL,
		uploadBaseURL: ts.URL,
		client:        testDriveHTTPClient(ts),
		tokenFn:       func(context.Context) (string, error) { return token, nil },
		now: func() time.Time {
			tick = tick.Add(24 * time.Hour)
			return tick
		},
		uploadChunk: driveUploadChunkSize,
	})
	defer cleanup()

	// Run 5 daily backups.
	for i := 1; i <= 5; i++ {
		n, err := s.backupOnce(context.Background(), backupKey, workRoot)
		if err != nil {
			t.Fatalf("backup %d failed: %v", i, err)
		}
		if n <= int64(driveBackupChunkSize)*2 {
			t.Fatalf("backup %d expected multi-chunk size > 2 MiB, got %d", i, n)
		}
		// Ensure private random temp subdirectory was cleaned up completely.
		entries, err := os.ReadDir(workRoot)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("backup %d left temp entries behind: %d", i, len(entries))
		}
	}

	if fake.uploadChunks.Load() < 15 {
		t.Fatalf("expected multi-chunk resumable uploads (>=15 chunks for 5 runs), got %d", fake.uploadChunks.Load())
	}
	if fake.deleteCalls.Load() != 0 {
		t.Fatalf("DELETE must never be called; got %d", fake.deleteCalls.Load())
	}
	if fake.trashCalls.Load() != 2 {
		t.Fatalf("expected exactly 2 old backups trashed across 5 runs (retain latest 3), got %d", fake.trashCalls.Load())
	}

	// Verify Drive state: 3 untrashed verified backups for this install, 2 trashed,
	// and all 3 unrelated/unverified files completely untouched.
	fake.mu.Lock()
	var activeThisInstall []*fakeDriveFile
	trashedThisInstall := 0
	for _, f := range fake.files {
		if f.meta.ID == "user_file_keep" || f.meta.ID == "other_install_keep" || f.meta.ID == "unverified_same_install_keep" {
			if f.meta.Trashed {
				t.Fatalf("non-eligible file %s was trashed", f.meta.ID)
			}
			continue
		}
		if f.meta.Trashed {
			trashedThisInstall++
		} else {
			activeThisInstall = append(activeThisInstall, f)
		}
	}
	fake.mu.Unlock()

	if len(activeThisInstall) != 3 || trashedThisInstall != 2 {
		t.Fatalf("expected 3 active + 2 trashed verified backups, got %d active + %d trashed", len(activeThisInstall), trashedThisInstall)
	}

	// Verify the uploaded ciphertext does NOT contain plaintext mail or the backup key,
	// and decrypts cleanly into a valid SQLite database readable by openStorage.
	sample := activeThisInstall[0]
	if bytes.Contains(sample.data, []byte("Synthetic backup test")) {
		t.Fatal("uploaded ciphertext contains plaintext mail")
	}
	if bytes.Contains(sample.data, backupKey) {
		t.Fatal("uploaded ciphertext contains raw backup key")
	}
	var restoredSQLite bytes.Buffer
	if _, err := decryptBackupStream(bytes.NewReader(sample.data), &restoredSQLite, backupKey); err != nil {
		t.Fatalf("decrypt uploaded backup failed: %v", err)
	}
	if bytes.Contains(restoredSQLite.Bytes(), []byte("Synthetic backup test")) {
		t.Fatal("sqlite snapshot itself must not contain plaintext mail")
	}
	if bytes.Contains(restoredSQLite.Bytes(), backupKey) {
		t.Fatal("sqlite snapshot must never store backup key in clear")
	}
	checkPath := filepath.Join(baseDir, "from-drive.sqlite")
	if err := os.WriteFile(checkPath, restoredSQLite.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	opened, err := openStorage(checkPath, master)
	if err != nil {
		t.Fatalf("restored Drive backup failed openStorage: %v", err)
	}
	_ = opened.db.Close()
}

func TestDriveBackupNeverTrimsWhenVerificationFails(t *testing.T) {
	s, _, baseDir := openTestBackupRelay(t)
	backupKey := testBackupKey(t, 0x77)
	token := "synthetic-drive-token-verify-test"
	fake, ts := newFakeDriveServer(t, token)

	installFP, err := s.store.driveInstallFingerprint(context.Background(), backupKey)
	if err != nil {
		t.Fatal(err)
	}
	// Seed 4 existing verified backups from this install.
	fake.mu.Lock()
	for i := 1; i <= 4; i++ {
		id := fmt.Sprintf("existing_verified_%d", i)
		sum := strings.Repeat(strconv.Itoa(i), 64)
		fake.files[id] = &fakeDriveFile{
			meta: driveFileMetadata{
				ID:             id,
				Name:           fmt.Sprintf("mailcraft-backup-%d.mcb1", i),
				Size:           "2048",
				SHA256Checksum: sum,
				CreatedTime:    fmt.Sprintf("2026-12-0%dT00:00:00Z", i),
				AppProperties: map[string]string{
					driveBackupAppPropApp:    driveBackupAppValue,
					driveBackupAppPropKind:   driveBackupKindValue,
					driveBackupAppPropFormat: driveBackupFormatValue,
					driveBackupAppPropInst:   installFP,
					driveBackupAppPropSnap:   fmt.Sprintf("snap-%d", i),
					driveBackupAppPropSHA256: sum,
				},
			},
		}
	}
	fake.mu.Unlock()

	// Make Drive verification return a mismatched SHA-256.
	fake.corruptGetSHA = true
	cleanup := setDriveBackupTestConfig(s, driveBackupConfig{
		apiBaseURL:    ts.URL,
		uploadBaseURL: ts.URL,
		client:        testDriveHTTPClient(ts),
		tokenFn:       func(context.Context) (string, error) { return token, nil },
		uploadChunk:   driveUploadChunkSize,
	})
	defer cleanup()

	_, err = s.backupOnce(context.Background(), backupKey, filepath.Join(baseDir, "tmp"))
	if !errors.Is(err, errDriveVerifyFailed) {
		t.Fatalf("expected errDriveVerifyFailed, got %v", err)
	}
	if fake.trashCalls.Load() != 0 || fake.deleteCalls.Load() != 0 || fake.listCalls.Load() != 0 {
		t.Fatalf("must not list/trash/delete when new snapshot is unverified: list=%d trash=%d delete=%d",
			fake.listCalls.Load(), fake.trashCalls.Load(), fake.deleteCalls.Load())
	}
}

func TestDriveBackupSecurityHardeningAndNoSecretLeaks(t *testing.T) {
	s, _, baseDir := openTestBackupRelay(t)
	backupKey := testBackupKey(t, 0x99)
	secretToken := "ya29.super-secret-bearer-token-value"
	secretBody := "SENSITIVE_UPSTREAM_BODY_MARKER"

	// 1. Default config enforces fixed HTTPS host and fails cleanly when driveToken not wired.
	if _, err := s.backupOnce(context.Background(), backupKey, filepath.Join(baseDir, "tmp")); !errors.Is(err, errDriveTokenUnavailable) {
		t.Fatalf("expected errDriveTokenUnavailable without parent driveToken, got %v", err)
	}

	// 2. Rejects invalid keys, dirs, non-HTTPS endpoints, bad tokens.
	if _, err := s.backupOnce(context.Background(), []byte("short"), baseDir); !errors.Is(err, errDriveBackupInvalidKey) {
		t.Fatalf("expected errDriveBackupInvalidKey, got %v", err)
	}
	if _, err := s.backupOnce(context.Background(), backupKey, ""); !errors.Is(err, errDriveBackupInvalidDir) {
		t.Fatalf("expected errDriveBackupInvalidDir, got %v", err)
	}
	if _, err := validDriveHTTPSBase("http://www.googleapis.com"); err == nil {
		t.Fatal("expected HTTP base URL rejection")
	}
	if _, err := validDriveHTTPSBase("https://user:pass@www.googleapis.com"); err == nil {
		t.Fatal("expected userinfo base URL rejection")
	}
	if validDriveFileID("../etc/passwd") || validDriveFileID("abc?q=1") || validDriveFileID("") {
		t.Fatal("expected malicious file IDs to be rejected")
	}

	// 3. Redirects refused on every stage without following.
	for _, op := range []string{"init", "chunk", "get", "list"} {
		fake, ts := newFakeDriveServer(t, secretToken)
		fake.redirectOnOp = op
		cleanup := setDriveBackupTestConfig(s, driveBackupConfig{
			apiBaseURL:    ts.URL,
			uploadBaseURL: ts.URL,
			client:        testDriveHTTPClient(ts),
			tokenFn:       func(context.Context) (string, error) { return secretToken, nil },
			uploadChunk:   driveUploadChunkSize,
		})
		_, err := s.backupOnce(context.Background(), backupKey, filepath.Join(baseDir, "tmp-"+op))
		cleanup()
		if !errors.Is(err, errDriveRedirectDenied) {
			t.Fatalf("op=%s: expected errDriveRedirectDenied, got %v", op, err)
		}
	}

	// 4. Poisoned resumable Location header pointing to another host or wrong path is rejected.
	for _, badLoc := range []string{
		"https://evil.example.org/upload/drive/v3/files?upload_id=x",
		"http://127.0.0.1/upload/drive/v3/files?upload_id=x",
	} {
		fake, ts := newFakeDriveServer(t, secretToken)
		fake.poisonLocation = badLoc
		cleanup := setDriveBackupTestConfig(s, driveBackupConfig{
			apiBaseURL:    ts.URL,
			uploadBaseURL: ts.URL,
			client:        testDriveHTTPClient(ts),
			tokenFn:       func(context.Context) (string, error) { return secretToken, nil },
			uploadChunk:   driveUploadChunkSize,
		})
		_, err := s.backupOnce(context.Background(), backupKey, filepath.Join(baseDir, "tmp-loc"))
		cleanup()
		if !errors.Is(err, errDriveInvalidUploadURI) {
			t.Fatalf("badLoc=%s: expected errDriveInvalidUploadURI, got %v", badLoc, err)
		}
		if fake.uploadChunks.Load() != 0 {
			t.Fatalf("must never send upload chunks to poisoned Location")
		}
	}

	// 5. Malicious file ID returned by Drive upload is rejected before GET/PATCH.
	{
		fake, ts := newFakeDriveServer(t, secretToken)
		fake.returnBadID = "../traversal"
		cleanup := setDriveBackupTestConfig(s, driveBackupConfig{
			apiBaseURL:    ts.URL,
			uploadBaseURL: ts.URL,
			client:        testDriveHTTPClient(ts),
			tokenFn:       func(context.Context) (string, error) { return secretToken, nil },
			uploadChunk:   driveUploadChunkSize,
		})
		_, err := s.backupOnce(context.Background(), backupKey, filepath.Join(baseDir, "tmp-badid"))
		cleanup()
		if !errors.Is(err, errDriveInvalidFileID) {
			t.Fatalf("expected errDriveInvalidFileID, got %v", err)
		}
		if fake.verifyCalls.Load() != 0 || fake.trashCalls.Load() != 0 {
			t.Fatal("must not call GET or PATCH on invalid file ID")
		}
	}

	// 6. Errors never leak Bearer token, resumable upload_id, or upstream response bodies.
	for _, op := range []string{"init", "chunk"} {
		fake, ts := newFakeDriveServer(t, secretToken)
		fake.failStatusOnOp = op
		fake.errorBodySecret = secretBody
		cleanup := setDriveBackupTestConfig(s, driveBackupConfig{
			apiBaseURL:    ts.URL,
			uploadBaseURL: ts.URL,
			client:        testDriveHTTPClient(ts),
			tokenFn:       func(context.Context) (string, error) { return secretToken, nil },
			uploadChunk:   driveUploadChunkSize,
		})
		_, err := s.backupOnce(context.Background(), backupKey, filepath.Join(baseDir, "tmp-leak-"+op))
		cleanup()
		if err == nil {
			t.Fatalf("op=%s: expected error", op)
		}
		msg := err.Error()
		for _, secret := range []string{secretToken, secretBody, "secret-upload-token", hex.EncodeToString(backupKey)} {
			if strings.Contains(msg, secret) {
				t.Fatalf("op=%s: error leaked sensitive string %q: %q", op, secret, msg)
			}
		}
	}
}
