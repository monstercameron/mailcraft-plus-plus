// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

func signPhoneRaw(t *testing.T, key *ecdsa.PrivateKey, origin, deviceID string, raw []byte) string {
	t.Helper()
	h := sha256.New()
	h.Write([]byte("MailCraft action v1\n"))
	h.Write([]byte(origin))
	h.Write([]byte("\n"))
	h.Write([]byte(deviceID))
	h.Write([]byte("\n"))
	h.Write(raw)
	sig, err := ecdsa.SignASN1(rand.Reader, key, h.Sum(nil))
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

func TestPhoneMIMEBccAndRecipients(t *testing.T) {
	src := phoneSource{
		email: "owner@example.org",
		entry: entry{
			Header: []byte("From: Alice <alice@example.org>\r\n" +
				"To: owner@example.org, Bob <bob@example.org>\r\n" +
				"Bcc: source-hidden@example.org\r\n" +
				"Message-ID: <parent@example.org>\r\n" +
				"References: <root@example.org>\r\n\r\n"),
		},
	}

	t.Run("To Cc and Bcc emit disjoint headers without leaking Bcc into To or Cc", func(t *testing.T) {
		in := phoneAction{
			Action:  "replyAll",
			From:    "OWNER@example.org",
			To:      "Alice <alice@example.org>, alice@example.org",
			Cc:      "alice@example.org, Bob <bob@example.org>",
			Bcc:     "bob@example.org, Secret <secret@example.org>, secret2@example.org",
			Subject: "Re: Caf\u00e9 status",
			Text:    "Synthetic update\nline 2",
		}
		raw, err := composePhone(in, src)
		if err != nil {
			t.Fatalf("composePhone failed: %v", err)
		}
		if err := validateGmailSendMIME(raw, src.email); err != nil {
			t.Fatalf("validateGmailSendMIME failed: %v", err)
		}
		msg, err := mail.ReadMessage(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("mail.ReadMessage failed: %v", err)
		}
		if got := msg.Header.Get("From"); got != "owner@example.org" {
			t.Fatalf("From=%q", got)
		}
		if got := msg.Header.Get("To"); got != "alice@example.org" {
			t.Fatalf("To=%q", got)
		}
		if got := msg.Header.Get("Cc"); got != "bob@example.org" {
			t.Fatalf("Cc=%q", got)
		}
		if got := msg.Header.Get("Bcc"); !strings.Contains(got, "secret@example.org") || !strings.Contains(got, "secret2@example.org") || strings.Contains(got, "bob@example.org") {
			t.Fatalf("unexpected Bcc=%q", got)
		}
		if strings.Contains(msg.Header.Get("To")+msg.Header.Get("Cc"), "secret") {
			t.Fatal("Bcc recipient leaked into To or Cc")
		}
		if bytes.Contains(raw, []byte("source-hidden@example.org")) {
			t.Fatal("source message Bcc leaked into reply")
		}
		if msg.Header.Get("In-Reply-To") != "<parent@example.org>" {
			t.Fatalf("missing In-Reply-To: %q", msg.Header.Get("In-Reply-To"))
		}
		// Single-part compatibility when no attachments are provided.
		if ct := msg.Header.Get("Content-Type"); ct != "text/plain; charset=UTF-8" {
			t.Fatalf("expected plain text Content-Type, got %q", ct)
		}
	})

	t.Run("Bcc-only message omits To and Cc without copying Bcc into To", func(t *testing.T) {
		in := phoneAction{
			Action:  "new",
			From:    src.email,
			Bcc:     "blind1@example.org, blind2@example.org",
			Subject: "Announcement",
			Text:    "Synthetic Bcc-only message",
		}
		raw, err := composePhone(in, src)
		if err != nil {
			t.Fatalf("composePhone Bcc-only failed: %v", err)
		}
		if err := validateGmailSendMIME(raw, src.email); err != nil {
			t.Fatalf("validateGmailSendMIME failed: %v", err)
		}
		msg, err := mail.ReadMessage(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if msg.Header.Get("To") != "" || msg.Header.Get("Cc") != "" {
			t.Fatalf("expected empty To/Cc, got To=%q Cc=%q", msg.Header.Get("To"), msg.Header.Get("Cc"))
		}
		if got := msg.Header.Get("Bcc"); !strings.Contains(got, "blind1@example.org") || !strings.Contains(got, "blind2@example.org") {
			t.Fatalf("unexpected Bcc=%q", got)
		}
	})

	t.Run("non-Gmail compose guard refuses Bcc header", func(t *testing.T) {
		in := phoneAction{
			Action:  "new",
			From:    src.email,
			To:      "alice@example.org",
			Bcc:     "secret@example.org",
			Subject: "Guard",
			Text:    "Body",
		}
		if _, err := composePhoneMIME(in, src, false); err == nil {
			t.Fatal("expected error when allowBccHeader=false with Bcc")
		}
		in.Bcc = ""
		if _, err := composePhoneMIME(in, src, false); err != nil {
			t.Fatalf("expected success without Bcc: %v", err)
		}
	})

	t.Run("Bcc overlapping To emits no Bcc header", func(t *testing.T) {
		in := phoneAction{
			Action:  "new",
			From:    src.email,
			To:      "alice@example.org",
			Bcc:     "ALICE@example.org",
			Subject: "Dedup",
			Text:    "Body",
		}
		raw, err := composePhone(in, src)
		if err != nil {
			t.Fatal(err)
		}
		msg, err := mail.ReadMessage(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if msg.Header.Get("Bcc") != "" {
			t.Fatalf("expected empty Bcc after dedup, got %q", msg.Header.Get("Bcc"))
		}
	})

	t.Run("recipient count and header injection rejections", func(t *testing.T) {
		injectedWord := "=?UTF-8?B?" + base64.StdEncoding.EncodeToString([]byte("Eve\r\nCc: leak@example.org")) + "?="
		tooMany := make([]string, gmailSendMaxRecipients+1)
		exactMax := make([]string, gmailSendMaxRecipients)
		for i := range tooMany {
			addr := fmt.Sprintf("u%03d@example.org", i)
			tooMany[i] = addr
			if i < gmailSendMaxRecipients {
				exactMax[i] = addr
			}
		}

		// Exactly 100 recipients across To+Cc+Bcc succeeds.
		ok100 := phoneAction{
			Action:  "new",
			From:    src.email,
			To:      strings.Join(exactMax[:40], ", "),
			Cc:      strings.Join(exactMax[40:70], ", "),
			Bcc:     strings.Join(exactMax[70:], ", "),
			Subject: "Limit ok",
			Text:    "Synthetic",
		}
		if _, err := composePhone(ok100, src); err != nil {
			t.Fatalf("100 recipients should pass: %v", err)
		}

		badCases := map[string]phoneAction{
			"no_recipients": {
				Action: "new", From: src.email, Subject: "Empty", Text: "Body",
			},
			"101_recipients": {
				Action: "new", From: src.email, To: strings.Join(tooMany[:50], ", "), Bcc: strings.Join(tooMany[50:], ", "), Subject: "Too many", Text: "Body",
			},
			"bcc_crlf_inject": {
				Action: "new", From: src.email, To: "alice@example.org", Bcc: "bob@example.org\r\nCc: leak@example.org", Subject: "Inject", Text: "Body",
			},
			"bcc_rfc2047_inject": {
				Action: "new", From: src.email, To: "alice@example.org", Bcc: injectedWord + " <bob@example.org>", Subject: "Inject", Text: "Body",
			},
			"bcc_group_syntax": {
				Action: "new", From: src.email, To: "alice@example.org", Bcc: "Hidden: bob@example.org;", Subject: "Group", Text: "Body",
			},
			"bcc_bad_domain": {
				Action: "new", From: src.email, To: "alice@example.org", Bcc: "bob@localhost", Subject: "Bad", Text: "Body",
			},
			"nul_in_text": {
				Action: "new", From: src.email, To: "alice@example.org", Subject: "Nul", Text: "bad\x00body",
			},
			"empty_text_no_attachments": {
				Action: "new", From: src.email, To: "alice@example.org", Subject: "Empty", Text: "   ",
			},
		}
		for name, tc := range badCases {
			if _, err := composePhone(tc, src); err == nil {
				t.Errorf("case %s: expected error, got nil", name)
			}
		}
	})

	t.Run("long UTF-8 subject folds cleanly under RFC 5322 line limits", func(t *testing.T) {
		longSubj := strings.Repeat("Caf\u00e9 ", 100) // 600 bytes UTF-8
		in := phoneAction{
			Action:  "new",
			From:    src.email,
			To:      "alice@example.org",
			Subject: longSubj,
			Text:    "Body",
		}
		raw, err := composePhone(in, src)
		if err != nil {
			t.Fatalf("long UTF-8 subject failed: %v", err)
		}
		sep := bytes.Index(raw, []byte("\r\n\r\n"))
		for _, line := range strings.Split(string(raw[:sep]), "\r\n") {
			if len(line) > 998 {
				t.Fatalf("header line exceeds 998 octets (%d)", len(line))
			}
		}
		msg, err := mail.ReadMessage(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
		if err != nil || decoded != longSubj {
			t.Fatalf("decoded subject mismatch: err=%v got=%q", err, decoded)
		}
	})
}

func TestPhoneMIMEAttachmentsAndValidation(t *testing.T) {
	src := phoneSource{email: "owner@example.org"}

	t.Run("multipart round trip with UTF-8 filename, special chars, empty type, downgraded multipart/message, zero-byte file", func(t *testing.T) {
		pdfBytes := []byte("%PDF-1.4\x00\x01\x02synthetic-binary-payload")
		txtBytes := []byte("Synthetic attachment text\nline 2")
		emlBytes := []byte("From: a@example.org\r\nSubject: nested\r\n\r\nhello")

		in := phoneAction{
			Action:  "new",
			From:    src.email,
			To:      "alice@example.org",
			Bcc:     "audit@example.org",
			Subject: "Files",
			Text:    "", // Empty text is allowed when attachments are present.
			Attachments: []phoneAttachment{
				{Name: "r\u00e9sum\u00e9 2026.pdf", Type: "APPLICATION/PDF", Data: base64.StdEncoding.EncodeToString(pdfBytes)},
				{Name: `report; "final".txt`, Type: "text/plain; charset=utf-8", Data: base64.StdEncoding.EncodeToString(txtBytes)},
				{Name: "unknown.bin", Type: "", Data: base64.StdEncoding.EncodeToString([]byte{0xff, 0x00, 0xfe})},
				{Name: "nested.eml", Type: "message/rfc822", Data: base64.StdEncoding.EncodeToString(emlBytes)},
				{Name: "empty.txt", Type: "multipart/mixed; boundary=evil", Data: ""},
			},
		}

		raw, err := composePhone(in, src)
		if err != nil {
			t.Fatalf("composePhone with 5 attachments failed: %v", err)
		}
		if err := validateGmailSendMIME(raw, src.email); err != nil {
			t.Fatalf("validateGmailSendMIME failed: %v", err)
		}
		msg, err := mail.ReadMessage(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		mt, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
		if err != nil || mt != "multipart/mixed" || params["boundary"] == "" {
			t.Fatalf("unexpected Content-Type: %q (%v)", msg.Header.Get("Content-Type"), err)
		}

		// Parse all MIME parts directly.
		mr := multipart.NewReader(msg.Body, params["boundary"])
		type gotPart struct {
			ct, cd, name string
			body         []byte
		}
		var parts []gotPart
		for {
			p, err := mr.NextRawPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("NextRawPart error: %v", err)
			}
			if p.Header.Get("Bcc") != "" {
				t.Fatal("Bcc must never appear in child MIME part")
			}
			if strings.ToLower(p.Header.Get("Content-Transfer-Encoding")) != "base64" {
				t.Fatalf("unexpected CTE %q", p.Header.Get("Content-Transfer-Encoding"))
			}
			decoded, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, p))
			if err != nil {
				t.Fatalf("base64 decode part failed: %v", err)
			}
			pct, _, err := mime.ParseMediaType(p.Header.Get("Content-Type"))
			if err != nil {
				t.Fatalf("parse part Content-Type failed: %v", err)
			}
			cd, cdParams, _ := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
			parts = append(parts, gotPart{ct: pct, cd: cd, name: cdParams["filename"], body: decoded})
		}
		if len(parts) != 6 {
			t.Fatalf("expected 1 text + 5 attachment parts, got %d", len(parts))
		}
		if parts[0].ct != "text/plain" || len(parts[0].body) != 0 {
			t.Fatalf("unexpected text part: %+v", parts[0])
		}
		wantTypes := []string{"application/pdf", "text/plain", "application/octet-stream", "application/octet-stream", "application/octet-stream"}
		wantBodies := [][]byte{pdfBytes, txtBytes, {0xff, 0x00, 0xfe}, emlBytes, {}}
		for i := range 5 {
			got := parts[i+1]
			if got.cd != "attachment" || got.ct != wantTypes[i] || got.name != in.Attachments[i].Name || !bytes.Equal(got.body, wantBodies[i]) {
				t.Fatalf("attachment %d mismatch: got=(cd=%q ct=%q name=%q len=%d) want=(ct=%q name=%q len=%d)",
					i, got.cd, got.ct, got.name, len(got.body), wantTypes[i], in.Attachments[i].Name, len(wantBodies[i]))
			}
		}

		// Also verify round-trip through the relay's own attachment parser (walkParts).
		msg2, err := mail.ReadMessage(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		var walkedNames []string
		var walkedSizes []int
		err = walkParts(textproto.MIMEHeader(msg2.Header), msg2.Body, 0, &count, func(name string, r io.Reader) error {
			b, e := io.ReadAll(r)
			if e != nil {
				return e
			}
			walkedNames = append(walkedNames, name)
			walkedSizes = append(walkedSizes, len(b))
			return nil
		})
		if err != nil || len(walkedNames) != 5 {
			t.Fatalf("walkParts failed: err=%v names=%v", err, walkedNames)
		}
		for i, want := range wantBodies {
			if walkedSizes[i] != len(want) {
				t.Fatalf("walkParts attachment %d size=%d want=%d", i, walkedSizes[i], len(want))
			}
		}
	})

	t.Run("exact 5 MiB aggregate across 5 files succeeds and 5 MiB + 1 fails with errPhoneTooLarge", func(t *testing.T) {
		chunk := bytes.Repeat([]byte("A"), 1<<20) // 1 MiB
		chunkB64 := base64.StdEncoding.EncodeToString(chunk)
		atts := make([]phoneAttachment, 5)
		for i := range 5 {
			atts[i] = phoneAttachment{
				Name: fmt.Sprintf("part-%d.bin", i+1),
				Type: "application/octet-stream",
				Data: chunkB64,
			}
		}
		ok := phoneAction{
			Action:      "new",
			From:        src.email,
			To:          "alice@example.org",
			Subject:     "Max 5 MiB",
			Text:        "Synthetic 5 MiB test",
			Attachments: atts,
		}
		raw, err := composePhone(ok, src)
		if err != nil {
			t.Fatalf("exact 5 MiB aggregate failed: %v", err)
		}
		if len(raw) > gmailSendRawLimit {
			t.Fatalf("composed MIME %d exceeds gmailSendRawLimit %d", len(raw), gmailSendRawLimit)
		}

		// Adding 1 byte pushes aggregate to 5 MiB + 1 -> errPhoneTooLarge.
		overChunk := append(append([]byte(nil), chunk...), 'B')
		atts[4].Data = base64.StdEncoding.EncodeToString(overChunk)
		ok.Attachments = atts
		if _, err := composePhone(ok, src); !errors.Is(err, errPhoneTooLarge) {
			t.Fatalf("5 MiB + 1 expected errPhoneTooLarge, got %v", err)
		}

		// 5 MiB attachments + 512 KiB of newlines expands beyond 8 MiB raw MIME -> errPhoneTooLarge.
		atts[4].Data = chunkB64
		ok.Attachments = atts
		ok.Text = strings.Repeat("\n", phoneMaxTextBytes)
		if _, err := composePhone(ok, src); !errors.Is(err, errPhoneTooLarge) {
			t.Fatalf("total MIME > 8 MiB expected errPhoneTooLarge, got %v", err)
		}

		// Text > 512 KiB -> errPhoneTooLarge.
		ok.Attachments = nil
		ok.Text = strings.Repeat("x", phoneMaxTextBytes+1)
		if _, err := composePhone(ok, src); !errors.Is(err, errPhoneTooLarge) {
			t.Fatalf("text > 512 KiB expected errPhoneTooLarge, got %v", err)
		}
	})

	t.Run("rejects >5 files, bad filenames, bad types, and bad base64", func(t *testing.T) {
		validData := base64.StdEncoding.EncodeToString([]byte("ok"))
		six := make([]phoneAttachment, 6)
		for i := range six {
			six[i] = phoneAttachment{Name: fmt.Sprintf("f%d.txt", i), Type: "text/plain", Data: validData}
		}

		bad := map[string][]phoneAttachment{
			"six_files":           six,
			"empty_name":          {{Name: "", Type: "text/plain", Data: validData}},
			"whitespace_name":     {{Name: "   ", Type: "text/plain", Data: validData}},
			"leading_space_name":  {{Name: " a.txt", Type: "text/plain", Data: validData}},
			"trailing_space_name": {{Name: "a.txt ", Type: "text/plain", Data: validData}},
			"dot_name":            {{Name: ".", Type: "text/plain", Data: validData}},
			"dotdot_name":         {{Name: "..", Type: "text/plain", Data: validData}},
			"slash_name":          {{Name: "dir/a.txt", Type: "text/plain", Data: validData}},
			"backslash_name":      {{Name: `dir\a.txt`, Type: "text/plain", Data: validData}},
			"crlf_name":           {{Name: "a.txt\r\nBcc: x@example.org", Type: "text/plain", Data: validData}},
			"nul_name":            {{Name: "a\x00.txt", Type: "text/plain", Data: validData}},
			"bidi_rlo_name":       {{Name: "invoice\u202efdp.exe", Type: "text/plain", Data: validData}},
			"long_name":           {{Name: strings.Repeat("a", phoneMaxFilenameBytes+1), Type: "text/plain", Data: validData}},
			"bad_type_no_slash":   {{Name: "a.txt", Type: "textplain", Data: validData}},
			"bad_type_empty_sub":  {{Name: "a.txt", Type: "text/", Data: validData}},
			"bad_type_crlf":       {{Name: "a.txt", Type: "text/plain\r\nX-Evil: 1", Data: validData}},
			"bad_type_too_long":   {{Name: "a.txt", Type: "application/" + strings.Repeat("x", phoneMaxMediaTypeBytes), Data: validData}},
			"bad_b64_chars":       {{Name: "a.txt", Type: "text/plain", Data: "not!base64!!"}},
			"bad_b64_unpadded":    {{Name: "a.txt", Type: "text/plain", Data: "YQ"}},
			"bad_b64_newline":     {{Name: "a.txt", Type: "text/plain", Data: "YWJj\r\n"}},
			"bad_b64_space":       {{Name: "a.txt", Type: "text/plain", Data: "YQ== "}},
			"bad_b64_noncanon":    {{Name: "a.txt", Type: "text/plain", Data: "AB=="}},
		}
		for name, atts := range bad {
			in := phoneAction{
				Action:      "new",
				From:        src.email,
				To:          "alice@example.org",
				Subject:     "Bad att",
				Text:        "Body",
				Attachments: atts,
			}
			if _, err := composePhone(in, src); err == nil {
				t.Errorf("case %s: expected error, got nil", name)
			}
		}
	})
}

func TestSignedPhoneSendWithBccAndAttachments(t *testing.T) {
	s, _ := ownerFixture(t)
	readerSeed(t, s)
	_, sent := phoneFixture(t, s)
	s.gmail.run = &worker{ctx: t.Context(), auth: login{Email: "demo@example.org"}}
	t.Cleanup(func() { s.gmail.run = nil })

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	device := &readerDevice{id: "phone-mime", key: &key.PublicKey}
	msgID := fingerprint([]byte("reader/" + bodyID(accountID("demo@example.org"), 7, imap.UID(1))))

	postRaw := func(raw []byte, sig string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, s.origin+"/reader/v1/action", bytes.NewReader(raw))
		if sig != "" {
			req.Header.Set("X-Action-Signature", sig)
		}
		w := httptest.NewRecorder()
		s.readerAction(w, req, device)
		return w
	}

	// 1. Signed new message with Bcc and Attachment preserves raw signature and delivers to Gmail.
	attBytes := []byte("Synthetic PDF payload 12345")
	payload := phoneAction{
		Action:  "new",
		Nonce:   fmt.Sprintf("%032x", 101),
		At:      time.Now().Unix(),
		From:    "demo@example.org",
		To:      "alice@example.org",
		Bcc:     "hidden@example.org",
		Subject: "Signed send",
		Text:    "Please see attached.",
		Attachments: []phoneAttachment{
			{Name: "notes.pdf", Type: "application/pdf", Data: base64.StdEncoding.EncodeToString(attBytes)},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	sig := signPhoneRaw(t, key, s.origin, device.id, raw)

	// Tampering with raw JSON (even adding whitespace or altering Bcc/attachment) fails signature with 403
	// and does not consume the nonce or contact Gmail.
	tamperedBcc := bytes.Replace(raw, []byte("hidden@example.org"), []byte("hacked@example.org"), 1)
	if w := postRaw(tamperedBcc, sig); w.Code != http.StatusForbidden {
		t.Fatalf("tampered Bcc expected 403, got %d", w.Code)
	}
	tamperedWhitespace := append(append([]byte(nil), raw...), ' ')
	if w := postRaw(tamperedWhitespace, sig); w.Code != http.StatusForbidden {
		t.Fatalf("tampered whitespace expected 403, got %d", w.Code)
	}
	if len(sent) != 0 {
		t.Fatalf("tampered requests must not contact Gmail, got %d", len(sent))
	}

	// Exact signed raw payload succeeds with 200 and sends valid multipart MIME with Bcc to Gmail.
	if w := postRaw(raw, sig); w.Code != http.StatusOK {
		t.Fatalf("signed send expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	if len(sent) != 1 {
		t.Fatalf("expected 1 sent message, got %d", len(sent))
	}
	delivered := <-sent
	parsed, err := mail.ReadMessage(bytes.NewReader(delivered))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Header.Get("Bcc") != "hidden@example.org" || parsed.Header.Get("To") != "alice@example.org" {
		t.Fatalf("unexpected headers: To=%q Bcc=%q", parsed.Header.Get("To"), parsed.Header.Get("Bcc"))
	}

	// Replaying the exact signed payload fails with 409 and does not resend.
	if w := postRaw(raw, sig); w.Code != http.StatusConflict {
		t.Fatalf("replay expected 409, got %d", w.Code)
	}
	if len(sent) != 0 {
		t.Fatalf("replay must not resend")
	}

	// 2. Signed exact 5 MiB attachment payload passes HTTP body limit and reaches Gmail.
	oneMiB := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("Z"), 1<<20))
	fiveMiB := phoneAction{
		Action:  "new",
		Nonce:   fmt.Sprintf("%032x", 102),
		At:      time.Now().Unix(),
		From:    "demo@example.org",
		Bcc:     "only-bcc@example.org",
		Subject: "5 MiB",
		Text:    "Synthetic 5 MiB upload",
		Attachments: []phoneAttachment{
			{Name: "1.bin", Type: "application/octet-stream", Data: oneMiB},
			{Name: "2.bin", Type: "application/octet-stream", Data: oneMiB},
			{Name: "3.bin", Type: "application/octet-stream", Data: oneMiB},
			{Name: "4.bin", Type: "application/octet-stream", Data: oneMiB},
			{Name: "5.bin", Type: "application/octet-stream", Data: oneMiB},
		},
	}
	raw5, err := json.Marshal(fiveMiB)
	if err != nil {
		t.Fatal(err)
	}
	if w := postRaw(raw5, signPhoneRaw(t, key, s.origin, device.id, raw5)); w.Code != http.StatusOK {
		t.Fatalf("5 MiB signed send expected 200, got %d", w.Code)
	}
	if len(sent) != 1 {
		t.Fatalf("expected 1 sent 5 MiB message, got %d", len(sent))
	}
	<-sent

	// 3. Aggregate > 5 MiB returns 413 without contacting Gmail.
	over5 := fiveMiB
	over5.Nonce = fmt.Sprintf("%032x", 103)
	over5.Attachments = append([]phoneAttachment(nil), fiveMiB.Attachments...)
	over5.Attachments[4].Data = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("Z"), (1<<20)+1))
	rawOver5, _ := json.Marshal(over5)
	if w := postRaw(rawOver5, signPhoneRaw(t, key, s.origin, device.id, rawOver5)); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("5 MiB + 1 expected 413, got %d", w.Code)
	}
	if len(sent) != 0 {
		t.Fatal("oversized attachments must not contact Gmail")
	}

	// 4. Raw HTTP request body exceeding phoneActionBodyLimit returns 413.
	huge := bytes.Repeat([]byte(" "), phoneActionBodyLimit+1)
	if w := postRaw(huge, sig); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("HTTP body > limit expected 413, got %d", w.Code)
	}

	// 5. Unknown field inside attachment object rejected with 400.
	unknownAtt := []byte(`{"Action":"new","Nonce":"` + fmt.Sprintf("%032x", 104) + `","At":` + fmt.Sprintf("%d", time.Now().Unix()) + `,"From":"demo@example.org","To":"alice@example.org","Text":"hi","Attachments":[{"Name":"a.txt","Type":"text/plain","Data":"YQ==","Extra":1}]}`)
	if w := postRaw(unknownAtt, signPhoneRaw(t, key, s.origin, device.id, unknownAtt)); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown attachment field expected 400, got %d", w.Code)
	}

	// 6. Non-send actions reject non-empty Bcc or Attachments with 400 (and unsigned non-prepare still gets 403).
	readWithAtt := phoneAction{
		Action:      "read",
		ID:          msgID,
		Nonce:       fmt.Sprintf("%032x", 105),
		At:          time.Now().Unix(),
		Bcc:         "hidden@example.org",
		Attachments: []phoneAttachment{{Name: "a.txt", Type: "text/plain", Data: "YQ=="}},
	}
	rawRead, _ := json.Marshal(readWithAtt)
	if w := postRaw(rawRead, ""); w.Code != http.StatusForbidden {
		t.Fatalf("unsigned read with attachments expected 403, got %d", w.Code)
	}
	if w := postRaw(rawRead, signPhoneRaw(t, key, s.origin, device.id, rawRead)); w.Code != http.StatusBadRequest {
		t.Fatalf("signed read with Bcc/Attachments expected 400, got %d", w.Code)
	}
	prepareWithBcc := []byte(`{"Action":"prepare","ID":"` + msgID + `","Bcc":"hidden@example.org"}`)
	if w := postRaw(prepareWithBcc, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("prepare with Bcc expected 400, got %d", w.Code)
	}

	// 7. Invalid filename on signed send returns 422 without contacting Gmail.
	badFile := phoneAction{
		Action:      "new",
		Nonce:       fmt.Sprintf("%032x", 106),
		At:          time.Now().Unix(),
		From:        "demo@example.org",
		To:          "alice@example.org",
		Subject:     "Bad file",
		Text:        "Body",
		Attachments: []phoneAttachment{{Name: "../secret.txt", Type: "text/plain", Data: "YQ=="}},
	}
	rawBadFile, _ := json.Marshal(badFile)
	if w := postRaw(rawBadFile, signPhoneRaw(t, key, s.origin, device.id, rawBadFile)); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid filename expected 422, got %d", w.Code)
	}
	if len(sent) != 0 {
		t.Fatal("invalid filename must not contact Gmail")
	}
}
