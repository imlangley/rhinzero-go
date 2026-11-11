// Package ephemeral ports v1's connection/ephemeralPolicy.js: the
// owner-controlled global disappearing-message policy with its three scopes
// (all / group / private), the send-time guard, and the chat sweep.
//
// v1 quirks enforced here (each covered by an acceptance test):
//
//   - Group ON uses 86400s; a zero duration to the group-enable IQ is rejected
//     outright — the live WhatsApp server answers setEphemeralDuration(jid, 0)
//     with "400 bad-request".
//   - Group OFF is the boolean setting path (setSetting(jid, "ephemeral",
//     false)), never a zero duration.
//   - Every private/all toggle rewrites the account default for NEW 1:1 chats
//     (profile.setDisappearingMode) even when the chat list is empty —
//     skipping it would let a brand-new chat start with a 24h timer after the
//     owner turned the feature off.
//   - The sweep starts changes in parallel (concurrency 6) with a jittered
//     120–400ms gap and aborts after 5 consecutive failures (throttle/disconnect
//     shape). Unknown groups get a metadata query first so a stale group cannot
//     turn a toggle into a blind "400 bad-request".
package ephemeral

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

// OnSeconds is the disappearing duration used when a switch is turned ON
// (24 hours, v1 EPHEMERAL_ON_SECONDS).
const OnSeconds uint32 = 86400

// Sweep timing constants (v1 EPHEMERAL_DELAY_MIN_MS / MAX_MS / CONCURRENCY /
// ABORT_AFTER_FAILURES).
const (
	SweepDelayMinMS = 120
	SweepDelayMaxMS = 400
	SweepWorkerN    = 6
	AbortAfterFails = 5
)

// ErrZeroDurationForbidden guards quirk (a): WhatsApp answers
// setEphemeralDuration(jid, 0) with "400 bad-request", so a zero duration must
// never reach the group-enable path (v1 routes disable through setSetting
// instead).
var ErrZeroDurationForbidden = errors.New("ephemeral: zero duration is forbidden on group enable (server 400 bad-request); use SetGroupEphemeralOff")

// ErrInvalidScope is returned when a toggle names an unknown scope.
var ErrInvalidScope = errors.New("ephemeral: invalid scope (want all|group|private)")

// GroupMeta is the subset of group metadata the policy needs.
type GroupMeta struct {
	JID        string
	Ephemeral  uint32 // 0 when the server reports no timer
	IsBotAdmin bool
}

// Transport abstracts the WhatsApp calls the policy drives, so every quirk is
// unit-testable against a fake (v1 client.group.* / client.profile.*).
type Transport interface {
	// SetGroupEphemeralOn maps to group.setEphemeralDuration(jid, seconds).
	SetGroupEphemeralOn(ctx context.Context, groupJID string, durationSec uint32) error
	// SetGroupEphemeralOff maps to group.setSetting(jid, "ephemeral", false).
	SetGroupEphemeralOff(ctx context.Context, groupJID string) error
	// SetDefaultDisappearingMode maps to profile.setDisappearingMode: the
	// account-wide default for NEW 1:1 chats only (seconds, 0 = off).
	SetDefaultDisappearingMode(ctx context.Context, durationSec uint32) error
	// QueryGroupMetadata maps to group.queryGroupMetadata.
	QueryGroupMetadata(ctx context.Context, groupJID string) (GroupMeta, error)
}

// --- flag / scope parsing (v1 parseEphemeralFlag / parseEphemeralScope) -----

// parseFlag parses a config/env-ish value: true/false, 1/0, on/off, yes/no.
// ok is false when the value is unset or unrecognized.
func parseFlag(value string) (enabled, ok bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "on", "yes":
		return true, true
	case "0", "false", "off", "no":
		return false, true
	default:
		return false, false
	}
}

var scopeRe = regexp.MustCompile(`^(?:(group|gc|priv|pc)-)?(on|off)$`)

// Scope is one policy scope.
type Scope string

const (
	ScopeAll     Scope = "all"
	ScopeGroup   Scope = "group"
	ScopePrivate Scope = "private"
)

// ParseScope parses the argument of `.set ephemeral <arg>`: on/off (all),
// group-on/group-off (gc accepted), priv-on/priv-off (pc accepted).
func ParseScope(value string) (Scope, bool, bool) {
	m := scopeRe.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return "", false, false
	}
	kind := strings.ToLower(m[1])
	var scope Scope
	switch {
	case kind == "":
		scope = ScopeAll
	case strings.HasPrefix(kind, "g"):
		scope = ScopeGroup
	default:
		scope = ScopePrivate
	}
	return scope, strings.EqualFold(m[2], "on"), true
}

// ScopeStates is one snapshot of the three config switches plus the env
// fallback. Values follow v2's three-state encoding for the RuntimeCfg ints
// (the JSON fields are plain ints, so all three states survive a save):
//
//	 1 = explicitly on
//	-1 = explicitly off   (".set ephemeral group-off" persists -1)
//	 0 = unset → inherit the master switch, then the env fallback
type ScopeStates struct {
	// All / Group / Private refluence cfg.ephemeral, cfg.ephemeralGroup,
	// cfg.ephemeralPrivate using the 1 / -1 / 0 encoding above.
	All, Group, Private int
	// EnvFallback mirrors the raw EPHEMERAL_MESSAGES value, "" when unset.
	EnvFallback string
}

// scopeEnabled mirrors v1 isEphemeralScopeEnabled: an explicit per-scope value
// wins; otherwise the master `all` switch (when it itself is explicit) decides;
// otherwise the env fallback; otherwise OFF. Default OFF.
func (s ScopeStates) scopeEnabled(scope Scope) bool {
	v := s.All
	if scope == ScopeGroup {
		v = s.Group
	} else if scope == ScopePrivate {
		v = s.Private
	}
	switch {
	case v == 1:
		return true
	case v == -1:
		return false
	}
	// Scope unset: an explicit master switch covers it.
	if scope != ScopeAll {
		if s.All == 1 {
			return true
		}
		if s.All == -1 {
			return false
		}
	}
	if enabled, ok := parseFlag(s.EnvFallback); ok {
		return enabled
	}
	return false
}

// IsScopeEnabled resolves one scope's policy: group, private, or all (the
// all-scope result equals "master enabled").
func IsScopeEnabled(states ScopeStates, scope Scope) bool {
	return states.scopeEnabled(scope)
}

// IsGroupJID reports whether a JID addresses a group chat (v1 isGroupChatJid).
func IsGroupJID(jid string) bool { return strings.HasSuffix(strings.ToLower(jid), "@g.us") }

// ToggleFunc is the full `.set ephemeral` application surface the command
// layer gets from the app wiring: it carries the config snapshot, the live
// transport and the joined-group list behind one call
// (v1 owner.js ephemeral switch handler).
type ToggleFunc func(ctx context.Context, states ScopeStates, scope Scope, enabled bool) error

// isPrivateJID reports whether a JID addresses a 1:1 chat (v1 isPrivateChatJid).
func isPrivateJID(jid string) bool {
	lower := strings.ToLower(jid)
	return strings.HasSuffix(lower, "@s.whatsapp.net") || strings.HasSuffix(lower, "@lid")
}

// ResolveExpiration returns the expiration to attach to a chat in the given
// scope: 86400 (24h) when ephemeral is enabled for that scope, 0 when disabled.
func ResolveExpiration(states ScopeStates, isGroup bool) uint32 {
	scope := ScopePrivate
	if isGroup {
		scope = ScopeGroup
	}
	if IsScopeEnabled(states, scope) {
		return OnSeconds
	}
	return 0
}

// ApplySendPolicy is the per-JID send guard called on EVERY send path
// (v1 applyEphemeralPolicy across send.js / carousel.js): it returns the
// ephemeral expiration to stamp on an outbound message for this chat.
// chatJID is used only to distinguish group from private scope; an empty JID
// resolves as the default (private). The returned expiration is 0 when the
// chat's scope is off, which the caller must attach as
// contextInfo.expiration = 0 to suppress any client-side auto-inject.
func ApplySendPolicy(states ScopeStates, chatJID string, isGroup bool) uint32 {
	return ResolveExpiration(states, isGroup)
}
