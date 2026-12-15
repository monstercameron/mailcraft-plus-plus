// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	driveBackupAPIBase    = "https://www.googleapis.com"
	driveBackupUploadBase = "https://www.googleapis.com"
	driveBackupScope      = "https://www.googleapis.com/auth/drive.file"

	driveBackupMagic         = "MCBKP001"
	driveBackupVersion       = uint32(1)
	driveBackupChunkSize     = uint32(1 << 20) // 1 MiB plaintext per AES-256-GCM record
	driveBackupSaltSize      = 32
	driveBackupHeaderSize    = 8 + 4 + 4 + driveBackupSaltSize // 48 bytes
	driveBackupFrameHdrSize  = 1 + 4                           // record type + uint32 length
	driveBackupGCMNonceSize  = 12
	driveBackupGCMTagSize    = 16
	driveBackupFooterSize    = 8 + 8 + 32 // totalPlainBytes + recordCount + plainSHA256
	driveBackupRecordData    = byte(1)
	driveBackupRecordFooter  = byte(2)
	driveBackupNonceKindData = uint32(0)
	driveBackupNonceKindFoot = uint32(1)
	driveBackupHKDFInfo      = "mailcraft-drive-backup-v1-key"
	driveBackupInstallPrefix = "mailcraft-drive-backup-install-v1:"
	driveBackupMaxRecords    = uint64(1 << 32)

	driveUploadChunkSize     = 1 << 20 // 1 MiB (4 * 256 KiB, valid Drive resumable chunk)
	driveMaxResponseBody     = 64 << 10
	driveMaxListPages        = 10
	driveMaxChunkStepsExtra  = 16
	driveBackupRetentionKeep = 3
	driveBackupHTTPTimeout   = 60 * time.Second

	driveBackupAppPropApp    = "mailcraft_app"
	driveBackupAppPropKind   = "mailcraft_kind"
	driveBackupAppPropFormat = "mailcraft_format"
	driveBackupAppPropInst   = "mailcraft_install"
	driveBackupAppPropSnap   = "mailcraft_snapshot_id"
	driveBackupAppPropPlain  = "mailcraft_plain_bytes"
	driveBackupAppPropSHA256 = "mailcraft_cipher_sha256"

	driveBackupAppValue    = "mailcraft-relay"
	driveBackupKindValue   = "encrypted-sqlite-backup"
	driveBackupFormatValue = "mcb1"

	driveBackupMetaRowID  = "install-id"
	driveBackupMetaAAD    = "drive-backup/install-id"
	driveBackupMetaSchema = `
CREATE TABLE IF NOT EXISTS drive_backup_meta(
    id TEXT PRIMARY KEY,
    content BLOB NOT NULL,
    saved INTEGER NOT NULL
) WITHOUT ROWID;`
)

var (
	errDriveBackupNotReady    = errors.New("drive backup storage not ready")
	errDriveBackupInvalidKey  = errors.New("drive backup requires a 32-byte key")
	errDriveBackupInvalidDir  = errors.New("drive backup requires a valid temp directory")
	errDriveTokenUnavailable  = errors.New("drive access token unavailable")
	errDriveInvalidToken      = errors.New("invalid drive access token")
	errDriveInvalidEndpoint   = errors.New("drive API endpoint must be a fixed HTTPS URL")
	errDriveRedirectDenied    = errors.New("drive redirect refused")
	errDriveInvalidFileID     = errors.New("invalid drive file id")
	errDriveInvalidUploadURI  = errors.New("invalid drive resumable upload URI")
	errDriveVerifyFailed      = errors.New("drive backup verification failed")
	errDriveBackupCorrupt     = errors.New("encrypted backup failed verification")
	errDriveBackupInvalidSnap = errors.New("sqlite snapshot invalid")
)

// driveBackupFormatREADME documents the MCB1 binary backup format and includes a
// standalone Python 3 recovery script for offline decryption and verification.
const driveBackupFormatREADME = `# MailCraft Drive Backup Format (MCB1) — Offline Python Recovery

Each Google Drive backup file is an independently encrypted snapshot of the
relay's SQLite database (whose rows are already sealed by the relay vault).
All multi-byte integers are unsigned big-endian.

## Binary Layout

### 1. Header (48 bytes, unencrypted, authenticated via AAD)
- Offset  0..7  (8 bytes):  Magic ASCII "MCBKP001" (4D 43 42 4B 50 30 30 31)
- Offset  8..11 (4 bytes):  Version = 1 (uint32 BE)
- Offset 12..15 (4 bytes):  ChunkSize = 1048576 (1 MiB, uint32 BE)
- Offset 16..47 (32 bytes): Salt (32 cryptographically random bytes per snapshot)

### 2. Per-Snapshot Subkey Derivation (HKDF-SHA256, RFC 5869)
- IKM:    32-byte backup key (64 hex characters in your backup key file)
- Hash:   SHA-256
- Salt:   Header[16:48] (32 bytes)
- Info:   "mailcraft-drive-backup-v1-key" (ASCII, 29 bytes)
- Length: 32 bytes (AES-256 key)

### 3. Streaming Data Records (record index i = 0, 1, ..., N-1)
- RecordType (1 byte):  0x01
- PlainLen   (4 bytes): L (uint32 BE), 1 <= L <= 1048576; only the final data
                        record may have L < 1048576
- Ciphertext (L + 16):  AES-256-GCM ciphertext || 16-byte GCM authentication tag
  - Key:   derived 32-byte subkey
  - Nonce: uint32_be(0) || uint64_be(i)                (12 bytes)
  - AAD:   Header[0:48] || 0x01 || uint64_be(i) || uint32_be(L) (61 bytes)

### 4. Authenticated Final Footer Record (mandatory, followed strictly by EOF)
- RecordType (1 byte):  0x02
- PlainLen   (4 bytes): 48 (uint32 BE)
- Ciphertext (64 bytes): AES-256-GCM(footer_plaintext) || 16-byte GCM tag
  - Key:   derived 32-byte subkey
  - Nonce: uint32_be(1) || uint64_be(N)                (12 bytes)
  - AAD:   Header[0:48] || 0x02 || uint64_be(N) || uint32_be(48) (61 bytes)
- Footer plaintext (48 bytes):
  - Offset  0..7  (8 bytes):  TotalPlainBytes (uint64 BE)
  - Offset  8..15 (8 bytes):  RecordCount N (uint64 BE)
  - Offset 16..47 (32 bytes): SHA-256 digest of the complete plaintext SQLite file

### 5. Verification Requirements
Decryption MUST fail and discard output if any record tag fails, if a short data
record is followed by another data record, if the footer is missing or fails
authentication, if TotalPlainBytes/RecordCount/SHA-256 mismatch, or if any
trailing bytes exist after the footer.

## Python 3 Recovery Script (requires: pip install cryptography)

    #!/usr/bin/env python3
    import hashlib, hmac, os, struct, sys
    from cryptography.hazmat.primitives import hashes
    from cryptography.hazmat.primitives.ciphers.aead import AESGCM
    from cryptography.hazmat.primitives.kdf.hkdf import HKDF

    MAGIC = b"MCBKP001"
    CHUNK_SIZE = 1 << 20
    HKDF_INFO = b"mailcraft-drive-backup-v1-key"

    def read_exact(f, n):
        b = f.read(n)
        if len(b) != n:
            raise ValueError("unexpected EOF")
        return b

    def restore(src_path, dst_path, key_hex_path):
        key = bytes.fromhex(open(key_hex_path, "r", encoding="ascii").read().strip())
        if len(key) != 32:
            raise ValueError("backup key must be 32 bytes (64 hex chars)")
        tmp_path = dst_path + ".tmp"
        try:
            with open(src_path, "rb") as src, open(tmp_path, "wb") as dst:
                header = read_exact(src, 48)
                magic, version, chunk_size, salt = struct.unpack(">8sII32s", header)
                if magic != MAGIC or version != 1 or chunk_size != CHUNK_SIZE:
                    raise ValueError("unsupported backup header")
                subkey = HKDF(
                    algorithm=hashes.SHA256(), length=32, salt=salt, info=HKDF_INFO
                ).derive(key)
                aead = AESGCM(subkey)
                h = hashlib.sha256()
                idx = 0
                total = 0
                saw_short = False
                while True:
                    rtype, plen = struct.unpack(">BI", read_exact(src, 5))
                    if rtype == 1:
                        if saw_short or plen == 0 or plen > chunk_size:
                            raise ValueError("invalid data record length")
                        ct = read_exact(src, plen + 16)
                        nonce = struct.pack(">IQ", 0, idx)
                        aad = header + struct.pack(">BQI", 1, idx, plen)
                        pt = aead.decrypt(nonce, ct, aad)
                        h.update(pt)
                        dst.write(pt)
                        total += len(pt)
                        idx += 1
                        if plen < chunk_size:
                            saw_short = True
                    elif rtype == 2:
                        if plen != 48:
                            raise ValueError("invalid footer length")
                        ct = read_exact(src, 48 + 16)
                        nonce = struct.pack(">IQ", 1, idx)
                        aad = header + struct.pack(">BQI", 2, idx, 48)
                        fplain = aead.decrypt(nonce, ct, aad)
                        exp_total, exp_count, exp_hash = struct.unpack(">QQ32s", fplain)
                        if exp_count != idx or exp_total != total:
                            raise ValueError("footer count/size mismatch")
                        if not hmac.compare_digest(h.digest(), exp_hash):
                            raise ValueError("plaintext sha256 mismatch")
                        if src.read(1) != b"":
                            raise ValueError("trailing bytes after footer")
                        break
                    else:
                        raise ValueError("unknown record type")
            os.replace(tmp_path, dst_path)
        except Exception:
            if os.path.exists(tmp_path):
                os.unlink(tmp_path)
            raise

    if __name__ == "__main__":
        if len(sys.argv) != 4:
            sys.exit("usage: restore.py <backup.mcb1> <out.sqlite> <key.hex>")
        restore(sys.argv[1], sys.argv[2], sys.argv[3])
`

// driveTokenProvider matches the parent's func (s *relay) driveToken(ctx context.Context) (string, error).
type driveTokenProvider interface {
	driveToken(ctx context.Context) (string, error)
}

type driveBackupConfig struct {
	apiBaseURL    string
	uploadBaseURL string
	client        *http.Client
	tokenFn       func(context.Context) (string, error)
	now           func() time.Time
	uploadChunk   int
}

type driveBackupLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	driveBackupLocksMu sync.Mutex
	driveBackupLocks   = map[*storage]*driveBackupLockEntry{}

	driveBackupTestMu  sync.Mutex
	driveBackupTestCfg = map[*relay]driveBackupConfig{}
)

func acquireDriveBackupLock(st *storage) func() {
	driveBackupLocksMu.Lock()
	entry := driveBackupLocks[st]
	if entry == nil {
		entry = &driveBackupLockEntry{}
		driveBackupLocks[st] = entry
	}
	entry.refs++
	driveBackupLocksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		driveBackupLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(driveBackupLocks, st)
		}
		driveBackupLocksMu.Unlock()
	}
}

func setDriveBackupTestConfig(s *relay, cfg driveBackupConfig) func() {
	driveBackupTestMu.Lock()
	driveBackupTestCfg[s] = cfg
	driveBackupTestMu.Unlock()
	return func() {
		driveBackupTestMu.Lock()
		delete(driveBackupTestCfg, s)
		driveBackupTestMu.Unlock()
	}
}

func driveBackupConfigFor(s *relay) driveBackupConfig {
	driveBackupTestMu.Lock()
	cfg, ok := driveBackupTestCfg[s]
	driveBackupTestMu.Unlock()
	if ok {
		return cfg
	}
	return driveBackupConfig{
		apiBaseURL:    driveBackupAPIBase,
		uploadBaseURL: driveBackupUploadBase,
		now:           time.Now,
		uploadChunk:   driveUploadChunkSize,
	}
}

func (s *relay) resolveDriveToken(ctx context.Context, cfg driveBackupConfig) (string, error) {
	var (
		token string
		err   error
	)
	if cfg.tokenFn != nil {
		token, err = cfg.tokenFn(ctx)
	} else if p, ok := any(s).(driveTokenProvider); ok {
		token, err = p.driveToken(ctx)
	} else {
		return "", errDriveTokenUnavailable
	}
	if err != nil {
		return "", errDriveTokenUnavailable
	}
	if !validDriveBearerToken(token) {
		return "", errDriveInvalidToken
	}
	return token, nil
}

func validDriveBearerToken(tok string) bool {
	if tok == "" || len(tok) > 8192 {
		return false
	}
	for i := 0; i < len(tok); i++ {
		if tok[i] <= 0x20 || tok[i] >= 0x7f {
			return false
		}
	}
	return true
}

func validDriveHTTPSBase(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errDriveInvalidEndpoint
	}
	u.Path = ""
	return u, nil
}

func validDriveUploadSessionURI(raw string, expectedUploadBase *url.URL) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", errDriveInvalidUploadURI
	}
	if !strings.EqualFold(u.Host, expectedUploadBase.Host) {
		return "", errDriveInvalidUploadURI
	}
	if !strings.HasPrefix(u.Path, "/upload/drive/v3/files") {
		return "", errDriveInvalidUploadURI
	}
	return u.String(), nil
}

func validDriveFileID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func newDriveHTTPClient() *http.Client {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.Proxy = nil
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	tr.DialContext = (&net.Dialer{Timeout: 15 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = 15 * time.Second
	tr.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{
		Transport: tr,
		Timeout:   driveBackupHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func safeDriveClient(custom *http.Client) *http.Client {
	if custom == nil {
		return newDriveHTTPClient()
	}
	timeout := custom.Timeout
	if timeout <= 0 {
		timeout = driveBackupHTTPTimeout
	}
	return &http.Client{
		Transport: custom.Transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (s *storage) driveInstallFingerprint(ctx context.Context, backupKey []byte) (string, error) {
	if s == nil || s.db == nil || s.box == nil {
		return "", errDriveBackupNotReady
	}
	if len(backupKey) != 32 {
		return "", errDriveBackupInvalidKey
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, driveBackupMetaSchema); err != nil {
		return "", err
	}
	var sealed []byte
	err = tx.QueryRowContext(ctx, "SELECT content FROM drive_backup_meta WHERE id=?", driveBackupMetaRowID).Scan(&sealed)
	if err == sql.ErrNoRows {
		rawID := make([]byte, 32)
		if _, err = rand.Read(rawID); err != nil {
			return "", err
		}
		defer clear(rawID)
		sealed = s.seal(driveBackupMetaAAD, rawID)
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO drive_backup_meta(id,content,saved) VALUES(?,?,unixepoch())`, driveBackupMetaRowID, sealed); err != nil {
			return "", err
		}
		if err = tx.QueryRowContext(ctx, "SELECT content FROM drive_backup_meta WHERE id=?", driveBackupMetaRowID).Scan(&sealed); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	rawID, err := s.unseal(driveBackupMetaAAD, sealed)
	if err != nil || len(rawID) != 32 {
		return "", errSealed
	}
	defer clear(rawID)
	if err = tx.Commit(); err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, backupKey)
	mac.Write([]byte(driveBackupInstallPrefix))
	mac.Write(rawID)
	sum := mac.Sum(nil)
	defer clear(sum)
	return hex.EncodeToString(sum), nil
}

func createPrivateBackupWorkDir(baseDir string) (string, error) {
	if baseDir == "" || strings.ContainsRune(baseDir, 0) {
		return "", errDriveBackupInvalidDir
	}
	cleanBase := filepath.Clean(baseDir)
	if fi, err := os.Stat(cleanBase); err != nil {
		if !os.IsNotExist(err) {
			return "", errDriveBackupInvalidDir
		}
		if err := os.MkdirAll(cleanBase, 0700); err != nil {
			return "", err
		}
	} else if !fi.IsDir() {
		return "", errDriveBackupInvalidDir
	}
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	workDir := filepath.Join(cleanBase, "drive-backup-"+hex.EncodeToString(suffix[:]))
	if err := os.Mkdir(workDir, 0700); err != nil {
		return "", err
	}
	return workDir, nil
}

func (s *storage) snapshotSQLite(ctx context.Context, snapPath string) error {
	if s == nil || s.db == nil {
		return errDriveBackupNotReady
	}
	if _, err := os.Stat(snapPath); !os.IsNotExist(err) {
		return errors.New("snapshot target already exists")
	}
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", snapPath); err != nil {
		return errors.New("sqlite snapshot failed")
	}
	_ = os.Chmod(snapPath, 0600)
	f, err := os.Open(snapPath)
	if err != nil {
		return errDriveBackupInvalidSnap
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() < 16 {
		return errDriveBackupInvalidSnap
	}
	var magic [16]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil || string(magic[:]) != "SQLite format 3\x00" {
		return errDriveBackupInvalidSnap
	}
	return nil
}

func driveBackupNonce(kind uint32, index uint64) [driveBackupGCMNonceSize]byte {
	var nonce [driveBackupGCMNonceSize]byte
	binary.BigEndian.PutUint32(nonce[0:4], kind)
	binary.BigEndian.PutUint64(nonce[4:12], index)
	return nonce
}

func driveBackupAAD(header []byte, recType byte, index uint64, plainLen uint32) [driveBackupHeaderSize + 1 + 8 + 4]byte {
	var aad [driveBackupHeaderSize + 1 + 8 + 4]byte
	copy(aad[0:driveBackupHeaderSize], header)
	aad[driveBackupHeaderSize] = recType
	binary.BigEndian.PutUint64(aad[driveBackupHeaderSize+1:driveBackupHeaderSize+9], index)
	binary.BigEndian.PutUint32(aad[driveBackupHeaderSize+9:driveBackupHeaderSize+13], plainLen)
	return aad
}

func deriveBackupAEAD(key, salt []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errDriveBackupInvalidKey
	}
	if len(salt) != driveBackupSaltSize {
		return nil, errDriveBackupCorrupt
	}
	subkey, err := hkdf.Key(sha256.New, key, salt, driveBackupHKDFInfo, 32)
	if err != nil {
		return nil, err
	}
	defer clear(subkey)
	block, err := aes.NewCipher(subkey)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

type encryptedSnapshotStats struct {
	plainBytes   int64
	cipherBytes  int64
	cipherSHA256 string
}

// encryptBackupStream encrypts src to dst using streaming 1 MiB AES-256-GCM
// records with a fresh HKDF-SHA256 subkey and an authenticated final footer.
func encryptBackupStream(src io.Reader, dst io.Writer, key []byte) (encryptedSnapshotStats, error) {
	if len(key) != 32 {
		return encryptedSnapshotStats{}, errDriveBackupInvalidKey
	}
	var header [driveBackupHeaderSize]byte
	copy(header[0:8], driveBackupMagic)
	binary.BigEndian.PutUint32(header[8:12], driveBackupVersion)
	binary.BigEndian.PutUint32(header[12:16], driveBackupChunkSize)
	if _, err := rand.Read(header[16:48]); err != nil {
		return encryptedSnapshotStats{}, err
	}
	aead, err := deriveBackupAEAD(key, header[16:48])
	if err != nil {
		return encryptedSnapshotStats{}, err
	}

	cipherHash := sha256.New()
	plainHash := sha256.New()
	out := io.MultiWriter(dst, cipherHash)
	var cipherTotal int64
	writeOut := func(b []byte) error {
		n, err := out.Write(b)
		cipherTotal += int64(n)
		return err
	}
	if err := writeOut(header[:]); err != nil {
		return encryptedSnapshotStats{}, err
	}

	plainBuf := make([]byte, driveBackupChunkSize)
	defer clear(plainBuf)
	ctBuf := make([]byte, 0, int(driveBackupChunkSize)+driveBackupGCMTagSize)
	var frameHdr [driveBackupFrameHdrSize]byte

	var recordCount uint64
	var plainTotal uint64
	for {
		n, err := io.ReadFull(src, plainBuf)
		if n > 0 {
			if recordCount >= driveBackupMaxRecords {
				return encryptedSnapshotStats{}, errors.New("backup exceeds maximum record count")
			}
			chunk := plainBuf[:n]
			plainHash.Write(chunk)
			nonce := driveBackupNonce(driveBackupNonceKindData, recordCount)
			aad := driveBackupAAD(header[:], driveBackupRecordData, recordCount, uint32(n))
			ctBuf = aead.Seal(ctBuf[:0], nonce[:], chunk, aad[:])

			frameHdr[0] = driveBackupRecordData
			binary.BigEndian.PutUint32(frameHdr[1:5], uint32(n))
			if werr := writeOut(frameHdr[:]); werr != nil {
				return encryptedSnapshotStats{}, werr
			}
			if werr := writeOut(ctBuf); werr != nil {
				return encryptedSnapshotStats{}, werr
			}
			plainTotal += uint64(n)
			recordCount++
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return encryptedSnapshotStats{}, err
		}
	}

	var footerPlain [driveBackupFooterSize]byte
	defer clear(footerPlain[:])
	binary.BigEndian.PutUint64(footerPlain[0:8], plainTotal)
	binary.BigEndian.PutUint64(footerPlain[8:16], recordCount)
	plainDigest := plainHash.Sum(nil)
	copy(footerPlain[16:48], plainDigest)

	footerNonce := driveBackupNonce(driveBackupNonceKindFoot, recordCount)
	footerAAD := driveBackupAAD(header[:], driveBackupRecordFooter, recordCount, driveBackupFooterSize)
	footerCT := aead.Seal(ctBuf[:0], footerNonce[:], footerPlain[:], footerAAD[:])

	frameHdr[0] = driveBackupRecordFooter
	binary.BigEndian.PutUint32(frameHdr[1:5], driveBackupFooterSize)
	if err := writeOut(frameHdr[:]); err != nil {
		return encryptedSnapshotStats{}, err
	}
	if err := writeOut(footerCT); err != nil {
		return encryptedSnapshotStats{}, err
	}

	return encryptedSnapshotStats{
		plainBytes:   int64(plainTotal),
		cipherBytes:  cipherTotal,
		cipherSHA256: hex.EncodeToString(cipherHash.Sum(nil)),
	}, nil
}

// decryptBackupStream decrypts and verifies an MCB1 stream into dst.
// Callers restoring to disk MUST write to a temporary file and rename only
// after decryptBackupStream returns nil.
func decryptBackupStream(src io.Reader, dst io.Writer, key []byte) (int64, error) {
	if len(key) != 32 {
		return 0, errDriveBackupInvalidKey
	}
	var header [driveBackupHeaderSize]byte
	if _, err := io.ReadFull(src, header[:]); err != nil {
		return 0, errDriveBackupCorrupt
	}
	if string(header[0:8]) != driveBackupMagic {
		return 0, errDriveBackupCorrupt
	}
	if binary.BigEndian.Uint32(header[8:12]) != driveBackupVersion {
		return 0, errDriveBackupCorrupt
	}
	chunkSize := binary.BigEndian.Uint32(header[12:16])
	if chunkSize != driveBackupChunkSize {
		return 0, errDriveBackupCorrupt
	}
	aead, err := deriveBackupAEAD(key, header[16:48])
	if err != nil {
		return 0, errDriveBackupCorrupt
	}

	ctBuf := make([]byte, int(chunkSize)+driveBackupGCMTagSize)
	ptBuf := make([]byte, 0, int(chunkSize))
	defer clear(ptBuf[:cap(ptBuf)])
	var frameHdr [driveBackupFrameHdrSize]byte

	plainHash := sha256.New()
	var recordCount uint64
	var plainTotal uint64
	sawShort := false

	for {
		if _, err := io.ReadFull(src, frameHdr[:]); err != nil {
			return 0, errDriveBackupCorrupt
		}
		recType := frameHdr[0]
		plen := binary.BigEndian.Uint32(frameHdr[1:5])

		switch recType {
		case driveBackupRecordData:
			if sawShort || plen == 0 || plen > chunkSize || recordCount >= driveBackupMaxRecords {
				return 0, errDriveBackupCorrupt
			}
			ctSlice := ctBuf[:int(plen)+driveBackupGCMTagSize]
			if _, err := io.ReadFull(src, ctSlice); err != nil {
				return 0, errDriveBackupCorrupt
			}
			nonce := driveBackupNonce(driveBackupNonceKindData, recordCount)
			aad := driveBackupAAD(header[:], driveBackupRecordData, recordCount, plen)
			pt, err := aead.Open(ptBuf[:0], nonce[:], ctSlice, aad[:])
			if err != nil || uint32(len(pt)) != plen {
				return 0, errDriveBackupCorrupt
			}
			plainHash.Write(pt)
			if _, err := dst.Write(pt); err != nil {
				return 0, err
			}
			plainTotal += uint64(len(pt))
			recordCount++
			if plen < chunkSize {
				sawShort = true
			}

		case driveBackupRecordFooter:
			if plen != driveBackupFooterSize {
				return 0, errDriveBackupCorrupt
			}
			ctSlice := ctBuf[:driveBackupFooterSize+driveBackupGCMTagSize]
			if _, err := io.ReadFull(src, ctSlice); err != nil {
				return 0, errDriveBackupCorrupt
			}
			nonce := driveBackupNonce(driveBackupNonceKindFoot, recordCount)
			aad := driveBackupAAD(header[:], driveBackupRecordFooter, recordCount, driveBackupFooterSize)
			footerPlain, err := aead.Open(ptBuf[:0], nonce[:], ctSlice, aad[:])
			if err != nil || len(footerPlain) != driveBackupFooterSize {
				return 0, errDriveBackupCorrupt
			}
			expPlainBytes := binary.BigEndian.Uint64(footerPlain[0:8])
			expRecordCount := binary.BigEndian.Uint64(footerPlain[8:16])
			expDigest := footerPlain[16:48]
			gotDigest := plainHash.Sum(nil)
			if expRecordCount != recordCount || expPlainBytes != plainTotal || subtle.ConstantTimeCompare(gotDigest, expDigest) != 1 {
				return 0, errDriveBackupCorrupt
			}
			var trail [1]byte
			n, err := src.Read(trail[:])
			if n != 0 || err != io.EOF {
				return 0, errDriveBackupCorrupt
			}
			return int64(plainTotal), nil

		default:
			return 0, errDriveBackupCorrupt
		}
	}
}

func encryptSnapshotFile(snapPath, encPath string, key []byte) (encryptedSnapshotStats, error) {
	in, err := os.Open(snapPath)
	if err != nil {
		return encryptedSnapshotStats{}, err
	}
	defer in.Close()
	out, err := os.OpenFile(encPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return encryptedSnapshotStats{}, err
	}
	stats, encErr := encryptBackupStream(in, out, key)
	syncErr := out.Sync()
	closeErr := out.Close()
	if encErr != nil {
		_ = os.Remove(encPath)
		return encryptedSnapshotStats{}, encErr
	}
	if syncErr != nil {
		_ = os.Remove(encPath)
		return encryptedSnapshotStats{}, syncErr
	}
	if closeErr != nil {
		_ = os.Remove(encPath)
		return encryptedSnapshotStats{}, closeErr
	}
	return stats, nil
}

// restoreBackupFile decrypts and verifies srcPath atomically into dstPath.
// Partial or unverified output is never left at dstPath.
func restoreBackupFile(srcPath, dstPath string, key []byte, overwrite bool) (int64, error) {
	if len(key) != 32 {
		return 0, errDriveBackupInvalidKey
	}
	if srcPath == "" || dstPath == "" {
		return 0, errors.New("source and destination paths are required")
	}
	if !overwrite {
		if _, err := os.Stat(dstPath); err == nil {
			return 0, errors.New("destination file already exists (pass -force to overwrite)")
		} else if !os.IsNotExist(err) {
			return 0, err
		}
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return 0, err
	}
	defer src.Close()

	dstDir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dstDir, 0700); err != nil {
		return 0, err
	}
	var rnd [12]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return 0, err
	}
	tmpPath := filepath.Join(dstDir, ".restore-"+hex.EncodeToString(rnd[:])+".tmp")
	tmp, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	n, err := decryptBackupStream(src, tmp, key)
	if err != nil {
		cleanup()
		return 0, err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	return n, nil
}

func loadHexBackupKeyFile(path string) ([]byte, error) {
	if path == "" {
		return nil, errDriveBackupInvalidKey
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	key, err := hex.DecodeString(string(bytes.TrimSpace(raw)))
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, errDriveBackupInvalidKey
	}
	return key, nil
}

// runDriveBackupRestoreCLI is an offline restore and verification CLI helper.
// Keys are loaded only from -key-file (64 hex chars), never from argv.
func runDriveBackupRestoreCLI(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("restore-backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	inPath := fs.String("in", "", "Path to encrypted .mcb1 backup file")
	outPath := fs.String("out", "", "Path to write restored SQLite database")
	keyFile := fs.String("key-file", "", "Path to 32-byte hex backup key file")
	verifyOnly := fs.Bool("verify-only", false, "Verify encrypted backup without writing output")
	force := fs.Bool("force", false, "Overwrite existing output file")
	showREADME := fs.Bool("readme", false, "Print binary format README and Python recovery script")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showREADME {
		_, err := io.WriteString(stdout, driveBackupFormatREADME)
		return err
	}
	if *inPath == "" || *keyFile == "" || (!*verifyOnly && *outPath == "") {
		return errors.New("required flags: -in, -key-file, and either -out or -verify-only (or -readme)")
	}
	key, err := loadHexBackupKeyFile(*keyFile)
	if err != nil {
		return err
	}
	defer clear(key)

	if *verifyOnly {
		f, err := os.Open(*inPath)
		if err != nil {
			return err
		}
		defer f.Close()
		n, err := decryptBackupStream(f, io.Discard, key)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "verified %d plaintext bytes\n", n)
		return err
	}
	n, err := restoreBackupFile(*inPath, *outPath, key, *force)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "restored %d plaintext bytes\n", n)
	return err
}

type driveFileMetadata struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Size           string            `json:"size"`
	SHA256Checksum string            `json:"sha256Checksum"`
	Trashed        bool              `json:"trashed"`
	CreatedTime    string            `json:"createdTime"`
	AppProperties  map[string]string `json:"appProperties"`
}

type driveFileListResponse struct {
	NextPageToken string              `json:"nextPageToken"`
	Files         []driveFileMetadata `json:"files"`
}

const driveFileFields = "id,name,size,sha256Checksum,trashed,createdTime,appProperties"

type driveBackupClient struct {
	apiBase    *url.URL
	uploadBase *url.URL
	httpClient *http.Client
	token      string
	chunkSize  int
}

func newDriveBackupClient(cfg driveBackupConfig, token string) (*driveBackupClient, error) {
	if !validDriveBearerToken(token) {
		return nil, errDriveInvalidToken
	}
	apiBase, err := validDriveHTTPSBase(cfg.apiBaseURL)
	if err != nil {
		return nil, err
	}
	uploadBase, err := validDriveHTTPSBase(cfg.uploadBaseURL)
	if err != nil {
		return nil, err
	}
	chunk := cfg.uploadChunk
	if chunk <= 0 {
		chunk = driveUploadChunkSize
	}
	if chunk%(256<<10) != 0 {
		return nil, errors.New("drive upload chunk size must be a multiple of 256 KiB")
	}
	return &driveBackupClient{
		apiBase:    apiBase,
		uploadBase: uploadBase,
		httpClient: safeDriveClient(cfg.client),
		token:      token,
		chunkSize:  chunk,
	}, nil
}

func sanitizeDriveHTTPError(op string, err error) error {
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("drive %s canceled", op)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("drive %s timed out", op)
	}
	return fmt.Errorf("drive %s request failed", op)
}

func drainAndClose(r io.ReadCloser) {
	if r == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(r, driveMaxResponseBody))
	_ = r.Close()
}

func (c *driveBackupClient) doJSON(ctx context.Context, method, targetURL string, reqBody []byte, dst any, op string) error {
	var body io.Reader
	if reqBody != nil {
		body = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, body)
	if err != nil {
		return fmt.Errorf("drive %s request build failed", op)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return sanitizeDriveHTTPError(op, err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return errDriveRedirectDenied
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("drive %s failed with status %d", op, resp.StatusCode)
	}
	if dst == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, driveMaxResponseBody))
	if err != nil {
		return fmt.Errorf("drive %s response read failed", op)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("drive %s response decode failed", op)
	}
	return nil
}

func (c *driveBackupClient) initiateResumableUpload(ctx context.Context, fileName string, totalBytes int64, props map[string]string) (string, error) {
	payload, err := json.Marshal(struct {
		Name          string            `json:"name"`
		MimeType      string            `json:"mimeType"`
		AppProperties map[string]string `json:"appProperties"`
	}{
		Name:          fileName,
		MimeType:      "application/octet-stream",
		AppProperties: props,
	})
	if err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("uploadType", "resumable")
	q.Set("fields", driveFileFields)
	initURL := c.uploadBase.String() + "/upload/drive/v3/files?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, initURL, bytes.NewReader(payload))
	if err != nil {
		return "", errors.New("drive upload init request failed")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	req.Header.Set("X-Upload-Content-Type", "application/octet-stream")
	req.Header.Set("X-Upload-Content-Length", strconv.FormatInt(totalBytes, 10))

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", sanitizeDriveHTTPError("upload init", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "", errDriveRedirectDenied
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("drive upload init failed with status %d", resp.StatusCode)
	}
	return validDriveUploadSessionURI(resp.Header.Get("Location"), c.uploadBase)
}

func parseDriveCommittedEnd(rangeHeader string, offset, chunkEnd int64) (int64, error) {
	if strings.TrimSpace(rangeHeader) == "" {
		return 0, errors.New("missing drive range header on incomplete upload")
	}
	rest, ok := strings.CutPrefix(strings.TrimSpace(rangeHeader), "bytes=")
	if !ok {
		return 0, errors.New("invalid drive range header")
	}
	startStr, endStr, ok := strings.Cut(rest, "-")
	if !ok {
		return 0, errors.New("invalid drive range header")
	}
	start, err1 := strconv.ParseInt(startStr, 10, 64)
	end, err2 := strconv.ParseInt(endStr, 10, 64)
	if err1 != nil || err2 != nil || start != 0 || end < 0 || end < offset-1 || end > chunkEnd {
		return 0, errors.New("invalid drive committed range")
	}
	return end, nil
}

func (c *driveBackupClient) uploadResumableFile(ctx context.Context, sessionURI, encPath string, totalBytes int64) (driveFileMetadata, error) {
	if totalBytes <= 0 {
		return driveFileMetadata{}, errDriveBackupCorrupt
	}
	f, err := os.Open(encPath)
	if err != nil {
		return driveFileMetadata{}, err
	}
	defer f.Close()

	buf := make([]byte, c.chunkSize)
	var offset int64
	maxSteps := int(totalBytes/int64(c.chunkSize)) + 1 + driveMaxChunkStepsExtra

	for step := 0; step < maxSteps && offset < totalBytes; step++ {
		want := int64(c.chunkSize)
		if rem := totalBytes - offset; rem < want {
			want = rem
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return driveFileMetadata{}, err
		}
		chunk := buf[:want]
		if _, err := io.ReadFull(f, chunk); err != nil {
			return driveFileMetadata{}, err
		}
		chunkEnd := offset + want - 1
		isFinal := chunkEnd+1 == totalBytes

		req, err := http.NewRequestWithContext(ctx, http.MethodPut, sessionURI, bytes.NewReader(chunk))
		if err != nil {
			return driveFileMetadata{}, errors.New("drive upload chunk request failed")
		}
		req.ContentLength = want
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, chunkEnd, totalBytes))

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return driveFileMetadata{}, sanitizeDriveHTTPError("upload chunk", err)
		}

		if resp.StatusCode == http.StatusPermanentRedirect {
			rangeHdr := resp.Header.Get("Range")
			drainAndClose(resp.Body)
			if isFinal {
				return driveFileMetadata{}, errors.New("drive upload incomplete on final chunk")
			}
			committedEnd, err := parseDriveCommittedEnd(rangeHdr, offset, chunkEnd)
			if err != nil {
				return driveFileMetadata{}, err
			}
			offset = committedEnd + 1
			continue
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			drainAndClose(resp.Body)
			return driveFileMetadata{}, errDriveRedirectDenied
		}
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
			raw, rerr := io.ReadAll(io.LimitReader(resp.Body, driveMaxResponseBody))
			drainAndClose(resp.Body)
			if !isFinal {
				return driveFileMetadata{}, errors.New("drive upload completed early")
			}
			if rerr != nil {
				return driveFileMetadata{}, errors.New("drive upload response read failed")
			}
			var meta driveFileMetadata
			if err := json.Unmarshal(raw, &meta); err != nil {
				return driveFileMetadata{}, errors.New("drive upload response decode failed")
			}
			if !validDriveFileID(meta.ID) {
				return driveFileMetadata{}, errDriveInvalidFileID
			}
			return meta, nil
		}
		status := resp.StatusCode
		drainAndClose(resp.Body)
		return driveFileMetadata{}, fmt.Errorf("drive upload chunk failed with status %d", status)
	}
	return driveFileMetadata{}, errors.New("drive upload exceeded step limit")
}

func (c *driveBackupClient) getFileMetadata(ctx context.Context, fileID string) (driveFileMetadata, error) {
	if !validDriveFileID(fileID) {
		return driveFileMetadata{}, errDriveInvalidFileID
	}
	q := url.Values{}
	q.Set("fields", driveFileFields)
	target := c.apiBase.String() + "/drive/v3/files/" + url.PathEscape(fileID) + "?" + q.Encode()
	var meta driveFileMetadata
	if err := c.doJSON(ctx, http.MethodGet, target, nil, &meta, "get"); err != nil {
		return driveFileMetadata{}, err
	}
	if !validDriveFileID(meta.ID) {
		return driveFileMetadata{}, errDriveInvalidFileID
	}
	return meta, nil
}

func (c *driveBackupClient) listInstallBackups(ctx context.Context, installFingerprint string) ([]driveFileMetadata, error) {
	query := fmt.Sprintf(
		"trashed = false and appProperties has { key='%s' and value='%s' } and appProperties has { key='%s' and value='%s' } and appProperties has { key='%s' and value='%s' }",
		driveBackupAppPropApp, driveBackupAppValue,
		driveBackupAppPropKind, driveBackupKindValue,
		driveBackupAppPropInst, installFingerprint,
	)
	var all []driveFileMetadata
	pageToken := ""
	for page := 0; page < driveMaxListPages; page++ {
		q := url.Values{}
		q.Set("q", query)
		q.Set("spaces", "drive")
		q.Set("orderBy", "createdTime desc")
		q.Set("pageSize", "100")
		q.Set("fields", "nextPageToken,files("+driveFileFields+")")
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		target := c.apiBase.String() + "/drive/v3/files?" + q.Encode()
		var resp driveFileListResponse
		if err := c.doJSON(ctx, http.MethodGet, target, nil, &resp, "list"); err != nil {
			return nil, err
		}
		all = append(all, resp.Files...)
		if resp.NextPageToken == "" {
			return all, nil
		}
		pageToken = resp.NextPageToken
	}
	return all, nil
}

func (c *driveBackupClient) trashFile(ctx context.Context, fileID string) error {
	if !validDriveFileID(fileID) {
		return errDriveInvalidFileID
	}
	q := url.Values{}
	q.Set("fields", "id,trashed")
	target := c.apiBase.String() + "/drive/v3/files/" + url.PathEscape(fileID) + "?" + q.Encode()
	var res struct {
		ID      string `json:"id"`
		Trashed bool   `json:"trashed"`
	}
	if err := c.doJSON(ctx, http.MethodPatch, target, []byte(`{"trashed":true}`), &res, "trash"); err != nil {
		return err
	}
	if res.ID != fileID || !res.Trashed {
		return errors.New("drive trash verification failed")
	}
	return nil
}

func isVerifiedInstallBackup(meta driveFileMetadata, installFingerprint string) bool {
	if !validDriveFileID(meta.ID) || meta.Trashed {
		return false
	}
	size, err := strconv.ParseInt(meta.Size, 10, 64)
	if err != nil || size <= 0 {
		return false
	}
	props := meta.AppProperties
	if props == nil {
		return false
	}
	if props[driveBackupAppPropApp] != driveBackupAppValue ||
		props[driveBackupAppPropKind] != driveBackupKindValue ||
		props[driveBackupAppPropFormat] != driveBackupFormatValue ||
		props[driveBackupAppPropInst] != installFingerprint ||
		props[driveBackupAppPropSnap] == "" {
		return false
	}
	expectedSHA := props[driveBackupAppPropSHA256]
	if len(expectedSHA) != 64 || !strings.EqualFold(meta.SHA256Checksum, expectedSHA) {
		return false
	}
	return true
}

func verifyUploadedBackup(meta driveFileMetadata, expectedID, installFingerprint, snapshotID string, stats encryptedSnapshotStats) error {
	if meta.ID != expectedID || !isVerifiedInstallBackup(meta, installFingerprint) {
		return errDriveVerifyFailed
	}
	size, err := strconv.ParseInt(meta.Size, 10, 64)
	if err != nil || size != stats.cipherBytes {
		return errDriveVerifyFailed
	}
	if meta.AppProperties[driveBackupAppPropSnap] != snapshotID {
		return errDriveVerifyFailed
	}
	if meta.AppProperties[driveBackupAppPropPlain] != strconv.FormatInt(stats.plainBytes, 10) {
		return errDriveVerifyFailed
	}
	if !strings.EqualFold(meta.AppProperties[driveBackupAppPropSHA256], stats.cipherSHA256) {
		return errDriveVerifyFailed
	}
	if !strings.EqualFold(meta.SHA256Checksum, stats.cipherSHA256) {
		return errDriveVerifyFailed
	}
	return nil
}

func selectBackupsToTrash(listed []driveFileMetadata, newestVerified driveFileMetadata, installFingerprint string, keep int) []driveFileMetadata {
	if keep < 1 {
		keep = 1
	}
	byID := make(map[string]driveFileMetadata, len(listed)+1)
	for _, f := range listed {
		if isVerifiedInstallBackup(f, installFingerprint) {
			byID[f.ID] = f
		}
	}
	byID[newestVerified.ID] = newestVerified

	verified := make([]driveFileMetadata, 0, len(byID))
	for _, f := range byID {
		verified = append(verified, f)
	}
	parseTime := func(raw string) time.Time {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			t, _ = time.Parse(time.RFC3339, raw)
		}
		return t
	}
	sort.Slice(verified, func(i, j int) bool {
		if verified[i].ID == newestVerified.ID {
			return true
		}
		if verified[j].ID == newestVerified.ID {
			return false
		}
		ti, tj := parseTime(verified[i].CreatedTime), parseTime(verified[j].CreatedTime)
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return verified[i].ID > verified[j].ID
	})
	if len(verified) <= keep {
		return nil
	}
	var excess []driveFileMetadata
	for _, f := range verified[keep:] {
		if f.ID == newestVerified.ID {
			continue
		}
		excess = append(excess, f)
	}
	return excess
}

// backupOnce creates an encrypted SQLite snapshot in a private random
// subdirectory of dir, uploads it to Google Drive via resumable upload under
// drive.file scope, verifies the uploaded object, and moves verified backups
// from this install older than the latest three to Drive trash.
// Returns the verified uploaded ciphertext size in bytes.
func (s *relay) backupOnce(ctx context.Context, key []byte, dir string) (int64, error) {
	return s.backupOnceWithConfig(ctx, key, dir, driveBackupConfigFor(s))
}

func (s *relay) backupOnceWithConfig(ctx context.Context, key []byte, dir string, cfg driveBackupConfig) (int64, error) {
	if s == nil || s.store == nil || s.store.db == nil || s.store.box == nil {
		return 0, errDriveBackupNotReady
	}
	if len(key) != 32 {
		return 0, errDriveBackupInvalidKey
	}
	if dir == "" || strings.ContainsRune(dir, 0) {
		return 0, errDriveBackupInvalidDir
	}

	unlock := acquireDriveBackupLock(s.store)
	defer unlock()

	token, err := s.resolveDriveToken(ctx, cfg)
	if err != nil {
		return 0, err
	}
	client, err := newDriveBackupClient(cfg, token)
	if err != nil {
		return 0, err
	}

	installFingerprint, err := s.store.driveInstallFingerprint(ctx, key)
	if err != nil {
		return 0, err
	}

	workDir, err := createPrivateBackupWorkDir(dir)
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(workDir)

	snapPath := filepath.Join(workDir, "snapshot.sqlite")
	encPath := filepath.Join(workDir, "snapshot.mcb1")

	if err := s.store.snapshotSQLite(ctx, snapPath); err != nil {
		return 0, err
	}
	stats, err := encryptSnapshotFile(snapPath, encPath, key)
	_ = os.Remove(snapPath)
	if err != nil {
		return 0, err
	}

	var snapRand [16]byte
	if _, err := rand.Read(snapRand[:]); err != nil {
		return 0, err
	}
	snapshotID := hex.EncodeToString(snapRand[:])

	nowFn := cfg.now
	if nowFn == nil {
		nowFn = time.Now
	}
	fileName := fmt.Sprintf("mailcraft-backup-%s-%s.mcb1", nowFn().UTC().Format("20060102T150405Z"), snapshotID[:12])
	props := map[string]string{
		driveBackupAppPropApp:    driveBackupAppValue,
		driveBackupAppPropKind:   driveBackupKindValue,
		driveBackupAppPropFormat: driveBackupFormatValue,
		driveBackupAppPropInst:   installFingerprint,
		driveBackupAppPropSnap:   snapshotID,
		driveBackupAppPropPlain:  strconv.FormatInt(stats.plainBytes, 10),
		driveBackupAppPropSHA256: stats.cipherSHA256,
	}

	sessionURI, err := client.initiateResumableUpload(ctx, fileName, stats.cipherBytes, props)
	if err != nil {
		return 0, err
	}
	uploaded, err := client.uploadResumableFile(ctx, sessionURI, encPath, stats.cipherBytes)
	_ = os.Remove(encPath)
	if err != nil {
		return 0, err
	}
	verified, err := client.getFileMetadata(ctx, uploaded.ID)
	if err != nil {
		return 0, err
	}
	if err := verifyUploadedBackup(verified, uploaded.ID, installFingerprint, snapshotID, stats); err != nil {
		return 0, err
	}

	listed, err := client.listInstallBackups(ctx, installFingerprint)
	if err != nil {
		return 0, err
	}
	for _, old := range selectBackupsToTrash(listed, verified, installFingerprint, driveBackupRetentionKeep) {
		if err := client.trashFile(ctx, old.ID); err != nil {
			return 0, err
		}
	}
	return stats.cipherBytes, nil
}
