// prefix_perf_test.go — pins the hoisted prefix splitter to the exact behavior
// of the original per-call regexp.MustCompile(`[\\/]+`), and gives a small
// measurement affordance for the sanitizer. No signing/config code is touched.
package r2

import (
	"regexp"
	"strings"
	"testing"
)

// TestSanitizePrefixMatchesInlineRegex checks every separator/traversal shape
// against a fresh copy of the original expression, so hoisting cannot silently
// change the object-key prefix (and therefore the signed key/signature).
func TestSanitizePrefixMatchesInlineRegex(t *testing.T) {
	inline := regexp.MustCompile(`[\\/]+`)
	for _, prefix := range []string{
		"image-edit",
		"a//b/../c",
		"a\\\\b\\c",                      // repeated backslashes
		"..\\..\\etc",                    // traversal via backslash
		"pr\u00e9fix/\u5b50\u76ee\u5f55", // non-ASCII segments
		"",
		"////",
		strings.Repeat("seg/", 40) + "tail",
	} {
		// Legacy maps "" to "misc" before splitting. Apply that default to the
		// reference copy only; keep the original input for the failure report.
		ref := prefix
		if ref == "" {
			ref = "misc"
		}
		parts := inline.Split(ref, -1)
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if seg := sanitizeKeySegment(part); seg != "" {
				out = append(out, seg)
			}
		}
		want := "misc"
		if len(out) > 0 {
			want = strings.Join(out, "/")
		}
		if got := sanitizePrefix(prefix); got != want {
			t.Errorf("sanitizePrefix(%q) = %q, want %q", prefix, got, want)
		}
	}
}

func BenchmarkR2SanitizePrefix(b *testing.B) {
	prefixes := []string{"delivery", "a//b/../c", "a\\\\b", "image-edit"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := sanitizePrefix(prefixes[i%len(prefixes)]); got == "" {
			b.Fatal("empty sanitized prefix")
		}
	}
}
