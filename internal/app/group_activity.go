// group_activity.go - live writer for the per-user activity counters the AI
// group tools (get_group_stats / get_group_leaderboard) and the DM
// get_user_stats tool read.
package app

import (
	"context"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// countGroupActivity records one admitted group frame for its sender, matching
// v1 index.js:478-483 (group, not fromMe, real sender + id; messages always,
// commands only for an explicit command, stickers for a sticker leaf).
//
// Deliberate difference from v1: v1's NEXT callback also counted reaction and
// protocol-revoke frames (utils.js reaches NEXT for both) and frames a later
// guard blocked; this writer counts only KindMessage after trusted ingress.
//
// v1 buffered these counters for GROUP_STATS_FLUSH_MS and dropped a failed
// window; this writes the additive row directly instead of adding a flush
// goroutine/timer. Cost: one extra SQL roundtrip per admitted group frame on the
// single writer connection. Best-effort like v1: a stats failure is logged and
// never fails the user's request, and the row is never fabricated as updated.
func (a *App) countGroupActivity(ctx context.Context, env ingest.Envelope, explicitCommand bool) {
	if a.Store == nil || !env.IsGroup || env.IsFromMe || env.Kind != ingest.KindMessage ||
		env.SenderJID == "" || env.MessageID == "" {
		return
	}
	// One person is one row: a device-suffixed wire sender ("user:53@…") must
	// not create a second row that later overwrites or splits the real counter.
	member := credits.CanonicalUserJID(env.SenderJID)
	if member == "" {
		return
	}
	seen := env.Timestamp.UnixMilli()
	if seen <= 0 {
		seen = time.Now().UnixMilli()
	}
	stat := store.GroupMemberStat{
		GroupJID:   env.ChatJID,
		MemberJID:  member, // verified JID from the stanza, never a digit guess
		MsgCount:   1,
		LastSeenAt: seen,
	}
	if explicitCommand {
		stat.Commands = 1
	}
	// v1 cht.type === "sticker" covers animated stickers too (same leaf type).
	if k := env.Media.Kind; k == ingest.MediaSticker || k == ingest.MediaAnimatedSticker {
		stat.Stickers = 1
	}
	if err := a.Store.FlushGroupMemberStats(ctx, []store.GroupMemberStat{stat}); err != nil {
		// The store wraps the raw group/member JID into this error, so the log
		// carries hashes only, never the JID text.
		a.Logger.Warn("group_stats_write_failed",
			"chat_hash", observability.HashSender(env.ChatJID),
			"sender_hash", observability.HashSender(env.SenderJID))
	}
}

// countPrivateActivity records one admitted private-chat frame for its sender on
// the canonical profile row (same counters shape as the group stats). The DM
// get_user_stats tool reads these back; a device-suffixed wire sender collapses
// into the one canonical row, so one person never splits across rows.
func (a *App) countPrivateActivity(ctx context.Context, env ingest.Envelope, explicitCommand bool) {
	if a.Store == nil || env.IsGroup || env.IsFromMe || env.Kind != ingest.KindMessage ||
		env.SenderJID == "" || env.MessageID == "" {
		return
	}
	member := credits.CanonicalUserJID(env.SenderJID)
	if member == "" {
		return
	}
	seen := env.Timestamp.UnixMilli()
	if seen <= 0 {
		seen = time.Now().UnixMilli()
	}
	stat := store.PrivateUserStat{UserJID: member, Messages: 1, LastSeenAt: seen}
	if explicitCommand {
		stat.Commands = 1
	}
	switch env.Media.Kind {
	case ingest.MediaNone:
	case ingest.MediaSticker, ingest.MediaAnimatedSticker:
		stat.Stickers = 1
	default:
		stat.Media = 1
	}
	if err := a.Store.FlushPrivateUserStats(ctx, stat); err != nil {
		a.Logger.Warn("private_stats_write_failed",
			"sender_hash", observability.HashSender(env.SenderJID))
	}
}
