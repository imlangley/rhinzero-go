// runtime.go — the inbound-to-reply pipeline: builds credits owner matcher,
// AI stack, command registry (all builtin + domain commands), freezes it into
// the immutable Router, and wires the dispatcher plus every outbound/send
// hook (ephemeral policy). HandleInboundMessage is the single entry the
// WhatsApp event loop calls for every events.Message.
package app

import (
	"context"
	"fmt"
	"runtime/debug"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/provider"
	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// DefaultRateLimitPerMin is the production fallback for RouteSpecs without
// their own limit (v1 had only a global 5-per-5s cooldown; v2 rates per
// command — 20/min keeps the same protective spirit per command).
const defaultRateLimitPerMin = 20

// pendingWiring holds components built at boot whose live WhatsApp surfaces
// (media messenger, group transport, download front-ends) attach later, when
// the socket exists (attachWhatsAppRuntime).
type pendingWiring struct {
	cmdDeps    *commands.Deps
	dispatcher *dispatch.Dispatcher
}

// wireRuntime builds every dispatch-facing subsystem. Called once from Boot
// with the queues + deduper already created; on error the caller tears the
// App down.
func (a *App) wireRuntime(ctx context.Context, deduper *ingest.Deduper, ytQueue, galQueue *download.Queue) error {
	db := a.Store
	if db == nil {
		return fmt.Errorf("app: runtime wiring needs a booted store")
	}

	// Credits: owner matcher (env numbers + config.json owner list) + service.
	// ONE shared matcher backs ONE live owner check used by BOTH the dispatcher
	// guard and the auto-AI owner bypass: it Reloads from the LIVE snapshot on
	// every check, so a config reload (owner list edits) takes effect without a
	// restart and the two call sites cannot drift. There is no boot capture of
	// the owner list. LID vs phone namespace handling lives in
	// credits.OwnerMatcher (parent-owned).
	var tiers map[string]int
	botName := "Rhinzero"
	botNickname := "rhin"
	ownerName := "Owner"
	if a.ConfigMgr != nil {
		snap := a.ConfigMgr.Snapshot()
		tiers = snap.Cfg.AffinityTiers
		if snap.BotName != "" {
			botName = snap.BotName
		}
		if snap.BotNickname != "" {
			botNickname = snap.BotNickname
		}
		if snap.OwnerName != "" {
			ownerName = snap.OwnerName
		}
	}
	// Seeded empty on purpose: every check Reloads from the live snapshot first,
	// so a boot-time owner capture would be dead state.
	ownerMatcher := credits.NewOwnerMatcher(nil, nil)
	// ONE owner check, reused by the dispatcher guard and the auto-AI owner
	// bypass. It reloads the shared matcher from the LIVE snapshot so a config
	// reload (owner list edits) takes effect without a restart; LID vs phone
	// namespace handling lives in credits.OwnerMatcher (parent-owned).
	ownerCheck := func(senderJID, senderLID string) bool {
		var liveOwners []string
		if a.ConfigMgr != nil {
			liveOwners = a.ConfigMgr.Snapshot().Owner
		}
		ownerMatcher.Reload(a.Env.BotOwnerNumbers, liveOwners)
		return ownerMatcher.IsOwner(senderJID, senderLID)
	}
	a.mu.Lock()
	a.ownerCheck = ownerCheck
	a.mu.Unlock()

	creditSvc := credits.NewService(db)

	// AI stack: persona composer, provider client, default tool catalog, engine.
	// BotFullName/BotNickname/OwnerName are the actual operator values, not the
	// composer defaults.
	cache, perr := composer.NewPersonaCache("persona")
	if perr != nil {
		a.Logger.Warn("persona_cache_unavailable", "err", perr.Error())
		cache = nil // composer falls back to the identity stub
	}
	aiProvider := provider.New(a.Env)
	toolCatalog := aitools.NewCatalog(nil, aitools.CatalogOptions{DB: db})
	engine := &pel.Engine{
		Provider: aiProvider,
		Tools:    toolCatalog,
		DB:       db,
		Config:   a.Env,
		Prompt: composer.ComposeInput{
			Cache:       cache,
			BotFullName: botName,
			BotNickname: botNickname,
			OwnerName:   ownerName,
		},
	}

	// Command registry: builtins + all domain modules registered exactly
	// once at boot, then frozen into the immutable O(1) Router.
	registry := dispatch.NewRegistry()
	cmdDeps := &commands.Deps{
		Credits:      creditSvc,
		DB:           db,
		Config:       a.ConfigMgr,
		Env:          &a.Env,
		Tiers:        tiers,
		StartedAt:    time.Now(),
		AI:           engine,
		ImageEditP:   aiProvider,
		Queue:        ytQueue,
		GalleryQueue: galQueue,
	}
	if err := commands.RegisterAll(registry, cmdDeps); err != nil {
		return fmt.Errorf("app: register commands: %w", err)
	}
	router := registry.Freeze()
	cmdDeps.Router = router

	dispatcher := &dispatch.Dispatcher{
		Router:  router,
		Credits: creditSvc,
		DB:      db,
		Deduper: deduper,
		Owner:   ownerCheck,
		// Live public flag: a config reload flips private mode without a boot
		// capture (fail open when no config file exists).
		Config: func() bool {
			if a.ConfigMgr == nil {
				return true
			}
			return a.ConfigMgr.Snapshot().Cfg.Public
		},
		// Reply/Groups/AbortReaction arrive with the live WhatsApp adapter in
		// attachWhatsAppRuntime; the dispatcher's nil-guards keep a reaction
		// frame safe in the headless (SkipWhatsApp) window before that.
		DefaultRateLimitPerMin: defaultRateLimitPerMin,
		Logger:                 a.Logger,
	}
	a.mu.Lock()
	a.Router = router
	a.Dispatcher = dispatcher
	a.pending = &pendingWiring{cmdDeps: cmdDeps, dispatcher: dispatcher}
	a.mu.Unlock()
	return nil
}

// attachWhatsAppRuntime connects the live adapter surfaces (media messenger,
// group transport, ephemeral send hook, event subscription). No-op in
// SkipWhatsApp mode.
func attachWhatsAppRuntime(a *App, svc *wa.Service) {
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil {
		return
	}
	adapter := newWAAdapter(svc, a.Store, a.Env.WAPhoneNumber+"@s.whatsapp.net", a.Logger)
	welc := newWelcomer(svc, a.Store, a.Env.WAPhoneNumber+"@s.whatsapp.net", a.Logger)
	wiring.cmdDeps.Media = adapter
	wiring.cmdDeps.GroupsTransport = adapter
	wiring.cmdDeps.GroupLister = adapter
	wiring.cmdDeps.DownloadMedia = adapter.downloadMedia
	wiring.cmdDeps.BotJID = a.Env.WAPhoneNumber + "@s.whatsapp.net"
	wiring.cmdDeps.EphemeralToggle = buildEphemeralToggle(svc, wiring.cmdDeps.BotJID)
	wiring.cmdDeps.InteractiveSender = adapter
	wiring.dispatcher.Reply = adapter
	wiring.dispatcher.Groups = adapter
	wiring.dispatcher.AbortReaction = adapter.abortReaction
	wiring.dispatcher.Presence = adapter
	wiring.dispatcher.AutoTyping = func() bool {
		if a.ConfigMgr == nil {
			return false
		}
		return a.ConfigMgr.Snapshot().Cfg.AutoTyping
	}
	svc.Sender().AddHook(ephemeralSendHook(a))
	svc.RegisterHandler(func(ctx context.Context, anyEvt any) {
		switch evt := anyEvt.(type) {
		case *events.Message:
			a.autoRead(svc, evt)
			_ = a.HandleInboundMessage(ctx, evt)
		case *events.GroupInfo:
			// Archive hygiene: when the bot leaves/is kicked, drop the group's
			// record (v1 chatArchive.js). Best-effort, never blocks the loop.
			adapter.forgetOnBotLeave(ctx, evt)
			// Welcome/goodbye notices (v1 stubTypeMsg.js).
			welc.handle(ctx, evt)
		}
	})
}

// autoRead fire-and-forgets a read receipt per v1 client.js:210 — gated on
// autoreadpc (private) / autoreadgc (group), never blocking dispatch.
func (a *App) autoRead(svc *wa.Service, evt *events.Message) {
	if evt == nil || evt.Info.IsFromMe || a.ConfigMgr == nil {
		return
	}
	cfg := a.ConfigMgr.Snapshot().Cfg
	if !(evt.Info.IsGroup && cfg.AutoReadGC) && !(!evt.Info.IsGroup && cfg.AutoReadPC) {
		return
	}
	if evt.Info.ID == "" {
		return
	}
	svc.Sender().MarkRead(evt.Info.Chat, evt.Info.Sender, []types.MessageID{evt.Info.ID})
}

// HandleInboundMessage runs one raw WhatsApp event through the full pipeline:
// normalize → canonical dedupe admission → lane scheduling → guard + credit
// pipeline. It is the function wa.Service.RegisterHandler subscribes to.
//
// Heads-up for tests: when a scheduler is attached (live Boot), the frame runs
// asynchronously on a lane and ResultOK means "admitted"; without a scheduler
// (headless) it runs inline and returns the real dispatch result.
func (a *App) HandleInboundMessage(ctx context.Context, evt *events.Message) dispatch.Result {
	a.mu.Lock()
	dispatcher := a.Dispatcher
	deduper := a.Deduper
	sched := a.sched
	a.mu.Unlock()
	if dispatcher == nil || evt == nil {
		return dispatch.ResultFailed
	}

	var prefixes []string
	if a.ConfigMgr != nil {
		prefixes = a.ConfigMgr.Snapshot().Cfg.Prefixes
	}
	// Normalize EXACTLY ONCE. ChatJID is canonical here, so the dedupe key is
	// never Acquire("", id).
	env, decision, reason := ingest.Normalize(evt, ingest.NormalizeOptions{
		Prefixes:            prefixes,
		AllowFromMeCommands: true, // owner self-commands (.d) keep working
	})
	switch decision {
	case ingest.DecisionError:
		a.Logger.Warn("ingest_error", "reason", reason)
		return dispatch.ResultFailed
	case ingest.DecisionSkip:
		return dispatch.ResultOK // not actionable; not a dispatch failure
	}

	// v1 client.js:214 logs every actionable frame. Hashes/ids only — the
	// raw text and JIDs never reach the log (redaction is belt, not braces).
	senderHash := observability.HashSender(env.SenderJID)
	kind := "message"
	if env.Kind == ingest.KindReaction {
		kind = "reaction"
	}
	a.Logger.InfoContext(ctx, "inbound",
		"chatKind", observability.ChatKind(env.IsGroup),
		"msg_id", env.MessageID,
		"cmd", env.Command,
		"sender_hash", senderHash,
		"kind", kind)

	// Prefix-less frames (no command): drop unless the private auto-AI lane
	// is on (v1 cfg.cfg.ai_interactive.private routes plain DMs to the AI).
	autoAI := false
	if env.Command == "" {
		if !a.ResolveAutoAI(env) {
			return dispatch.ResultOK
		}
		autoAI = true
		// Auto-AI: route the plain DM through the .rhin handler, carrying
		// the message text — resolveCommand never set RawArgs on a
		// prefix-less frame, so without this the AI turn would be empty.
		env.Command = "rhin"
		env.RawArgs = strings.TrimSpace(env.RawText)
	}

	// Canonical admission FIRST (after normalize + the auto-AI route rewrite):
	// Acquire with the real chat + message id, once. A duplicate is dropped; a
	// retry proceeds (the dispatcher re-journals). Moderation below runs only on
	// admitted frames, so a moderated redelivery is a true duplicate rather than
	// a re-enforcement.
	if deduper != nil {
		switch deduper.Acquire(env.ChatJID, env.MessageID, time.Now()) {
		case ingest.AcquireDuplicate:
			return dispatch.ResultDuplicate
		case ingest.AcquireRetry, ingest.AcquireProcess:
			// proceed
		}
	}

	// Group moderation pre-check (antilink/antibot/antitoxic red lane). The
	// dispatcher's group-ban guard re-checks bancmd on the command path.
	if env.IsGroup {
		if result, handled := a.moderateGroup(ctx, env); handled {
			// Moderation already decided: journal the outcome so a redelivery
			// is a true duplicate, never a re-run.
			a.journal(deduper, env, result)
			return result
		}
	}

	if sched == nil {
		// Headless/no-scheduler: run the full admitted pipeline inline.
		return a.dispatchAdmitted(ctx, dispatcher, env)
	}

	// Live: schedule on the right fixed lane. Same-chat AI work stays FIFO on
	// the AI lane; control commands stay responsive while media blocks the
	// ordinary lane; busy runs on control without a credit reservation. Each
	// job records the honest terminal dedupe status even if it panics outside
	// the dispatcher (see scheduleJob).
	l := classifyLane(a.Router, env, autoAI)
	job, busy := a.scheduleJob(dispatcher, deduper, env)
	sched.submit(l, env.ChatJID, job, busy)
	return dispatch.ResultOK
}

// scheduleJob wraps the admitted pipeline so a panic OUTSIDE the dispatcher's
// own recovery still records the terminal failed-retry-once dedupe status (an
// in-flight entry must never strand) before the panic reaches the scheduler's
// logger. Panic values propagate; only the journaling is guaranteed here.
func (a *App) scheduleJob(dispatcher *dispatch.Dispatcher, deduper *ingest.Deduper, env ingest.Envelope) (job func(context.Context), busy func(context.Context)) {
	job = func(ctx context.Context) {
		defer a.recoverAdmitted(env, deduper)
		a.dispatchAdmitted(ctx, dispatcher, env)
	}
	// busy carries the SAME envelope and deduper, so its panic recovery must be
	// just as honest: a panicking ReplyMessenger must journal the failed-retry
	// status (never leave the admitted frame locked as in-flight), log once, and
	// never reserve or count AI usage. Without this defer the panic reaches only
	// the scheduler's envelope-less runJob recovery, which cannot journal.
	busy = func(ctx context.Context) {
		defer a.recoverAdmitted(env, deduper)
		a.replyBusy(ctx, deduper, dispatcher, env)
	}
	return job, busy
}

// recoverAdmitted handles a panic raised by an admitted job OUTSIDE the
// dispatcher's own handler recovery: it journals the terminal failed-retry-once
// status (so the frame is never a stranded in-flight lock) and logs the crash
// with message context and a stack, then swallows it. Both the admitted job and
// the busy fallback in scheduleJob carry the envelope and use this. The
// scheduler's runJob recovery remains the envelope-less backstop for jobs that
// have no frame (so a panic is logged/contained exactly once).
func (a *App) recoverAdmitted(env ingest.Envelope, deduper *ingest.Deduper) {
	r := recover()
	if r == nil {
		return
	}
	a.journal(deduper, env, dispatch.ResultFailed)
	a.Logger.Error("scheduler_job_panic",
		"msg_id", env.MessageID, "cmd", env.Command,
		"panic", fmt.Sprint(r), "stack", string(debug.Stack()))
}

// dispatchAdmitted runs the guard + credit pipeline for an already-admitted
// frame (dedupe journal entry is in-flight). The dispatcher journals the
// terminal outcome itself on every path, so no extra journal is written here.
func (a *App) dispatchAdmitted(ctx context.Context, dispatcher *dispatch.Dispatcher, env ingest.Envelope) dispatch.Result {
	return dispatcher.DispatchAdmitted(ctx, env, time.Now())
}

// journal records the terminal dedupe outcome for a frame the dispatcher never
// saw (a moderation decision), so a redelivery is a true duplicate rather than
// a re-run.
func (a *App) journal(deduper *ingest.Deduper, env ingest.Envelope, result dispatch.Result) {
	if deduper == nil || env.MessageID == "" {
		return
	}
	outcome := ingest.OutcomeSucceeded
	if result == dispatch.ResultFailed {
		outcome = ingest.OutcomeFailedRetryOnce
	}
	deduper.Mark(env.ChatJID, env.MessageID, outcome, time.Now())
}

// replyBusy sends the "AI is busy" notice on the control lane (already running
// there) WITHOUT a credit reservation: the frame was admitted but not served, so
// the user gets an explicit busy message instead of silence. The send inherits
// the parent (scheduler) context so a cancelled shutdown prevents the send, and
// it journals the terminal dedupe status honestly: served on success, a failed
// retry on error, and never a false success when the reply is unavailable.
func (a *App) replyBusy(ctx context.Context, deduper *ingest.Deduper, dispatcher *dispatch.Dispatcher, env ingest.Envelope) {
	if dispatcher.Reply == nil {
		// No reply surface: the frame could not be served — journal the
		// failure, never success.
		a.journal(deduper, env, dispatch.ResultFailed)
		return
	}
	if err := ctx.Err(); err != nil {
		// Cancelled before the send: do not send, do not claim success.
		a.journal(deduper, env, dispatch.ResultFailed)
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := dispatcher.Reply.ReplyText(sctx, env.ChatJID, env.MessageID, env.SenderJID,
		"lagi rame banget nih, coba lagi sebentar ya 🙏"); err != nil {
		a.Logger.Warn("ai_busy_reply_failed", "err", err)
		a.journal(deduper, env, dispatch.ResultFailed)
		return
	}
	a.journal(deduper, env, dispatch.ResultOK)
}

// classifyLane maps an admitted frame to its fixed lane. The AI lane covers the
// .rhin chat command and its aliases (and the auto-AI route) so same-chat turn
// history — including an ordered .resetaichat barrier — stays FIFO. Control
// covers cheap, must-stay-responsive commands (menu/about/status and the owner
// set/credit/profile family); everything else (media, download, group, maker)
// is ordinary so heavy work never blocks control.
func classifyLane(router *dispatch.Router, env ingest.Envelope, autoAI bool) lane {
	if autoAI {
		return laneAI
	}
	if router == nil {
		return laneOrdinary
	}
	route, ok := router.Lookup(env.Command)
	if !ok {
		return laneControl // unknown commands are a cheap lookup + reply
	}
	switch route.Category() {
	case "ai":
		return laneAI
	case "umum", "owner":
		return laneControl
	default:
		return laneOrdinary
	}
}

// moderateGroup runs the red-lane moderation checks for a group frame.
// handled=true means moderation already decided the outcome. Enforcement
// mirrors v1 interactive.js: antilink/antitoxic delete the offending message
// (antilink kick additionally removes the sender), antibot kicks the sender.
func (a *App) moderateGroup(ctx context.Context, env ingest.Envelope) (dispatch.Result, bool) {
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.DB == nil {
		return dispatch.ResultOK, false
	}
	g, err := groups.Settings(ctx, wiring.cmdDeps.DB, env.ChatJID)
	if err != nil {
		a.Logger.Warn("moderation_settings_load_failed", "err", err)
		return dispatch.ResultOK, false // fail open; dispatcher guards re-check
	}
	for _, verdict := range []groups.ModerationVerdict{
		groups.AntilinkVerdict(g, env.RawText),
		groups.AntibotVerdict(g, env.SenderJID),
		groups.AntitoxicVerdict(g, env.RawText),
	} {
		if verdict.Action == groups.ActionNone {
			continue
		}
		a.Logger.Warn("moderation_hit",
			"chat", env.ChatJID, "action", string(verdict.Action),
			"reason", verdict.Reason, "matched", verdict.Matched,
			"msg_id", env.MessageID)
		// Enforcement needs the live adapter (wired with WhatsApp); absent or
		// failing, log and still stop the frame — never propagate the error.
		switch verdict.Action {
		case groups.ActionDelete:
			if runner, ok := wiring.cmdDeps.Media.(dispatch.ReplyMessenger); ok {
				_ = runner.RevokeMessage(ctx, env.ChatJID, env.SenderJID, env.MessageID)
			} else {
				a.Logger.Warn("moderation_missing_adapter")
			}
		case groups.ActionKick:
			transport, ok := wiring.cmdDeps.GroupsTransport.(commands.GroupActionTransport)
			if !ok {
				a.Logger.Warn("moderation_missing_adapter")
				return dispatch.ResultOK, true
			}
			if err := transport.GroupKick(ctx, env.ChatJID, env.SenderJID); err != nil {
				a.Logger.Warn("moderation_kick_failed", "err", err.Error())
			}
		}
		return dispatch.ResultOK, true
	}
	return dispatch.ResultOK, false
}

// ResolveAutoAI reports whether a prefix-less private message should run the
// AI chat (v1 cfg.cfg.ai_interactive.private + privateAutoAiGuard: OTP/code
// and machine-generated traffic skip the lane; owners bypass the guard).
func (a *App) ResolveAutoAI(env ingest.Envelope) bool {
	if env.Command != "" || env.IsGroup {
		return false
	}
	if a.ConfigMgr == nil {
		return false
	}
	if !a.ConfigMgr.Snapshot().Cfg.AIInteractive.Private {
		return false
	}
	// Owners bypass the OTP/machine guard (v1 privateAutoAiGuard owner bypass):
	// an owner's plain DM always reaches the AI.
	a.mu.Lock()
	owner := a.ownerCheck
	a.mu.Unlock()
	if owner != nil && owner(env.SenderJID, env.SenderLID) {
		return true
	}
	if a.autoAIGuardReason(env.RawText) != "" {
		return false
	}
	return true
}
