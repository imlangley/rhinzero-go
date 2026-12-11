package ai

import (
	"strings"
	"testing"
)

// referenceTruncateRunes is the pre-change implementation: always convert to
// []rune, which turns invalid UTF-8 bytes into U+FFFD when clipping.
func referenceTruncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func TestTruncateRunesMatchesReference(t *testing.T) {
	cases := []struct {
		name string
		s    string
		max  int
	}{
		{"empty", "", 16},
		{"zero max", "abc", 0},
		{"negative max", "abc", -3},
		{"fits exact", "abc", 3},
		{"fits under", "abc", 4},
		{"ascii clip", "abcdef", 3},
		{"unicode clip", "héllo", 3},
		{"cjk clip", "日本語abc", 2},
		{"astral clip", "😀😀😀", 2},
		{"astral exact", "😀😀😀", 3},
		{"invalid within cap", string([]byte{'a', 0xff, 'b'}), 16},
		{"invalid clipped", string([]byte{'a', 0xff, 'b'}), 2},
		{"invalid only", string([]byte{0xff, 0xfe}), 1},
		{"long unicode", strings.Repeat("é", 10), 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := truncateRunes(tc.s, tc.max)
			if want := referenceTruncateRunes(tc.s, tc.max); got != want {
				t.Fatalf("truncateRunes(%q, %d) = %q, want %q", tc.s, tc.max, got, want)
			}
		})
	}

	// Invalid UTF-8 that already fits must keep its original bytes; only the
	// clipped path replaces bytes with U+FFFD, exactly as string([]rune) did.
	invalid := string([]byte{'a', 0xff, 'b'})
	if got := truncateRunes(invalid, 16); got != invalid {
		t.Errorf("within-cap invalid = %q, want original bytes", got)
	}
	if got, want := truncateRunes(invalid, 2), "a\uFFFD"; got != want {
		t.Errorf("clipped invalid = %q, want %q", got, want)
	}
}
