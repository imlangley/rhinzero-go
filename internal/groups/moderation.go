// Package groups ports v1's helpers/Events/group.js moderation helpers
// (admin/botAdmin guards, antilink, antibot, antitoxic, bancmd/unbancmd) and
// v1's connection/chatArchive.js (forgetChat + stale group pruning, M6.3).
package groups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
)

// Sentinel errors surfaced by the guards.
var (
	ErrNotAdmin      = errors.New("groups: sender is not a group admin")
	ErrBotNotAdmin   = errors.New("groups: bot is not a group admin")
	ErrNotInGroup    = errors.New("groups: sender is not a group participant")
	ErrCommandBanned = errors.New("groups: command is banned in this group")
)

// InviteLinkPattern matches WhatsApp group invite links
// (v1 antilink core target: chat.whatsapp.com/<code>).
var InviteLinkPattern = regexp.MustCompile(`(?i)chat\.whatsapp\.com/(invite\+|join\+)?[0-9a-z]{16,}`)

// URLPattern matches bare external URLs so "antilink: external" can police
// any link, not just WhatsApp invites.
var URLPattern = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s<>"']{4,}`)

// ToxicWords is the default v1 antitoxic vocabulary. Per-group additions live
// in the caller (v1 stored them alongside the toggle); this base list always
// applies when antitoxic is on.
var ToxicWords = []string{
	"anjing", "bangsat", "bajingan", "brengsek", "tolol", "goblok", "bego",
	"kampret", "jablay", "pantek", "fuck", "bitch", "asshole", "bastard",
	"dick", "cunt", "motherfucker", "kontol", "memek", "pepek", "ngentot",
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

// --- admin / botAdmin guards (v1 group.js isAdmin / isBotAdmin) -------------

// senderAdmin reports whether memberJID is an admin or super-admin of the group.
func senderAdmin(meta GroupSnapshot, memberJID string) bool {
	for _, p := range meta.Participants {
		if p.JID == memberJID {
			return p.Admin != ""
		}
	}
	return false
}

// senderInGroup reports whether memberJID is a participant (any rank).
func senderInGroup(meta GroupSnapshot, memberJID string) bool {
	for _, p := range meta.Participants {
		if p.JID == memberJID {
			return true
		}
	}
	return false
}

// RequireAdmin asserts the sender is a group admin (a command marked
// isAdmin in v1 must fail closed when they are not).
func RequireAdmin(meta GroupSnapshot, senderJID string) error {
	if !senderAdmin(meta, senderJID) {
		return fmt.Errorf("%w: %s", ErrNotAdmin, senderJID)
	}
	return nil
}

// RequireBotAdmin asserts the bot itself is a group admin — enforcement
// actions (delete / kick) need it, and every guard must fail closed without it.
func RequireBotAdmin(meta GroupSnapshot, botJID string) error {
	if !senderAdmin(meta, botJID) {
		return fmt.Errorf("%w: %s", ErrBotNotAdmin, botJID)
	}
	return nil
}

// RequireParticipant asserts the sender is still a member of the group.
func RequireParticipant(meta GroupSnapshot, senderJID string) error {
	if !senderInGroup(meta, senderJID) {
		return fmt.Errorf("%w: %s", ErrNotInGroup, senderJID)
	}
	return nil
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
	mode := strings.ToLower(strings.TrimSpace(settings.AntilinkMode))
	switch mode {
	case AntilinkDelete, AntilinkKick:
	default:
		return ModerationVerdict{Action: ActionNone}
	}

	var matched, reason string
	if InviteLinkPattern.MatchString(msg) {
		matched = InviteLinkPattern.FindString(msg)
		reason = "WhatsApp invite link"
	} else if URLPattern.MatchString(msg) {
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

// BannedCmdVerdict fires a delete when the message invokes a command this
// group has banned (v1 bancmd / unbancmd).
func BannedCmdVerdict(settings store.GroupSettings, msg string, prefixes ...string) ModerationVerdict {
	banned := BannedCmds(settings)
	if len(banned) == 0 {
		return ModerationVerdict{Action: ActionNone}
	}
	cmd, ok := extractCommand(msg, prefixes)
	if !ok {
		return ModerationVerdict{Action: ActionNone}
	}
	for _, b := range banned {
		if strings.EqualFold(b, cmd) {
			return ModerationVerdict{Action: ActionDelete, Reason: "banned command", Matched: cmd}
		}
	}
	return ModerationVerdict{Action: ActionNone}
}

// extractCommand pulls the bare command word out of the first line ("!sticker
// foo" → "sticker") under any of the accepted prefixes.
func extractCommand(msg string, prefixes []string) (string, bool) {
	line := strings.TrimSpace(strings.SplitN(msg, "\n", 2)[0])
	if line == "" {
		return "", false
	}
	if len(prefixes) == 0 {
		prefixes = []string{".", "!", "/", "#"}
	}
	for _, p := range prefixes {
		if !strings.HasPrefix(line, p) {
			continue
		}
		rest := strings.TrimPrefix(line, p)
		if rest == "" {
			continue
		}
		word := strings.Fields(rest)[0]
		return strings.TrimPrefix(strings.ToLower(word), p), true
	}
	return "", false
}
