// runtime.go — the inbound-to-reply pipeline: builds credits owner matcher,
// AI stack, command registry (all builtin + domain commands), freezes it into
// the immutable Router, and wires the dispatcher plus every outbound/send
// hook (ephemeral policy). HandleInboundMessage is the single entry the
// WhatsApp event loop calls for every events.Message.
package app

import (
	"context"
	"fmt"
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
	var fileOwners []string
	botName := "Rhinzero"
	var tiers map[string]int
	publicMode := true // fail open when no config file exists (dev bootstrap)
	if a.ConfigMgr != nil {
		snap := a.ConfigMgr.Snapshot()
		fileOwners = snap.Owner
		tiers = snap.Cfg.AffinityTiers
		publicMode = snap.Cfg.Public
		if snap.BotName != "" {
			botName = snap.BotName
		}
	}
	ownerMatcher := credits.NewOwnerMatcher([]string{a.Env.WAPhoneNumber}, fileOwners)
	creditSvc := credits.NewService(db)

	// AI stack: persona composer, provider client, default tool catalog, engine.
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
		Owner:   ownerMatcher.IsOwner,
		Config:  func() bool { return publicMode },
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
	svc.RegisterHandler(func(anyEvt any) {
		switch evt := anyEvt.(type) {
		case *events.Message:
			a.autoRead(svc, evt)
			_ = a.HandleInboundMessage(context.Background(), evt)
		case *events.GroupInfo:
			// Archive hygiene: when the bot leaves/is kicked, drop the group's
			// record (v1 chatArchive.js). Best-effort, never blocks the loop.
			adapter.forgetOnBotLeave(context.Background(), evt)
			// Welcome/goodbye notices (v1 stubTypeMsg.js).
			welc.handle(context.Background(), evt)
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
// dedupe → normalize → group moderation pre-check → dispatcher. It is the
// function wa.Service.RegisterHandler subscribes to.
func (a *App) HandleInboundMessage(ctx context.Context, evt *events.Message) dispatch.Result {
	a.mu.Lock()
	dispatcher := a.Dispatcher
	deduper := a.Deduper
	a.mu.Unlock()
	if dispatcher == nil || evt == nil {
		return dispatch.ResultFailed
	}

	// Dedupe first (v1 hoisted dedupe ahead of everything else).
	if deduper != nil {
		switch deduper.Acquire("", evt.Info.ID, time.Now()) {
		case ingest.AcquireDuplicate:
			return dispatch.ResultDuplicate
		case ingest.AcquireRetry, ingest.AcquireProcess:
			// proceed (retry is re-journaled below)
		}
	}

	var prefixes []string
	if a.ConfigMgr != nil {
		prefixes = a.ConfigMgr.Snapshot().Cfg.Prefixes
	}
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
	if env.Command == "" {
		if !a.ResolveAutoAI(env) {
			return dispatch.ResultOK
		}
		// Auto-AI: route the plain DM through the .rhin handler, carrying
		// the message text — resolveCommand never set RawArgs on a
		// prefix-less frame, so without this the AI turn would be empty.
		env.Command = "rhin"
		env.RawArgs = strings.TrimSpace(env.RawText)
	}

	// Group moderation pre-check (antilink/antibot/antitoxic red lane). The
	// dispatcher's group-ban guard re-checks bancmd on the command path.
	if env.IsGroup {
		if result, handled := a.moderateGroup(ctx, env); handled {
			return result
		}
	}

	result := dispatcher.Dispatch(ctx, env, time.Now())
	if deduper != nil && env.MessageID != "" {
		outcome := ingest.OutcomeSucceeded
		if result == dispatch.ResultFailed {
			outcome = ingest.OutcomeFailedRetryOnce
		}
		deduper.Mark(env.ChatJID, env.MessageID, outcome, time.Now())
	}
	return result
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
	if a.autoAIGuardReason(env.RawText) != "" {
		return false
	}
	return true
}
