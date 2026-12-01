// group_activity.go - live writer for the group_member_stats counters the AI
// group tools (get_group_stats / get_group_leaderboard) read.
package app

import (
	"context"
	"time"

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
	seen := env.Timestamp.UnixMilli()
	if seen <= 0 {
		seen = time.Now().UnixMilli()
	}
	stat := store.GroupMemberStat{
		GroupJID:   env.ChatJID,
		MemberJID:  env.SenderJID, // verified JID from the stanza, never a digit guess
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
