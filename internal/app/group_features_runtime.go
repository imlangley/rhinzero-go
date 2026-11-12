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

// mentionsBot reports whether the envelope mentions the bot, comparing the
// canonical user part so an @lid/@s.whatsapp.net spelling of the same number
// still matches.
func mentionsBot(env ingest.Envelope, botJID string) bool {
	botUser := jidUserPart(botJID)
	if botUser == "" {
		return false
	}
	for _, m := range env.MentionedJIDs {
		if jidUserPart(m) == botUser {
			return true
		}
	}
	return false
}

// EvaluateGroupFeatures runs the per-message feature decision for one group
// envelope with caller-supplied admin/owner flags. It returns ActionNone when
// nothing fires; the caller enforces ActionDelete/ActionKick/ActionIgnore.
func EvaluateGroupFeatures(features store.GroupFeatures, env ingest.Envelope, senderIsAdmin, senderIsOwner bool, botJID string) groups.ModerationVerdict {
	return groups.ShouldModerate(features, groups.IncomingMessage{
		Text:          env.RawText,
		Media:         mediaClassOf(env.Media.Kind),
		IsCommand:     env.Command != "",
		SenderJID:     env.SenderJID,
		BotJID:        botJID,
		SenderIsAdmin: senderIsAdmin,
		SenderIsOwner: senderIsOwner,
		MentionsBot:   mentionsBot(env, botJID),
	})
}

// jidUserPart returns the user portion of a JID ("6281@s.whatsapp.net" →
// "6281"), or the trimmed input when it carries no "@".
func jidUserPart(jid string) string {
	for i := 0; i < len(jid); i++ {
		if jid[i] == '@' {
			return jid[:i]
		}
	}
	return jid
}
