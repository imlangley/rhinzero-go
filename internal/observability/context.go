package observability

import (
	"crypto/sha256"
	"encoding/hex"
)

// ChatKind values for per-message log fields.
const (
	ChatDM    = "dm"
	ChatGroup = "group"
)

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
