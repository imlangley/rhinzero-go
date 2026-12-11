// input.go — v1 helpers/inputSanitizer.js contract: the AI-bound text is
// stripped of JID-shaped mentions, whitespace-collapsed, trimmed and capped in
// UTF-16 code units. Natural "@" prose (emails) is preserved because only
// @<5-15 digits> matches. Quoted text gets the same stripping without the cap.
package ai

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf16"
)

// DefaultInputMaxChars is v1 DEFAULT_AI_INPUT_MAX_CHARS (AI_INPUT_MAX_CHARS,
// floor 500).
const DefaultInputMaxChars = 4000

// jidMentionPattern is v1's /@\d{5,15}(?:@s\.whatsapp\.net)?\b/.
var jidMentionPattern = regexp.MustCompile(`@\d{5,15}(?:@s\.whatsapp\.net)?\b`)

func collapseWhitespace(s string) string { return strings.Join(strings.Fields(s), " ") }

// SanitizeQuotedText is v1 sanitizeReplyQuotedText: strip JID mentions, collapse
// whitespace, trim. Empty is allowed (caller decides no-work).
func SanitizeQuotedText(text string) string {
	return collapseWhitespace(jidMentionPattern.ReplaceAllString(text, ""))
}

// SanitizeInputText is v1 sanitizeAiInputText + truncateAiInputText: strip
// mentions, collapse whitespace, trim, then cap at maxChars UTF-16 units with
// v1's truncation marker. A zero/negative maxChars falls back to the default.
func SanitizeInputText(text string, maxChars int) string {
	if maxChars <= 0 {
		maxChars = DefaultInputMaxChars
	}
	sanitized := SanitizeQuotedText(text)
	if utf16Len(sanitized) <= maxChars {
		return sanitized
	}
	return truncateUTF16(sanitized, maxChars) +
		fmt.Sprintf("\n\n[pesan dipotong otomatis: terlalu panjang, batas %d karakter]", maxChars)
}

// utf16Len counts UTF-16 code units without allocating. Invalid UTF-8 decodes
// to RuneError (one unit), matching utf16.Encode([]rune(s)).
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// truncateUTF16 cuts at a rune boundary counting UTF-16 code units, like v1's
// String.slice(0, maxChars).
func truncateUTF16(s string, max int) string {
	var b strings.Builder
	units := 0
	for _, r := range s {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		if units+w > max {
			break
		}
		b.WriteRune(r)
		units += w
	}
	return strings.TrimSpace(b.String())
}
