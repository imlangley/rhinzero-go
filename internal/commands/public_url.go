package commands

import (
	"net/url"
	"strings"
	"unicode"

	"github.com/imlangley/rhinzero-go/internal/download"
)

// maxPublicURL bounds a link taken from a provider or a user; signed media links
// stay well below it.
const maxPublicURL = 4096

// publicURL returns the trimmed link when it is safe to show, fetch or hand to a
// provider, else "": absolute http(s), no login details, no spaces or control
// characters, and not this machine or a private network.
func publicURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) > maxPublicURL || strings.ContainsFunc(raw, func(r rune) bool {
		return r == unicode.ReplacementChar || unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || download.ValidatePublicURL(raw) != nil {
		return ""
	}
	return raw
}

// isHTTPSURL reports whether raw is a public link over https.
func isHTTPSURL(raw string) bool {
	return strings.HasPrefix(strings.ToLower(publicURL(raw)), "https://")
}
