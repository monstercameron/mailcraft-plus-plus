// SPDX-License-Identifier: MIT
package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAndroidDownload(t *testing.T) {
	s, body := ownerFixture(t)
	login := func() string { return ownerRequest(t, s, "/", nil, "", "", "", 401).Body.String() }
	if strings.Contains(login(), androidPath) {
		t.Fatal("missing package advertised")
	}
	ownerRequest(t, s, androidPath, nil, "", "", "", 404)
	dir := filepath.Join(s.root, "android")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "MailCraft.apk")
	if err := os.WriteFile(name, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if strings.Count(login(), androidPath) != 1 {
		t.Fatal("missing lock screen download")
	}
	for _, tc := range []struct {
		method, path, site string
		status             int
	}{
		{"GET", androidPath, "same-origin", 200},
		{"HEAD", androidPath, "", 200},
		{"GET", androidPath, "cross-site", 200},
		{"HEAD", androidPath, "cross-site", 200},
		{"GET", androidPath, "same-site", 200},
		{"POST", androidPath, "cross-site", 405},
		{"GET", androidPath + "?v=1", "cross-site", 404},
		{"GET", "/android/other.apk", "cross-site", 403},
		{"GET", "/store/mailbox", "cross-site", 403},
		{"GET", "/", "cross-site", 403},
		{"POST", androidPath, "same-origin", 405},
		{"GET", androidPath + "?v=1", "", 404},
		{"GET", "/android/%4dailCraft.apk", "", 404},
		{"GET", "/android/other.apk", "", 403},
		{"GET", "/store/mailbox", "", 403},
	} {
		r := httptest.NewRequest(tc.method, s.origin+tc.path, nil)
		r.Header.Set("Sec-Fetch-Site", tc.site)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%+v returned %d", tc, w.Code)
		}
		if w.Code == 200 && (w.Header().Get("Content-Type") != "application/vnd.android.package-archive" ||
			w.Header().Get("Content-Disposition") != `attachment; filename="MailCraft.apk"` ||
			w.Header().Get("Content-Length") != "7" ||
			(tc.method == "GET" && w.Body.String() != "fixture") || (tc.method == "HEAD" && w.Body.Len() != 0)) {
			t.Errorf("invalid download %+v", tc)
		}
	}
	r := httptest.NewRequest("GET", "https://other.example.org"+androidPath, nil)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("installer served on an unconfigured host")
	}
	if err := os.WriteFile(filepath.Join(s.root, "index.html"), []byte("<template>mailcraft-android-download</template>"), 0600); err != nil {
		t.Fatal(err)
	}
	c := ownerRequest(t, s, "/session/login", nil, body, s.origin, "", 204).Result().Cookies()[0]
	if ownerRequest(t, s, "/", c, "", "", "", 200).Body.String() != androidLink {
		t.Fatal("missing in-app download")
	}
	if err := os.Truncate(name, 0); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(login(), androidPath) {
		t.Fatal("empty package advertised")
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if os.Symlink(filepath.Join(s.root, "index.html"), name) == nil {
		ownerRequest(t, s, androidPath, nil, "", "", "", 404)
	}
}
