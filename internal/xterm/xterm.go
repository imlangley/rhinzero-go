// Package xterm resolves the XTerm/Termai API base URL + key the way v1
// toolkit/set/xtermApi.js does: env (XTERM_* then TERMAI_*) wins per field
// over config.json api.xterm, then the public defaults.
package xterm

import "strings"

const (
	// DefaultURL is v1 xtermApi.js:8 DEFAULT_XTERM_URL.
	DefaultURL = "https://api.termai.cc"
	// DefaultKey is the free public key v1 ships as config.json api.xterm.key.
	// It is not a secret: a user's own key in env/config overrides it.
	DefaultKey = "Bell409"
)

// Resolve picks the base URL + key. envURL/envKey beat cfgURL/cfgKey per
// field; empty fields fall through to the defaults (v1 xtermApi.js:11-21).
func Resolve(envURL, envKey, cfgURL, cfgKey string) (baseURL, key string) {
	baseURL, key = DefaultURL, DefaultKey
	if v := strings.TrimSpace(envURL); v != "" {
		baseURL = v
	} else if v := strings.TrimSpace(cfgURL); v != "" {
		baseURL = v
	}
	if v := strings.TrimSpace(envKey); v != "" {
		key = v
	} else if v := strings.TrimSpace(cfgKey); v != "" {
		key = v
	}
	return strings.TrimRight(baseURL, "/"), key
}
