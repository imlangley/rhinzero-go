// ai_names.go — bounded display-name resolution for identities the CURRENT
// stanza already proved (its sender, its authoritative mention list, or its
// quoted speaker). It never derives one namespace from the other, never scans
// global contacts, and never uses group-participant DisplayName (whatsmeow
// exposes a redacted phone there for anonymous announcement groups).
package app

import (
	"context"
	"errors"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// aiMentionedMax bounds one turn's mention block (v1 caps its mention list).
const aiMentionedMax = 12

// aiDisplayName resolves a label for jid, which must come from an identity this
// frame already proved. Order: exact current pushname, then the most recent
// same-chat admitted line, then the exact stored profile row. "" = unknown; the
// caller keeps the JID tag rather than inventing a name.
func (a *App) aiDisplayName(ctx context.Context, env ingest.Envelope, jid string, recent []composer.ChatLineInput) (string, error) {
	jid = canonicalToolJID(jid)
	if jid == "" {
		return "", nil
	}
	if sameJID(jid, env.SenderJID) || sameJID(jid, env.SenderLID) {
		if name := strings.TrimSpace(env.PushName); name != "" {
			return name, nil
		}
	}
	for i := len(recent) - 1; i >= 0; i-- {
		line := recent[i]
		if line.IsBot || !sameJID(line.SenderJID, jid) {
			continue
		}
		if name := strings.TrimSpace(line.Name); name != "" {
			return name, nil
		}
	}
	if a.Store == nil {
		return "", nil
	}
	profile, err := a.Store.GetProfile(ctx, jid)
	switch {
	case err == nil:
		if profile == nil {
			return "", nil
		}
		return strings.TrimSpace(profile.PushName), nil
	case ctx.Err() != nil:
		return "", ctx.Err()
	case errors.Is(err, store.ErrNotFound):
		return "", nil
	default:
		// A missing/failed name must not fail the user's turn.
		return "", nil
	}
}

// quotedParticipantJID prefers the stanza-verified phone form of the quoted
// speaker for display; the raw form is kept when no pair was proven.
func quotedParticipantJID(env ingest.Envelope) string {
	if env.Quoted == nil {
		return ""
	}
	if env.QuotedParticipantAlt != "" {
		return env.QuotedParticipantAlt
	}
	return env.Quoted.Participant
}

// aiMentionedUsers maps only env.MentionedJIDs (the stanza's authoritative
// list) into bounded mention entries. The bot's own PN/LID is skipped, the
// namespace is preserved, and duplicate canonical forms collapse.
func (a *App) aiMentionedUsers(ctx context.Context, env ingest.Envelope, botPN, botLID string, recent []composer.ChatLineInput) ([]composer.MentionedUserInput, error) {
	if !env.IsGroup || len(env.MentionedJIDs) == 0 {
		return nil, nil
	}
	out := make([]composer.MentionedUserInput, 0, aiMentionedMax)
	seen := make(map[string]struct{}, aiMentionedMax)
	for _, raw := range env.MentionedJIDs {
		jid := canonicalToolJID(raw)
		if jid == "" {
			continue
		}
		parts := credits.SplitJIDParts(jid)
		if parts.Server != "s.whatsapp.net" && parts.Server != "lid" {
			continue
		}
		if sameJID(jid, botPN) || sameJID(jid, botLID) {
			continue
		}
		if _, dup := seen[jid]; dup {
			continue
		}
		seen[jid] = struct{}{}
		name, err := a.aiDisplayName(ctx, env, jid, recent)
		if err != nil {
			return nil, err
		}
		out = append(out, composer.MentionedUserInput{JID: jid, Name: name})
		if len(out) == aiMentionedMax {
			break
		}
	}
	return out, nil
}
