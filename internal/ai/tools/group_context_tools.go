package tools

// Native chat-context tools from v1 buildToolsArray: get_group_info,
// get_user_info, get_user_stats, get_group_stats, get_group_leaderboard.
// Group outputs use a strict field whitelist verified by the parent callback;
// no credits/balance, history, contact data, invite links or full roster leaks.
// The one exception is deliberate: get_user_stats for the CURRENT speaker
// returns that speaker's own plan/XP/usage (v1 getSelfStats), because the
// requester asked for their own numbers; group-local counters stay the only
// shape for any other member. Group-local counters exist only where
// group_member_stats has rows (v1 getGroupSummary skips members without one),
// so an empty table must stay hasData=false rather than a reconstructed archive.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	chatToolOutputMax = 4000
	chatAdminListMax  = 25
	chatLeaderMax     = 25
	chatArgsMaxByte   = 8 << 10

	groupMemberListMax     = 50
	groupMemberListDefault = 30
	groupMemberNameMax     = 80
)

// groupActivityMax bounds one group's stats read. It matches the roster cap so
// every member's row is read and metric ranking is never biased by a
// sum-ordered SQL LIMIT.
const groupActivityMax = 1024

func decodeChatArgs(raw json.RawMessage, dst any) error {
	if len(raw) > chatArgsMaxByte {
		return fmt.Errorf("invalid arguments: too large")
	}
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("invalid arguments: expected JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid arguments")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("invalid arguments: trailing data")
	}
	return nil
}

// decodeInfoArgs accepts an optional/ignored argument object for read-only
// info tools whose chat is always the trusted context. Models often add a
// chat/group hint even when the schema says none; rejecting it produced a
// false "invalid arguments" failure. The hint never selects a chat.
func decodeInfoArgs(raw json.RawMessage) error {
	if len(raw) > chatArgsMaxByte {
		return fmt.Errorf("invalid arguments: too large")
	}
	if len(raw) == 0 {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("invalid arguments: expected JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var ignored map[string]any
	if err := dec.Decode(&ignored); err != nil {
		return fmt.Errorf("invalid arguments")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("invalid arguments: trailing data")
	}
	return nil
}

func marshalChatResult(data map[string]any, listKey string, max int) (string, error) {
	for {
		b, err := json.Marshal(data)
		if err != nil {
			return "", fmt.Errorf("result encode failed")
		}
		if utf16Len(string(b)) <= max {
			return string(b), nil
		}
		inner, ok := data["data"].(map[string]any)
		if !ok {
			return "", fmt.Errorf("result too large for budget")
		}
		items, ok := inner[listKey].([]map[string]any)
		if !ok || len(items) == 0 {
			return "", fmt.Errorf("result too large for budget")
		}
		drop := len(items) / 2
		if drop < 1 {
			drop = 1
		}
		inner[listKey] = items[:len(items)-drop]
	}
}

type groupCounts struct {
	Messages int64
	Commands int64
	Stickers int64
	LastSeen int64
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func jidNamespace(raw string) (local, ns string) {
	i := strings.IndexByte(raw, '@')
	if i < 0 {
		return raw, ""
	}
	return raw[:i], strings.ToLower(raw[i+1:])
}

func canonicalJID(raw string) string {
	return credits.CanonicalUserJID(strings.TrimSpace(raw))
}

func canonicalMembers(in []string) []string {
	out := make([]string, 0, len(in))
	for _, raw := range in {
		if c := canonicalJID(raw); c != "" {
			out = append(out, c)
		}
	}
	return out
}

// resolveToolTarget refuses PN/LID digit derivation and cross-namespace
// identity guesses. In groups the target must be a verified member JID.
func resolveToolTarget(raw, viewer string, isGroup bool, members []string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return viewer, true
	}
	viewerCanon := canonicalJID(viewer)
	if viewerCanon == "" {
		return "", false
	}
	target := canonicalJID(raw)
	if !strings.Contains(raw, "@") {
		if !isAllDigits(raw) || !strings.HasSuffix(viewerCanon, "@s.whatsapp.net") {
			return "", false
		}
		target = canonicalJID(raw + "@s.whatsapp.net")
	}
	if target == "" {
		return "", false
	}
	viewerLocal, viewerNS := jidNamespace(viewerCanon)
	targetLocal, targetNS := jidNamespace(target)
	// Same digits in different namespaces are different people.
	if targetNS != viewerNS && targetLocal == viewerLocal {
		return "", false
	}
	if isGroup {
		// Empty membership proves nothing: fail closed for foreign targets.
		if len(members) == 0 {
			return "", false
		}
		for _, m := range members {
			if canonicalJID(m) == target {
				return target, true
			}
		}
		return "", false
	}
	// Private chats never resolve a third party.
	return target, target == viewerCanon
}

func verifiedGroupTarget(raw string, tc ai.ToolContext, info ToolGroupInfo) (string, error) {
	target, ok := resolveToolTarget(raw, tc.SenderJID, true, canonicalMembers(info.Members))
	if !ok {
		// Unverifiable is not the same as proven outsider: rosters carry one
		// namespace (PN or LID) and an unlisted form may still be the sender.
		return "", fmt.Errorf("target identity not verified in this group (unverified PN/LID guesses are refused); omit user_tag for your own stats")
	}
	return target, nil
}

func queryGroupActivity(ctx context.Context, c *Catalog, groupJID string) (map[string]groupCounts, bool, error) {
	if c.opts.DB == nil {
		return nil, false, fmt.Errorf("group stats unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, false, fmt.Errorf("tools: %w", err)
	}
	var total int
	if err := c.opts.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM group_member_stats WHERE group_jid = ?`, groupJID).Scan(&total); err != nil {
		return nil, false, fmt.Errorf("group stats unavailable: %w", err)
	}
	rows, err := c.opts.DB.QueryContext(ctx,
		`SELECT member_jid, msg_count, commands, stickers, last_seen_at FROM group_member_stats
		 WHERE group_jid = ? ORDER BY (msg_count + commands + stickers) DESC, member_jid ASC LIMIT ?`,
		groupJID, groupActivityMax)
	if err != nil {
		return nil, false, fmt.Errorf("group stats unavailable: %w", err)
	}
	defer rows.Close()
	out := make(map[string]groupCounts)
	fetched := 0
	for rows.Next() {
		var jid string
		var s groupCounts
		if err := rows.Scan(&jid, &s.Messages, &s.Commands, &s.Stickers, &s.LastSeen); err != nil {
			return nil, false, fmt.Errorf("group stats unreadable: %w", err)
		}
		fetched++
		// Historical rows may hold the same person twice (e.g. a device-suffixed
		// JID from an old write). Canonicalizing collapses them, and the counters
		// must be SUMMED here: overwriting kept only the smaller duplicate and
		// made a heavy member look nearly inactive.
		key := canonicalJID(jid)
		if prev, ok := out[key]; ok {
			prev.Messages += s.Messages
			prev.Commands += s.Commands
			prev.Stickers += s.Stickers
			if s.LastSeen > prev.LastSeen {
				prev.LastSeen = s.LastSeen
			}
			out[key] = prev
			continue
		}
		out[key] = s
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("group stats unreadable: %w", err)
	}
	return out, total > fetched, nil
}

func currentGroupInfo(ctx context.Context, c *Catalog, tc ai.ToolContext) (ToolGroupInfo, error) {
	if !tc.IsGroup || !strings.HasSuffix(tc.ChatJID, "@g.us") {
		return ToolGroupInfo{}, fmt.Errorf("not a group chat")
	}
	if c.opts.GroupInfoBackend == nil {
		return ToolGroupInfo{}, fmt.Errorf("group info unavailable: no trusted source")
	}
	if err := ctx.Err(); err != nil {
		return ToolGroupInfo{}, fmt.Errorf("tools: %w", err)
	}
	info, err := c.opts.GroupInfoBackend(ctx, tc.ChatJID, tc.SenderJID)
	if err != nil {
		return ToolGroupInfo{}, fmt.Errorf("group info unavailable: %w", err)
	}
	// The backend cannot silently answer for another chat.
	if canonicalJID(info.JID) == "" || canonicalJID(info.JID) != canonicalJID(tc.ChatJID) {
		return ToolGroupInfo{}, fmt.Errorf("group info mismatch: wrong chat")
	}
	// ToolContext comes from an admitted frame of THIS group, so the sender is
	// already a verified participant; a roster may carry only the other
	// namespace form. Requiring a second roster match here false-denies valid
	// members. The chat-identity check above is the security boundary.
	return sanitizeGroupInfo(info), nil
}

func sanitizeChatField(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' {
			return -1
		}
		switch r {
		case '[', ']', '<', '>':
			return ' '
		}
		return r
	}, s)
	return truncateRunes(strings.Join(strings.Fields(s), " "), max)
}

// sanitizeGroupInfo keeps untrusted metadata as plain text, never as an
// instruction marker, and bounds every field before formatting/marshalling.
func sanitizeGroupInfo(info ToolGroupInfo) ToolGroupInfo {
	clean := sanitizeChatField
	info.Subject = clean(info.Subject, 120)
	info.Topic = clean(info.Topic, 240)
	info.Description = clean(info.Description, 240)
	info.Owner = canonicalJID(info.Owner)
	info.Created = clean(info.Created, 40)
	info.JID = canonicalJID(info.JID)
	info.Members = canonicalMembers(info.Members)
	for i, a := range info.Admins {
		if c := canonicalJID(a); c != "" {
			a = c
		}
		info.Admins[i] = clean(a, 120)
	}
	if len(info.Admins) > chatAdminListMax {
		info.Admins = info.Admins[:chatAdminListMax]
	}
	return info
}

func newGroupInfoTool(c *Catalog) ai.Tool {
	return webTool{
		catalog:     c,
		name:        "get_group_info",
		description: "Get current-group metadata only: subject/description, creation date, creator, verified admin list, member count, chat settings and bot features. No arguments; never returns invite links or private member profiles.",
		parameters:  json.RawMessage(`{"type":"object"}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			if err := decodeInfoArgs(rawArgs); err != nil {
				return "", err
			}
			info, err := currentGroupInfo(ctx, c, tc)
			if err != nil {
				return "", err
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "Group: %s\n", first(info.Subject, "Unknown"))
			fmt.Fprintf(&sb, "Description: %s\n", first(info.Description, "(none)"))
			fmt.Fprintf(&sb, "Members: %d\nCreated: %s\nGroup creator: %s\n\nAdmins:\n",
				info.MemberCount, first(info.Created, "unknown"), first(info.Owner, "unknown"))
			if len(info.Admins) == 0 {
				sb.WriteString("  (none)\n")
			} else {
				for i, admin := range info.Admins {
					if i >= chatAdminListMax {
						break
					}
					fmt.Fprintf(&sb, "  %s\n", truncateRunes(admin, 120))
				}
			}
			fmt.Fprintf(&sb, "\nSettings:\n  Announce: %s\n  Locked: %s\n  Ephemeral: %s\n  Join approval: %s\n",
				yesNo(info.Announce), yesNo(info.Locked), ephemeral(info.EphemeralH), yesNo(info.JoinApproval))
			sb.WriteString("Bot features:")
			keys := make([]string, 0, len(info.BotFeatures))
			for k := range info.BotFeatures {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(&sb, "\n  %s: %s", truncateRunes(k, 40), yesNo(info.BotFeatures[k]))
			}
			return truncateRunes(sb.String(), chatToolOutputMax), nil
		},
	}
}

func yesNo(v bool) string {
	if v {
		return "YES"
	}
	return "NO"
}

func ephemeral(hours int) string {
	if hours <= 0 {
		return "OFF"
	}
	return strconv.Itoa(hours) + "h"
}

func newUserInfoTool(c *Catalog) ai.Tool {
	return webTool{
		catalog:     c,
		name:        "get_user_info",
		description: "Get a chat-local user's verified name, role and WhatsApp About/status. Requires an explicit user_tag; unverified PN/LID guesses are denied. No contacts, history or private profile fields.",
		parameters:  json.RawMessage(`{"type":"object","properties":{"user_tag":{"type":"string"}},"required":["user_tag"]}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			var args struct {
				UserTag string `json:"user_tag"`
			}
			if err := decodeChatArgs(rawArgs, &args); err != nil {
				return "", err
			}
			tag := strings.TrimSpace(args.UserTag)
			if tag == "" {
				return "", fmt.Errorf("user_tag required")
			}
			if c.opts.UserInfoBackend == nil {
				return "", fmt.Errorf("user info unavailable: no trusted source")
			}
			if err := ctx.Err(); err != nil {
				return "", fmt.Errorf("tools: %w", err)
			}
			target := canonicalJID(tc.SenderJID)
			if tc.IsGroup {
				info, err := currentGroupInfo(ctx, c, tc)
				if err != nil {
					return "", err
				}
				target, err = verifiedGroupTarget(tag, tc, info)
				if err != nil {
					return "", err
				}
			} else {
				// DM never fetches a third party's About.
				requested, ok := resolveToolTarget(tag, tc.SenderJID, false, nil)
				if !ok || requested != target {
					return "", fmt.Errorf("only the current user is available in a private chat")
				}
			}
			info, err := c.opts.UserInfoBackend(ctx, tc.ChatJID, tc.SenderJID, target, tc.IsGroup)
			if err != nil {
				return "", fmt.Errorf("user info unavailable: %w", err)
			}
			if !info.Allowed || canonicalJID(info.JID) == "" || canonicalJID(info.JID) != target {
				return "", fmt.Errorf("user info denied: unverified target")
			}
			local, _ := jidNamespace(target)
			out := fmt.Sprintf("User: @%s (%s)\nRole: %s\nAbout: %s",
				truncateRunes(local, 40), sanitizeChatField(info.Name, 80),
				truncateRunes(first(info.Role, "member"), 40), sanitizeChatField(info.About, 600))
			return truncateRunes(out, chatToolOutputMax), nil
		},
	}
}

// selfStatsJSON is the requester's own profile view (v1 getSelfStats shape).
// Credit/balance fields stay out: this result can be read in a group chat.
func selfStatsJSON(p *store.Profile, scope, jid string) (string, error) {
	return marshalChatResult(map[string]any{"ok": true, "scope": scope,
		"data": map[string]any{
			"jid": jid, "plan": p.Plan, "xp": p.XP, "aiUsageCount": p.AIUsageCount,
			"commandCount": p.CommandCount, "memberSince": time.UnixMilli(p.CreatedAt).UTC().Format("2006-01-02"),
			"lastActive": time.UnixMilli(p.UpdatedAt).UTC().Format("2006-01-02"),
		},
	}, "members", chatToolOutputMax)
}

func noProfileStatsJSON() (string, error) {
	b, err := json.Marshal(map[string]any{"ok": false, "reason": "no_user_profile", "data": nil})
	if err != nil {
		return "", fmt.Errorf("result encode failed")
	}
	return string(b), nil
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// isoDateOrNil renders a full RFC3339Nano timestamp as the legacy date-only
// lastActive. It is an approximation, never a precise last-seen clock.
func isoDateOrNil(iso string) any {
	if iso == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, iso)
	if err != nil {
		return nil
	}
	return t.UTC().Format("2006-01-02")
}

func profileTimeISO(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
}

// selfStatsPrivateJSON is the DM-only shape: the current speaker's own profile
// plus live credit status. It is never built for a group turn.
func selfStatsPrivateJSON(s ToolSelfStats) (string, error) {
	data := map[string]any{
		"jid": s.JID, "plan": s.Plan, "affinity": s.Affinity,
		"xp": s.XP, "aiUsageCount": s.AIUsageCount, "commandCount": s.CommandCount,
		// Private-chat activity counted from this user's own admitted DMs.
		"privateMessages": s.PCMessages, "privateCommands": s.PCCommands,
		"privateStickers": s.PCStickers, "privateMedia": s.PCMedia,
		"privateLastMessageAt": nilIfEmpty(profileTimeISO(s.PCLastSeenAt)),
		"memberSince":          nilIfEmpty(s.MemberSince), "profileUpdatedAt": nilIfEmpty(s.ProfileUpdatedAt),
		"lastActive": isoDateOrNil(s.ProfileUpdatedAt), "lastActiveApproximate": true,
		"lastActiveSource": "profile_updated_at",
		"unlimited":        s.Unlimited,
		// topup is the permanent top-up bucket only; periodCreditUsed is the
		// live window usage. nil means unavailable (owner unlimited or stale
		// profile window), not zero.
		"topupCreditBalance": s.TopupCreditBalance,
		"periodCreditUsed":   s.PeriodCreditUsed,
		"planRemaining":      s.PlanRemaining,
		"totalRemaining":     s.TotalRemaining,
		"windowKey":          nilIfEmpty(s.WindowKey),
		"windowCurrent":      s.WindowCurrent,
	}
	if s.StoredAffinity != "" {
		// Stored override is billing truth; shown beside the effective tier.
		data["storedAffinity"] = s.StoredAffinity
	}
	return marshalChatResult(map[string]any{"ok": true, "scope": "private_self", "data": data}, "members", chatToolOutputMax)
}

// selfStatsFallbackJSON is the no-backend DM path: profile only, never money.
func selfStatsFallbackJSON(p *store.Profile, isOwner bool) (string, error) {
	affinity := credits.AffinityForProfile(p.AffinityOverride.String, int(p.XP), isOwner, nil)
	plan := credits.NormalizePlan(p.Plan, isOwner)
	if isOwner {
		plan = "owner"
	}
	data := map[string]any{
		"jid": p.JID, "plan": plan, "affinity": string(affinity.Tier),
		"xp": p.XP, "aiUsageCount": p.AIUsageCount, "commandCount": p.CommandCount,
		"privateMessages": p.PCMessages, "privateCommands": p.PCCommands,
		"privateStickers": p.PCStickers, "privateMedia": p.PCMedia,
		"privateLastMessageAt": nilIfEmpty(profileTimeISO(p.PCLastSeenAt)),
		"memberSince":          nilIfEmpty(profileTimeISO(p.CreatedAt)), "profileUpdatedAt": nilIfEmpty(profileTimeISO(p.UpdatedAt)),
		"lastActive": isoDateOrNil(profileTimeISO(p.UpdatedAt)), "lastActiveApproximate": true,
		"lastActiveSource": "profile_updated_at",
	}
	return marshalChatResult(map[string]any{"ok": true, "scope": "private_self", "data": data}, "members", chatToolOutputMax)
}

func newUserStatsTool(c *Catalog) ai.Tool {
	return webTool{
		catalog:     c,
		name:        "get_user_stats",
		description: "Usage stats with a strict chat boundary: DM returns only the current speaker's plan/affinity/XP/AI usage, their own private-chat activity counts (messages/commands/stickers/media), plus their own live credit status; group returns the current speaker's own plan/XP/AI usage (no credit) or group-local messages/commands/stickers for a verified same-group member. Other users' private profiles are never exposed.",
		parameters:  json.RawMessage(`{"type":"object","properties":{"user_tag":{"type":"string"}}}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			var args struct {
				UserTag string `json:"user_tag"`
			}
			if err := decodeChatArgs(rawArgs, &args); err != nil {
				return "", err
			}
			if err := ctx.Err(); err != nil {
				return "", fmt.Errorf("tools: %w", err)
			}
			viewer := canonicalJID(tc.SenderJID)
			if viewer == "" {
				return "", fmt.Errorf("stats unavailable: no sender identity")
			}
			tag := strings.TrimSpace(args.UserTag)
			if !tc.IsGroup {
				// v1 rule: private chat always resolves to the sender. A foreign
				// tag is denied before any profile or credit lookup.
				if tag != "" {
					requested, ok := resolveToolTarget(tag, tc.SenderJID, false, nil)
					if !ok || requested != viewer {
						return "", fmt.Errorf("only the current user is available in a private chat")
					}
				}
				if c.opts.SelfStatsBackend != nil {
					stats, err := c.opts.SelfStatsBackend(ctx, viewer, tc.IsOwner)
					if err != nil {
						return "", fmt.Errorf("stats unavailable: %w", err)
					}
					if !stats.HasProfile {
						return noProfileStatsJSON()
					}
					// The callback may only answer for the current speaker. A
					// mismatched JID fails before any field is emitted.
					if canonicalJID(stats.JID) != viewer {
						return "", fmt.Errorf("stats unavailable: self identity mismatch")
					}
					return selfStatsPrivateJSON(stats)
				}
				if c.opts.DB == nil {
					return "", fmt.Errorf("stats unavailable")
				}
				p, err := c.opts.DB.GetProfile(ctx, viewer)
				if errors.Is(err, store.ErrNotFound) {
					return noProfileStatsJSON()
				}
				if err != nil {
					return "", fmt.Errorf("stats unavailable: %w", err)
				}
				return selfStatsFallbackJSON(p, tc.IsOwner)
			}
			if c.opts.DB == nil {
				return "", fmt.Errorf("stats unavailable")
			}
			// Self needs no roster proof: this frame already authenticated the
			// sender in this chat, and a group roster lists only one namespace
			// form (PN or LID) for the same person. Roster verification stays
			// mandatory for every other target below.
			if tag == "" || canonicalJID(tag) == viewer {
				p, err := c.opts.DB.GetProfile(ctx, viewer)
				if err != nil {
					return "", fmt.Errorf("no stats yet for this user: %w", err)
				}
				return selfStatsJSON(p, "group_self", viewer)
			}
			info, err := currentGroupInfo(ctx, c, tc)
			if err != nil {
				return "", err
			}
			member, err := verifiedGroupTarget(tag, tc, info)
			if err != nil {
				return "", err
			}
			var s groupCounts
			err = c.opts.DB.QueryRowContext(ctx,
				`SELECT msg_count, commands, stickers, last_seen_at FROM group_member_stats WHERE group_jid = ? AND member_jid = ?`,
				tc.ChatJID, member).Scan(&s.Messages, &s.Commands, &s.Stickers, &s.LastSeen)
			if err != nil {
				return "", fmt.Errorf("no group activity recorded for this member")
			}
			return marshalChatResult(map[string]any{"ok": true, "scope": "group_local", "groupId": tc.ChatJID,
				"data": map[string]any{
					"jid": member, "messages": s.Messages, "commands": s.Commands, "stickers": s.Stickers,
					"lastSeen": time.UnixMilli(s.LastSeen).In(composer.JakartaLocation).Format("2006-01-02 15:04"),
				},
			}, "members", chatToolOutputMax)
		},
	}
}

// verifiedPrimaryOf maps a roster member's verified alternate PN/LID form to
// that member's primary JID. Only unambiguous pairs are used: an alt claimed by
// two primaries, or a primary that is itself somebody's alt (a cycle), yields no
// mapping so those rows stay separate instead of being merged into a guessed
// person. Nothing here derives one namespace from the other's digits.
func verifiedPrimaryOf(alts map[string]string) map[string]string {
	claims := make(map[string][]string, len(alts))
	for primary, alt := range alts {
		p, a := canonicalJID(primary), canonicalJID(alt)
		if p == "" || a == "" || p == a {
			continue
		}
		claims[a] = append(claims[a], p)
	}
	out := make(map[string]string, len(claims))
	for alt, primaries := range claims {
		if len(primaries) != 1 {
			continue // ambiguous reverse mapping: fail closed, no merge
		}
		if _, chained := claims[primaries[0]]; chained {
			continue // the target is itself an alt: a cycle, not one person
		}
		out[alt] = primaries[0]
	}
	return out
}

// groupSummaryMembers lists every member with group-local counters recorded for
// THIS chat, not just the roster intersection: WhatsApp rosters carry one
// namespace form (PN or LID) while counters are stored under whichever form the
// bot observed, so intersecting dropped almost everyone. Stats rows of the same
// verified PN/LID pair are merged into ONE roster person (summed counters, max
// lastSeen); an unpaired row is still listed under its own stats JID with
// group-local counters only. Only a row proven to be a current roster member
// (info.Members or a verified MemberAlts pair) carries a taggable mention; a
// former/unverified row keeps its counters with mentionAvailable=false. Order is
// total activity desc, then JID, so a later cap keeps the most active rows and
// stays deterministic.
func groupSummaryMembers(info ToolGroupInfo, activity map[string]groupCounts) []map[string]any {
	admins := make(map[string]bool, len(info.Admins))
	for _, a := range info.Admins {
		if c := canonicalJID(a); c != "" {
			admins[c] = true
		}
	}
	// Roster authorization for a mention handle: the current member list plus
	// every primary of a verified PN/LID pair. A stats-only row outside this set
	// is still tracked but never advertised as taggable.
	roster := make(map[string]bool, len(info.Members)+len(info.MemberAlts))
	for _, m := range info.Members {
		if c := canonicalJID(m); c != "" {
			roster[c] = true
		}
	}
	for primary := range info.MemberAlts {
		if c := canonicalJID(primary); c != "" {
			roster[c] = true
		}
	}
	primaryOf := verifiedPrimaryOf(info.MemberAlts)
	type merged struct {
		counts     groupCounts
		admin      bool
		authorized bool
	}
	byJID := make(map[string]*merged, len(activity))
	for statsJID, s := range activity {
		jid := statsJID
		if primary, ok := primaryOf[statsJID]; ok {
			jid = primary
		}
		m, ok := byJID[jid]
		if !ok {
			m = &merged{}
			byJID[jid] = m
		}
		m.counts.Messages += s.Messages
		m.counts.Commands += s.Commands
		m.counts.Stickers += s.Stickers
		if s.LastSeen > m.counts.LastSeen {
			m.counts.LastSeen = s.LastSeen
		}
		if admins[jid] || admins[statsJID] {
			m.admin = true
		}
		if roster[jid] || roster[statsJID] {
			m.authorized = true
		}
	}
	out := make([]map[string]any, 0, len(byJID))
	for jid, m := range byJID {
		local, _ := jidNamespace(jid)
		taggable := m.authorized && local != ""
		entry := map[string]any{
			"jid": jid, "isAdmin": m.admin, "mentionAvailable": taggable,
			"messages": m.counts.Messages, "commands": m.counts.Commands,
			"stickers": m.counts.Stickers, "lastSeen": m.counts.LastSeen,
		}
		if taggable {
			entry["mention"] = "@" + local
		}
		if name := sanitizeChatField(info.MemberNames[jid], groupMemberNameMax); name != "" {
			entry["name"] = name
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		as, bs := a["messages"].(int64)+a["commands"].(int64)+a["stickers"].(int64),
			b["messages"].(int64)+b["commands"].(int64)+b["stickers"].(int64)
		if as != bs {
			return as > bs
		}
		return a["jid"].(string) < b["jid"].(string)
	})
	return out
}

func newGroupStatsTool(c *Catalog) ai.Tool {
	return webTool{
		catalog:     c,
		name:        "get_group_stats",
		description: "Current-group summary only: member/admin counts and group-local message/command/sticker counters. Members with mentionAvailable=false are former/unverified tracked counters and must not be @tagged. Denied outside a group; no plan, credits, history or other-chat data.",
		parameters:  json.RawMessage(`{"type":"object"}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			if err := decodeInfoArgs(rawArgs); err != nil {
				return "", err
			}
			info, err := currentGroupInfo(ctx, c, tc)
			if err != nil {
				return "", err
			}
			activity, limited, err := queryGroupActivity(ctx, c, tc.ChatJID)
			if err != nil {
				return "", err
			}
			members := groupSummaryMembers(info, activity)
			if len(members) > chatLeaderMax {
				members = members[:chatLeaderMax]
			}
			data := map[string]any{
				"groupId": tc.ChatJID, "subject": info.Subject,
				"memberCount": info.MemberCount, "adminCount": info.AdminCount,
				"members": members, "hasData": len(members) > 0, "limited": limited,
			}
			return marshalChatResult(map[string]any{"ok": true, "data": data}, "members", chatToolOutputMax)
		},
	}
}

// groupMembersTool offers the current-group roster only inside a group chat.
// The chat JID always comes from the trusted ToolContext, never model args.
type groupMembersTool struct {
	webTool
}

func (t groupMembersTool) Eligible(tc ai.ToolContext) bool { return tc.IsGroup }

func newGroupMembersTool(c *Catalog) ai.Tool {
	return groupMembersTool{webTool{
		catalog:     c,
		name:        "get_group_members",
		description: "List members of the CURRENT group chat so you can mention/tag them: display name (when known) plus @userpart mention handle and an (admin) marker. Optional query filters by name or userpart; limit 1-50 (default 30). Never another chat, invite links, phone digits beyond the visible JID userpart, or private profiles.",
		parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"number"}}}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			var args struct {
				Query string          `json:"query"`
				Limit json.RawMessage `json:"limit"`
			}
			if err := decodeChatArgs(rawArgs, &args); err != nil {
				return "", err
			}
			if !tc.IsGroup || !strings.HasSuffix(tc.ChatJID, "@g.us") {
				return "", fmt.Errorf("not a group chat")
			}
			if c.opts.GroupMembersBackend == nil {
				return "", fmt.Errorf("group members unavailable: no trusted source")
			}
			if len(args.Limit) > 0 {
				t := bytes.TrimSpace(args.Limit)
				if len(t) == 0 || (t[0] < '0' || t[0] > '9') {
					return "", fmt.Errorf("invalid member limit")
				}
			}
			limit := groupMemberListDefault
			if n, ok := flexibleNumber(args.Limit); ok {
				limit = clampFloatToInt(n, 1, groupMemberListMax)
			}
			query := strings.ToLower(strings.TrimSpace(args.Query))
			if err := ctx.Err(); err != nil {
				return "", fmt.Errorf("tools: %w", err)
			}
			members, err := c.opts.GroupMembersBackend(ctx, tc.ChatJID)
			if err != nil {
				return "", fmt.Errorf("group members unavailable: %w", err)
			}
			lines := make([]string, 0, limit)
			total := 0
			for _, m := range members {
				jid := canonicalJID(m.JID)
				if jid == "" {
					continue
				}
				local, ns := jidNamespace(jid)
				if ns != "s.whatsapp.net" && ns != "lid" {
					continue
				}
				name := sanitizeChatField(m.Name, groupMemberNameMax)
				if query != "" && !strings.Contains(strings.ToLower(name), query) && !strings.Contains(strings.ToLower(local), query) {
					continue
				}
				total++
				if len(lines) >= limit {
					continue
				}
				line := "@" + local
				if name != "" {
					line = fmt.Sprintf("%s (@%s)", name, local)
				}
				if m.Admin {
					line += " (admin)"
				}
				lines = append(lines, line)
			}
			if len(lines) == 0 {
				return "No matching members in this group.", nil
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "Members of this group (%d shown", len(lines))
			if total > len(lines) {
				fmt.Fprintf(&sb, ", %d matching", total)
			}
			sb.WriteString("):\n")
			for _, line := range lines {
				sb.WriteString(line)
				sb.WriteByte('\n')
			}
			return truncateRunes(sb.String(), chatToolOutputMax), nil
		},
	}}
}

// marshalLeaderboard encodes one leaderboard page within the chat budget,
// trimming the tail of the page when the encoded result is too large. Every
// trim keeps the page honest: limited=true, and moreAvailable/nextOffset are
// recomputed from what was actually sent, so a shortened page never claims to
// be complete. It is leaderboard-local on purpose: the shared chat marshal
// stays untouched for other tools.
func marshalLeaderboard(data map[string]any, max int) (string, error) {
	inner, _ := data["data"].(map[string]any)
	for {
		b, err := json.Marshal(data)
		if err != nil {
			return "", fmt.Errorf("result encode failed")
		}
		if utf16Len(string(b)) <= max {
			return string(b), nil
		}
		items, ok := inner["entries"].([]map[string]any)
		if !ok || len(items) == 0 {
			return "", fmt.Errorf("result too large for budget")
		}
		drop := len(items) / 2
		if drop < 1 {
			drop = 1
		}
		items = items[:len(items)-drop]
		inner["entries"] = items
		inner["hasData"] = len(items) > 0
		inner["limited"] = true
		offset, _ := inner["offset"].(int)
		total, _ := inner["totalEntries"].(int)
		more := offset+len(items) < total
		inner["moreAvailable"] = more
		if more {
			inner["nextOffset"] = offset + len(items)
		} else {
			delete(inner, "nextOffset")
		}
	}
}

func newGroupLeaderboardTool(c *Catalog) ai.Tool {
	metrics := map[string]bool{"messages": true, "commands": true, "stickers": true}
	return webTool{
		catalog:     c,
		name:        "get_group_leaderboard",
		description: "Rank current-group members by messages, commands or stickers. Paginated: offset 0-1024 and limit 1-25 (default 10); totalEntries, moreAvailable and nextOffset describe the tracked group-local counters of THIS chat (not a full chat archive), and limited=true means extra/older rows were not all read or sent. Every entry carries jid and mentionAvailable; only mentionAvailable=true entries include a mention handle (@userpart) you can copy into your reply to tag that member, and mention only people you actually name in the answer. A mentionAvailable=false entry is a former/unverified member with tracked counters: list them by name or jid but never @tag them. No private profile fields.",
		parameters:  json.RawMessage(`{"type":"object","properties":{"metric":{"type":"string","enum":["messages","commands","stickers"]},"limit":{"type":"number"},"offset":{"type":"number"}}}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			if len(rawArgs) > chatArgsMaxByte {
				return "", fmt.Errorf("invalid arguments: too large")
			}
			var args struct {
				Metric string          `json:"metric"`
				Limit  json.RawMessage `json:"limit"`
				Offset json.RawMessage `json:"offset"`
			}
			if err := decodeChatArgs(rawArgs, &args); err != nil {
				return "", err
			}
			if len(args.Limit) > 0 {
				t := bytes.TrimSpace(args.Limit)
				if len(t) == 0 || (t[0] < '0' || t[0] > '9') {
					return "", fmt.Errorf("invalid leaderboard limit")
				}
			}
			if len(args.Offset) > 0 {
				t := bytes.TrimSpace(args.Offset)
				if len(t) == 0 || (t[0] < '0' || t[0] > '9') {
					return "", fmt.Errorf("invalid leaderboard offset")
				}
			}
			metric := strings.ToLower(strings.TrimSpace(args.Metric))
			if metric == "" {
				metric = "messages"
			}
			if !metrics[metric] {
				return "", fmt.Errorf("invalid leaderboard metric")
			}
			limit := 10
			if n, ok := flexibleNumber(args.Limit); ok {
				limit = clampFloatToInt(n, 1, chatLeaderMax)
			}
			offset := 0
			if n, ok := flexibleNumber(args.Offset); ok {
				offset = clampFloatToInt(n, 0, groupActivityMax)
			}
			info, err := currentGroupInfo(ctx, c, tc)
			if err != nil {
				return "", err
			}
			activity, limited, err := queryGroupActivity(ctx, c, tc.ChatJID)
			if err != nil {
				return "", err
			}
			members := groupSummaryMembers(info, activity)
			ranked := make([]map[string]any, 0, len(members))
			for _, m := range members {
				if n, _ := m[metric].(int64); n > 0 {
					ranked = append(ranked, m)
				}
			}
			// Metric desc, then JID ASC: a tie never falls back to total sum.
			sort.Slice(ranked, func(i, j int) bool {
				a, _ := ranked[i][metric].(int64)
				b, _ := ranked[j][metric].(int64)
				if a != b {
					return a > b
				}
				return ranked[i]["jid"].(string) < ranked[j]["jid"].(string)
			})
			total := len(ranked)
			if offset > total {
				offset = total
			}
			end := offset + limit
			if end > total {
				end = total
			}
			page := ranked[offset:end]
			more := end < total
			data := map[string]any{
				"groupId": tc.ChatJID, "metric": metric, "limit": limit, "offset": offset,
				"entries": page, "totalEntries": total, "hasData": len(page) > 0,
				"moreAvailable": more, "limited": limited,
			}
			if more {
				data["nextOffset"] = end
			}
			return marshalLeaderboard(map[string]any{"ok": true, "data": data}, chatToolOutputMax)
		},
	}
}
