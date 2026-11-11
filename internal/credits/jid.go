// Package credits ports v1's toolkit/credit (featureCosts, creditCore) and
// toolkit/ownerIdentity to Go: the command cost table, the 12h WIB credit
// window, affinity tiers, and owner identity matching. High-level credit
// reservation lives in service.go on top of internal/store's atomic ledger.
package credits

import (
	"strconv"
	"strings"
	"sync/atomic"
)

// JIDParts is the parsed shape of a WhatsApp JID (v1 connection/jid.js
// splitJidParts parity). Device is the companion suffix of "user:14@server".
type JIDParts struct {
	User   string
	Server string
	Device int
}

// SplitJIDParts parses "user:device@server" without allocating more than the
// returned struct. Malformed or empty input yields the zero struct.
func SplitJIDParts(jid string) JIDParts {
	raw := strings.TrimSpace(jid)
	if raw == "" {
		return JIDParts{}
	}
	user, server := raw, ""
	if at := strings.LastIndex(raw, "@"); at >= 0 {
		user, server = raw[:at], raw[at+1:]
	}
	device := 0
	if colon := strings.LastIndex(user, ":"); colon >= 0 {
		if n, err := strconv.Atoi(user[colon+1:]); err == nil && n >= 0 {
			device = n
			user = user[:colon]
		}
	}
	return JIDParts{User: user, Server: server, Device: device}
}

// StripDevice removes the ":device" companion suffix (v1 stripDevice parity):
// "628xxx:14@s.whatsapp.net" → "628xxx@s.whatsapp.net".
func StripDevice(jid string) string {
	p := SplitJIDParts(jid)
	if p.User == "" {
		return ""
	}
	if p.Server == "" {
		return p.User
	}
	return p.User + "@" + p.Server
}

// NormalizePhoneDigits reduces any owner/sender value — "+62 812-3456:14@s.whatsapp.net",
// "628xxx:14@s.whatsapp.net", "628xxx" — to its bare digit string.
func NormalizePhoneDigits(v string) string {
	p := SplitJIDParts(v)
	var b strings.Builder
	b.Grow(len(p.User))
	for _, r := range p.User {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// CanonicalUserJID normalizes a personal JID to its stable primary form:
// phone JIDs become "<digits>@s.whatsapp.net" (device stripped); @lid and
// @g.us keep their (device-stripped) user@server form. Store profile rows are
// keyed by this value.
func CanonicalUserJID(jid string) string {
	p := SplitJIDParts(jid)
	if p.User == "" {
		return ""
	}
	if p.Server == "s.whatsapp.net" || p.Server == "" {
		digits := NormalizePhoneDigits(p.User)
		if digits == "" {
			return ""
		}
		return digits + "@s.whatsapp.net"
	}
	return p.User + "@" + p.Server
}

// OwnerMatcher answers "is this sender an owner?" in O(1) against the set of
// owner numbers built from Env.BotOwnerNumbers + FileConfig.Owner (v1
// ownerIdentity.js parity: digits-only comparison, so device suffixes and
// formatting can never spoof or defeat a match). Reload swaps the set for a
// fresh config snapshot atomically.
type OwnerMatcher struct {
	set atomic.Pointer[map[string]struct{}]
}

// NewOwnerMatcher builds the matcher from env and config.json owner lists.
// Both accept any mix of raw JIDs and formatted numbers.
func NewOwnerMatcher(envNumbers, fileOwners []string) *OwnerMatcher {
	m := &OwnerMatcher{}
	m.Reload(envNumbers, fileOwners)
	return m
}

// Reload atomically replaces the owner set (dynamic config snapshot check).
func (m *OwnerMatcher) Reload(envNumbers, fileOwners []string) {
	set := make(map[string]struct{}, len(envNumbers)+len(fileOwners))
	for _, src := range [][]string{envNumbers, fileOwners} {
		for _, v := range src {
			if d := NormalizePhoneDigits(v); d != "" {
				set[d] = struct{}{}
			}
		}
	}
	m.set.Store(&set)
}

// IsOwner reports whether senderJID or senderLID matches a configured owner
// number. Device suffixes (":12") and formatting ("+62-812...") are stripped
// before lookup, so neither can trick it. An empty set matches nothing.
func (m *OwnerMatcher) IsOwner(senderJID, senderLID string) bool {
	set := m.set.Load()
	if set == nil || len(*set) == 0 {
		return false
	}
	if d := NormalizePhoneDigits(senderJID); d != "" {
		if _, ok := (*set)[d]; ok {
			return true
		}
	}
	if d := NormalizePhoneDigits(senderLID); d != "" {
		if _, ok := (*set)[d]; ok {
			return true
		}
	}
	return false
}
