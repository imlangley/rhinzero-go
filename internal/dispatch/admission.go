package dispatch

// admission.go - the trusted passive-cost seam for an already-admitted frame,
// plus the coalesced-burst entry that keeps ONE handler run for a passive burst
// while every ORIGINAL frame keeps its own guard pass, lease and journal entry.
//
// Only the app's verified passive-AI path may override the route cost, and only
// for the "rhin" trigger. Normal Dispatch/DispatchAdmitted keep the typed route
// cost; nested child dispatch never inherits this override.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// maxAdmissionCost bounds a caller-supplied override; it is not a billing
// catalog and must never be used to invent arbitrary prices.
const maxAdmissionCost = 100_000

// Admission carries an optional trusted cost override for one admitted frame.
type Admission struct {
	CostSpec *credits.CostSpec
}

// BurstFrame is one original passive frame in a coalesced burst. Env keeps the
// frame's own identity (chat, message id, sender) so its guards, lease and
// journal entry stay reconcilable; Admission keeps its own passive cost class.
type BurstFrame struct {
	Env       ingest.Envelope
	Admission Admission
}

// admittedFrame is one frame AFTER its own guard chain and rate-limit step, but
// before the credit reservation. The burst entry captures it for every original,
// then promotes the newest accepted frame to anchor without guarding it twice.
type admittedFrame struct {
	spec *RouteSpec
	cc   *CommandContext
}

// admitCapture is set by dispatchOptions.admitOnly: the pipeline stops right
// after the guards and hands the prepared frame back instead of reserving or
// running a handler. A nil capture frame means the frame was terminal.
type admitCapture struct {
	frame *admittedFrame
}

// acceptedFrame is one original that passed its own guards (and rate-limit
// step) and therefore may join the merged turn and be billed.
type acceptedFrame struct {
	frame    BurstFrame
	admitted *admittedFrame
	isOwner  bool
}

// burstState is the coalesced part of one burst: every accepted original keeps
// its own lease, and the newest accepted frame (the anchor) runs the single
// handler; the anchor itself is sliced out of accepted before the pipeline runs.
type burstState struct {
	accepted []acceptedFrame
	leases   []*credits.Lease
	settled  bool // guard early-returns still need the accepted siblings journaled
}

// burstSettlement is the aggregate sibling outcome of one burst, so a failed
// burst reports the ACTUAL refunded amount instead of the anchor's alone. The
// commit and refund failures stay separate: a failed COMMIT whose refund
// succeeded is reported as a charged/refunded amount, not as a lost refund.
type burstSettlement struct {
	cost      int
	refunded  int64
	noop      bool
	commitErr error
	refundErr error
}

func (s burstSettlement) err() error { return errors.Join(s.commitErr, s.refundErr) }

// DispatchAdmittedWith runs the admitted pipeline with an optional cost
// override. The override is accepted only for the verified "rhin" trigger with
// a non-negative, bounded spec; every other command keeps its normal route
// cost. It still journals the terminal outcome once.
func (d *Dispatcher) DispatchAdmittedWith(ctx context.Context, env ingest.Envelope, now time.Time, admission Admission) Result {
	opts := dispatchOptions{journal: true}
	if admission.CostSpec != nil {
		if !strings.EqualFold(strings.TrimSpace(env.Command), "rhin") {
			return ResultGuardRejected
		}
		spec := *admission.CostSpec
		if err := validateAdmissionCost(spec); err != nil {
			if logger := d.logger(); logger != nil {
				logger.Warn("admission_cost_rejected", "err", err)
			}
			return ResultGuardRejected
		}
		opts.costSpec = &spec
	}
	return d.dispatchAdmittedWith(ctx, env, now, opts)
}

// DispatchAdmittedBurst runs ONE handler for a coalesced passive burst while
// charging and journaling every original frame exactly once.
//
// EVERY original — the anchor included — is FIRST admitted on its own: the same
// guard chain and rate-limit step, exactly once each, before any credit is
// reserved or the provider is called. A frame that fails its own guards is
// answered and journaled as terminal and never joins the turn. The NEWEST
// accepted frame then becomes the anchor (reply/quote identity, and the frame
// that runs the single handler); its prepared admission is reused, so it is
// never guarded twice. The older accepted frames keep their own lease each and
// are finalized with the burst's outcome. A burst of one frame is the plain
// single-frame path.
func (d *Dispatcher) DispatchAdmittedBurst(ctx context.Context, frames []BurstFrame, now time.Time) Result {
	if len(frames) == 0 {
		return ResultGuardRejected
	}
	if len(frames) == 1 {
		return d.DispatchAdmittedWith(ctx, frames[0].Env, now, frames[0].Admission)
	}
	logger := d.logger()
	anchor := frames[len(frames)-1]
	// Trust boundary: a burst may only contain original frames from one chat,
	// one exact sender and the "rhin" trigger. Anything else is a caller bug;
	// fail closed and journal every frame so none stays in flight.
	for _, f := range frames {
		if f.Env.ChatJID != anchor.Env.ChatJID ||
			f.Env.SenderJID != anchor.Env.SenderJID ||
			f.Env.MessageID == "" ||
			!strings.EqualFold(f.Env.Command, anchor.Env.Command) ||
			!strings.EqualFold(f.Env.Command, "rhin") {
			logger.Warn("burst_frames_rejected", "reason", "mixed_or_incomplete")
			for _, bad := range frames {
				d.markFrame(bad.Env, ingest.OutcomeSucceeded, now)
			}
			return ResultGuardRejected
		}
		if spec := f.Admission.CostSpec; spec != nil {
			if validateAdmissionCost(*spec) != nil {
				logger.Warn("admission_cost_rejected", "reason", "burst_frame")
				for _, bad := range frames {
					d.markFrame(bad.Env, ingest.OutcomeSucceeded, now)
				}
				return ResultGuardRejected
			}
		}
	}

	b := &burstState{}
	// Per-ORIGINAL admission BEFORE any paid work: every frame runs the real
	// guard chain and its own rate-limit step exactly once. A rejected frame is
	// answered and journaled on its own; it never discards the other eligible
	// work (the promoted anchor is chosen from the accepted frames below).
	for _, f := range frames {
		cap := &admitCapture{}
		result := d.dispatchAdmittedWith(ctx, f.Env, now, dispatchOptions{admitOnly: cap})
		if cap.frame == nil {
			// The frame already got its rejection reply; journal it terminal so
			// a redelivery is a true duplicate.
			outcome := ingest.OutcomeSucceeded
			if result == ResultFailed {
				outcome = ingest.OutcomeFailedRetryOnce
			}
			d.markFrame(f.Env, outcome, now)
			continue
		}
		b.accepted = append(b.accepted, acceptedFrame{frame: f, admitted: cap.frame, isOwner: cap.frame.cc.IsOwner})
	}
	if len(b.accepted) == 0 {
		// Every original was terminal in its own guard pass: nothing left to run.
		return ResultGuardRejected
	}
	// Newest accepted frame is the anchor; its prepared guards are reused.
	anchorAccepted := b.accepted[len(b.accepted)-1]
	b.accepted = b.accepted[:len(b.accepted)-1]

	opts := dispatchOptions{journal: true, burst: b, preAdmitted: anchorAccepted.admitted}
	if spec := anchorAccepted.frame.Admission.CostSpec; spec != nil {
		s := *spec
		opts.costSpec = &s
	}
	result := d.dispatchAdmittedWith(ctx, anchorAccepted.frame.Env, now, opts)
	// If the anchor itself ended before the reserve, the accepted siblings never
	// ran: journal them terminal exactly once.
	if !b.settled {
		d.settleBurst(ctx, b, now, false, false, false, false, "burst_anchor_rejected")
	}
	return result
}

func validateAdmissionCost(spec credits.CostSpec) error {
	if spec.Cost < 0 || spec.Cost > maxAdmissionCost {
		return fmt.Errorf("dispatch: admission cost out of range")
	}
	if spec.DefaultRefundRatio < 0 || spec.DefaultRefundRatio > 1 {
		return fmt.Errorf("dispatch: admission refund ratio out of range")
	}
	if spec.Category == "" {
		return fmt.Errorf("dispatch: admission category required")
	}
	return nil
}

// reserveBurst reserves one lease per accepted original at its own existing
// price, before any provider work.
func (d *Dispatcher) reserveBurst(ctx context.Context, b *burstState) error {
	if b == nil {
		return nil
	}
	for i := range b.accepted {
		env := b.accepted[i].frame.Env
		spec := credits.CommandCost("rhin")
		if a := b.accepted[i].frame.Admission.CostSpec; a != nil {
			spec = *a
		}
		trigger := strings.ToLower(strings.TrimSpace(env.Command))
		if trigger == "" {
			trigger = "rhin"
		}
		lease, err := d.Credits.ReserveForCommandSpec(ctx, env.SenderJID, trigger, b.accepted[i].isOwner, spec)
		if err != nil {
			return err
		}
		b.leases = append(b.leases, lease)
	}
	return nil
}

// mergeBurst adds the accepted siblings' typed text and URLs to the anchor
// frame and publishes the immutable original frames for the handler's media
// contract. Identity, quote and media stay the anchor's.
func (d *Dispatcher) mergeBurst(b *burstState, env *ingest.Envelope, cc *CommandContext) {
	if b == nil || env == nil {
		return
	}
	var texts []string
	var urls []string
	originalAnchor := *env
	sources := make([]ingest.Envelope, 0, len(b.accepted)+1)
	for i := range b.accepted {
		s := b.accepted[i].frame.Env
		sources = append(sources, s)
		if t := strings.TrimSpace(s.RawArgs); t != "" {
			texts = append(texts, t)
		}
		urls = append(urls, s.URLs...)
	}
	if t := strings.TrimSpace(env.RawArgs); t != "" {
		texts = append(texts, t)
	}
	urls = append(urls, env.URLs...)
	if len(texts) > 0 {
		env.RawArgs = strings.Join(texts, "\n")
		env.RawText = env.RawArgs
	}
	if len(urls) > 0 {
		env.URLs = urls
	}
	if cc != nil {
		cc.Envelope = *env
		sources = append(sources, originalAnchor)
		cc.BurstSources = sources
	}
}

// settleBurst finalizes every accepted original's lease with the burst's shared
// outcome and journals each one once. A failed sibling finalization is logged
// and reported in the aggregate; the anchor's own outcome is never rewritten.
func (d *Dispatcher) settleBurst(ctx context.Context, b *burstState, now time.Time, failed, noRetry, commit, mediaFailed bool, reason string) burstSettlement {
	out := burstSettlement{noop: true}
	if b == nil {
		return out
	}
	b.settled = true
	outcome := ingest.OutcomeSucceeded
	if failed {
		outcome = ingest.OutcomeFailedRetryOnce
		if noRetry {
			outcome = ingest.OutcomeFailedNoRetry
		}
	}
	logger := d.logger()
	for i := range b.accepted {
		var lease *credits.Lease
		if i < len(b.leases) {
			lease = b.leases[i]
		}
		if lease != nil {
			out.cost += lease.Cost
			out.noop = out.noop && lease.Noop
			fctx, cancel := d.finalizeBudget(ctx)
			if commit {
				if err := lease.Commit(fctx); err != nil {
					// A failed commit leaves the lease pending: recover the money
					// instead of stranding it. The answer was already delivered, so
					// the frame stays terminal (no replay), but the settlement
					// failure is reported, never swallowed.
					cancel()
					rctx, rcancel := d.finalizeBudget(ctx)
					amount, refundErr := lease.Refund(rctx, false, "burst_commit_recovered")
					rcancel()
					out.refunded += amount
					logger.Error("lease_commit_failed", slog.Any("err", err), slog.String("reason", "burst"))
					out.commitErr = errors.Join(out.commitErr, err)
					if refundErr != nil {
						logger.Warn("lease_refund_failed", slog.Any("err", refundErr), slog.String("reason", "burst_commit_recovered"))
						out.refundErr = errors.Join(out.refundErr, refundErr)
					}
				} else {
					cancel()
				}
			} else {
				amount, refundErr := lease.Refund(fctx, mediaFailed, reason)
				cancel()
				out.refunded += amount
				if refundErr != nil {
					logger.Warn("lease_refund_failed", slog.Any("err", refundErr), slog.String("reason", reason))
					out.refundErr = errors.Join(out.refundErr, refundErr)
				}
			}
		}
		d.markFrame(b.accepted[i].frame.Env, outcome, now)
	}
	b.leases = nil
	return out
}

// markFrame journals one original frame's terminal outcome.
func (d *Dispatcher) markFrame(env ingest.Envelope, outcome ingest.Outcome, now time.Time) {
	if d.Deduper == nil || env.MessageID == "" {
		return
	}
	d.Deduper.Mark(env.ChatJID, env.MessageID, outcome, now)
}

// burstInsufficient reports whether a sibling reservation failed for lack of
// credit (the one case that answers with the shared credit hint).
func burstInsufficient(err error) bool {
	return errors.Is(err, store.ErrInsufficientCredits)
}
