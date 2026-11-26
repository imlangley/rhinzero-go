// Package groups ports v1's helpers/Events/group.js moderation helpers
// (antilink, antibot, antitoxic, bancmd/unbancmd settings) and
// v1's connection/chatArchive.js (forgetChat + stale group pruning, M6.3).
package groups

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// Antilink enforcement modes (v1 antilink action values: off | delete | kick).
const (
	AntilinkOff    = "off"
	AntilinkDelete = "delete"
	AntilinkKick   = "kick"
)

// DefaultAntilinkMode is applied when a group row carries no explicit mode.
const DefaultAntilinkMode = AntilinkOff

// ModerationAction is what the caller must do after a moderation check fires.
type ModerationAction string

const (
	ActionNone   ModerationAction = ""
	ActionDelete ModerationAction = "delete"
	ActionKick   ModerationAction = "kick"
	// ActionIgnore means "silently drop this frame" (v1 client.js:333 mute /
	// onlyadmin early return). The caller stops dispatch without deleting.
	ActionIgnore ModerationAction = "ignore"
)

// InviteLinkPattern matches WhatsApp group invite links
// (v1 antilink core target: chat.whatsapp.com/<code>).
var InviteLinkPattern = regexp.MustCompile(`(?i)chat\.whatsapp\.com/(invite\+|join\+)?[0-9a-z]{16,}`)

// URLPattern matches bare external URLs so "antilink: external" can police
// any link, not just WhatsApp invites.
var URLPattern = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s<>"']{4,}`)

// ToxicWords is a modest, explicit local Indonesian profanity list. Matching
// is case-insensitive literal substring: no regex, no remote fetch. Per-group
// additions live in store.GroupFeatures.Badwords, also matched literally.
var ToxicWords = []string{
	"anjing", "bangsat", "bajingan", "brengsek", "tolol", "goblok",
	"bego", "kampret", "kontol", "memek", "pepek", "ngentot",
}

// --- settings access -------------------------------------------------------

// Settings returns the group's moderation settings, falling back to a safe
// zero-value row (antilink off, all extras disabled) when the group has no
// stored settings yet.
func Settings(ctx context.Context, db *store.DB, groupJID string) (store.GroupSettings, error) {
	g, err := db.GetGroupSettings(ctx, groupJID)
	if errors.Is(err, store.ErrNotFound) {
		return store.GroupSettings{GroupJID: groupJID, AntilinkMode: DefaultAntilinkMode}, nil
	}
	return g, err
}

// --- antilink (v1 antilink detector + delete/kick enforcement) --------------

// ModerationVerdict is the outcome of one moderation check.
type ModerationVerdict struct {
	Action  ModerationAction
	Reason  string
	Matched string // the offending text fragment, when any
}

// AntilinkVerdict checks msg against the group's antilink mode:
//
//	off    → never fires
//	delete → fires on WhatsApp invite links OR external URLs
//	kick   → same detection, kick action (requires the bot to be admin)
func AntilinkVerdict(settings store.GroupSettings, msg string) ModerationVerdict {
	return antilinkVerdict(settings.AntilinkMode, msg, nil, nil)
}

// antilinkVerdict is the mode+text core shared by the settings-driven wrapper
// and the group-feature decision (which carries the mode in the envelope).
// A non-empty links slice follows v1 utils.js:600-607: only a URL containing
// one of the group's configured fragments fires. An empty slice preserves the
// older broad detector for groups that never configured a list.
func antilinkVerdict(mode, msg string, links, urls []string) ModerationVerdict {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case AntilinkDelete, AntilinkKick:
	default:
		return ModerationVerdict{Action: ActionNone}
	}

	var matched, reason string
	switch {
	case len(links) > 0:
		candidates := urls
		if len(candidates) == 0 {
			candidates = []string{msg} // direct callers without ingest URLs
		}
		for _, candidate := range candidates {
			lowerURL := strings.ToLower(candidate)
			for _, link := range links {
				if link = strings.ToLower(strings.TrimSpace(link)); link != "" && strings.Contains(lowerURL, link) {
					matched, reason = link, "group link"
					break
				}
			}
			if reason != "" {
				break
			}
		}
	case InviteLinkPattern.MatchString(msg):
		matched = InviteLinkPattern.FindString(msg)
		reason = "WhatsApp invite link"
	case URLPattern.MatchString(msg):
		matched = URLPattern.FindString(msg)
		reason = "external link"
	}
	if reason == "" {
		return ModerationVerdict{Action: ActionNone}
	}
	action := ActionDelete
	if mode == AntilinkKick {
		action = ActionKick
	}
	return ModerationVerdict{Action: action, Reason: reason, Matched: matched}
}

// --- anti-bot (v1 bot detection on participant join + message) --------------

// botJIDPattern matches WhatsApp's bot / LID account shapes v1 blocks when
// antibot is on: 1310xxx@lid (official WA bots) and @bot suffixes.
var botJIDPattern = regexp.MustCompile(`(?i)(^1310\d{5,}@lid$|@bot$|@whatsapp\.bot$)`)

// IsBotJID reports whether a JID belongs to a known bot account shape.
func IsBotJID(jid string) bool { return botJIDPattern.MatchString(strings.ToLower(jid)) }

// AntibotVerdict fires (delete + kick) when antibot is on and senderJID looks
// like a bot account.
func AntibotVerdict(settings store.GroupSettings, senderJID string) ModerationVerdict {
	if !settings.AntibotEnabled {
		return ModerationVerdict{Action: ActionNone}
	}
	if !IsBotJID(senderJID) {
		return ModerationVerdict{Action: ActionNone}
	}
	return ModerationVerdict{Action: ActionKick, Reason: "bot account", Matched: senderJID}
}

// --- anti-toxic (v1 antitoxic word matcher) ---------------------------------

// AntitoxicVerdict fires a delete when antitoxic is on and msg contains a
// toxic word (substring match, case-insensitive).
func AntitoxicVerdict(settings store.GroupSettings, msg string) ModerationVerdict {
	if !settings.AntitoxicEnabled {
		return ModerationVerdict{Action: ActionNone}
	}
	lower := strings.ToLower(msg)
	for _, word := range ToxicWords {
		if strings.Contains(lower, word) {
			return ModerationVerdict{Action: ActionDelete, Reason: "toxic word", Matched: word}
		}
	}
	return ModerationVerdict{Action: ActionNone}
}

// --- bancmd / unbancmd (v1 banned_cmds_json) --------------------------------

// BannedCmds decodes the group's banned_cmds_json. A malformed or empty value
// yields nil so enforcement fails open on corruption (v1 wrapped reads in try).
func BannedCmds(settings store.GroupSettings) []string {
	if strings.TrimSpace(settings.BannedCmdsJSON) == "" {
		return nil
	}
	var cmds []string
	if err := json.Unmarshal([]byte(settings.BannedCmdsJSON), &cmds); err != nil {
		return nil
	}
	return cmds
}

// SetBannedCmds encodes an updated banned-command list for storage.
func SetBannedCmds(cmds []string) string {
	if len(cmds) == 0 {
		return ""
	}
	b, err := json.Marshal(cmds)
	if err != nil {
		return ""
	}
	return string(b)
}
