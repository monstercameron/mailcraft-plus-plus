// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const backupRow = "drive-backup-v1"

type backupSchedule struct {
	mu     sync.Mutex
	dir    string
	key    []byte
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{}
	busy   bool
}
type backupGrant struct {
	Refresh string
	Last    int64
	Bytes   int64
	Failed  bool
	Next    int64
}

func (s *relay) prepareBackups(path string, key []byte) {
	b := &s.backups
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dir = filepath.Dir(path)
	// The stream uses HKDF-SHA256 with independent random salt and a backup-specific context.
	b.key = append([]byte(nil), key...)
	b.wake = make(chan struct{}, 1)
}
func backupAAD(cfg gmailConsentConfig) string {
	v := sha256.Sum256([]byte(cfg.clientID + "\x00" + cfg.sender))
	return backupRow + "/" + hex.EncodeToString(v[:])
}

// Caller holds backups.mu. Keep Drive and Gmail grants separate even on the same account.
func (s *relay) backupGrant(ctx context.Context, cfg gmailConsentConfig) (g backupGrant, err error) {
	st := s.readyStore()
	if st == nil {
		return g, errSealed
	}
	var raw []byte
	if err = st.db.QueryRowContext(ctx, "SELECT content FROM gmail_oauth_tokens WHERE id=?", backupRow).Scan(&raw); err != nil {
		return
	}
	p, err := st.unseal(backupAAD(cfg), raw)
	if err != nil {
		return
	}
	defer clear(p)
	err = json.Unmarshal(p, &g)
	if err == nil && !validOAuthValue(g.Refresh) {
		err = errSealed
	}
	return
}
func (s *relay) saveGrant(ctx context.Context, cfg gmailConsentConfig, g backupGrant) error {
	st := s.readyStore()
	if st == nil || !validOAuthValue(g.Refresh) {
		return errSealed
	}
	plain, err := json.Marshal(g)
	if err != nil {
		return err
	}
	defer clear(plain)
	if _, err = st.db.ExecContext(ctx, gmailConsentSchema); err != nil {
		return err
	}
	_, err = st.db.ExecContext(ctx, "INSERT INTO gmail_oauth_tokens(id,content,saved) VALUES(?,?,unixepoch()) ON CONFLICT(id) DO UPDATE SET content=excluded.content,saved=excluded.saved", backupRow, st.seal(backupAAD(cfg), plain))
	return err
}
func (s *relay) connectBackup(ctx context.Context, cfg gmailConsentConfig, refresh string) error {
	b := &s.backups
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.key) != 32 {
		return errSealed
	}
	if err := s.saveGrant(ctx, cfg, backupGrant{Refresh: refresh}); err != nil {
		return err
	}
	select {
	case b.wake <- struct{}{}:
	default:
	}
	return nil
}
func (s *relay) driveToken(ctx context.Context) (string, error) {
	cfg, ok := s.gmailConsentEnvConfig()
	if !ok {
		return "", errDriveTokenUnavailable
	}
	s.backups.mu.Lock()
	grant, err := s.backupGrant(ctx, cfg)
	s.backups.mu.Unlock()
	if err != nil {
		return "", errDriveTokenUnavailable
	}
	_, endpoint, _ := s.consentEndpoints()
	if !validFixedHTTPSURL(endpoint) {
		return "", errDriveTokenUnavailable
	}
	form := url.Values{"client_id": {cfg.clientID}, "client_secret": {cfg.clientSecret}, "grant_type": {"refresh_token"}, "refresh_token": {grant.Refresh}}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", errDriveTokenUnavailable
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := s.gmailOAuthClient().Do(req)
	if err != nil {
		return "", errDriveTokenUnavailable
	}
	defer res.Body.Close()
	var tok googleTokenResponse
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, maxGmailOAuthBody)).Decode(&tok) != nil || !strings.EqualFold(tok.TokenType, "Bearer") || !validDriveBearerToken(tok.AccessToken) || !validGoogleScope(tok.Scope, driveBackupScope) {
		return "", errDriveTokenUnavailable
	}
	return tok.AccessToken, nil
}
func (s *relay) startBackups() {
	b := &s.backups
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.key) != 32 || b.cancel != nil || s.verifier == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	b.done = make(chan struct{})
	go func() {
		defer close(b.done)
		tick := time.NewTicker(5 * time.Minute)
		defer tick.Stop()
		for {
			s.runBackup(ctx)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			case <-b.wake:
			}
		}
	}()
}
func (s *relay) stopBackups() {
	b := &s.backups
	b.mu.Lock()
	if b.cancel != nil {
		b.cancel()
		b.mu.Unlock()
		<-b.done
		b.mu.Lock()
	}
	clear(b.key)
	b.key = nil
	b.mu.Unlock()
}
func (s *relay) runBackup(ctx context.Context) {
	cfg, ok := s.gmailConsentEnvConfig()
	if !ok {
		return
	}
	b := &s.backups
	b.mu.Lock()
	grant, err := s.backupGrant(ctx, cfg)
	if err != nil || grant.Next > time.Now().Unix() || b.busy {
		b.mu.Unlock()
		return
	}
	b.busy = true
	b.mu.Unlock()
	job, cancel := context.WithTimeout(ctx, 45*time.Minute)
	size, uploadErr := s.backupOnce(job, b.key, b.dir)
	cancel()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.busy = false
	latest, err := s.backupGrant(ctx, cfg)
	if err != nil || latest.Refresh != grant.Refresh {
		return
	}
	now := time.Now()
	latest.Failed = uploadErr != nil
	if uploadErr != nil {
		latest.Next = now.Add(time.Hour).Unix()
	} else {
		latest.Last = now.Unix()
		latest.Bytes = size
		latest.Next = now.Add(24 * time.Hour).Unix()
	}
	if s.saveGrant(ctx, cfg, latest) != nil || uploadErr != nil {
		s.recordSecurity("backup_failed", nil)
	} else {
		s.recordSecurity("backup_verified", nil)
	}
}
func (s *relay) backupSettings(w http.ResponseWriter, r *http.Request) {
	valid, _, lifetime := s.authorize(w, r)
	if !valid || !s.ownerLifetimeActive(lifetime) || r.Header.Get("X-Personal-Mail") != "1" {
		http.Error(w, "Locked", 401)
		return
	}
	cfg, ok := s.gmailConsentEnvConfig()
	b := &s.backups
	b.mu.Lock()
	defer b.mu.Unlock()
	available := ok && len(b.key) == 32
	grant, err := s.backupGrant(r.Context(), cfg)
	connected := available && err == nil
	if r.Method == "POST" {
		if !connected || b.busy || r.Header.Get("Origin") != s.origin {
			w.WriteHeader(403)
			return
		}
		if r.URL.Path == "/security/backup-stop" {
			_, err = s.store.db.ExecContext(r.Context(), "DELETE FROM gmail_oauth_tokens WHERE id=?", backupRow)
			if err == nil {
				s.recordSecurity("backup_stopped", r)
				connected = false
			}
		} else {
			if time.Now().Unix()-grant.Last < 300 {
				w.WriteHeader(429)
				return
			}
			grant.Next = 0
			err = s.saveGrant(r.Context(), cfg, grant)
			if err == nil {
				select {
				case b.wake <- struct{}{}:
				default:
				}
			}
		}
		if err != nil {
			w.WriteHeader(503)
			return
		}
	} else if r.Method != "GET" || r.URL.Path != "/security/backup" {
		w.WriteHeader(405)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"available": available, "connected": connected, "busy": b.busy, "last": grant.Last, "bytes": grant.Bytes, "failed": grant.Failed})
}

const backupSettingsHTML = `<section class="card"><h2>Encrypted backups</h2>
<p class="lead">Back up the encrypted database to Google Drive daily. Keep the newest three verified copies. Keep a separate copy of your mail key for recovery.</p>
<p id="backup-status" role="status">Checking Drive…</p>
<form id="drive-connect" action="/drive/connect" method="post" hidden><button class="btn" type="submit">Connect Google Drive</button></form>
<div id="drive-actions" hidden><button class="btn" id="backup-now">Back up now</button> <button class="btn btn-secondary" id="backup-disconnect">Stop backups</button></div>
</section>
<section class="card"><h2>Sync privacy</h2>
<p><label><input type="checkbox" id="private-sync"> Extra encryption for mailbox and settings on this browser</label></p>
<p class="lead">Enable here before opening mail. After turning it off, lock and sign in again to start a new session. The relay can still read your data. Sign-in, attachments, Gmail downloads and AI requests use HTTPS.</p>
</section>`
const backupSettingsJS = `(() => {
const el=id=>document.getElementById(id), status=el('backup-status')
if(!status)return
let timer
async function refresh(action){
 clearTimeout(timer)
 try{
 const res=await fetch('/security/backup'+(action==='stop'?'-stop':''),{method:action?'POST':'GET',headers:{'X-Personal-Mail':'1'},cache:'no-store',redirect:'error'})
 if(res.status===429){status.textContent='A backup just finished. Try again in five minutes.';return}
 if(!res.ok)throw Error()
 const b=await res.json()
 el('drive-connect').hidden=!b.available||b.connected
 el('drive-actions').hidden=!b.connected
 for(const id of ['backup-now','backup-disconnect'])el(id).disabled=b.busy
 status.textContent=!b.available?'Google authorization is unavailable on this server.':!b.connected?'Daily backups are off.':b.busy?'Encrypting and uploading…':b.failed?'Upload failed. Retrying in an hour. Check your Drive connection.':!b.last?'First backup queued.':'Verified '+new Date(b.last*1000).toLocaleString()+' · '+(b.bytes/1048576).toFixed(1)+' MB'
 if(b.connected)timer=setTimeout(()=>refresh(),b.busy||action||!b.last?8000:60000)
 }catch{status.textContent='Could not check backups. Refresh after signing in.'}
}
el('backup-now').onclick=()=>refresh('now')
el('backup-disconnect').onclick=()=>{if(confirm('Stop daily backups and forget the Drive connection? Existing backups stay in Drive.'))refresh('stop')}
refresh()
})()`
