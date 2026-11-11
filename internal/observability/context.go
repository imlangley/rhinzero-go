package observability

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
)

// ChatKind values for TraceMeta.ChatKind.
const (
	ChatDM    = "dm"
	ChatGroup = "group"
)

// TraceMeta carries immutable per-message observability context through the
// pipeline. SenderHash is a privacy-safe short hash — never the raw phone.
type TraceMeta struct {
	MessageID  string
	Command    string
	ChatKind   string // dm | group
	SenderHash string
}

type traceKey struct{}

// WithTrace returns a child context carrying meta.
func WithTrace(ctx context.Context, meta TraceMeta) context.Context {
	return context.WithValue(ctx, traceKey{}, meta)
}

// HashSender derives a stable, privacy-safe 12-hex-char sender identifier
// from a JID or phone number. The raw input is never logged.
func HashSender(jidOrPhone string) string {
	sum := sha256.Sum256([]byte(jidOrPhone))
	return hex.EncodeToString(sum[:6])
}

// ChatKind maps an is-group flag onto the ChatKind constants.
func ChatKind(isGroup bool) string {
	if isGroup {
		return ChatGroup
	}
	return ChatDM
}
