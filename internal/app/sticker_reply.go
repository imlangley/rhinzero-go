// sticker_reply.go — v1's inbound sticker-response branch
// (helpers/interactive.js:372-401, called at :870 before AI/custom routing).
// A sticker-only frame is answered from this chat's cache or the opt-in legacy set, quoted
// to the inbound message. It is a passive, cost-zero reply: no AI turn, no
// pack capture, no sound, no delay and no command registration.
package app

import (
	"context"
	"fmt"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// stickerReplySender is the no-recapture send surface (waAdapter).
type stickerReplySender interface {
	SendFollowUpSticker(context.Context, string, string, []byte) error
}

// stickerReplyEligible reports v1's handleReplyToBotSticker gate. A DM needs no
// quote; a group needs the quoted message to be the bot's own (PN or LID) or a
// real own mention. Bot identity comes only from the verified wiring, so a
// missing identity or a same-digit LID/PN spoof never matches.
func (a *App) stickerReplyEligible(env ingest.Envelope) bool {
	if env.IsFromMe || env.Kind != ingest.KindMessage || env.Command != "" {
		return false
	}
	switch env.Media.Kind {
	case ingest.MediaSticker, ingest.MediaAnimatedSticker:
	default:
		return false
	}
	if !env.IsGroup {
		return true
	}
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil {
		return false
	}
	return quotedOwnBot(env, wiring.cmdDeps.BotJID, wiring.botLID) ||
		mentionsBot(env, wiring.cmdDeps.BotJID, wiring.botLID)
}

// quotedOwnBot matches the quoted participant (or its verified phone alt)
// against the bot's own PN/LID, namespace-preserving.
func quotedOwnBot(env ingest.Envelope, botJIDs ...string) bool {
	if env.Quoted == nil {
		return false
	}
	for _, raw := range []string{env.Quoted.Participant, env.QuotedParticipantAlt} {
		if raw == "" {
			continue
		}
		key, ok := personalJIDKey(raw)
		if !ok {
			continue
		}
		for _, id := range botJIDs {
			if bot, ok := personalJIDKey(id); ok && key == bot {
				return true
			}
		}
	}
	return false
}

// stickerReplyStore is the scoped pack cache (plus opt-in legacy); tests inject the followUp seam.
func (a *App) stickerReplyStore() followUpStore {
	if a.followUp.store != nil {
		return a.followUp.store
	}
	if a.packCache == nil {
		return nil
	}
	return a.packCache
}

// dispatchStickerReply runs the branch inline when no scheduler is attached and
// otherwise on the bounded ordinary lane. The already-admitted dedupe entry is
// journaled terminal inside the job, which also inherits shutdown cancellation.
// A full media lane never blocks the serial WA stream: the frame gets the
// bounded busy notice instead (journals served, sends no cached sticker, takes
// no credit). The busy closure mirrors scheduleJob's, so a panicking
// ReplyMessenger still journals the honest failed status.
func (a *App) dispatchStickerReply(ctx context.Context, sched *scheduler, dispatcher *dispatch.Dispatcher, deduper *ingest.Deduper, env ingest.Envelope) dispatch.Result {
	job := func(jobCtx context.Context) {
		defer a.recoverAdmitted(env, deduper)
		a.handleStickerReply(jobCtx, dispatcher, deduper, env)
	}
	if sched == nil {
		return a.handleStickerReply(ctx, dispatcher, deduper, env)
	}
	busy := func(busyCtx context.Context) {
		defer a.recoverAdmitted(env, deduper)
		a.replyBusy(busyCtx, deduper, dispatcher, env)
	}
	sched.submit(laneOrdinary, env.ChatJID, job, busy)
	return dispatch.ResultOK
}

// handleStickerReply sends at most one sticker and journals the honest dedupe
// outcome. A failed send attempt is terminal (no replay); only a pre-send
// lookup/read failure is retry-once.
func (a *App) handleStickerReply(ctx context.Context, dispatcher *dispatch.Dispatcher, deduper *ingest.Deduper, env ingest.Envelope) dispatch.Result {
	attempted, err := a.sendStickerReply(ctx, dispatcher, env)
	result := dispatch.ResultOK
	switch {
	case err == nil:
		a.journal(deduper, env, result)
	case attempted:
		// The send may have reached the client: journal a terminal no-retry
		// outcome, never a generic retry-once, so a redelivery cannot replay it.
		a.Logger.Warn("sticker_reply_send_failed", "msg_id", env.MessageID, "err", err)
		if deduper != nil && env.MessageID != "" {
			deduper.Mark(env.ChatJID, env.MessageID, ingest.OutcomeFailedNoRetry, time.Now())
		}
	default:
		a.Logger.Warn("sticker_reply_failed", "msg_id", env.MessageID, "err", err)
		result = dispatch.ResultFailed
		a.journal(deduper, env, result)
	}
	return result
}

// sendStickerReply reports whether the send was attempted so the caller can
// distinguish a retryable pre-send failure from an ambiguous delivery error.
func (a *App) sendStickerReply(ctx context.Context, dispatcher *dispatch.Dispatcher, env ingest.Envelope) (attempted bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	sender, _ := dispatcher.Reply.(stickerReplySender)
	if sender == nil {
		return false, fmt.Errorf("sticker reply: no send surface")
	}
	store := a.stickerReplyStore()
	if store == nil {
		return false, fmt.Errorf("sticker reply: no pack cache")
	}
	candidates, err := store.FollowUpCandidates(ctx, env.ChatJID, stickerFollowUpCandidateLimit)
	if err != nil {
		return false, fmt.Errorf("sticker reply candidates: %w", err)
	}
	if len(candidates) == 0 {
		return false, nil // silent terminal: eligible but nothing cached
	}
	index := followUpPick(a.followUp.roll(), len(candidates))
	if index < 0 {
		return false, nil
	}
	webp, err := store.Sticker(ctx, env.ChatJID, candidates[index].Hash)
	if err != nil {
		return false, fmt.Errorf("sticker reply read: %w", err)
	}
	if len(webp) == 0 {
		return false, fmt.Errorf("sticker reply: empty sticker")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// This send runs outside the dispatcher, so install the same admitted
	// envelope the dispatcher would have: the quote then carries the real
	// sender/leaf instead of a key-only shell.
	sendCtx := dispatch.BotActionContext(dispatch.WithReplyEnvelope(ctx, env), "sticker_reply")
	if err := sender.SendFollowUpSticker(sendCtx, env.ChatJID, env.MessageID, webp); err != nil {
		return true, fmt.Errorf("sticker reply send: %w", err)
	}
	return true, nil
}
