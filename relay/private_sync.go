// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	privateSyncVersion       = 1
	privateSyncMaxKeys       = 12
	privateSyncKeyTTL        = 30 * time.Minute
	privateSyncMaxSkew       = 60 * time.Second
	privateSyncMaxSeen       = 4096
	privateSyncMaxMessages   = 1 << 20
	privateSyncMaxHandshake  = 4 << 10
	privateSyncMaxHeaderJSON = 8 << 10
	privateSyncMaxHeaderB64  = 12 << 10
	privateSyncMaxHeaders    = 32
	privateSyncMaxHeaderKey  = 64
	privateSyncMaxHeaderVal  = 2048
	privateSyncMaxMailbox    = 64 << 20
	privateSyncMaxPrefs      = 2 << 20
	privateSyncNonceSize     = 12
	privateSyncTagSize       = 16
	privateSyncPubKeySize    = 65
	privateSyncHeaderName    = "X-Mail-Private"
	privateSyncBodyHeader    = "X-Mail-Private-Body"
	privateSyncRekeyHeader   = "X-Mail-Private-Rekey"
	privateSyncInfoC2S       = "mailcraft-private-sync-v1:c2s"
	privateSyncInfoS2C       = "mailcraft-private-sync-v1:s2c"
)

var (
	privateNow                = time.Now
	errPrivateRespTooLarge    = errors.New("private sync response too large")
	errPrivateMalformedHeader = errors.New("malformed private sync header")
	errPrivateMalformedFrame  = errors.New("malformed private sync frame")
)

type privateChannel struct {
	mu   sync.Mutex
	keys map[string]*privateKey
}

type privateKey struct {
	id        string
	c2s       cipher.AEAD
	s2c       cipher.AEAD
	created   time.Time
	lastUsed  time.Time
	expiresAt time.Time
	messages  uint64
	seen      map[[16]byte]int64
}

type privateHandshakeRequest struct {
	V               int    `json:"v"`
	ClientPublicKey string `json:"clientPublicKey"`
}

type privateHandshakeResponse struct {
	V               int    `json:"v"`
	KeyID           string `json:"keyId"`
	SessionID       string `json:"sessionId"`
	ServerPublicKey string `json:"serverPublicKey"`
	ServerTime      int64  `json:"serverTime"`
	ExpiresIn       int64  `json:"expiresIn"`
}

type privateEnvelopeMeta struct {
	version int
	keyID   string
	reqID   string
	reqRaw  [16]byte
	ts      int64
	nonce   [privateSyncNonceSize]byte
}

func (s *relay) privateSync(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery != "" {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	if r.URL.Path == "/session/private" {
		s.privateSyncHandshake(w, r)
		return
	}
	maxDoc, ok := privateSyncDocLimit(r.URL.Path)
	if !ok || next == nil {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("X-Personal-Mail") != "1" || (r.Method != http.MethodGet && r.Header.Get("Origin") != s.origin) {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	entry, cookieOK := s.privateSyncSession(r)
	if !cookieOK {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	hasEnvelope := len(r.Header.Values(privateSyncHeaderName)) > 0 || len(r.Header.Values(privateSyncBodyHeader)) > 0
	if entry == nil {
		if s.verifier != nil {
			http.Error(w, "Locked", http.StatusUnauthorized)
			return
		}
		if hasEnvelope {
			http.Error(w, "Access denied", http.StatusForbidden)
			return
		}
		next(w, r)
		return
	}

	s.owners.mu.Lock()
	ch := entry.channel
	sessionID := entry.id
	s.owners.mu.Unlock()

	if !hasEnvelope {
		if ch != nil {
			http.Error(w, "Private sync required for this session", http.StatusForbidden)
			return
		}
		next(w, r)
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodPatch {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	meta, err := parsePrivateMeta(r.Header)
	if err != nil {
		http.Error(w, "Invalid private sync header", http.StatusBadRequest)
		return
	}

	now := privateNow()
	key, rekey := lookupPrivateKey(ch, meta.keyID, now)
	if rekey {
		w.Header().Set(privateSyncRekeyHeader, "1")
		http.Error(w, "Private sync key expired", http.StatusUnauthorized)
		return
	}

	nowMs := now.UnixMilli()
	skewMs := privateSyncMaxSkew.Milliseconds()
	if meta.ts < nowMs-skewMs || meta.ts > nowMs+skewMs {
		http.Error(w, "Private sync request expired", http.StatusForbidden)
		return
	}

	if checkPrivateReplay(ch, key, meta.reqRaw, nowMs) {
		http.Error(w, "Private sync replay detected", http.StatusForbidden)
		return
	}

	ciphertext, status := readPrivateRequestCiphertext(w, r, maxDoc)
	if status != 0 {
		http.Error(w, http.StatusText(status), status)
		return
	}

	reqAAD := privateAAD("req", sessionID, meta.keyID, meta.reqID, meta.ts, r.Method, r.URL.Path, 0)
	plaintext, err := key.c2s.Open(nil, meta.nonce[:], ciphertext, reqAAD)
	if err != nil {
		http.Error(w, "Invalid private sync payload", http.StatusBadRequest)
		return
	}

	innerHeaders, innerBody, err := unpackPrivateFrame(plaintext, r.Method == http.MethodGet, maxDoc)
	if err != nil {
		http.Error(w, "Invalid private sync payload", http.StatusBadRequest)
		return
	}

	switch recordPrivateReplay(ch, key, meta.reqRaw, meta.ts+2*skewMs, now) {
	case privateReplayOK:
	case privateReplayDuplicate:
		http.Error(w, "Private sync replay detected", http.StatusForbidden)
		return
	case privateReplayFull:
		http.Error(w, "Busy", http.StatusTooManyRequests)
		return
	case privateReplayRekey:
		w.Header().Set(privateSyncRekeyHeader, "1")
		http.Error(w, "Private sync key expired", http.StatusUnauthorized)
		return
	}

	innerReq, err := buildPrivateInnerRequest(r, innerHeaders, innerBody)
	if err != nil {
		http.Error(w, "Invalid private sync headers", http.StatusBadRequest)
		return
	}

	rec := newPrivateResponseRecorder(w.Header(), maxDoc)
	next(rec, innerReq)
	if rec.overflow {
		http.Error(w, "Response too large", http.StatusServiceUnavailable)
		return
	}
	respStatus := rec.status
	if respStatus == 0 {
		respStatus = http.StatusOK
	}
	if respStatus < 200 || respStatus > 599 {
		http.Error(w, "Invalid upstream response", http.StatusBadGateway)
		return
	}

	bodyless := respStatus == http.StatusNoContent || respStatus == http.StatusResetContent || respStatus == http.StatusNotModified
	respBody := rec.body.Bytes()
	if bodyless && len(respBody) > 0 {
		http.Error(w, "Invalid upstream response", http.StatusBadGateway)
		return
	}

	respFrame, err := packPrivateFrame(collectPrivateResponseHeaders(rec.header), respBody)
	if err != nil {
		http.Error(w, "Unable to encode response", http.StatusInternalServerError)
		return
	}

	var respNonce [privateSyncNonceSize]byte
	if _, err := rand.Read(respNonce[:]); err != nil {
		http.Error(w, "Unable to encrypt response", http.StatusInternalServerError)
		return
	}
	respTs := privateNow().UnixMilli()
	respAAD := privateAAD("res", sessionID, meta.keyID, meta.reqID, respTs, r.Method, r.URL.Path, respStatus)
	sealed := key.s2c.Seal(nil, respNonce[:], respFrame, respAAD)

	outMeta := formatPrivateMeta(meta.keyID, meta.reqID, respTs, respNonce)
	cleanPrivateOuterHeaders(w.Header())
	w.Header().Set(privateSyncHeaderName, outMeta)
	if bodyless {
		encoded := base64.RawURLEncoding.EncodeToString(sealed)
		if len(encoded) > privateSyncMaxHeaderB64 {
			http.Error(w, "Response metadata too large", http.StatusInternalServerError)
			return
		}
		w.Header().Set(privateSyncBodyHeader, encoded)
		w.WriteHeader(respStatus)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(respStatus)
	_, _ = w.Write(sealed)
}

func (s *relay) privateSyncHandshake(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("X-Personal-Mail") != "1" || r.Header.Get("Origin") != s.origin {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}

	cookieDigest, entry, cookieOK := s.privateSyncSessionWithKey(r)
	if !cookieOK || entry == nil {
		if s.verifier != nil {
			http.Error(w, "Locked", http.StatusUnauthorized)
		} else {
			http.Error(w, "Access denied", http.StatusForbidden)
		}
		return
	}
	if generation := r.Header.Get("X-Mail-Session"); generation != "" && generation != entry.id {
		http.Error(w, "Session changed", http.StatusConflict)
		return
	}
	sessionID := entry.id

	var req privateHandshakeRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, privateSyncMaxHandshake))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF {
		http.Error(w, "Invalid private sync handshake", http.StatusBadRequest)
		return
	}
	if req.V != privateSyncVersion {
		http.Error(w, "Unsupported private sync version", http.StatusBadRequest)
		return
	}
	clientPubRaw, err := base64.RawURLEncoding.DecodeString(req.ClientPublicKey)
	if err != nil || len(clientPubRaw) != privateSyncPubKeySize || clientPubRaw[0] != 0x04 {
		http.Error(w, "Invalid client public key", http.StatusBadRequest)
		return
	}
	clientPub, err := ecdh.P256().NewPublicKey(clientPubRaw)
	if err != nil {
		http.Error(w, "Invalid client public key", http.StatusBadRequest)
		return
	}

	serverPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		http.Error(w, "Unable to negotiate key", http.StatusInternalServerError)
		return
	}
	shared, err := serverPriv.ECDH(clientPub)
	if err != nil {
		http.Error(w, "Unable to negotiate key", http.StatusBadRequest)
		return
	}
	defer clear(shared)

	var kidRaw [16]byte
	if _, err := rand.Read(kidRaw[:]); err != nil {
		http.Error(w, "Unable to negotiate key", http.StatusInternalServerError)
		return
	}
	keyID := hex.EncodeToString(kidRaw[:])
	serverPubRaw := serverPriv.PublicKey().Bytes()

	c2s, s2c, err := derivePrivateAEADs(shared, s.origin, sessionID, keyID, clientPubRaw, serverPubRaw)
	if err != nil {
		http.Error(w, "Unable to negotiate key", http.StatusInternalServerError)
		return
	}

	now := privateNow()
	s.owners.mu.Lock()
	active := s.owners.active[cookieDigest]
	if active == nil || active != entry || !now.Before(active.until) {
		if active != nil && !now.Before(active.until) {
			s.owners.revoke(cookieDigest)
		}
		s.owners.mu.Unlock()
		http.Error(w, "Locked", http.StatusUnauthorized)
		return
	}
	if active.channel == nil {
		active.channel = &privateChannel{keys: make(map[string]*privateKey)}
	}
	ch := active.channel
	s.owners.mu.Unlock()

	ch.mu.Lock()
	if ch.keys == nil {
		ch.keys = make(map[string]*privateKey)
	}
	for id, k := range ch.keys {
		if !now.Before(k.expiresAt) || k.messages >= privateSyncMaxMessages {
			delete(ch.keys, id)
		}
	}
	for len(ch.keys) >= privateSyncMaxKeys {
		var oldestID string
		var oldest *privateKey
		for id, k := range ch.keys {
			if oldest == nil || k.lastUsed.Before(oldest.lastUsed) || (k.lastUsed.Equal(oldest.lastUsed) && k.created.Before(oldest.created)) {
				oldestID, oldest = id, k
			}
		}
		if oldest == nil {
			break
		}
		delete(ch.keys, oldestID)
	}
	ch.keys[keyID] = &privateKey{
		id:        keyID,
		c2s:       c2s,
		s2c:       s2c,
		created:   now,
		lastUsed:  now,
		expiresAt: now.Add(privateSyncKeyTTL),
		seen:      make(map[[16]byte]int64),
	}
	ch.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(privateHandshakeResponse{
		V:               privateSyncVersion,
		KeyID:           keyID,
		SessionID:       sessionID,
		ServerPublicKey: base64.RawURLEncoding.EncodeToString(serverPubRaw),
		ServerTime:      now.UnixMilli(),
		ExpiresIn:       int64(privateSyncKeyTTL / time.Second),
	})
}

func (s *relay) privateSyncSession(r *http.Request) (*ownerSession, bool) {
	_, entry, ok := s.privateSyncSessionWithKey(r)
	return entry, ok
}

func (s *relay) privateSyncSessionWithKey(r *http.Request) ([32]byte, *ownerSession, bool) {
	cookie, err := r.Cookie(s.cookie("").Name)
	if err != nil || cookie.Value == "" {
		return [32]byte{}, nil, false
	}
	if s.verifier == nil {
		if !equal(cookie.Value, s.session) {
			return [32]byte{}, nil, false
		}
		return [32]byte{}, nil, true
	}
	digest := sha256.Sum256([]byte(cookie.Value))
	now := privateNow()
	s.owners.mu.Lock()
	defer s.owners.mu.Unlock()
	entry := s.owners.active[digest]
	if entry != nil && !now.Before(entry.until) {
		s.owners.revoke(digest)
		entry = nil
	}
	if entry == nil {
		return digest, nil, true
	}
	return digest, entry, true
}

func privateSyncDocLimit(path string) (int64, bool) {
	switch path {
	case "/store/mailbox":
		return privateSyncMaxMailbox, true
	case "/store/preferences":
		return privateSyncMaxPrefs, true
	default:
		return 0, false
	}
}

func derivePrivateAEADs(shared []byte, origin, sessionID, keyID string, clientPub, serverPub []byte) (cipher.AEAD, cipher.AEAD, error) {
	salt := privateTranscriptSalt(origin, sessionID, keyID, clientPub, serverPub)
	c2sRaw, err := hkdf.Key(sha256.New, shared, salt[:], privateSyncInfoC2S, 32)
	if err != nil {
		return nil, nil, err
	}
	defer clear(c2sRaw)
	s2cRaw, err := hkdf.Key(sha256.New, shared, salt[:], privateSyncInfoS2C, 32)
	if err != nil {
		return nil, nil, err
	}
	defer clear(s2cRaw)

	c2sBlock, err := aes.NewCipher(c2sRaw)
	if err != nil {
		return nil, nil, err
	}
	c2s, err := cipher.NewGCM(c2sBlock)
	if err != nil {
		return nil, nil, err
	}
	s2cBlock, err := aes.NewCipher(s2cRaw)
	if err != nil {
		return nil, nil, err
	}
	s2c, err := cipher.NewGCM(s2cBlock)
	if err != nil {
		return nil, nil, err
	}
	return c2s, s2c, nil
}

func privateTranscriptSalt(origin, sessionID, keyID string, clientPub, serverPub []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte("mailcraft-private-sync-v1\x00"))
	h.Write([]byte(origin))
	h.Write([]byte{0})
	h.Write([]byte(sessionID))
	h.Write([]byte{0})
	h.Write([]byte(keyID))
	h.Write([]byte{0})
	h.Write(clientPub)
	h.Write(serverPub)
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func privateAAD(direction, sessionID, keyID, reqID string, ts int64, method, path string, status int) []byte {
	var b strings.Builder
	b.Grow(128)
	b.WriteString("mailcraft-private-sync|v")
	b.WriteString(strconv.Itoa(privateSyncVersion))
	b.WriteByte('|')
	b.WriteString(direction)
	b.WriteByte('|')
	b.WriteString(sessionID)
	b.WriteByte('|')
	b.WriteString(keyID)
	b.WriteByte('|')
	b.WriteString(reqID)
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(ts, 10))
	b.WriteByte('|')
	b.WriteString(method)
	b.WriteByte('|')
	b.WriteString(path)
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(status))
	return []byte(b.String())
}

func formatPrivateMeta(keyID, reqID string, ts int64, nonce [privateSyncNonceSize]byte) string {
	var b strings.Builder
	b.Grow(128)
	b.WriteString("v=")
	b.WriteString(strconv.Itoa(privateSyncVersion))
	b.WriteString(";kid=")
	b.WriteString(keyID)
	b.WriteString(";rid=")
	b.WriteString(reqID)
	b.WriteString(";ts=")
	b.WriteString(strconv.FormatInt(ts, 10))
	b.WriteString(";n=")
	b.WriteString(base64.RawURLEncoding.EncodeToString(nonce[:]))
	return b.String()
}

func parsePrivateMeta(h http.Header) (privateEnvelopeMeta, error) {
	vals := h.Values(privateSyncHeaderName)
	if len(vals) != 1 || len(vals[0]) == 0 || len(vals[0]) > 256 {
		return privateEnvelopeMeta{}, errPrivateMalformedHeader
	}
	var out privateEnvelopeMeta
	var seenV, seenKID, seenRID, seenTS, seenN bool
	for _, part := range strings.Split(vals[0], ";") {
		k, v, ok := strings.Cut(part, "=")
		if !ok || k == "" || v == "" {
			return privateEnvelopeMeta{}, errPrivateMalformedHeader
		}
		switch k {
		case "v":
			if seenV || v != strconv.Itoa(privateSyncVersion) {
				return privateEnvelopeMeta{}, errPrivateMalformedHeader
			}
			out.version = privateSyncVersion
			seenV = true
		case "kid":
			if seenKID || len(v) != 32 || !isLowerHex(v) {
				return privateEnvelopeMeta{}, errPrivateMalformedHeader
			}
			out.keyID = v
			seenKID = true
		case "rid":
			if seenRID || len(v) != 32 || !isLowerHex(v) {
				return privateEnvelopeMeta{}, errPrivateMalformedHeader
			}
			raw, err := hex.DecodeString(v)
			if err != nil || len(raw) != 16 {
				return privateEnvelopeMeta{}, errPrivateMalformedHeader
			}
			out.reqID = v
			copy(out.reqRaw[:], raw)
			seenRID = true
		case "ts":
			if seenTS || len(v) > 18 {
				return privateEnvelopeMeta{}, errPrivateMalformedHeader
			}
			ts, err := strconv.ParseInt(v, 10, 64)
			if err != nil || ts <= 0 {
				return privateEnvelopeMeta{}, errPrivateMalformedHeader
			}
			out.ts = ts
			seenTS = true
		case "n":
			if seenN || len(v) != 16 {
				return privateEnvelopeMeta{}, errPrivateMalformedHeader
			}
			raw, err := base64.RawURLEncoding.DecodeString(v)
			if err != nil || len(raw) != privateSyncNonceSize {
				return privateEnvelopeMeta{}, errPrivateMalformedHeader
			}
			copy(out.nonce[:], raw)
			seenN = true
		default:
			return privateEnvelopeMeta{}, errPrivateMalformedHeader
		}
	}
	if !seenV || !seenKID || !seenRID || !seenTS || !seenN {
		return privateEnvelopeMeta{}, errPrivateMalformedHeader
	}
	return out, nil
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func lookupPrivateKey(ch *privateChannel, keyID string, now time.Time) (*privateKey, bool) {
	if ch == nil {
		return nil, true
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	k := ch.keys[keyID]
	if k == nil {
		return nil, true
	}
	if !now.Before(k.expiresAt) || k.messages >= privateSyncMaxMessages {
		delete(ch.keys, keyID)
		return nil, true
	}
	return k, false
}

func checkPrivateReplay(ch *privateChannel, k *privateKey, reqID [16]byte, nowMs int64) bool {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	exp, exists := k.seen[reqID]
	return exists && exp >= nowMs
}

type privateReplayOutcome int

const (
	privateReplayOK privateReplayOutcome = iota
	privateReplayDuplicate
	privateReplayFull
	privateReplayRekey
)

func recordPrivateReplay(ch *privateChannel, k *privateKey, reqID [16]byte, expiresMs int64, now time.Time) privateReplayOutcome {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.keys[k.id] != k || !now.Before(k.expiresAt) || k.messages >= privateSyncMaxMessages {
		delete(ch.keys, k.id)
		return privateReplayRekey
	}
	nowMs := now.UnixMilli()
	if exp, exists := k.seen[reqID]; exists && exp >= nowMs {
		return privateReplayDuplicate
	}
	if len(k.seen) >= privateSyncMaxSeen/2 {
		for id, exp := range k.seen {
			if exp < nowMs {
				delete(k.seen, id)
			}
		}
	}
	if len(k.seen) >= privateSyncMaxSeen {
		return privateReplayFull
	}
	k.seen[reqID] = expiresMs
	k.lastUsed = now
	k.messages++
	return privateReplayOK
}

func readPrivateRequestCiphertext(w http.ResponseWriter, r *http.Request, maxDoc int64) ([]byte, int) {
	if r.Method == http.MethodGet {
		vals := r.Header.Values(privateSyncBodyHeader)
		if len(vals) != 1 || len(vals[0]) == 0 || len(vals[0]) > privateSyncMaxHeaderB64 {
			return nil, http.StatusBadRequest
		}
		if r.Body != nil {
			extra, err := io.ReadAll(io.LimitReader(r.Body, 1))
			if err != nil || len(extra) > 0 {
				return nil, http.StatusBadRequest
			}
		}
		raw, err := base64.RawURLEncoding.DecodeString(vals[0])
		if err != nil || len(raw) < 4+2+privateSyncTagSize {
			return nil, http.StatusBadRequest
		}
		return raw, 0
	}
	if len(r.Header.Values(privateSyncBodyHeader)) > 0 {
		return nil, http.StatusBadRequest
	}
	if r.Header.Get("Content-Type") != "application/octet-stream" {
		return nil, http.StatusUnsupportedMediaType
	}
	maxCipher := maxDoc + 4 + privateSyncMaxHeaderJSON + privateSyncTagSize
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCipher))
	if err != nil {
		return nil, http.StatusRequestEntityTooLarge
	}
	if len(raw) < 4+2+privateSyncTagSize {
		return nil, http.StatusBadRequest
	}
	return raw, 0
}

func packPrivateFrame(headers [][2]string, body []byte) ([]byte, error) {
	if headers == nil {
		headers = [][2]string{}
	}
	hdrJSON, err := json.Marshal(headers)
	if err != nil || len(hdrJSON) > privateSyncMaxHeaderJSON {
		return nil, errPrivateMalformedFrame
	}
	frame := make([]byte, 4+len(hdrJSON)+len(body))
	binary.BigEndian.PutUint32(frame[:4], uint32(len(hdrJSON)))
	copy(frame[4:], hdrJSON)
	copy(frame[4+len(hdrJSON):], body)
	return frame, nil
}

func unpackPrivateFrame(plain []byte, bodyless bool, maxBody int64) ([][2]string, []byte, error) {
	if len(plain) < 4 {
		return nil, nil, errPrivateMalformedFrame
	}
	hdrLen := binary.BigEndian.Uint32(plain[:4])
	if hdrLen == 0 || hdrLen > privateSyncMaxHeaderJSON || uint64(hdrLen) > uint64(len(plain)-4) {
		return nil, nil, errPrivateMalformedFrame
	}
	hdrBytes := plain[4 : 4+hdrLen]
	body := plain[4+hdrLen:]
	if bodyless && len(body) != 0 {
		return nil, nil, errPrivateMalformedFrame
	}
	if int64(len(body)) > maxBody {
		return nil, nil, errPrivateMalformedFrame
	}
	var pairs [][2]string
	if err := json.Unmarshal(hdrBytes, &pairs); err != nil || len(pairs) > privateSyncMaxHeaders {
		return nil, nil, errPrivateMalformedFrame
	}
	for _, pair := range pairs {
		if !validHeaderName(pair[0]) || !validHeaderValue(pair[1]) {
			return nil, nil, errPrivateMalformedFrame
		}
	}
	return pairs, body, nil
}

func validHeaderName(name string) bool {
	if len(name) == 0 || len(name) > privateSyncMaxHeaderKey {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func validHeaderValue(val string) bool {
	if len(val) > privateSyncMaxHeaderVal {
		return false
	}
	for i := 0; i < len(val); i++ {
		c := val[i]
		if c == 0 || c == '\r' || c == '\n' {
			return false
		}
	}
	return true
}

func isForbiddenInnerRequestHeader(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "host", "cookie", "origin", "authorization", "connection", "content-length", "transfer-encoding",
		"upgrade", "te", "trailer", "keep-alive":
		return true
	}
	return strings.HasPrefix(lower, "proxy-") ||
		strings.HasPrefix(lower, "sec-") ||
		strings.HasPrefix(lower, "x-forwarded-") ||
		strings.HasPrefix(lower, "x-mail-private")
}

func buildPrivateInnerRequest(outer *http.Request, pairs [][2]string, body []byte) (*http.Request, error) {
	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}
	inner, err := http.NewRequestWithContext(outer.Context(), outer.Method, outer.URL.String(), bodyReader)
	if err != nil {
		return nil, err
	}
	inner.Host = outer.Host
	inner.RemoteAddr = outer.RemoteAddr
	inner.ContentLength = int64(len(body))
	for _, pair := range pairs {
		if isForbiddenInnerRequestHeader(pair[0]) {
			continue
		}
		inner.Header.Add(pair[0], pair[1])
	}
	inner.Header.Set("X-Personal-Mail", "1")
	if origin := outer.Header.Get("Origin"); origin != "" {
		inner.Header.Set("Origin", origin)
	}
	return inner, nil
}

type privateResponseRecorder struct {
	header   http.Header
	body     bytes.Buffer
	status   int
	maxBody  int64
	overflow bool
}

func newPrivateResponseRecorder(outer http.Header, maxBody int64) *privateResponseRecorder {
	h := make(http.Header)
	for k, vals := range outer {
		if strings.HasPrefix(strings.ToLower(k), "x-mail-") && !strings.HasPrefix(strings.ToLower(k), "x-mail-private") {
			cp := make([]string, len(vals))
			copy(cp, vals)
			h[k] = cp
		}
	}
	return &privateResponseRecorder{header: h, maxBody: maxBody}
}

func (r *privateResponseRecorder) Header() http.Header {
	return r.header
}

func (r *privateResponseRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}

func (r *privateResponseRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if int64(r.body.Len())+int64(len(p)) > r.maxBody {
		r.overflow = true
		return 0, errPrivateRespTooLarge
	}
	return r.body.Write(p)
}

func collectPrivateResponseHeaders(h http.Header) [][2]string {
	var pairs [][2]string
	for k, vals := range h {
		lower := strings.ToLower(k)
		if lower == "set-cookie" || strings.HasPrefix(lower, "x-mail-private") || !validHeaderName(k) {
			continue
		}
		for _, v := range vals {
			if !validHeaderValue(v) || len(pairs) >= privateSyncMaxHeaders {
				continue
			}
			pairs = append(pairs, [2]string{k, v})
		}
	}
	return pairs
}

func cleanPrivateOuterHeaders(h http.Header) {
	for _, name := range []string{"ETag", "X-Inbox-Page", "X-Inbox-Total", "Content-Type", "Content-Length", privateSyncBodyHeader, privateSyncRekeyHeader} {
		h.Del(name)
	}
}

const privateSyncJS string = `(() => {
  "use strict";
  if (window.__mailcraftPrivateSyncInstalled) return;
  Object.defineProperty(window, "__mailcraftPrivateSyncInstalled", { value: true });

  const STORAGE_KEY = "mailcraft.privateSync";
  const LOCK_KEY = "personal-mail.lock";
  const VERSION = 1;
  const MAX_SKEW_MS = 60000;
  const MAX_HEADER_JSON = 8192;
  const MAX_MAILBOX_BYTES = 64 * 1024 * 1024;
  const MAX_PREFS_BYTES = 2 * 1024 * 1024;
  const HDR_META = "X-Mail-Private";
  const HDR_BODY = "X-Mail-Private-Body";
  const HDR_REKEY = "X-Mail-Private-Rekey";
  const TARGET_PATHS = new Set(["/store/mailbox", "/store/preferences"]);

  const enc = new TextEncoder();
  const dec = new TextDecoder();
  const origFetch = window.fetch.bind(window);

  let active = readOptIn();
  let channel = null;
  let negotiating = null;

  function readOptIn() {
    try {
      return !!(window.localStorage && window.localStorage.getItem(STORAGE_KEY) === "1");
    } catch (_) {
      return false;
    }
  }

  function clearChannel() {
    channel = null;
  }

  function b64uEncode(bytes) {
    let bin = "";
    for (let i = 0; i < bytes.length; i++) {
      bin += String.fromCharCode(bytes[i]);
    }
    return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
  }

  function b64uDecode(str) {
    if (typeof str !== "string" || str.length === 0 || str.length % 4 === 1 || !/^[A-Za-z0-9_-]+$/.test(str)) {
      throw new Error("Invalid base64url");
    }
    const pad = str.length % 4 === 0 ? "" : "=".repeat(4 - (str.length % 4));
    const bin = atob(str.replace(/-/g, "+").replace(/_/g, "/") + pad);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) {
      out[i] = bin.charCodeAt(i);
    }
    return out;
  }

  function hexEncode(bytes) {
    let s = "";
    for (let i = 0; i < bytes.length; i++) {
      s += bytes[i].toString(16).padStart(2, "0");
    }
    return s;
  }

  function isLowerHex(str, len) {
    return typeof str === "string" && str.length === len && /^[0-9a-f]+$/.test(str);
  }

  function randomBytes(n) {
    if (!window.crypto || !window.crypto.getRandomValues) {
      throw new Error("Web Crypto unavailable");
    }
    const b = new Uint8Array(n);
    window.crypto.getRandomValues(b);
    return b;
  }

  function concatBytes(parts) {
    let total = 0;
    for (const p of parts) total += p.byteLength;
    const out = new Uint8Array(total);
    let off = 0;
    for (const p of parts) {
      out.set(p, off);
      off += p.byteLength;
    }
    return out;
  }

  function buildAAD(dir, sessionId, keyId, reqId, ts, method, path, status) {
    return enc.encode(
      "mailcraft-private-sync|v" + VERSION + "|" + dir + "|" + sessionId + "|" + keyId + "|" + reqId + "|" + ts + "|" + method + "|" + path + "|" + status
    );
  }

  function formatMeta(keyId, reqId, ts, nonce) {
    return "v=" + VERSION + ";kid=" + keyId + ";rid=" + reqId + ";ts=" + ts + ";n=" + b64uEncode(nonce);
  }

  function parseMeta(raw) {
    if (typeof raw !== "string" || raw.length === 0 || raw.length > 256) {
      throw new Error("Invalid private sync header");
    }
    const parts = raw.split(";");
    const seen = Object.create(null);
    for (const part of parts) {
      const idx = part.indexOf("=");
      if (idx <= 0 || idx === part.length - 1) throw new Error("Invalid private sync header");
      const k = part.slice(0, idx);
      const v = part.slice(idx + 1);
      if (k in seen) throw new Error("Duplicate private sync field");
      seen[k] = v;
    }
    if (seen.v !== String(VERSION) || !isLowerHex(seen.kid, 32) || !isLowerHex(seen.rid, 32) || !/^\d{1,18}$/.test(seen.ts || "")) {
      throw new Error("Invalid private sync metadata");
    }
    const ts = Number(seen.ts);
    if (!Number.isSafeInteger(ts) || ts <= 0) throw new Error("Invalid timestamp");
    const nonce = b64uDecode(seen.n || "");
    if (nonce.byteLength !== 12) throw new Error("Invalid nonce");
    return { keyId: seen.kid, reqId: seen.rid, ts, nonce };
  }

  function packFrame(headers, body) {
    const pairs = [];
    headers.forEach((value, name) => {
      pairs.push([name, value]);
    });
    const hdrBytes = enc.encode(JSON.stringify(pairs));
    if (hdrBytes.byteLength > MAX_HEADER_JSON) {
      throw new Error("Private sync headers too large");
    }
    const out = new Uint8Array(4 + hdrBytes.byteLength + body.byteLength);
    new DataView(out.buffer).setUint32(0, hdrBytes.byteLength, false);
    out.set(hdrBytes, 4);
    out.set(body, 4 + hdrBytes.byteLength);
    return out;
  }

  function unpackFrame(plain, bodyless, maxBody) {
    if (plain.byteLength < 4) throw new Error("Truncated private sync frame");
    const hdrLen = new DataView(plain.buffer, plain.byteOffset, 4).getUint32(0, false);
    if (hdrLen === 0 || hdrLen > MAX_HEADER_JSON || hdrLen > plain.byteLength - 4) {
      throw new Error("Invalid private sync header length");
    }
    const hdrSlice = plain.subarray(4, 4 + hdrLen);
    const body = plain.slice(4 + hdrLen);
    if (bodyless && body.byteLength !== 0) throw new Error("Unexpected response body");
    if (body.byteLength > maxBody) throw new Error("Private sync body too large");
    const pairs = JSON.parse(dec.decode(hdrSlice));
    if (!Array.isArray(pairs)) throw new Error("Invalid private sync headers");
    const headers = new Headers();
    for (const pair of pairs) {
      if (!Array.isArray(pair) || pair.length !== 2 || typeof pair[0] !== "string" || typeof pair[1] !== "string") {
        throw new Error("Invalid header entry");
      }
      headers.append(pair[0], pair[1]);
    }
    return { headers, body };
  }

  async function negotiate() {
    const subtle = window.crypto && window.crypto.subtle;
    if (!subtle) {
      throw new Error("Private sync requires Web Crypto");
    }
    const keyPair = await subtle.generateKey({ name: "ECDH", namedCurve: "P-256" }, false, ["deriveBits"]);
    const clientPubBytes = new Uint8Array(await subtle.exportKey("raw", keyPair.publicKey));
    const resp = await origFetch("/session/private", {
      method: "POST",
      credentials: "same-origin",
      cache: "no-store",
      mode: "same-origin",
      redirect: "error",
      headers: {
        "X-Personal-Mail": "1",
        "Content-Type": "application/json"
      },
      body: JSON.stringify({
        v: VERSION,
        clientPublicKey: b64uEncode(clientPubBytes)
      })
    });
    if (resp.status === 401 || resp.status === 403 || resp.status === 409) {
      clearChannel();
      return { authResponse: resp };
    }
    if (!resp.ok) {
      throw new Error("Private sync handshake failed: " + resp.status);
    }
    const data = await resp.json();
    if (!data || data.v !== VERSION || !isLowerHex(data.keyId, 32) || typeof data.sessionId !== "string" || !data.sessionId || typeof data.serverPublicKey !== "string") {
      throw new Error("Invalid private sync handshake response");
    }
    const serverPubBytes = b64uDecode(data.serverPublicKey);
    if (serverPubBytes.byteLength !== 65 || serverPubBytes[0] !== 0x04) {
      throw new Error("Invalid server public key");
    }
    const serverPub = await subtle.importKey("raw", serverPubBytes, { name: "ECDH", namedCurve: "P-256" }, false, []);
    const sharedBits = await subtle.deriveBits({ name: "ECDH", public: serverPub }, keyPair.privateKey, 256);
    const ikm = await subtle.importKey("raw", sharedBits, "HKDF", false, ["deriveKey"]);
    const saltInput = concatBytes([
      enc.encode("mailcraft-private-sync-v1\0" + window.location.origin + "\0" + data.sessionId + "\0" + data.keyId + "\0"),
      clientPubBytes,
      serverPubBytes
    ]);
    const salt = await subtle.digest("SHA-256", saltInput);
    const c2s = await subtle.deriveKey(
      { name: "HKDF", hash: "SHA-256", salt, info: enc.encode("mailcraft-private-sync-v1:c2s") },
      ikm,
      { name: "AES-GCM", length: 256 },
      false,
      ["encrypt"]
    );
    const s2c = await subtle.deriveKey(
      { name: "HKDF", hash: "SHA-256", salt, info: enc.encode("mailcraft-private-sync-v1:s2c") },
      ikm,
      { name: "AES-GCM", length: 256 },
      false,
      ["decrypt"]
    );
    const now = Date.now();
    const serverTime = typeof data.serverTime === "number" && Number.isFinite(data.serverTime) ? data.serverTime : now;
    const ttlMs = typeof data.expiresIn === "number" && data.expiresIn > 0 ? data.expiresIn * 1000 : 1800000;
    const next = {
      keyId: data.keyId,
      sessionId: data.sessionId,
      c2s,
      s2c,
      clockOffset: serverTime - now,
      expiresAt: now + ttlMs
    };
    channel = next;
    return { channel: next };
  }

  async function ensureChannel(failedKeyId) {
    if (failedKeyId && channel && channel.keyId === failedKeyId) {
      channel = null;
    }
    if (channel && Date.now() < channel.expiresAt - 5000) {
      return { channel };
    }
    if (!negotiating) {
      negotiating = negotiate().finally(() => {
        negotiating = null;
      });
    }
    return negotiating;
  }

  async function readBodyBytes(input, init, method) {
    if (method === "GET" || method === "HEAD") {
      return new Uint8Array(0);
    }
    if (init && init.body !== undefined) {
      const b = init.body;
      if (b === null) return new Uint8Array(0);
      if (b instanceof Uint8Array) return b.slice();
      if (ArrayBuffer.isView(b)) return new Uint8Array(b.buffer, b.byteOffset, b.byteLength).slice();
      if (b instanceof ArrayBuffer) return new Uint8Array(b).slice();
      if (typeof b === "string") return enc.encode(b);
      if (typeof Blob !== "undefined" && b instanceof Blob) return new Uint8Array(await b.arrayBuffer());
      return new Uint8Array(await new Response(b).arrayBuffer());
    }
    if (typeof Request !== "undefined" && input instanceof Request) {
      const src = typeof input.clone === "function" ? input.clone() : input;
      return new Uint8Array(await src.arrayBuffer());
    }
    return new Uint8Array(0);
  }

  function resolveTarget(input) {
    let rawUrl;
    if (typeof input === "string") {
      rawUrl = input;
    } else if (input instanceof URL) {
      rawUrl = input.href;
    } else if (typeof Request !== "undefined" && input instanceof Request) {
      rawUrl = input.url;
    } else {
      return null;
    }
    try {
      const u = new URL(rawUrl, window.location.href);
      if (u.origin === window.location.origin && TARGET_PATHS.has(u.pathname)) {
        return u;
      }
    } catch (_) {
      return null;
    }
    return null;
  }

  async function sendOnce(ch, targetUrl, method, innerHeaders, bodyBytes, opts) {
    const subtle = window.crypto && window.crypto.subtle;
    if (!subtle) throw new Error("Private sync requires Web Crypto");
    const maxBody = targetUrl.pathname === "/store/mailbox" ? MAX_MAILBOX_BYTES : MAX_PREFS_BYTES;
    const reqId = hexEncode(randomBytes(16));
    const nonce = randomBytes(12);
    const ts = Math.round(Date.now() + ch.clockOffset);
    const reqAAD = buildAAD("req", ch.sessionId, ch.keyId, reqId, ts, method, targetUrl.pathname, 0);
    const plain = packFrame(innerHeaders, bodyBytes);
    const ct = new Uint8Array(await subtle.encrypt({ name: "AES-GCM", iv: nonce, additionalData: reqAAD }, ch.c2s, plain));

    const outerHeaders = new Headers();
    if (innerHeaders.has("X-Personal-Mail")) {
      outerHeaders.set("X-Personal-Mail", innerHeaders.get("X-Personal-Mail"));
    }
    outerHeaders.set(HDR_META, formatMeta(ch.keyId, reqId, ts, nonce));

    const fetchInit = {
      method,
      headers: outerHeaders,
      credentials: opts.credentials,
      cache: opts.cache,
      mode: opts.mode,
      redirect: opts.redirect
    };
    if (opts.signal) fetchInit.signal = opts.signal;

    if (method === "GET") {
      outerHeaders.set(HDR_BODY, b64uEncode(ct));
    } else {
      outerHeaders.set("Content-Type", "application/octet-stream");
      fetchInit.body = ct;
    }

    const resp = await origFetch(targetUrl.pathname + targetUrl.search, fetchInit);
    const metaRaw = resp.headers.get(HDR_META);
    if (!metaRaw) {
      if (resp.status === 401 && resp.headers.get(HDR_REKEY) === "1") {
        return { rekey: true, response: resp };
      }
      if (resp.status === 401 || resp.status === 403) {
        clearChannel();
        return { response: resp };
      }
      if (resp.status === 413 || resp.status === 429 || resp.status === 503) {
        return { response: resp };
      }
      throw new Error("Private sync refused unencrypted response: " + resp.status);
    }

    const rmeta = parseMeta(metaRaw);
    if (rmeta.keyId !== ch.keyId || rmeta.reqId !== reqId) {
      throw new Error("Private sync response binding mismatch");
    }
    const nowAdjusted = Math.round(Date.now() + ch.clockOffset);
    if (Math.abs(rmeta.ts - nowAdjusted) > MAX_SKEW_MS) {
      throw new Error("Private sync response expired");
    }
    const bodyless = resp.status === 204 || resp.status === 205 || resp.status === 304;
    let respCipher;
    if (bodyless) {
      const b64 = resp.headers.get(HDR_BODY);
      if (!b64) throw new Error("Missing private sync response metadata");
      respCipher = b64uDecode(b64);
    } else {
      respCipher = new Uint8Array(await resp.arrayBuffer());
    }
    const respAAD = buildAAD("res", ch.sessionId, ch.keyId, reqId, rmeta.ts, method, targetUrl.pathname, resp.status);
    const respPlain = new Uint8Array(
      await subtle.decrypt({ name: "AES-GCM", iv: rmeta.nonce, additionalData: respAAD }, ch.s2c, respCipher)
    );
    const unpacked = unpackFrame(respPlain, bodyless, maxBody);
    return {
      response: new Response(bodyless ? null : unpacked.body, {
        status: resp.status,
        statusText: resp.statusText,
        headers: unpacked.headers
      })
    };
  }

  async function privateFetch(input, init) {
    const targetUrl = resolveTarget(input);
    if (!targetUrl) {
      return origFetch(input, init);
    }
    if (!active && readOptIn()) {
      active = true;
    }
    // Compress the serialized mailbox alone, before optional encryption.
    if (targetUrl.pathname === "/store/mailbox" && init && init.method === "PATCH" &&
        typeof CompressionStream === "function" && init.body instanceof Uint8Array && init.body.byteLength >= 65536) {
      const compressed = await new Response(new Blob([init.body]).stream().pipeThrough(new CompressionStream("gzip"))).arrayBuffer();
      if (compressed.byteLength < init.body.byteLength) {
        const headers = new Headers(init.headers);
        headers.set("X-Mail-Packed", "gzip");
        init = {...init, headers, body:new Uint8Array(compressed)};
      }
    }
    if (!active) {
      return origFetch(input, init);
    }
    if (targetUrl.search !== "") {
      throw new Error("Private sync query strings not allowed");
    }

    const isReq = typeof Request !== "undefined" && input instanceof Request;
    const method = ((init && init.method) || (isReq && input.method) || "GET").toUpperCase();
    const innerHeaders = new Headers(init && init.headers !== undefined ? init.headers : (isReq ? input.headers : undefined));
    const opts = {
      credentials: (init && init.credentials) || (isReq && input.credentials) || "same-origin",
      cache: (init && init.cache) || (isReq && input.cache) || "no-store",
      mode: (init && init.mode) || (isReq && input.mode) || "same-origin",
      redirect: (init && init.redirect) || (isReq && input.redirect) || "error",
      signal: init && init.signal !== undefined ? init.signal : (isReq ? input.signal : undefined)
    };
    const bodyBytes = await readBodyBytes(input, init, method);

    if (opts.signal && opts.signal.aborted) {
      throw opts.signal.reason || new DOMException("The operation was aborted.", "AbortError");
    }
    let state = await ensureChannel(null);
    if (state.authResponse) {
      return state.authResponse.clone();
    }
    let result = await sendOnce(state.channel, targetUrl, method, innerHeaders, bodyBytes, opts);
    if (result.rekey) {
      state = await ensureChannel(state.channel.keyId);
      if (state.authResponse) {
        return state.authResponse.clone();
      }
      result = await sendOnce(state.channel, targetUrl, method, innerHeaders, bodyBytes, opts);
      if (result.rekey) {
        clearChannel();
      }
    }
    return result.response;
  }

  window.fetch = function (input, init) {
    return privateFetch(input, init);
  };

  function bindToggle() {
    const box = document.getElementById("private-sync");
    if (!box || box.type !== "checkbox" || box.dataset.privateSyncBound === "1") {
      return;
    }
    box.dataset.privateSyncBound = "1";
    box.checked = readOptIn();
    box.addEventListener("change", () => {
      try {
        if (box.checked) {
          window.localStorage.setItem(STORAGE_KEY, "1");
        } else {
          window.localStorage.removeItem(STORAGE_KEY);
        }
      } catch (_) {
        box.checked = readOptIn();
      }
      clearChannel();
      const status = document.getElementById("private-sync-status");
      if (status) {
        status.textContent = box.checked
          ? "Enabled for this browser. Reload Personal Mail to apply."
          : "Disabled for this browser. Reload Personal Mail to apply.";
      }
    });
  }

  window.addEventListener("storage", (ev) => {
    if (!ev) return;
    if (ev.key === LOCK_KEY) {
      clearChannel();
    } else if (ev.key === STORAGE_KEY) {
      const box = document.getElementById("private-sync");
      if (box && box.type === "checkbox") {
        box.checked = readOptIn();
      }
    }
  });

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", bindToggle, { once: true });
  } else {
    bindToggle();
  }
})();
`
