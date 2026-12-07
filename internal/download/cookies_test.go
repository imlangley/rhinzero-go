package download

import (
	"reflect"
	"testing"
)

// TestCookieLineHelpers pins the splitter semantics the cookie sync depends on:
// empty input, a trailing newline and CRLF must not shift rows.
func TestCookieLineHelpers(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"empty", "", nil},
		{"no newline", "a", []string{"a"}},
		{"trailing newline", "a\n", []string{"a"}},
		{"blank interior", "a\n\nb\n", []string{"a", "", "b"}},
		{"crlf", "a\r\nb\r\n", []string{"a", "b"}},
		{"only newline", "\n", []string{""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := splitLines(tc.in); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("splitLines(%q) = %#v, want %#v", tc.in, got, tc.want)
			}
		})
	}
}
