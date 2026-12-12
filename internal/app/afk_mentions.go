// afk_mentions.go — AFK-back delivery with a native sender mention (v1
// interactive.js:983-991 sends afkBack with mentions:[sender]). The command
// layer owns the shared text/target helpers so `.afk` and this path format the
// same way.
package app

import (
	"context"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// sendAFKBack is best-effort like the previous plain reply: a failed send is
// logged, never retried or replayed, and never changes the AFK state already
// cleared by the caller. The mention target and the @token are the same
// canonical sender form; without a mention surface the text falls back to the
// readable name only (no fake @handle).
func (a *App) sendAFKBack(ctx context.Context, wiring *pendingWiring, env ingest.Envelope, elapsedMS int64) {
	if wiring == nil || wiring.cmdDeps == nil {
		return
	}
	deps := wiring.cmdDeps
	target := commands.AFKMentionTarget(env)
	name := commands.AFKDisplayName(env.PushName)
	duration := groups.FormatDuration(elapsedMS)
	if target != "" && deps.GroupLister != nil {
		text := commands.AFKBackNotice(name, credits.SplitJIDParts(target).User, duration)
		if err := deps.GroupLister.SendMentions(ctx, env.ChatJID, env.MessageID, env.SenderJID, text, []string{target}); err != nil {
			if a.Logger != nil {
				a.Logger.Warn("afk_back_send_failed", "err", err)
			}
		}
		return
	}
	if r, ok := deps.Media.(dispatch.ReplyMessenger); ok {
		_ = r.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			commands.AFKBackNotice(name, "", duration))
	}
}
