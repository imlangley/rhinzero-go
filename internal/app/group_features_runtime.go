// group_features_runtime.go — the standalone bridge between the ingest
// contract and the pure groups.ShouldModerate decision. It exists so the
// dispatcher/runtime can ask "does this group message violate a feature?"
// without importing ingest into the groups package and without the groups
// package guessing identities.
//
// Every identity/flag is passed IN by the caller from real state:
//   - senderIsAdmin / senderIsOwner come from the dispatcher's group admin
//     check and the owner matcher (never parsed from the message text).
//   - botJID is the bot's own canonical JID, compared against the envelope's
//     MentionedJIDs to decide MentionsBot.
//
// The parent wires this into the runtime AFTER handoff (runtime.go is not
// touched here); this file only provides the pure mapping + tests.
package app

import (
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// mediaClassOf maps an ingest.MediaKind onto the coarse groups.MediaClass the
// media-block family keys on. Contacts and locations are not part of the
// media-block family and map to none.
func mediaClassOf(kind ingest.MediaKind) groups.MediaClass {
	switch kind {
	case ingest.MediaImage:
		return groups.MediaImage
	case ingest.MediaVideo, ingest.MediaGif:
		return groups.MediaVideo
	case ingest.MediaSticker, ingest.MediaAnimatedSticker:
		return groups.MediaSticker
	case ingest.MediaVoiceNote:
		return groups.MediaVoice
	case ingest.MediaAudio:
		return groups.MediaAudio
	case ingest.MediaDocument:
		return groups.MediaDoc
	default:
		return groups.MediaNone
	}
}

// mentionsBot reports whether the envelope mentions any of the bot's own JIDs
// (PN and LID when the store knows it).
//
// Matching is namespace-preserving: an identity resolves to a canonical
// user@server key only when it is a real 1:1 JID (phone @s.whatsapp.net or
// @lid), with the device suffix stripped via credits.SplitJIDParts. A LID and
// a phone JID never match on equal digits alone — LIDs are opaque and this
// bridge is only ever handed the bot's own JIDs, so it cannot prove a PN<->LID
// equivalence; treating equal digits as equal would let an unrelated @lid spoof
// the bot. Empty/malformed inputs, a missing server, and non-personal servers
// (g.us/broadcast/newsletter/…) never match.
func mentionsBot(env ingest.Envelope, botJIDs ...string) bool {
	var keys []string
	for _, id := range botJIDs {
		if key, ok := personalJIDKey(id); ok {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return false
	}
	for _, m := range env.MentionedJIDs {
		key, ok := personalJIDKey(m)
		if !ok {
			continue
		}
		for _, bot := range keys {
			if key == bot {
				return true
			}
		}
	}
	return false
}

// personalJIDKey returns a namespace-preserving canonical key for a 1:1 JID
// (device stripped; phone JIDs reduced to digits). ok=false for empty,
// malformed, server-less, or non-personal identities, which must never be
// treated as a personal mention.
func personalJIDKey(jid string) (string, bool) {
	p := credits.SplitJIDParts(jid)
	switch p.Server {
	case "s.whatsapp.net":
		if digits := credits.NormalizePhoneDigits(p.User); digits != "" {
			return digits + "@s.whatsapp.net", true
		}
	case "lid":
		if p.User != "" {
			return p.User + "@lid", true
		}
	}
	return "", false
}

// groupGate carries the caller-resolved permission facts one group frame needs.
// Every value comes from real state (owner matcher, live group metadata, the
// persisted antilink mode) — never parsed from message text.
type groupGate struct {
	SenderIsAdmin bool
	SenderIsOwner bool
	BotIsAdmin    bool
	AntilinkMode  string
}

// EvaluateGroupFeatures runs the per-message feature decision for one group
// envelope with caller-supplied permission flags. It returns ActionNone when
// nothing fires; the caller enforces ActionDelete/ActionKick/ActionIgnore.
func EvaluateGroupFeatures(features store.GroupFeatures, env ingest.Envelope, gate groupGate) groups.ModerationVerdict {
	return groups.ShouldModerate(features, groups.IncomingMessage{
		Text:                 env.RawText,
		Media:                mediaClassOf(env.Media.Kind),
		IsCommand:            env.Command != "",
		IsFromMe:             env.IsFromMe,
		SenderJID:            env.SenderJID,
		SenderIsAdmin:        gate.SenderIsAdmin,
		SenderIsOwner:        gate.SenderIsOwner,
		BotIsAdmin:           gate.BotIsAdmin,
		AntilinkMode:         gate.AntilinkMode,
		URLs:                 env.URLs,
		IsGroupStatusMention: env.IsGroupStatusMention,
		MentionCount:         len(env.MentionedJIDs),
		HasURL:               len(env.URLs) > 0,
	})
}
