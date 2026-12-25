// guards.go — the dispatcher pipeline for one ingest.Envelope.
//
// Order (v1 dispatcher.js parity, dedupe hoisted ahead of everything):
//
//	dedupe → unknown command → private-mode → group command ban →
//	reaction guard → permission guards (OwnerOnly, GroupOnly,
//	PrivateOnly, AdminOnly, BotAdminRequired) → rate limit →
//	credit reserve → handler → commit / refund.
//
// Invariants carried over from v1:
//   - reactions NEVER silently vanish: any rejection on the reaction path
//     routes through AbortReaction (feedback or reaction clear).
//   - failed commands NEVER burn credits: handler error or MarkMediaFailed
//     refunds the lease (media-failure selects the refund ratio).
//   - guard rejections journal OutcomeSucceeded so a redelivery is a true
//     duplicate, never a silent retry loop.
package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// leaseFinalizeTimeout bounds the detached financial commit/refund of an
// already-admitted command. It is a separate short budget, not the request
// lifetime: a canceled request must still close its reservation.
const leaseFinalizeTimeout = 5 * time.Second

// Result is the dispatch outcome (observability + tests).
type Result uint8

const (
	ResultOK                  Result = iota // handled (committed or refunded)
	ResultDuplicate                         // dedupe dropped a redelivery
	ResultUnknownCommand                    // no route for Envelope.Command
	ResultGuardRejected                     // mode/ban/reaction/permission/rate limit
	ResultInsufficientCredits               // reservation denied
	ResultFailed                            // handler error (retry journaled)
)

// OwnerCheck answers "is this sender an owner?" — wires directly onto
// credits.OwnerMatcher.IsOwner(senderJID, senderLID).
type OwnerCheck func(senderJID, senderLID string) bool

// AbortReactionFunc gives rejected reactions explicit feedback (error
// reaction or reply) instead of the v1 Anti-Pattern #8 silent blackhole.
type AbortReactionFunc func(ctx context.Context, cc *CommandContext, reason string)

// Dispatcher orchestrates guards + credit lifecycle for every command.
// Dispatch is safe for concurrent use; all fields are set once at boot.
type Dispatcher struct {
	Router  *Router
	Credits *credits.Service
	DB      *store.DB
	Deduper *ingest.Deduper
	Reply   ReplyMessenger
	Owner   OwnerCheck
	// Config returns cfg.public; when nil the mode check is skipped.
	Config func() bool
	// Groups is optional; when nil group metadata checks are skipped.
	Groups GroupInspector
	// Presence is the optional chatstate hook (typing indicator); when nil,
	// or AutoTyping is false, no chatstate is sent (v1 cfg.autotyping gate).
	Presence   ChatPresence
	AutoTyping func() bool
	// AbortReaction is required so a rejected reaction is never silent.
	AbortReaction AbortReactionFunc
	// DefaultRateLimitPerMin applies when RouteSpec.RateLimitPerMin == 0;
	// 0 = unlimited.
	DefaultRateLimitPerMin int
	Logger                 *slog.Logger
	// Observe receives every finished known command. It must be quick: it runs
	// on the command's own goroutine.
	Observe func(Observation)
	// Blocked reports a command the owner switched off for every chat, with
	// the line to show. Owners pass unless the switch includes them.
	Blocked func(command string, owner bool) (message string, blocked bool)
}

// Observation is one finished command without any of its content.
type Observation struct {
	Command   string
	Result    Result
	Usage     bool // help was shown; nothing ran
	OwnerOnly bool
	Group     bool
	Nested    bool
	Elapsed   time.Duration
}

// Dispatch runs the full guard + credit pipeline for env, acquiring the
// dedupe journal ONCE. This is the direct-call entry: a caller that has NOT
// already admitted the frame must use it.
func (d *Dispatcher) Dispatch(ctx context.Context, env ingest.Envelope, now time.Time) Result {
	// Dedupe FIRST: one message id can never run twice end-to-end.
	if d.Deduper != nil {
		switch d.Deduper.Acquire(env.ChatJID, env.MessageID, now) {
		case ingest.AcquireDuplicate:
			return ResultDuplicate
		case ingest.AcquireRetry:
			if logger := d.logger(); logger != nil {
				logger.Info("dispatch_retry", slog.String("msg_id", env.MessageID))
			}
		}
	}
	return d.dispatchAdmitted(ctx, env, now)
}

// DispatchAdmitted runs the guard + credit pipeline for an envelope the
// scheduler has ALREADY admitted (its dedupe journal entry exists and is
// in-flight). It does not Acquire again, so the canonical admission is not
// double-counted or self-blocked as a duplicate; it only journals the terminal
// outcome once. Unknown routes are journaled as served so a frame can never be
// stuck in-flight forever.
func (d *Dispatcher) DispatchAdmitted(ctx context.Context, env ingest.Envelope, now time.Time) Result {
	return d.dispatchAdmitted(ctx, env, now)
}

// logger returns the dispatcher logger or the process default.
func (d *Dispatcher) logger() *slog.Logger {
	if d.Logger != nil {
		return d.Logger
	}
	return slog.Default()
}

// dispatchOptions are internal pipeline switches. The zero value is never used
// directly: Dispatch/DispatchAdmitted pass journal:true, and nested dispatch
// passes journal:false so a child frame can never touch the parent's journal.
type dispatchOptions struct {
	replyEnvelope           *ingest.Envelope // selected child input never changes the outbound quote
	journal                 bool
	costSpec                *credits.CostSpec
	allowCostIncrease       bool // trusted passive admission only; see Admission
	nested                  *NestedResult
	suppressFailureFeedback bool
}

// dispatchAdmitted is the shared pipeline: no dedupe acquisition, one journal
// write at the end.
func (d *Dispatcher) dispatchAdmitted(ctx context.Context, env ingest.Envelope, now time.Time) Result {
	return d.dispatchAdmittedWith(ctx, env, now, dispatchOptions{journal: true})
}

func (d *Dispatcher) dispatchAdmittedWith(ctx context.Context, env ingest.Envelope, now time.Time, opts dispatchOptions) Result {
	env.Command = d.Router.Canonical(env.Command)
	if opts.suppressFailureFeedback {
		ctx = SuppressFailureFeedback(ctx)
	}
	logger := d.logger()
	dispatchStarted := time.Now()
	chatKind := observability.ChatDM
	if env.IsGroup {
		chatKind = observability.ChatGroup
	}
	timer := observability.StartTiming(env.Command, chatKind)
	// Outbound quote seam: the transport reads the original normalized
	// envelope off the handler ctx to quote the inbound command leaf.
	if opts.replyEnvelope != nil {
		ctx = withReplyEnvelope(ctx, *opts.replyEnvelope)
	} else {
		ctx = withReplyEnvelope(ctx, env)
	}
	timer.Mark(observability.StageIngest)

	var cc *CommandContext
	var spec *RouteSpec
	var attempted, usage bool
	// Nested callers get the truthful outcome even on early guard returns.
	defer func() {
		if opts.nested == nil {
			return
		}
		opts.nested.Attempted = attempted
		if cc != nil {
			opts.nested.EffectDone = cc.effectDone.Load()
			opts.nested.MediaFailed = cc.MediaFailed()
			opts.nested.FeedbackSent = cc.feedbackSent.Load()
		}
	}()
	// finish journals the outcome, closes the timing span, and emits the
	// single command_latency line (v1 dispatcher.js:388 parity).
	finish := func(failed bool) func(Result) Result {
		return func(result Result) Result {
			outcome := ingest.OutcomeSucceeded
			if failed {
				outcome = ingest.OutcomeFailedRetryOnce
				if cc != nil && (cc.effectDone.Load() || cc.noRetry.Load()) {
					outcome = ingest.OutcomeFailedNoRetry
				}
			}
			if opts.journal && d.Deduper != nil {
				d.Deduper.Mark(env.ChatJID, env.MessageID, outcome, now)
			}
			// Single credit/outcome seam for the private transcript. TxID/Cost are
			// the RESERVED lease; "charged" reports the final financial verdict
			// (false after a failed dispatch refunds), and "ledger"="required"
			// states the credit ledger remains the financial truth. An
			// insufficient-credit frame has no lease, so nothing is logged.
			if cc != nil && cc.CreditLease != nil {
				lease := cc.CreditLease
				logger.InfoContext(ctx, "credit_outcome",
					slog.String("cmd", env.Command),
					slog.String("msg_id", env.MessageID),
					slog.String("tx_id", lease.TxID),
					slog.Int("cost", lease.Cost),
					slog.Bool("noop", lease.Noop),
					slog.Bool("charged", lease.Committed),
					slog.String("ledger", "required"),
				)
			}
			timer.Mark(observability.StageSend)
			logCommandLatency(ctx, logger, env, chatKind, timer, result, dispatchStarted)
			if d.Observe != nil && spec != nil {
				d.Observe(Observation{Command: spec.Name, Result: result, Usage: usage, OwnerOnly: spec.OwnerOnly,
					Group: env.IsGroup, Nested: opts.nested != nil, Elapsed: time.Since(dispatchStarted)})
			}
			return result
		}
	}

	{
		route, ok := d.Router.Lookup(env.Command)
		if !ok {
			// Unknown commands consume nothing. Journal it as served (the frame
			// was handled by a decision, never left in-flight) so a redelivery is
			// a true duplicate rather than a permanent in-flight lock.
			if env.Kind == ingest.KindReaction && d.AbortReaction != nil {
				d.AbortReaction(ctx, nil, "unknown_command")
			}
			// v1 logs unknown lookups too (outcome NOTFOUND) — no timer exists
			// yet, so latency is measured inline.
			logCommandLatency(ctx, logger, env, chatKind, nil, ResultUnknownCommand, dispatchStarted)
			if opts.journal && d.Deduper != nil {
				d.Deduper.Mark(env.ChatJID, env.MessageID, ingest.OutcomeSucceeded, now)
			}
			return ResultUnknownCommand
		}
		spec = &route.Spec
		cc = &CommandContext{Envelope: env, Timer: timer, Reply: d.Reply,
			allowCreditCostIncrease: opts.allowCostIncrease}
		if opts.suppressFailureFeedback {
			cc.SuppressFailureFeedback()
		}
		if d.Reply != nil {
			cc.Reply = trackedReply{ReplyMessenger: d.Reply, cc: cc}
		}
		if d.Owner != nil {
			cc.IsOwner = d.Owner(env.SenderJID, env.SenderLID)
		}

		reject := func(reason, msg string) Result {
			logger.Debug("dispatch_rejected", slog.String("reason", reason), slog.String("cmd", spec.Name))
			if err := d.reply(ctx, logger, cc, env, msg); err != nil {
				return d.fail(logger, finish(true), env, err, "guard_reply_failed")
			}
			return finish(false)(ResultGuardRejected)
		}

		// Private mode: owners only (v1 cfg.public == false).
		if d.Config != nil && !d.Config() && !cc.IsOwner {
			return reject("private_mode", "bot lagi mode privat nih, aksesnya tanya owner ya.")
		}
		if d.DB != nil && !cc.IsOwner {
			banned, err := d.DB.UserBanned(ctx, credits.CanonicalUserJID(env.SenderJID), now.UnixMilli())
			if err != nil {
				logger.Warn("user_ban_check_failed", "err", err)
				return finish(true)(ResultFailed)
			}
			if banned {
				return finish(false)(ResultGuardRejected)
			}
		}

		// Switched off for every chat by the owner: no lease, so no credit.
		if d.Blocked != nil {
			if msg, blocked := d.Blocked(spec.Name, cc.IsOwner); blocked {
				return reject("command_disabled", msg)
			}
		}

		// Group command ban.
		if d.Groups != nil && env.IsGroup {
			banned, err := d.Groups.IsCommandBanned(ctx, env.ChatJID, spec.Name)
			if err != nil {
				logger.Warn("group_ban_check_failed", slog.Any("err", err))
			} else if banned {
				return reject("command_banned",
					fmt.Sprintf("`%s` lagi diblokir admin di grup ini ya.", spec.Name))
			}
		}

		// Reaction guard: reactions only run commands that opted in, and aborts
		// are loud (v1 Anti-Pattern #8).
		if env.Kind == ingest.KindReaction && !spec.AllowReaction && env.ReactionTargetID != "" {
			logger.Warn("reaction_command_aborted", slog.String("reason", "reaction_not_allowed"), slog.String("cmd", spec.Name))
			if d.AbortReaction != nil {
				d.AbortReaction(ProgressContext(ctx), cc, "reaction_not_allowed")
			}
			return finish(false)(ResultGuardRejected)
		}
		timer.Mark(observability.StageGuard)

		// Permission guards — v1 dispatch order: owner, group, private, admin,
		// bot-admin.
		switch {
		case spec.OwnerOnly && !cc.IsOwner:
			return reject("owner_only", "`"+spec.Name+"` khusus owner bot ya.")
		case spec.GroupOnly && !env.IsGroup:
			return reject("group_only", "`"+spec.Name+"` cuma bisa dipakai di grup ya.")
		case spec.PrivateOnly && env.IsGroup:
			return reject("private_only", "`"+spec.Name+"` khusus chat pribadi ya.")
		case spec.AdminOnly || spec.BotAdminRequired:
			cc.IsGroupAdmin, cc.IsBotGroupAdmin = d.admins(ctx, env, logger)
			if spec.AdminOnly && !cc.IsGroupAdmin && !cc.IsOwner {
				return reject("admin_only", "`"+spec.Name+"` khusus admin grup ya.")
			}
			if spec.BotAdminRequired && !cc.IsBotGroupAdmin && !cc.IsOwner {
				return reject("bot_admin_required", "jadikan bot admin dulu di grup ini ya.")
			}
		}

		// Global badword guard (v1 dispatcher.js:168-183): an opted-in route whose
		// argument text contains an owner-listed word never reserves credit or runs.
		// It sits AFTER the permission guards (v1 order) and BEFORE the reserve, so
		// this is a zero-cost rejection with exactly one message — the UsageError
		// outcome, reached without a lease to refund. The match is the same
		// case-sensitive substring on the argument text as v1, falling back to the
		// quoted text when no argument was typed (v1 cht.q).
		if spec.BadwordGuard && d.DB != nil {
			argText := env.RawArgs
			if argText == "" && env.Quoted != nil {
				argText = env.Quoted.Text
			}
			if words, err := d.DB.ListBadwords(ctx); err != nil {
				// A read failure must not brick every opted-in command; the filter is
				// content policy, not a security boundary. Log and let it through.
				logger.Warn("badword_list_failed", slog.Any("err", err))
			} else if hit := MatchBadwords(argText, words); len(hit) > 0 {
				return reject("badword", BadwordRejectText(hit))
			}
		}

		// Rate limit: per user + command, one fixed 60s window in the store.
		if limit := d.rateLimitFor(spec); limit > 0 {
			scope := fmt.Sprintf("rl:%s:%s", credits.CanonicalUserJID(env.SenderJID), spec.Name)
			allowed, _, retryAfterMS, err := d.DB.CheckAndIncrementRateLimit(ctx, scope, limit, 60_000, now.UnixMilli())
			if err != nil {
				return d.fail(logger, finish(false), env, err, "rate_limit_check_failed")
			}
			if !allowed {
				secs := retryAfterMS / 1000
				if secs < 1 {
					secs = 1
				}
				displayName := env.Command
				if displayName == "" {
					displayName = spec.Name
				}
				return reject("rate_limited",
					fmt.Sprintf("sabar dulu ya, `%s` bisa dipakai lagi dalam %d detik. batasnya %d kali per menit.", displayName, secs, limit))
			}
		}

		// Credit reserve. The price is the command's; the ledger keeps the word
		// the user typed (an empty trigger falls back to the route name).
	}
	timer.Mark(observability.StageReserve)
	costTrigger := strings.ToLower(strings.TrimSpace(env.Command))
	if costTrigger == "" {
		costTrigger = spec.Name
	}
	costSpec := credits.CommandCost(spec.Name) // an alias costs what its command costs
	if spec.PriceAs != nil {
		if name := spec.PriceAs(env.RawArgs); name != "" {
			costSpec = credits.CommandCost(name)
		}
	}
	if freeMenuArgsMatch(spec, env.RawArgs, env.Args) {
		// A code-owned, exact no-fetch menu word. The lease still uses the real
		// trigger name so the ledger stays honest; its cost is the free
		// empty-command spec, so no balance is needed.
		costSpec = credits.CommandCost("")
	}
	if opts.costSpec != nil {
		costSpec = *opts.costSpec
	}
	lease, err := d.Credits.ReserveForCommandSpec(ctx, env.SenderJID, costTrigger, cc.IsOwner, costSpec)
	if err != nil {
		if errors.Is(err, store.ErrInsufficientCredits) {
			result := d.creditReply(logger, ctx, cc, env, spec.Name)
			if opts.nested != nil && result == ResultFailed {
				opts.nested.Err = err
			}
			return finish(result == ResultFailed)(result)
		}
		if opts.nested != nil {
			opts.nested.Err = err
		}
		return d.fail(logger, finish(true), env, err, "credit_reserve_failed")
	}
	cc.CreditLease = lease

	// Handler with panic recovery: a panicking command is a failed command
	// with a full refund, never a crashed process and never a burned credit.
	timer.Mark(observability.StageHandler)
	// v1 runtimeHelpers.js withThinkingPresence: composing before the work,
	// renewed while it runs, one paused after (cfg.autotyping gate). The
	// session joins its ticker goroutine before the final paused.
	if d.Presence != nil && d.AutoTyping != nil && d.AutoTyping() {
		session := startTypingSession(ctx, d.Presence, env.ChatJID, typingRenewInterval, typingRenewCap, typingSendTimeout)
		defer session.Stop(ctx)
	}
	handlerErr := func() (herr error) {
		attempted = true
		defer func() {
			if r := recover(); r != nil {
				herr = fmt.Errorf("panic in %s: %v", spec.Name, r)
				logger.Error("command_panic",
					slog.String("cmd", spec.Name), slog.Any("panic", r), slog.String("stack", string(debug.Stack())))
			}
		}()
		handlerCtx := context.WithValue(ctx, commandContextKey{}, cc)
		if NeedsMediaSlot(*spec, env) {
			admitted, release, err := media.AcquirePayload(handlerCtx)
			if err != nil {
				return err
			}
			defer release()
			handlerCtx = admitted
		}
		return spec.Handler(handlerCtx, cc)
	}()
	cc.Reply = d.Reply // Financial/usage feedback is not evidence of handler completion.

	// Financial finalization runs on a short DETACHED budget: an already
	// admitted command must still close its reservation exactly once even
	// when the request context was canceled. context.WithoutCancel is used
	// ONLY here, never to detach network work.
	//
	// Each financial attempt gets its OWN fresh budget: a Commit that burned
	// its deadline must not leave the follow-up refund running on an already
	// expired context (which would silently fail).
	finalizeCtx, cancelFinalize := d.finalizeBudget(ctx)
	defer cancelFinalize()

	// UsageError: the handler reported bad input / nothing to do. This is a
	// help outcome, not a failure: refund in FULL once, send exactly ONE usage
	// message, skip the command counter, skip the generic failure reply, and
	// journal the frame as served so a redelivery is a true duplicate.
	var usageErr *UsageError
	if errors.As(handlerErr, &usageErr) {
		if _, refundErr := lease.Refund(finalizeCtx, false, "usage"); refundErr != nil {
			// The refund failed: never claim a help-only outcome or fake a full
			// promise. Say what actually happened and retry the frame.
			logger.Warn("lease_refund_failed", slog.Any("err", refundErr), slog.String("reason", "usage"))
			if opts.nested != nil {
				opts.nested.Err = refundErr
			}
			d.refundFeedback(ctx, logger, cc, env, spec.Name,
				lease.Cost, lease.Noop, 0, refundErr, refundErr)
			return d.fail(logger, finish(true), env, refundErr, "usage_refund_failed")
		}
		if usageErr.Message != "" {
			if err := d.replyDetached(ctx, logger, cc, env, usageErr.Message); err != nil {
				if opts.nested != nil {
					opts.nested.Err = err
				}
				return d.fail(logger, finish(true), env, err, "usage_reply_failed")
			}
		}
		usage = true
		if opts.nested != nil {
			opts.nested.Usage = true
		}
		return finish(false)(ResultOK)
	}

	if handlerErr == nil && !cc.MediaFailed() {
		if !cc.effectDone.Load() {
			handlerErr = errors.New("dispatch: handler completed without delivery or effect evidence")
		}
	}
	if handlerErr == nil && !cc.MediaFailed() {
		if err := lease.Commit(finalizeCtx); err != nil {
			// Honest failure: never report success, never count usage over an
			// uncommitted lease. The recovery refund gets a FRESH detached
			// budget (Commit already consumed finalizeCtx) — a failed commit
			// leaves the lease pending, so this restores the balance instead of
			// stranding it. The user sees the truthful actual amount, never a
			// promised auto-refund.
			logger.Error("lease_commit_failed", slog.Any("err", err))
			recoverCtx, cancelRecover := d.finalizeBudget(ctx)
			amount, refundErr := lease.Refund(recoverCtx, false, "commit_recovered")
			cancelRecover()
			if refundErr != nil {
				logger.Warn("lease_refund_failed", slog.Any("err", refundErr), slog.String("reason", "commit_recovered"))
			}
			if opts.nested != nil {
				opts.nested.Err = err
				if refundErr != nil {
					opts.nested.Err = errors.Join(err, refundErr)
				}
			}
			d.refundFeedback(ctx, logger, cc, env, spec.Name,
				lease.Cost, lease.Noop, amount, refundErr, err)
			return d.fail(logger, finish(true), env, err, "lease_commit_failed")
		}
		d.recordUsage(finalizeCtx, env.SenderJID, logger)
		return finish(false)(ResultOK)
	}

	reason := "command_failed"
	if cc.MediaFailed() {
		reason = "media_failed"
	}
	amount, refundErr := lease.Refund(finalizeCtx, cc.MediaFailed(), reason)
	if refundErr != nil {
		logger.Warn("lease_refund_failed", slog.Any("err", refundErr))
	}
	if opts.nested != nil {
		opts.nested.Err = handlerErr
		if refundErr != nil {
			opts.nested.Err = errors.Join(handlerErr, refundErr)
		}
	}
	// refundFeedback detaches its own short send budget: the request ctx is
	// often already canceled here, and the one message that says what actually
	// happened must not be dropped because of it.
	d.refundFeedback(ctx, logger, cc, env, spec.Name,
		lease.Cost, lease.Noop, amount, refundErr, handlerErr)
	return d.fail(logger, finish(true), env, handlerErr, reason)
}

// finalizeBudget returns a short DETACHED budget for one financial step
// (commit or refund). context.WithoutCancel keeps the ctx values (trace, quote
// seam) but drops cancellation, so a canceled request still closes its
// reservation. Callers must defer/call the returned cancel.
func (d *Dispatcher) finalizeBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), leaseFinalizeTimeout)
}

// replyDetached sends one terminal reply on a short budget detached from a
// possibly-canceled handler ctx. context.WithoutCancel preserves the ctx's
// values (the outbound quote seam and trace metadata survive), so replies still
// travel on the handler ctx's identity; only the deadline is detached so a
// cancellation cannot silence the one message that closes the outcome.
// Network work must never use this.
func (d *Dispatcher) replyDetached(ctx context.Context, logger *slog.Logger, cc *CommandContext, env ingest.Envelope, msg string) error {
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), typingCleanupTimeout)
	defer cancel()
	return d.reply(sendCtx, logger, cc, env, msg)
}

func logCommandLatency(ctx context.Context, logger *slog.Logger, env ingest.Envelope, chatKind string, timer *observability.CommandTimer, result Result, started time.Time) {
	outcome := "ok"
	switch result {
	case ResultUnknownCommand:
		outcome = "unknown"
	case ResultGuardRejected, ResultInsufficientCredits:
		outcome = "rejected"
	case ResultFailed:
		outcome = "failed"
	}
	var elapsed int64
	if timer != nil {
		elapsed = timer.Snapshot()[observability.StageTotal] / 1000
	} else {
		elapsed = time.Since(started).Milliseconds()
	}
	logger.InfoContext(ctx, "command_latency",
		slog.String("cmd", env.Command),
		slog.String("chatKind", chatKind),
		slog.String("msg_id", env.MessageID),
		slog.String("sender_hash", observability.HashSender(env.SenderJID)),
		slog.String("outcome", outcome),
		slog.Int64("elapsed_ms", elapsed),
	)
}

// freeMenuArgsMatch is exact by whole trimmed word, never by prefix or
// substring. RawArgs is authoritative; when it is empty but Args were already
// parsed the joined words are compared honestly instead of inventing a match.
func freeMenuArgsMatch(spec *RouteSpec, rawArgs string, args []string) bool {
	if spec == nil || len(spec.FreeMenuArgs) == 0 {
		return false
	}
	got := strings.TrimSpace(rawArgs)
	if got == "" && len(args) > 0 {
		got = strings.TrimSpace(strings.Join(args, " "))
	}
	for _, allowed := range spec.FreeMenuArgs {
		if strings.EqualFold(got, strings.TrimSpace(allowed)) {
			return true
		}
	}
	return false
}

// refundFeedback sends the ONE bounded user-visible outcome for a failed
// command. It reports the ACTUAL refunded amount — never "penuh" unless the
// full cost came back, never a promised auto-return or a "processing" state
// that nothing queued, and never a refunded amount on a Noop lease (owner /
// cost-0 was never charged). A failed or zero refund says so and points at the
// owner. No provider error, URL or key reaches user text.
//
// shortcut: a handler that still sends its own hint AND returns nil gets this
// extra failure line; upgrade each such handler to return a *UsageError (the
// seam now exists), after which the dispatcher sends the single usage message
// and this line never doubles. Never drop the financial outcome instead.
func (d *Dispatcher) refundFeedback(ctx context.Context, logger *slog.Logger, cc *CommandContext, env ingest.Envelope, specName string, cost int, noop bool, amount int64, refundErr, handlerErr error) {
	if cc == nil || cc.Reply == nil {
		return
	}
	// Nested children report their outcome to the trusted caller; the caller
	// owns the single user-visible bubble.
	if FailureFeedbackSuppressed(ctx) || cc.FailureFeedbackSuppressed() {
		return
	}
	displayName := env.Command
	if displayName == "" {
		displayName = specName
	}
	prefix := "prosesnya belum beres nih. coba lagi bentar ya."
	var note *FailureNote
	var size *media.SizeError
	hasSize := errors.As(handlerErr, &size)
	if handlerErr != nil {
		prefix = fmt.Sprintf("`%s` belum kelar nih, coba lagi bentar ya.", displayName)
		if errors.As(handlerErr, &note) && strings.TrimSpace(note.Note) != "" {
			prefix = note.Note
		} else if hasSize {
			prefix = size.Hint()
		}
	}
	if cc.effectDone.Load() {
		prefix = fmt.Sprintf("aksi atau kiriman `%s` mungkin udah diterima, jadi jangan ulang dulu ya.", displayName)
	}
	msg := prefix
	if !noop { // owners / cost-0 commands have no amount to report
		switch {
		case refundErr != nil || amount <= 0:
			// Nothing proved a retry is queued or that the refund will succeed,
			// so promise neither: state the actual amount received.
			msg += fmt.Sprintf(" gua belum bisa pastiin pengembaliannya (diterima %d dari %d kredit). kabarin pemilik bot ya.", amount, cost)
		case amount < int64(cost):
			msg += fmt.Sprintf(" baru %d dari %d kredit yang balik. kabarin pemilik bot kalau perlu bantuan ya.", amount, cost)
		}
	}
	// Detach from a possibly-canceled request ctx with a short bounded budget:
	// this is the final financial feedback for an already-admitted command, so
	// a cancellation must not silence it.
	_ = d.replyDetached(ctx, logger, cc, env, msg) // The failed outcome and refund remain valid if feedback fails.
}

// NeedsMediaSlot reports whether the dispatcher holds the shared media slot for
// this whole command. Queued downloads take it in the worker, never while
// waiting for it. AI routes take it around their own download: a model can think
// for minutes, and every other media job would wait behind it.
func NeedsMediaSlot(spec RouteSpec, env ingest.Envelope) bool {
	switch spec.Category {
	case "media":
		return true
	case "download", "ai":
		return false
	}
	return env.Media.Kind != ingest.MediaNone || (env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone)
}

// rateLimitFor resolves the effective per-minute limit for a route.
func (d *Dispatcher) rateLimitFor(spec *RouteSpec) int {
	if spec.RateLimitPerMin > 0 {
		return spec.RateLimitPerMin
	}
	return d.DefaultRateLimitPerMin
}

// admins resolves group admin state via the inspector; errors degrade to
// (false, false) so the guards fail closed.
func (d *Dispatcher) admins(ctx context.Context, env ingest.Envelope, logger *slog.Logger) (isUserAdmin, isBotAdmin bool) {
	if d.Groups == nil || !env.IsGroup {
		return false, false
	}
	ua, ba, err := d.Groups.IsGroupAdmin(ctx, env.ChatJID, env.SenderJID)
	if err != nil {
		logger.Warn("group_admin_check_failed", slog.Any("err", err))
		return false, false
	}
	return ua, ba
}

// fail logs and journals a failed dispatch.
func (d *Dispatcher) fail(logger *slog.Logger, fin func(Result) Result, env ingest.Envelope, err error, reason string) Result {
	logger.Error("dispatch_failed",
		slog.String("reason", reason), slog.String("cmd", env.Command),
		slog.String("msg_id", env.MessageID),
		slog.String("sender_hash", observability.HashSender(env.SenderJID)),
		slog.Any("err", err))
	return fin(ResultFailed)
}

// reply returns delivery errors separately from the guard or financial verdict.
// Quoting follows the frame kind: reactions quote
// the reaction target, messages quote the command message.
func (d *Dispatcher) reply(ctx context.Context, logger *slog.Logger, cc *CommandContext, env ingest.Envelope, msg string) error {
	if cc == nil || cc.Reply == nil {
		return errors.New("dispatch: reply transport unavailable")
	}
	quoted := env.MessageID
	if env.Kind == ingest.KindReaction {
		quoted = env.ReactionTargetID
	}
	if err := cc.Reply.ReplyText(ctx, env.ChatJID, quoted, env.SenderJID, msg); err != nil {
		logger.Warn("guard_reply_failed", slog.Any("err", err))
		return err
	}
	cc.feedbackSent.Store(true)
	return nil
}

// creditReply answers ErrInsufficientCredits with the live balance and the
// WIB reset label (v1 message parity).
func (d *Dispatcher) creditReply(logger *slog.Logger, ctx context.Context, cc *CommandContext, env ingest.Envelope, cmd string) Result {
	displayName := env.Command
	if displayName == "" {
		displayName = cmd
	}
	msg := fmt.Sprintf("`%s` belum bisa jalan nih, kredit lu kurang.\nsaldo sementara ga kebaca, coba bentar lagi ya.", displayName)
	if st, err := d.Credits.PeekStatus(ctx, env.SenderJID, env.PushName, cc.IsOwner, nil); err == nil {
		msg = fmt.Sprintf("`%s` belum bisa jalan nih, kredit lu kurang.\nsaldo: %d kredit\nreset: %s", displayName, st.TotalRemaining, st.Window.NextResetLabel)
	} else {
		logger.Warn("credit_status_peek_failed", slog.Any("err", err))
	}
	if err := d.reply(ctx, logger, cc, env, msg); err != nil {
		return ResultFailed
	}
	return ResultInsufficientCredits
}

// recordUsage bumps the per-user command counter; best-effort telemetry on
// top of the ledger commit, never a dispatch failure.
func (d *Dispatcher) recordUsage(ctx context.Context, senderJID string, logger *slog.Logger) {
	jid := credits.CanonicalUserJID(senderJID)
	if jid == "" || d.DB == nil {
		return
	}
	now := time.Now().UnixMilli()
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO user_profiles (jid, command_count, created_at, updated_at)
			VALUES (?, 1, ?, ?)
			ON CONFLICT(jid) DO UPDATE SET command_count = command_count + 1, updated_at = excluded.updated_at`,
			jid, now, now)
		return err
	})
	if err != nil {
		logger.Warn("record_usage_failed", slog.Any("err", err))
	}
}
