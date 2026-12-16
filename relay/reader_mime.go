// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	phoneActionBodyLimit    = 9 << 20
	phoneMaxTextBytes       = 512 << 10
	phoneMaxSubjectBytes    = 800
	phoneMaxAttachments     = 5
	phoneMaxAttachmentBytes = 5 << 20
	phoneMaxFilenameBytes   = 200
	phoneMaxMediaTypeBytes  = 255
)

var errPhoneTooLarge = errors.New("phone message exceeds size limit")

type phoneAttachment struct {
	Name, Type, Data string
}

type decodedPhoneAttachment struct {
	name      string
	mediaType string
	data      []byte
}

func isStrictStdBase64(s string) bool {
	if len(s)%4 != 0 {
		return false
	}
	if len(s) == 0 {
		return true
	}
	pad := 0
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == '=' {
			if i < len(s)-2 {
				return false
			}
			pad++
			continue
		}
		if pad > 0 {
			return false
		}
		ok := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '+' || b == '/'
		if !ok {
			return false
		}
	}
	return pad <= 2
}

func validatePhoneAttachmentName(name string) error {
	if name == "" || len(name) > phoneMaxFilenameBytes || !utf8.ValidString(name) || strings.TrimSpace(name) != name {
		return errGmailInvalidMIME
	}
	if name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return errGmailInvalidMIME
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return errGmailInvalidMIME
		}
	}
	return nil
}

func isMIMETokenByte(b byte) bool {
	if (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '!', '#', '$', '&', '-', '^', '_', '.', '+':
		return true
	default:
		return false
	}
}

func normalizePhoneAttachmentType(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "application/octet-stream", nil
	}
	if len(raw) > phoneMaxMediaTypeBytes || !utf8.ValidString(raw) || hasControlChar(raw) {
		return "", errGmailInvalidMIME
	}
	mediaType, _, err := mime.ParseMediaType(trimmed)
	if err != nil {
		return "", errGmailInvalidMIME
	}
	major, minor, ok := strings.Cut(mediaType, "/")
	if !ok || major == "" || minor == "" || len(major) > 127 || len(minor) > 127 || strings.Contains(minor, "/") {
		return "", errGmailInvalidMIME
	}
	for i := 0; i < len(major); i++ {
		if !isMIMETokenByte(major[i]) {
			return "", errGmailInvalidMIME
		}
	}
	for i := 0; i < len(minor); i++ {
		if !isMIMETokenByte(minor[i]) {
			return "", errGmailInvalidMIME
		}
	}
	// RFC 2046 forbids base64 transfer encoding on multipart/* and message/* entities,
	// and downgrading them also prevents MIME structure smuggling.
	if major == "multipart" || major == "message" {
		return "application/octet-stream", nil
	}
	return major + "/" + minor, nil
}

func decodePhoneAttachments(items []phoneAttachment) ([]decodedPhoneAttachment, error) {
	if len(items) == 0 {
		return nil, nil
	}
	if len(items) > phoneMaxAttachments {
		return nil, errGmailInvalidMIME
	}
	out := make([]decodedPhoneAttachment, 0, len(items))
	totalDecoded := 0
	for _, item := range items {
		if err := validatePhoneAttachmentName(item.Name); err != nil {
			return nil, err
		}
		mediaType, err := normalizePhoneAttachmentType(item.Type)
		if err != nil {
			return nil, err
		}
		if !isStrictStdBase64(item.Data) {
			return nil, errGmailInvalidMIME
		}
		remaining := phoneMaxAttachmentBytes - totalDecoded
		if len(item.Data) > base64.StdEncoding.EncodedLen(remaining) {
			return nil, errPhoneTooLarge
		}
		decoded, err := base64.StdEncoding.Strict().DecodeString(item.Data)
		if err != nil {
			return nil, errGmailInvalidMIME
		}
		if len(decoded) > remaining {
			return nil, errPhoneTooLarge
		}
		totalDecoded += len(decoded)
		out = append(out, decodedPhoneAttachment{
			name:      item.Name,
			mediaType: mediaType,
			data:      decoded,
		})
	}
	return out, nil
}

func parsePhoneRecipients(toRaw, ccRaw, bccRaw string) (to, cc, bcc []string, err error) {
	parseField := func(raw string) ([]string, error) {
		if len(raw) > gmailSendMaxFieldLen {
			return nil, errGmailInvalidMIME
		}
		if strings.TrimSpace(raw) == "" {
			return nil, nil
		}
		return parseStrictAddressList(raw)
	}
	rawTo, err := parseField(toRaw)
	if err != nil {
		return nil, nil, nil, err
	}
	rawCc, err := parseField(ccRaw)
	if err != nil {
		return nil, nil, nil, err
	}
	rawBcc, err := parseField(bccRaw)
	if err != nil {
		return nil, nil, nil, err
	}
	totalEntries := len(rawTo) + len(rawCc) + len(rawBcc)
	if totalEntries == 0 || totalEntries > gmailSendMaxRecipients {
		return nil, nil, nil, errGmailInvalidMIME
	}
	seen := make(map[string]struct{}, totalEntries)
	dedup := func(list []string) []string {
		var unique []string
		for _, addr := range list {
			if _, ok := seen[addr]; ok {
				continue
			}
			seen[addr] = struct{}{}
			unique = append(unique, addr)
		}
		return unique
	}
	to = dedup(rawTo)
	cc = dedup(rawCc)
	bcc = dedup(rawBcc)
	return to, cc, bcc, nil
}

func encodePhoneSubject(subject string) string {
	encoded := mime.QEncoding.Encode("utf-8", subject)
	if !strings.HasPrefix(encoded, "=?utf-8?q?") {
		return encoded
	}
	return strings.ReplaceAll(encoded, "?= =?utf-8?q?", "?=\r\n =?utf-8?q?")
}

func writeBase64Wrapped(w io.Writer, data []byte, trailingCRLF bool) error {
	if len(data) == 0 {
		return nil
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	for len(encoded) > 0 {
		n := min(76, len(encoded))
		if _, err := io.WriteString(w, encoded[:n]); err != nil {
			return err
		}
		encoded = encoded[n:]
		if trailingCRLF || len(encoded) > 0 {
			if _, err := io.WriteString(w, "\r\n"); err != nil {
				return err
			}
		}
	}
	return nil
}

func generateMIMEBoundary() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	// "_" cannot occur in standard base64 bodies, and 192 random bits prevent prediction.
	return "=_MailCraft_" + hex.EncodeToString(b[:]), nil
}

// composePhone builds a validated RFC 5322 message for Gmail API delivery.
// Gmail API strips the top-level Bcc header before delivering copies to recipients.
func composePhone(in phoneAction, src phoneSource) ([]byte, error) {
	return composePhoneMIME(in, src, true)
}

func composePhoneMIME(in phoneAction, src phoneSource, allowBccHeader bool) ([]byte, error) {
	from := canonicalEmailAddress(src.email)
	if from == "" || !strings.EqualFold(in.From, from) {
		return nil, errGmailInvalidMIME
	}
	if !utf8.ValidString(in.Subject) || hasControlChar(in.Subject) || len(in.Subject) > phoneMaxSubjectBytes {
		return nil, errGmailInvalidMIME
	}
	if !utf8.ValidString(in.Text) || strings.ContainsRune(in.Text, 0) {
		return nil, errGmailInvalidMIME
	}
	if len(in.Text) > phoneMaxTextBytes {
		return nil, errPhoneTooLarge
	}
	if len(in.Attachments) == 0 && strings.TrimSpace(in.Text) == "" {
		return nil, errGmailInvalidMIME
	}

	to, cc, bcc, err := parsePhoneRecipients(in.To, in.Cc, in.Bcc)
	if err != nil {
		return nil, err
	}
	// Never emit a Bcc header for non-Gmail transports, and never silently drop Bcc recipients.
	if len(bcc) > 0 && !allowBccHeader {
		return nil, errGmailInvalidMIME
	}

	attachments, err := decodePhoneAttachments(in.Attachments)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "From: %s\r\n", from)
	if len(to) > 0 {
		fmt.Fprintf(&buf, "To: %s\r\n", strings.Join(to, ",\r\n "))
	}
	if len(cc) > 0 {
		fmt.Fprintf(&buf, "Cc: %s\r\n", strings.Join(cc, ",\r\n "))
	}
	if len(bcc) > 0 {
		fmt.Fprintf(&buf, "Bcc: %s\r\n", strings.Join(bcc, ",\r\n "))
	}
	fmt.Fprintf(&buf, "Date: %s\r\nSubject: %s\r\n", time.Now().UTC().Format(time.RFC1123Z), encodePhoneSubject(in.Subject))

	if in.Action == "reply" || in.Action == "replyAll" {
		h := sourceHeader(src)
		parent := strings.TrimSpace(h.Get("Message-Id"))
		safe := func(v string) bool {
			return len(v) > 4 && len(v) <= 254 && strings.HasPrefix(v, "<") && strings.HasSuffix(v, ">") && canonicalEmailAddress(v[1:len(v)-1]) != ""
		}
		if safe(parent) {
			fmt.Fprintf(&buf, "In-Reply-To: %s\r\nReferences: ", parent)
			refs := strings.Fields(h.Get("References"))
			for _, v := range refs[max(0, len(refs)-20):] {
				if safe(v) && v != parent {
					fmt.Fprintf(&buf, "%s\r\n ", v)
				}
			}
			fmt.Fprintf(&buf, "%s\r\n", parent)
		}
	}

	body := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(in.Text)
	crlfBody := []byte(strings.ReplaceAll(body, "\n", "\r\n"))

	if len(attachments) == 0 {
		buf.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n")
		if err := writeBase64Wrapped(&buf, crlfBody, true); err != nil {
			return nil, errGmailInvalidMIME
		}
	} else {
		boundary, err := generateMIMEBoundary()
		if err != nil {
			return nil, errGmailInvalidMIME
		}
		topCT := mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": boundary})
		if topCT == "" || hasControlChar(topCT) {
			return nil, errGmailInvalidMIME
		}
		fmt.Fprintf(&buf, "MIME-Version: 1.0\r\nContent-Type: %s\r\n\r\n", topCT)

		mw := multipart.NewWriter(&buf)
		if err := mw.SetBoundary(boundary); err != nil {
			return nil, errGmailInvalidMIME
		}
		textPart, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {"text/plain; charset=UTF-8"},
			"Content-Transfer-Encoding": {"base64"},
		})
		if err != nil {
			return nil, errGmailInvalidMIME
		}
		if err := writeBase64Wrapped(textPart, crlfBody, false); err != nil {
			return nil, errGmailInvalidMIME
		}

		for _, att := range attachments {
			ctHeader := mime.FormatMediaType(att.mediaType, map[string]string{"name": att.name})
			cdHeader := mime.FormatMediaType("attachment", map[string]string{"filename": att.name})
			if ctHeader == "" || cdHeader == "" || hasControlChar(ctHeader) || hasControlChar(cdHeader) {
				return nil, errGmailInvalidMIME
			}
			part, err := mw.CreatePart(textproto.MIMEHeader{
				"Content-Type":              {ctHeader},
				"Content-Disposition":       {cdHeader},
				"Content-Transfer-Encoding": {"base64"},
			})
			if err != nil {
				return nil, errGmailInvalidMIME
			}
			if err := writeBase64Wrapped(part, att.data, false); err != nil {
				return nil, errGmailInvalidMIME
			}
		}
		if err := mw.Close(); err != nil {
			return nil, errGmailInvalidMIME
		}
	}

	raw := buf.Bytes()
	if len(raw) > gmailSendRawLimit {
		return nil, errPhoneTooLarge
	}
	if err := validateGmailSendMIME(raw, from); err != nil {
		return nil, err
	}
	return raw, nil
}
