// SPDX-License-Identifier: MIT
package main

import (
	"archive/zip"
	"crypto/md5"
	"encoding/hex"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

const androidPath = "/android/MailCraft.apk"
const androidLink = `<div style="margin-top:16px;border-top:1px solid var(--border);text-align:center">
<a href="` + androidPath + `" download="MailCraft.apk" rel="noreferrer" style="display:inline-flex;align-items:center;gap:8px;min-height:44px;color:var(--blue);font-weight:600;text-underline-offset:3px">
<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3v12m-5-5 5 5 5-5M4 15v5h16v-5"/></svg>Download Android app</a>
<div style="font-size:12px;color:var(--muted,var(--ink))">{{if .Version}}<strong style="color:var(--ink);font-weight:600">v{{.Version}}</strong> &middot; {{end}}Read-only &middot; Android 13+ &middot; ARM64</div>
{{if .MD5}}<div style="display:flex;flex-wrap:wrap;justify-content:center;align-items:center;gap:4px 6px;margin-top:8px;font-size:12px;color:var(--muted,var(--ink))"><span>MD5</span><code dir="ltr" title="Select MD5 checksum" style="max-width:100%;box-sizing:border-box;padding:2px 6px;border:1px solid var(--border);border-radius:5px;background:var(--bg);color:var(--ink);font:12px/1.4 ui-monospace,monospace;overflow-wrap:anywhere;user-select:all;-webkit-user-select:all">{{.MD5}}</code></div>{{end}}</div>`

// Only the operator-mounted release can be served before sign-in.
func (s *relay) androidPackage() *os.File {
	if s.verifier == nil || !strings.HasPrefix(s.origin, "https://") {
		return nil
	}
	dir := filepath.Join(s.root, "android")
	if d, err := os.Lstat(dir); err != nil || !d.IsDir() {
		return nil
	}
	name := filepath.Join(dir, "MailCraft.apk")
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil
	}
	f, err := os.Open(name)
	if err != nil {
		return nil
	}
	if current, err := f.Stat(); err != nil || !os.SameFile(info, current) {
		f.Close()
		return nil
	}
	return f
}

type androidDetails struct {
	Version string
	MD5     string
}

type androidCache struct {
	mu      sync.Mutex
	file    os.FileInfo
	details androidDetails
}

var androidVersion = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,3}\.[0-9]{1,3}$`)
var androidTemplate = template.Must(template.New("android").Parse(androidLink))

// Version is a tiny asset generated from the APK variant's versionName.
// Older packages without the asset still get a checksum and a working link.
func readAndroidVersion(f *os.File, size int64) string {
	z, err := zip.NewReader(f, size)
	if err != nil {
		return ""
	}
	r, err := z.Open("assets/mailcraft-version.txt")
	if err != nil {
		return ""
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, 33))
	v := strings.TrimSpace(string(b))
	if err != nil || len(b) > 32 || !androidVersion.MatchString(v) {
		return ""
	}
	return v
}

// Hash once per mounted file, including when an atomic update preserves
// length and timestamp. SectionReader leaves the download offset untouched.
func (c *androidCache) lookup(f *os.File, info os.FileInfo) androidDetails {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file != nil && os.SameFile(c.file, info) && c.file.Size() == info.Size() && c.file.ModTime().Equal(info.ModTime()) {
		return c.details
	}
	h := md5.New() // Download checksum only. Android verifies the signing key.
	if n, err := io.Copy(h, io.NewSectionReader(f, 0, info.Size())); err != nil || n != info.Size() {
		return androidDetails{}
	}
	c.details = androidDetails{Version: readAndroidVersion(f, info.Size()), MD5: hex.EncodeToString(h.Sum(nil))}
	c.file = info
	return c.details
}

func (s *relay) androidDownload() *androidDetails {
	f := s.androidPackage()
	if f == nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	d := s.android.lookup(f, info)
	return &d
}

func (s *relay) serveAndroid(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	f := s.androidPackage()
	if f == nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	d := s.android.lookup(f, info)
	if d.Version != "" {
		w.Header().Set("X-APK-Version", d.Version)
	}
	if d.MD5 != "" {
		w.Header().Set("X-APK-MD5", d.MD5)
	}
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	w.Header().Set("Content-Disposition", `attachment; filename="MailCraft.apk"`)
	http.ServeContent(w, r, "MailCraft.apk", info.ModTime(), f)
}
