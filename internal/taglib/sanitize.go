package taglib

import (
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// sanitize cleans one value before it reaches TagLib: invalid UTF-8 becomes U+FFFD (TagLib drops
// the whole string on one bad byte), NULs go, CRLF/CR become LF, the result is NFC and trimmed.
func sanitize(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.ReplaceAll(s, "\x00", "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(norm.NFC.String(s))
}

// sanitizeAll sanitizes vs and drops values left empty, so no empty data atom or frame is written.
func sanitizeAll(vs []string) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		if v = sanitize(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// truncateUTF8 cuts s to at most n bytes without splitting a code point (Nero chapter titles hold at most 255 bytes).
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
