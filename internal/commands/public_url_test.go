package commands

import (
	"strings"
	"testing"
)

func TestPublicURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://example.com/a?b=1":   true,
		" http://example.com ":        true,
		"HTTPS://example.com/x":       true,
		"":                            false,
		"ftp://example.com":           false,
		"https://":                    false,
		"http://127.0.0.1/":           false,
		"http://100.64.0.1/":          false,
		"http://app.localhost/":       false,
		"https://user:pw@example.com": false,
		"https://example.com/a b":     false,
		"https://example.com/" + strings.Repeat("a", maxPublicURL): false,
	} {
		if got := publicURL(raw); (got != "") != want || got != "" && got != strings.TrimSpace(raw) {
			t.Errorf("publicURL(%.40q) = %.40q, want accepted=%v", raw, got, want)
		}
	}
	if isHTTPSURL("http://example.com") || !isHTTPSURL("HTTPS://example.com") {
		t.Error("isHTTPSURL must accept only https")
	}
}
