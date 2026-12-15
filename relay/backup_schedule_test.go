// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestDriveConsentSeparateFromGmail(t *testing.T) {
	s, c, db, key := gmailConsentFixture(t)
	s.prepareBackups(db, key)
	defer s.stopBackups()
	cfg, ok := s.gmailConsentEnvConfig()
	if !ok {
		t.Fatal("missing config")
	}
	if err := s.store.putGmailRefreshToken(context.Background(), cfg, testGmailRefreshToken); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", s.origin+"/drive/connect", nil)
	req.Header.Set("Origin", s.origin)
	req.AddCookie(c)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != 303 || loc.Query().Get("scope") != "openid email "+driveBackupScope || loc.Query().Get("redirect_uri") != s.origin+"/gmail/callback" {
		t.Fatal("bad Drive consent request", w.Code)
	}
	if validGoogleScope(gmailOAuthScope, driveBackupScope) || validGoogleScope(driveBackupScope+" "+gmailSendScope, driveBackupScope) {
		t.Fatal("accepted unrelated scope")
	}
	fake := httptest.NewTLSServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/userinfo" {
			fmt.Fprintf(out, `{"email":%q,"email_verified":true,"sub":"fixture"}`, testGmailSender)
			return
		}
		fmt.Fprintf(out, `{"access_token":%q,"refresh_token":"synthetic-backup-grant","scope":%q,"token_type":"Bearer"}`, testGmailAccessToken, driveBackupScope)
	}))
	defer fake.Close()
	s.consent.client = fake.Client()
	s.consent.tokenURL = fake.URL + "/token"
	s.consent.userinfoURL = fake.URL + "/userinfo"
	cb := httptest.NewRequest("GET", s.origin+"/gmail/callback?code=test&state="+url.QueryEscape(loc.Query().Get("state")), nil)
	cb.AddCookie(w.Result().Cookies()[0])
	cb.Header.Set("Sec-Fetch-Site", "cross-site")
	cb.Header.Set("Sec-Fetch-Mode", "navigate")
	cb.Header.Set("Sec-Fetch-Dest", "document")
	out := httptest.NewRecorder()
	s.ServeHTTP(out, cb)
	if out.Code != 200 || !strings.Contains(out.Body.String(), "Google Drive connected") {
		t.Fatal("callback", out.Code)
	}
	token, e := s.driveToken(context.Background())
	if e != nil || token != testGmailAccessToken || s.gmailRefreshToken() != testGmailRefreshToken {
		t.Fatal("mixed authorizations")
	}
	g, e := s.backupGrant(context.Background(), cfg)
	if e != nil || g.Refresh != "synthetic-backup-grant" {
		t.Fatal("lost grant")
	}
	var enc []byte
	if s.store.db.QueryRow("select content from gmail_oauth_tokens where id=?", backupRow).Scan(&enc) != nil || bytes.Contains(enc, []byte(g.Refresh)) {
		t.Fatal("token not encrypted")
	}
	g.Next = time.Now().Add(time.Hour).Unix()
	if s.saveGrant(context.Background(), cfg, g) != nil {
		t.Fatal("schedule save")
	}
	s.runBackup(context.Background())
	got, e := s.backupGrant(context.Background(), cfg)
	if e != nil || got != g {
		t.Fatal("backup ran too early")
	}
	stop := callSecurity(s, "POST", "/security/backup-stop", c, "", map[string]string{"Origin": s.origin, "X-Personal-Mail": "1"})
	if stop.Code != 200 || s.gmailRefreshToken() != testGmailRefreshToken {
		t.Fatal("disconnect", stop.Code)
	}
	if _, err := s.backupGrant(context.Background(), cfg); err == nil {
		t.Fatal("preserved disconnected token")
	}
}
func TestCompressedMailboxSave(t *testing.T) {
	s, c, _, _ := gmailConsentFixture(t)
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write([]byte(`{"x":"synthetic"}`))
	z.Close()
	patch := func(payload []byte) int {
		req := httptest.NewRequest("PATCH", s.origin+"/store/mailbox", bytes.NewReader(payload))
		req.AddCookie(c)
		for name, value := range map[string]string{"Origin": s.origin, "Content-Type": "application/octet-stream", "X-Personal-Mail": "1", "If-Match": `"empty"`, "X-Prefix": "0", "X-Suffix": "0", "X-Mail-Packed": "gzip"} {
			req.Header.Set(name, value)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec.Code
	}
	if patch([]byte("bad gzip")) != 400 || patch(b.Bytes()) != 204 || patch(b.Bytes()) != 412 {
		t.Fatal("gzip validation or revision protection")
	}
}
func TestIMAPSizeDriftRequiresIdentity(t *testing.T) {
	data := []byte("Message-ID: <fixture@example.org>\r\n\r\nmessage")
	m := entry{Header: data, Size: int64(len(data)) + 1}
	if !matchesLiteral(m, data) || matchesLiteral(m, []byte("Message-ID: <other@example.org>\r\n\r\nx")) || matchesLiteral(m, nil) {
		t.Fatal("literal identity")
	}
}
