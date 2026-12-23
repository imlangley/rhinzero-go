package media

import "unicode/utf8"

// CutRunes caps s at max characters without splitting one; max <= 0 gives "".
func CutRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.ValidString(s) {
		// Count runes without allocating; return the original string when it
		// already fits (the common case for the 16/500 caps).
		n := 0
		for i := range s {
			if n == max {
				return s[:i]
			}
			n++
		}
		return s
	}
	// Invalid UTF-8: keep the exact []rune conversion semantics (each invalid
	// byte becomes U+FFFD) for the clipped result.
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
