package composer

import (
	"strings"
	"testing"
)

// referenceMediaOriginLabel is the pre-change implementation, kept to pin the
// exact output of the single-computation version.
func referenceMediaOriginLabel(origin string) string {
	switch strings.ToLower(strings.TrimSpace(origin)) {
	case "quoted", "current":
		return strings.ToLower(strings.TrimSpace(origin))
	default:
		return "none"
	}
}

func TestMediaOriginLabelMatchesReference(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "none"},
		{" ", "none"},
		{"quoted", "quoted"},
		{"QUOTED", "quoted"},
		{" Quoted ", "quoted"},
		{"current", "current"},
		{"CURRENT", "current"},
		{"\tcurrent\n", "current"},
		{"\u00a0quoted\u00a0", "quoted"},
		{"\u2003current\u2003", "current"},
		{"reply", "none"},
		{"image", "none"},
		{"none", "none"},
		{"quoted current", "none"},
	}
	for _, tc := range cases {
		got := mediaOriginLabel(tc.in)
		if got != tc.want {
			t.Errorf("mediaOriginLabel(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if ref := referenceMediaOriginLabel(tc.in); got != ref {
			t.Errorf("mediaOriginLabel(%q) = %q, reference = %q", tc.in, got, ref)
		}
	}
}
