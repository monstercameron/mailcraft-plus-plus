// SPDX-License-Identifier: MIT
package main

import (
	"html/template"
	"net/http"
)

// The signed-out document contains neither the application nor mailbox data.
// A plain form also works when WebAssembly has not loaded.
func signInPage(w http.ResponseWriter, status int, message string) {
	// Same-origin form posts need the browser to send Origin. A blanket
	// no-referrer policy can turn it into "null" on a navigation.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)
	page, err := template.New("login").Parse(signInHTML)
	if err == nil {
		_ = page.Execute(w, message)
	}
}

const signInHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Unlock Personal Mail</title>
<style>
:root{color-scheme:light dark;--bg:#f3f5f8;--surface:white;--ink:#1a2029;--border:#ccd3df;--blue:#195ba7;--btn:white;--error:#aa2424}
@media(prefers-color-scheme:dark){:root{--bg:#17181c;--surface:#25262b;--ink:#f1f2f6;--border:#454953;--blue:#8fc0ff;--btn:#0d2039;--error:#ffaaa5}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--ink);display:grid;place-items:center;min-height:100dvh;font:14px system-ui,sans-serif;padding:18px}
main{width:min(100%,360px);padding:29px;border:1px solid var(--border);border-radius:14px;background:var(--surface)}
header{display:flex;align-items:center;gap:13px;margin-bottom:26px}svg{color:var(--blue)}
h1{font-size:21px;letter-spacing:-.4px;margin:0;font-weight:600}label{font-weight:500}
button,input{font:inherit;display:block;width:100%;border-radius:7px;padding:11px 13px}
input{background:var(--bg);border:1px solid var(--border);margin:8px 0 16px;font-size:16px;color:inherit}
:focus-visible{outline:2px solid var(--blue);outline-offset:2px}
button{background:var(--blue);color:var(--btn);border:0;font-weight:600;cursor:pointer}
button:hover{filter:brightness(1.07)}p{color:var(--error)}
</style></head><body><main><header>
<svg width="30" height="30" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="4" width="20" height="16" rx="3"/><path d="m3 6 9 7 9-7"/></svg>
<h1>Personal Mail</h1></header>
<form method="post" action="/session/login">
<label for="password">Owner password</label>
<input id="password" name="password" type="password" autocomplete="current-password" required autofocus maxlength="1024">
{{if .}}<p role="alert">{{.}}</p>{{end}}
<button type="submit">Unlock</button></form></main></body></html>`
