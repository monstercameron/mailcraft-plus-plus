// SPDX-License-Identifier: MIT
package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const androidPath = "/android/MailCraft.apk"
const androidLink = `<div style="margin-top:16px;border-top:1px solid var(--border);text-align:center">
<a href="` + androidPath + `" download="MailCraft.apk" rel="noreferrer" style="display:inline-flex;align-items:center;gap:8px;min-height:44px;color:var(--blue);font-weight:600;text-underline-offset:3px">
<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3v12m-5-5 5 5 5-5M4 15v5h16v-5"/></svg>Download Android app</a>
<div style="font-size:12px;color:var(--muted,var(--ink))">Read-only &middot; Android 13+ &middot; ARM64</div></div>`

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

func (s *relay) androidAvailable() bool {
	f := s.androidPackage()
	if f == nil {
		return false
	}
	f.Close()
	return true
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
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	w.Header().Set("Content-Disposition", `attachment; filename="MailCraft.apk"`)
	http.ServeContent(w, r, "MailCraft.apk", info.ModTime(), f)
}
