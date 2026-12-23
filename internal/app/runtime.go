// runtime.go — the inbound-to-reply pipeline: builds credits owner matcher,
// AI stack, command registry (all builtin + domain commands), freezes it into
// the immutable Router, and wires the dispatcher plus every outbound/send
// hook (ephemeral policy). HandleInboundMessage is the single entry the
// WhatsApp event loop calls for every events.Message.
package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/provider"
	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/diagnostics"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// DefaultRateLimitPerMin is the production fallback for RouteSpecs without
// their own limit (v1 had only a global 5-per-5s cooldown; v2 rates per
// command — 20/min keeps the same protective spirit per command).
const defaultRateLimitPerMin = 20

// offlineTurnKey marks the one command-less DM frame the runtime promoted to
// the rhin route while cfg.offline is active. Only the frozen rhin handler
// wrapper reads it; ordinary `.rhin` turns carry no value.
type offlineTurnKey struct{}

// maxOfflineSenders bounds the in-memory cap table (v1 pruned offresponse at
// 1000 keys); a sender outside it is dropped, never allowed a free turn.
const maxOfflineSenders = 1000

// pendingWiring holds components built at boot whose live WhatsApp surfaces
// (media messenger, group transport, download front-ends) attach later, when
// the socket exists (attachWhatsAppRuntime).
type pendingWiring struct {
	cmdDeps    *commands.Deps
	dispatcher *dispatch.Dispatcher
	search     *search.Client
	pack       *commands.PackDeps
	aiOutputs  *commands.AIOutputs
	// antidelete is the bounded, opt-in, in-memory group message history
	// (feature OFF clears it lazily; bot-leave/shutdown purge explicitly).
	antidelete      *antideleteCache
	reactionTargets *reactionTargetCache
	// viewOnce retains inbound view-once media protos durably (SQLite) so a
	// later quoted reply can relay them despite WhatsApp omitting the payload.
	viewOnce *viewOnceCache
	// latestMedia is the bounded, RAM-only authority for the newest admitted
	// inbound media frame per chat+requester, so a follow-up prompt reports the
	// latest media's own analysis or its absence instead of a stale older one.
	latestMedia *aiLatestMediaState
	// joinNotice bounds the onlyjoingc rejection notices per sender; v1 kept
	// the same cooldown in sender memories, not in a group profile.
	joinNotice map[string]time.Time
	// offlineCfg is the config snapshot pointer whose Offline block last reset
	// the counters (v1 cleared offresponse on both .offline and .online).
	offlineCfg *config.OfflineCfg
	// offlineCounts bounds one offline response count per canonical sender.
	offlineCounts map[string]int
	// offlineOrder mirrors v1's Object.keys(offresponse)[0] eviction order.
	offlineOrder []string
	// transcribeAudio is the offline DM audio seam; production uses the same
	// RhinAPI audio route as .transcribe, tests swap it to stay hermetic.
	transcribeAudio func(context.Context, ingest.Envelope, []byte) (string, error)
	// botLID is the bot's own LID as reported by the live client store; empty
	// when unpaired/headless. Group mention/reply matching accepts either the
	// PN (cmdDeps.BotJID) or this LID, never cross-namespace digits.
	botLID  string
	aiGroup groupContext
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
	// The store owns the billing allowance, so it receives the same boot-static
	// ladder the status projection gets. This runs before any dispatch wiring.
	db.SetAffinityThresholds(tiers)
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
	aiProvider.Logger = a.Logger
	// RhinAPI gateway client: built once from its own env pair (never RhinAI),
	// no startup request; empty base leaves it nil, invalid base fails safely.
	rhinClient, err := rhinapi.New(a.Env.RhinAPIBaseURL, a.Env.RhinAPIAPIKey, nil)
	if errors.Is(err, rhinapi.ErrNotConfigured) {
		rhinClient, err = nil, nil
	}
	if err != nil {
		return fmt.Errorf("app: rhinapi client: %w", err)
	}
	aiProvider.RhinAPI = rhinClient
	// Lyrics service: the AI search_lyrics tool reuses the exact .lyrics
	// lookup. cmdDeps is created below (it needs the engine), so the tool reads
	// this once-boot-assigned reference; no dispatch happens before wiring.
	var lyricsDeps *commands.Deps
	// Group/user info tools read trusted metadata through this same once-boot
	// reference; no dispatch happens before wiring.
	var toolDeps *commands.Deps
	var actionDispatcher *dispatch.Dispatcher
	var aiOutputs *commands.AIOutputs
	var confirms *commands.Confirms
	commandTools := aitools.NewCommandTools(func(ctx context.Context, tc ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		return a.executeAICommand(ctx, toolDeps, actionDispatcher, aiOutputs, tc, req)
	})
	var lyricsBackend func(context.Context, string) (string, error)
	if rhinClient != nil {
		lyricsBackend = func(ctx context.Context, query string) (string, error) {
			return commands.LyricsLookupText(ctx, lyricsDeps, query)
		}
	}
	toolCatalog := aitools.NewCatalog(commandTools, aitools.CatalogOptions{
		DB:                    db,
		APIBaseURL:            a.Env.APIBaseURL,
		APIKey:                a.Env.APIKey,
		SearchModel:           a.Env.SearchModel,
		SearchFallbackModel:   a.Env.SearchFallbackModel,
		PersonSearchModel:     a.Env.PersonSearchModel,
		WebFetchModel:         a.Env.WebFetchModel,
		FetchURLsMax:          a.Env.FetchURLsMax,
		ResultBudget:          a.Env.ToolResultBudget,
		WebFetchContextBudget: a.Env.WebFetchContextBudget,
		Logger:                a.Logger,
		GroupInfoBackend: func(ctx context.Context, groupJID, viewerJID string) (aitools.ToolGroupInfo, error) {
			return a.aiGroupInfoBackend(ctx, toolDeps, groupJID, viewerJID)
		},
		GroupMembersBackend: func(ctx context.Context, groupJID string) ([]aitools.ToolGroupMember, error) {
			return a.aiGroupMembersBackend(ctx, toolDeps, groupJID)
		},
		UserInfoBackend: func(ctx context.Context, chatJID, viewerJID, targetJID string, isGroup bool) (aitools.ToolUserInfo, error) {
			return a.aiUserInfoBackend(ctx, toolDeps, chatJID, viewerJID, targetJID, isGroup)
		},
		SelfStatsBackend: func(ctx context.Context, senderJID string, isOwner bool) (aitools.ToolSelfStats, error) {
			return a.aiSelfStatsBackend(ctx, toolDeps, senderJID, isOwner)
		},
		ProfilePhotoBackend: func(ctx context.Context, jid string) ([]byte, string, bool, error) {
			return a.aiProfilePhotoBackend(ctx, toolDeps, jid)
		},
		LyricsBackend: lyricsBackend,
		RhinAPI:       rhinClient,
	})
	engine := &pel.Engine{
		Provider: aiProvider,
		Tools:    toolCatalog,
		DB:       db,
		Config:   a.Env,
		Logger:   a.Logger,
		Context:  a.aiTurnContext,
		// Live config manager: the engine re-resolves operator names per turn so
		// a `.set` rename takes effect without a restart (nil-safe in pel).
		ConfigMgr: a.ConfigMgr,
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
	// RAM-only latest-inbound-media authority, shared by the runtime admission
	// (record) and the `.rhin` handler (attach on a delivered analysis).
	latestMedia := newAILatestMediaState()
	cmdDeps := &commands.Deps{
		Credits:      creditSvc,
		DB:           db,
		Config:       a.ConfigMgr,
		Env:          &a.Env,
		RhinAPI:      rhinClient,
		Tiers:        tiers,
		StartedAt:    time.Now(),
		AI:           engine,
		ImageEditP:   aiProvider,
		PackStore:    a.packCache,
		Queue:        ytQueue,
		GalleryQueue: galQueue,
		Logger:       a.Logger,
		OwnerCheck:   ownerCheck,
	}
	cmdDeps.LatestMediaAnalysis = latestMedia.recordAnalysis
	lyricsDeps = cmdDeps
	toolDeps = cmdDeps
	if err := commands.RegisterAll(registry, cmdDeps); err != nil {
		return fmt.Errorf("app: register commands: %w", err)
	}
	if err := commands.RegisterOwnerCommands(registry, cmdDeps, ownerCheck); err != nil {
		return fmt.Errorf("app: register owner commands: %w", err)
	}
	searchOpts := search.ClientOptions{RhinAPI: rhinClient, PixivRefreshToken: a.Env.PixivRefreshToken}
	searchClient := search.NewClient(searchOpts)
	if err := commands.RegisterSearchCommands(registry, cmdDeps, searchClient); err != nil {
		searchClient.Close()
		return fmt.Errorf("app: register search commands: %w", err)
	}
	if err := commands.RegisterRhinAPIImageSearchCommands(registry, cmdDeps, searchClient); err != nil {
		searchClient.Close()
		return fmt.Errorf("app: register RhinAPI image search: %w", err)
	}
	packDeps := &commands.PackDeps{Store: a.packCache}
	if err := commands.RegisterPackCommands(registry, packDeps); err != nil {
		searchClient.Close()
		return fmt.Errorf("app: register pack commands: %w", err)
	}
	// v1 blacklist + global badword (and the badword route opt-in), registered
	// from this boot path before Freeze — never from the command files another
	// lane restyles.
	if err := commands.RegisterModerationCommands(registry, cmdDeps, ownerCheck); err != nil {
		searchClient.Close()
		return fmt.Errorf("app: register moderation commands: %w", err)
	}
	// Bounded AI output choices (buttons/list/answer delivery). Registered before
	// the freeze; the resume callback attaches after the dispatcher exists.
	aiOutputs = commands.NewAIOutputs(cmdDeps)
	if err := aiOutputs.Register(registry); err != nil {
		searchClient.Close()
		return fmt.Errorf("app: register ai output choices: %w", err)
	}
	// One-tap confirmations (D1 bulk reset, D2/D5 group mutations). Registered
	// pre-freeze; the guarded group executor attaches after the dispatcher.
	confirms = commands.NewConfirms(cmdDeps)
	if err := confirms.Register(registry); err != nil {
		searchClient.Close()
		return fmt.Errorf("app: register ai confirm: %w", err)
	}
	cmdDeps.Confirms = confirms
	// .colong/.cp RAM-only payload relay (v1 tools.js). Pre-freeze; entries are
	// sender-bound, one-shot and expire after 10 minutes.
	if err := commands.NewPayloadRelay().Register(registry); err != nil {
		searchClient.Close()
		return fmt.Errorf("app: register payload relay: %w", err)
	}
	// The v1 offline DM responder reuses the rhin route (history, credits,
	// typing and AI lane) with a context marker selecting the offline path.
	// Rebuild the frozen table once at boot; the public catalog is unchanged.
	baseRouter := registry.Freeze()
	wrapped := dispatch.NewRegistry()
	for _, route := range baseRouter.Routes() {
		spec := route.Spec
		spec.Usage = commands.TutorialUsage(spec)
		if spec.Name == "rhin" {
			plain := spec.Handler
			// Only the AI route gets the optional sticker replay; the delay
			// runs in the same lane job and inherits its cancellation.
			spec.Handler = a.withStickerFollowUp(plain)
		}
		if err := wrapped.Register(spec); err != nil {
			return fmt.Errorf("app: rebuild router: %w", err)
		}
	}
	router := wrapped.Freeze()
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
	actionDispatcher = dispatcher
	a.wireAIOutputResume(aiOutputs, cmdDeps, dispatcher)
	cmdDeps.RhinAPIPicker.SetExecutor(func(ctx context.Context, inv dispatch.NestedInvocation) error {
		res := dispatcher.ExecuteNested(dispatch.SuppressFailureFeedback(ctx), inv, time.Now())
		if res.Err != nil {
			return res.Err
		}
		if res.MediaFailed || res.Result == dispatch.ResultFailed {
			return errors.New("app: RhinAPI action failed")
		}
		if res.Usage || res.Result == dispatch.ResultGuardRejected ||
			res.Result == dispatch.ResultInsufficientCredits || res.Result == dispatch.ResultUnknownCommand {
			if res.FeedbackSent {
				return &dispatch.UsageError{}
			}
			return &dispatch.UsageError{Message: "aksi belum bisa dijalankan, coba lagi ya."}
		}
		if !res.EffectDone {
			return errors.New("app: RhinAPI action completed without an effect")
		}
		return nil
	})
	// Confirmed actions re-run guards on the click. The click owns propagated
	// failure feedback, so the child must not send a duplicate generic bubble.
	confirms.SetGroupExecutor(func(ctx context.Context, inv dispatch.NestedInvocation) error {
		res := dispatcher.ExecuteNested(dispatch.SuppressFailureFeedback(ctx), inv, time.Now())
		if res.MediaFailed && res.Err == nil {
			res.Err = errors.New("app: confirmed group action media failure")
		}
		if res.Err != nil {
			return res.Err
		}
		if res.Usage || res.Result == dispatch.ResultGuardRejected ||
			res.Result == dispatch.ResultInsufficientCredits || res.Result == dispatch.ResultUnknownCommand {
			// The child already sent its one bubble (guard/usage/credit); an empty
			// UsageError still refunds/journal the click without a second reply.
			if res.FeedbackSent {
				return &dispatch.UsageError{}
			}
			return &dispatch.UsageError{Message: "aksi ga bisa dijalankan, coba lagi."}
		}
		if !res.EffectDone {
			return errors.New("app: confirmed group action completed without an effect")
		}
		return nil
	})
	viewOnce := newViewOnceCache(db)
	if err := viewOnce.prune(ctx); err != nil {
		a.Logger.Warn("viewonce_prune_failed", "err", err)
	}
	cmdDeps.ViewOnceLookup = viewOnce.get
	a.mu.Lock()
	a.Router = router
	a.Dispatcher = dispatcher
	a.pending = &pendingWiring{cmdDeps: cmdDeps, dispatcher: dispatcher, search: searchClient, pack: packDeps, antidelete: newAntideleteCache(), reactionTargets: newReactionTargetCache(), viewOnce: viewOnce, joinNotice: make(map[string]time.Time),
		latestMedia: latestMedia,
		aiOutputs:   aiOutputs,
		transcribeAudio: func(ctx context.Context, env ingest.Envelope, data []byte) (string, error) {
			return commands.TranscribeOfflineAudio(ctx, cmdDeps, env, data)
		},
	}
	a.mu.Unlock()
	return nil
}

// runAIReset runs one chat's reset through the scheduler barrier. The call
// returns only after the queued/in-flight AI work for that chat finished and
// the reset itself ran (or with an honest error).
func (a *App) runAIReset(ctx context.Context, chatJID string) error {
	a.mu.Lock()
	sched, db := a.sched, a.Store
	a.mu.Unlock()
	if sched == nil || db == nil {
		return errors.New("app: ai reset barrier unavailable")
	}
	return sched.runAIResetBarrier(ctx, chatJID, func(jobCtx context.Context) error {
		return db.ResetAIChat(jobCtx, chatJID)
	})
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
	// Transport observation for the private transcript: the one Sender observes
	// every bot outbound (traced or scheduled/welcome) exactly once. With no
	// recorder this is a cheap no-op.
	svc.Sender().SetObserver(a.observeSend)
	adapter := newWAAdapter(svc, a.Store, a.Env.WAPhoneNumber+"@s.whatsapp.net", a.Logger)
	adapter.packCache = a.packCache
	wiring.pack.Transport = NewPackTransport(adapter, a.Logger)
	welc := newWelcomer(svc, a.Store, a.Env.WAPhoneNumber+"@s.whatsapp.net", a.ConfigMgr, a.Logger)
	wiring.cmdDeps.Media = adapter
	wiring.cmdDeps.GroupsTransport = adapter
	wiring.cmdDeps.GroupLister = adapter
	baseDownload := adapter.downloadMedia
	wiring.cmdDeps.DownloadMedia = withViewOnceDownload(baseDownload, wiring.viewOnce)
	// Verified own identities win over the configured phone: BotJID must never
	// degrade to a bare "@s.whatsapp.net", and the own LID is kept alongside
	// the PN so group quote/mention matching never equates their digits.
	botPN, botLID := adapter.ownJIDs()
	botJID := ""
	if own := botPN.ToNonAD(); own.User != "" && own.Server == types.DefaultUserServer {
		botJID = own.String()
	}
	if botJID == "" {
		if digits := credits.NormalizePhoneDigits(a.Env.WAPhoneNumber); digits != "" {
			botJID = digits + "@s.whatsapp.net"
		}
	}
	wiring.cmdDeps.BotJID = botJID
	if !botLID.IsEmpty() {
		wiring.botLID = botLID.ToNonAD().String()
	}
	wiring.aiGroup.botPN = botJID
	wiring.aiGroup.botLID = wiring.botLID
	wiring.cmdDeps.AIMentionReply = a.aiMentionReply
	wiring.cmdDeps.EphemeralToggle = buildEphemeralToggle(svc, wiring.cmdDeps.BotJID)
	wiring.cmdDeps.InteractiveSender = adapter
	wiring.cmdDeps.GameRenderer = adapter
	// Live bulk reset goes through the scheduler barrier: queued/in-flight AI
	// work for each chat finishes first, then the reset runs, and the handler
	// reports the real outcome. No scheduler → the handler refuses, never
	// bypasses the barrier.
	if a.sched != nil {
		wiring.cmdDeps.RunAIReset = a.runAIReset
	}
	wiring.dispatcher.Reply = adapter
	wiring.dispatcher.Groups = adapter
	// Confirmed bot-leave clears that group's in-memory antidelete history
	// (never a group archive). adapter.go exposes the purge hook it calls.
	adapter.purgeAntidelete = func(chat string) {
		wiring.aiGroup.purge(chat)
		if wiring.antidelete != nil {
			wiring.antidelete.purgeChat(chat)
		}
	}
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
			// Welcome/goodbye notices (v1 stubTypeMsg.js) do metadata + profile
			// photo + send. Run them on the ordinary lane, never the serial WA
			// pump; a saturated lane falls back to a bounded inline run.
			if sched := a.sched; sched != nil && sched.tryOrdinary(func(wctx context.Context) { welc.handle(wctx, evt) }) {
				return
			}
			wctx, cancel := context.WithTimeout(ctx, welcomeHandleTimeout)
			welc.handle(wctx, evt)
			cancel()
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
	autoRead := evt.Info.IsGroup && cfg.AutoReadGC
	if !autoRead {
		autoRead = !evt.Info.IsGroup && cfg.AutoReadPC
	}
	if !autoRead {
		return
	}
	if evt.Info.ID == "" {
		return
	}
	svc.Sender().MarkRead(evt.Info.Chat, evt.Info.Sender, []types.MessageID{evt.Info.ID})
}

// reactionTargetLeaf returns the leaf a reaction may later rewrite, or nil when
// the frame must not be retained. This closes a privacy defect, not a blanket
// "no group reactions": a frame is refused only when it is marked private —
// view-once or ephemeral/expiry — which whatsmeow already delivered unwrapped,
// so env.IsViewOnce (merged in Normalize) and evt.RawMessage/IsEphemeral are the
// real signal while evt.Message has no wrapper left. Ordinary frames are cached
// as before.
func reactionTargetLeaf(env ingest.Envelope, evt *events.Message) *waE2E.Message {
	if env.IsViewOnce || env.EphemeralExpiration > 0 || evt.IsViewOnce || evt.IsEphemeral {
		return nil
	}
	leaf, wrapper := ingest.UnwrapMessage(evt.Message)
	if leaf == nil || wrapper != "" || ingest.HasPrivateWrapper(evt.Message) || ingest.HasPrivateWrapper(evt.RawMessage) {
		return nil
	}
	return leaf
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
	router := a.Router
	a.mu.Unlock()
	if dispatcher == nil || evt == nil {
		return dispatch.ResultFailed
	}
	// Drop events older than the operator's cutover timestamp before normalize,
	// dedupe or scheduling: a preserved session can replay messages Node v1
	// already handled, and the in-memory deduper cannot know those IDs.
	if cutoff := a.Env.ProcessAfterMS; cutoff > 0 && evt.Info.Timestamp.UnixMilli() < cutoff {
		a.Logger.Warn("inbound_older_than_cutoff",
			"reason", "before_process_after",
			"ts_bucket", evt.Info.Timestamp.UTC().Format("2006-01-02T15"))
		return dispatch.ResultOK // filtered, not a dispatch failure
	}

	var prefixes []string
	if a.ConfigMgr != nil {
		prefixes = a.ConfigMgr.Snapshot().Cfg.Prefixes
	}
	// KnownCommand backs no-prefix mode: only a first token the frozen router
	// actually serves becomes a command (v1 isKnownCommand, utils.js:256-257);
	// an unknown plain word stays prose for the AI lane. nil prefixes ->
	// ingest defaults to "."; an explicit empty list -> no-prefix mode.
	var knownCommand func(string) bool
	if router != nil {
		knownCommand = func(token string) bool {
			_, ok := router.Lookup(token)
			return ok
		}
	}
	// Normalize EXACTLY ONCE. ChatJID is canonical here, so the dedupe key is
	// never Acquire( "", id).
	env, decision, reason := ingest.Normalize(evt, ingest.NormalizeOptions{
		Prefixes:            prefixes,
		KnownCommand:        knownCommand,
		AllowFromMeCommands: true, // owner self-commands (.d) keep working
	})
	switch decision {
	case ingest.DecisionError:
		a.Logger.Warn("ingest_error", "reason", reason)
		return dispatch.ResultFailed
	case ingest.DecisionSkip:
		return dispatch.ResultOK // not actionable; not a dispatch failure
	}
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring != nil && wiring.viewOnce != nil && env.Kind == ingest.KindMessage &&
		env.IsViewOnce && env.Raw != nil {
		if err := wiring.viewOnce.remember(ctx, env.ChatJID, env.MessageID, env.Raw, time.Now()); err != nil {
			a.Logger.Warn("viewonce_store_failed", "err", err)
		}
	}
	if wiring != nil && wiring.viewOnce != nil && env.Quoted != nil &&
		env.Quoted.StanzaID != "" {
		hydrated, err := withViewOnceQuoted(ctx, env, wiring.viewOnce.get)
		if err != nil {
			a.Logger.Warn("viewonce_hydrate_failed", "err", err)
			return dispatch.ResultFailed
		}
		env = hydrated
	}
	// Prefix-mode prose (auto-AI, custom triggers) has no matched prefix, but
	// its output buttons/hints still need the live prefix to stay clickable.
	// Explicit no-prefix mode resolves to "" and stays prefix-less.
	if env.Prefix == "" {
		env.Prefix = resolveDisplayPrefix(a.ConfigMgr, "")
	}
	if wiring != nil && wiring.reactionTargets != nil && env.Kind == ingest.KindMessage && evt.Message != nil {
		if leaf := reactionTargetLeaf(env, evt); leaf != nil {
			wiring.reactionTargets.remember(env.ChatJID, evt.Info.Chat.ToNonAD().String(), env.MessageID, env.SenderJID, env.IsFromMe, leaf, time.Now())
		}
	}
	if env.Kind == ingest.KindReaction {
		if wiring == nil || wiring.reactionTargets == nil {
			return dispatch.ResultOK
		}
		var ok bool
		env, ok = a.prepareReaction(env, wiring.reactionTargets, time.Now())
		if !ok {
			a.Logger.Info("reaction_ignored", "reason", "target_unavailable", "msg_id", env.MessageID)
			return dispatch.ResultOK
		}
		if env.Command == "" {
			return dispatch.ResultOK
		}
	}

	// v1 counts a group member's command only from the text the user sent
	// (utils.js:369-373,567). Capture it before the platform/auto-AI rewrites
	// below turn prose into a synthetic `rhin` command.
	explicitCommand := env.Command != ""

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

	// Prefix-less frames (no command): try the auto-AI gate. For a private DM
	// that is the private lane (v1 cfg.ai_interactive.private); for a GROUP it
	// is v1's group lane (cfg.ai_interactive.group + per-group ai_interactive +
	// a real trigger — nickname prefix / bot mention / reply-to-bot).
	//
	// With auto-AI off, admit command-less frames for stored triggers first.
	// Group moderation still precedes custom replies and auto-content routing.
	autoAI := false
	offline := false
	platformDownload := false
	if wiring != nil && wiring.aiOutputs != nil {
		env, platformDownload = wiring.aiOutputs.PreparePlatformDownload(env)
	}
	// v1's inbound sticker reply (interactive.js:372-401, called at :870) is
	// checked before AI/custom routing. Keep such a frame out of the auto-AI
	// rewrite; the admitted branch below either answers with a cached sticker or
	// ends silently, never as an AI turn.
	stickerReply := a.stickerReplyEligible(env)
	// v1's offline case runs before the private auto-AI gate (client.js:219,
	// interactive.js:1205), so an eligible DM keeps its prose text until the
	// post-ingress cap check below rather than becoming an ordinary AI turn.
	offlineCandidate := a.offlineCandidate(env)
	if env.Command == "" && !offlineCandidate && !stickerReply && a.ResolveAutoAI(ctx, env) {
		autoAI = true
		env.Command = "rhin"
		env.RawArgs = strings.TrimSpace(env.RawText)
	}

	// Canonical admission FIRST (after normalize + the auto-AI route rewrite):
	// Acquire with the real chat + message id, once. A duplicate is dropped; a
	// retry proceeds (the dispatcher re-journals). Moderation below runs only on
	// admitted frames, so a moderated redelivery is a true duplicate rather than
	// a re-enforcement.
	// fresh is false only for the one allowed redelivery of a FAILED frame: the
	// first attempt already recorded its activity, so the retry must not count
	// the same message twice.
	fresh := deduper == nil
	if deduper != nil {
		switch deduper.Acquire(env.ChatJID, env.MessageID, time.Now()) {
		case ingest.AcquireDuplicate:
			return dispatch.ResultDuplicate
		case ingest.AcquireRetry:
			// proceed without a second activity count
		case ingest.AcquireProcess:
			fresh = true
		}
	}

	// Private transcript: attach the origin Trace to this frame's context so the
	// downstream runtime/send events can be joined to it. This is a cheap no-op
	// when recording is disabled. The inbound event itself is stored only for a
	// true eligible interaction (command / auto-AI / offline / sticker reply);
	// ambient group chatter that is later silently dropped is never recorded,
	// and a retry stores a content-free marker instead of duplicating content.
	if a.diag != nil {
		ctx = diagnostics.WithTrace(ctx, traceForEnv(env))
		if env.Command != "" || offlineCandidate || stickerReply {
			if fresh {
				a.recordInbound(ctx, env, env.Command, nil)
			} else {
				a.recordInboundRetry(ctx, env)
			}
		}
	}

	// Named cfg.public modes (v1 client.js:223-268) gate the frame before any
	// custom trigger, moderation/AFK, provider or credit work. "on"/"off" keep
	// the existing bool paths untouched. Owner/from-me bypasses every mode.
	if a.ConfigMgr != nil {
		snap := a.ConfigMgr.Snapshot()
		a.mu.Lock()
		owner := a.ownerCheck
		a.mu.Unlock()
		isOwner := env.IsFromMe || (owner != nil && owner(env.SenderJID, env.SenderLID))
		if snap != nil && !isOwner && restrictedPublicMode(snap.Cfg.PublicAccessMode()) {
			if result, handled := a.enforcePublicMode(ctx, dispatcher, deduper, env, snap, time.Now()); handled {
				a.recordTerminal(ctx, env, "public_gate")
				return result
			}
		}
	}

	// Authoritative latest-inbound-media marker: recorded ONCE per admitted
	// media bubble after dedupe + the public-mode gate. Direct frames record
	// here; group frames record after ingress/moderation accepted them (below),
	// so a banned or deleted frame never becomes the requester's latest media.
	// It is content-free (opaque id/kind/time only) and scoped to this exact
	// chat+requester; view-once/ephemeral and non-media frames are skipped.
	if wiring != nil && env.Kind == ingest.KindMessage && !env.IsGroup {
		private := env.IsViewOnce || env.EphemeralExpiration > 0 || evt.IsViewOnce || evt.IsEphemeral
		wiring.latestMedia.recordInbound(env.ChatJID, env.SenderJID, env.MessageID, env.Media.Kind, private, time.Now())
	}

	// Private-chat per-user activity: one canonical profile row per person,
	// counted once per fresh admitted DM frame (text, media, sticker, command).
	// Unlike group stats this does not depend on the bot replying.
	if fresh && !env.IsGroup && env.Kind == ingest.KindMessage {
		a.countPrivateActivity(ctx, env, explicitCommand)
	}

	// Owner custom tables (v1 isResponse) run only for admitted command-less
	// frames. A DM with auto-AI off still consults them before the silent drop;
	// the group branch consults them after moderation, never before it.
	if env.Command == "" && !env.IsGroup {
		// Reuse the common owner/mode/ban checks before any custom reply.
		// No group-command lookup runs for this command-less DM.
		if _, result, handled := a.groupIngress(ctx, dispatcher, env); handled {
			a.recordTerminal(ctx, env, "ingress_drop")
			a.journal(deduper, env, result)
			return result
		}
		if stickerReply {
			return a.dispatchStickerReply(ctx, sched, dispatcher, deduper, env)
		}
		if offlineCandidate {
			switch a.admitOfflineDM(env) {
			case offlineCapped:
				// v1 returns silently past the cap; journal the admitted frame so
				// a redelivery is a true duplicate, never a second provider turn.
				a.recordTerminal(ctx, env, "offline_capped")
				a.journal(deduper, env, dispatch.ResultOK)
				return dispatch.ResultOK
			case offlineAccepted:
				offline = true
				autoAI = true // same FIFO AI lane as the auto-AI DM path
				env.Command = "rhin"
				env.RawArgs = strings.TrimSpace(env.RawText)
			}
		}
		rewritten, handled, result := a.applyCustomAdmitted(ctx, dispatcher, env, offlineCandidate, fresh)
		if handled {
			a.recordTerminal(ctx, env, "custom_handled")
			a.journal(deduper, env, result)
			return result
		}
		env = rewritten
		if env.Command == "" {
			a.journal(deduper, env, dispatch.ResultOK)
			return dispatch.ResultOK
		}
	}

	// Group pre-checks (feature moderation + AFK), run on every admitted group
	// frame, command or not. Each journals its terminal outcome so a redelivery
	// is a true duplicate, never a re-run (no double AFK counter).
	if env.IsGroup {
		// Blacklist runs BEFORE the group-ingress gates (user ban, group-command
		// ban) for ADMITTED group messages, so a banned command cannot let a
		// blacklisted frame through. The global public-mode gate still runs
		// FIRST (v1 client.js:219-230: public before interactive), so an explicit
		// public-off policy keeps precedence and never triggers a destructive
		// moderation action.
		if result, handled := a.enforceBlacklist(ctx, env); handled {
			a.recordTerminal(ctx, env, "blacklist")
			a.journal(deduper, env, result)
			return result
		}
		// Sender-level ingress guards run BEFORE any group effect (moderation,
		// AFK counting, antidelete capture, auto-content routing): a private-mode
		// or banned sender must not delete/kick, bump an AFK counter or spend
		// provider work. A guard READ error fails closed (ResultFailed), never a
		// silent fail-open pass-through.
		effects, gateResult, gateHandled := a.groupIngress(ctx, dispatcher, env)
		if gateHandled {
			a.recordTerminal(ctx, env, "ingress_gate")
			a.journal(deduper, env, gateResult)
			return gateResult
		}
		if effects {
			// v1 counts group activity at admission (index.js:478-483), before
			// moderation/dispatch; a fresh admitted frame is counted exactly once.
			if fresh {
				a.countGroupActivity(ctx, env, explicitCommand)
			}
			// antidelete consumes a protocol REVOKE before moderation (moderation
			// drops protocol-only frames). The capture path is folded into
			// moderateGroup so it reuses the one features+admin read per frame.
			if env.Kind == ingest.KindRevoke {
				result := a.handleAntiDeleteRevoke(ctx, env)
				a.recordTerminal(ctx, env, "revoke")
				a.journal(deduper, env, result)
				return result
			}
			if result, handled := a.moderateGroup(ctx, env, evt); handled {
				a.recordTerminal(ctx, env, "moderation")
				a.journal(deduper, env, result)
				return result
			}
			// Group media becomes the requester's authoritative latest only after
			// ingress and moderation accepted the frame (never a banned/deleted
			// image). Content-free marker, same chat+requester scope as DMs.
			if wiring != nil && env.Kind == ingest.KindMessage {
				private := env.IsViewOnce || env.EphemeralExpiration > 0 || evt.IsViewOnce || evt.IsEphemeral
				wiring.latestMedia.recordInbound(env.ChatJID, env.SenderJID, env.MessageID, env.Media.Kind, private, time.Now())
			}
			if env.Command == "" && env.Kind == ingest.KindMessage && wiring != nil && a.ConfigMgr != nil {
				features, err := a.Store.GetGroupFeatures(ctx, env.ChatJID)
				if err == nil && features.AIInteractiveEnabled(a.ConfigMgr.Snapshot().Cfg.AIInteractive.Group) {
					wiring.aiGroup.remember(env, time.Now())
				} else {
					wiring.aiGroup.purge(env.ChatJID)
				}
			}
			if stickerReply {
				return a.dispatchStickerReply(ctx, sched, dispatcher, deduper, env)
			}
			if env.Command == "" {
				// Stored owner triggers run after moderation but before auto
				// content routing (v1 interactive.js:2684-2703).
				rewritten, handled, result := a.applyCustomAdmitted(ctx, dispatcher, env, false, fresh)
				if handled {
					a.recordTerminal(ctx, env, "custom_handled")
					a.journal(deduper, env, result)
					return result
				}
				env = rewritten
			}
			if env.Command == "" {
				// Auto content routing (v1 interactive.js:2684-2718): a supported
				// link (.autodownload) or an image/video (.autosticker) becomes
				// its command. It runs only AFTER moderation, so a violating frame
				// is deleted instead of downloaded/stickered.
				if rewritten, ok := a.routeAutoFeature(ctx, env); ok {
					// Recorded after resolve (the command is only known here); a
					// redelivery of a failed frame stays a content-free marker.
					a.recordResolved(ctx, rewritten, rewritten.Command, map[string]string{"auto": "1"}, false, fresh)
					env = rewritten
				} else {
					// Ambient group chatter that no feature handled and auto-AI
					// did not route is a SILENT policy drop. Journal it terminal so
					// the admitted dedupe entry never strands in-flight: a
					// redelivery is a true duplicate, not a re-run, and never a
					// ghost turn.
					a.journal(deduper, env, dispatch.ResultOK)
					return dispatch.ResultOK
				}
			}
		}
		// effects==false & handled==false: a blocked COMMAND frame. Skip every
		// group effect here; the dispatcher owns the rejection reply and journal.
	}

	// Passive AI pricing is a trusted origin decision made here, never read
	// from model/env strings: only the auto-AI promotion above can carry the
	// 5/1 admission. Explicit `.rhin`, aliases, reactions and offline keep the
	// normal route cost.
	admission := a.passiveAIAdmission(env, autoAI, offline)
	if platformDownload {
		wiring.aiOutputs.ConsumePlatformDownload(env)
	}

	if sched == nil {
		// Headless/no-scheduler: run the full admitted pipeline inline.
		return a.dispatchAdmittedWith(ctx, dispatcher, env, offline, admission)
	}

	// Live: schedule on the right fixed lane. Same-chat AI work stays FIFO on
	// the AI lane; control commands stay responsive while media blocks the
	// ordinary lane; busy runs on control without a credit reservation. Each
	// job records the honest terminal dedupe status even if it panics outside
	// the dispatcher (see scheduleJob).
	l := classifyLane(a.Router, env, autoAI)
	job, busy := a.scheduleJobWithAdmission(dispatcher, deduper, env, offline, admission)
	if a.diag != nil {
		// The worker gets a fresh context; re-attach this frame's Trace so the
		// dispatcher runtime events and the outbound send still correlate.
		trace, _ := diagnostics.TraceFrom(ctx)
		job = withTraceCtx(job, trace)
		busy = withTraceCtx(busy, trace)
	}
	sched.submit(l, env.ChatJID, job, busy)
	return dispatch.ResultOK
}

const (
	joinNoticeCooldown = 10 * time.Minute
	maxJoinNoticeKeys  = 2048
	accessProbeTimeout = 10 * time.Second
	// groupAdminProbeTimeout bounds the moderation metadata round-trip that runs
	// on the serial WA pump, so one stalled IQ cannot freeze every chat.
	groupAdminProbeTimeout = 10 * time.Second
	// welcomeHandleTimeout bounds the inline fallback for join/leave notices
	// when the ordinary lane is saturated.
	welcomeHandleTimeout = 15 * time.Second
)

// accessInviteSource / accessMemberSource are the two live WhatsApp surfaces
// onlyjoingc needs. They are type assertions on the existing inspector, not a
// new registry: the waAdapter already implements both (group_native_transport
// and group_transport). A missing surface is a transient denial, never a pass.
type accessInviteSource interface {
	InviteInfo(context.Context, string) (commands.GroupInviteDetail, error)
}
type accessMemberSource interface {
	GroupMembers(context.Context, string) ([]string, error)
}

func restrictedPublicMode(mode string) bool {
	switch mode {
	case "onlypc", "onlygc", "onlyjoingc":
		return true
	default:
		return false
	}
}

// enforcePublicMode applies v1 client.js:223-268. onlypc/onlygc are silent
// drops; onlyjoingc gates command frames and sends the v1 join notice (with
// the operator's existing invite list) at most once per cooldown. A failed
// probe is retry-once and sends no misleading "join" notice.
func (a *App) enforcePublicMode(ctx context.Context, dispatcher *dispatch.Dispatcher, deduper *ingest.Deduper, env ingest.Envelope, snap *config.FileConfig, now time.Time) (dispatch.Result, bool) {
	switch snap.Cfg.PublicAccessMode() {
	case "onlypc":
		if env.IsGroup {
			a.journal(deduper, env, dispatch.ResultOK)
			return dispatch.ResultOK, true
		}
	case "onlygc":
		if !env.IsGroup {
			a.journal(deduper, env, dispatch.ResultOK)
			return dispatch.ResultOK, true
		}
	case "onlyjoingc":
		if env.Command == "" {
			return dispatch.ResultOK, false // v1 gates only a command frame
		}
		member, transient := a.joinGCMember(ctx, dispatcher, env, snap)
		if member {
			return dispatch.ResultOK, false
		}
		if transient {
			a.Logger.Warn("onlyjoingc_probe_failed", "msg_id", env.MessageID)
			a.journal(deduper, env, dispatch.ResultFailed)
			return dispatch.ResultFailed, true
		}
		if dispatcher.Reply != nil && a.reserveJoinNotice(env.SenderJID, now) {
			if err := onlyJoinGCNotice(ctx, dispatcher.Reply, env, snap.Cfg.GCURLs); err != nil {
				a.Logger.Warn("onlyjoingc_notice_failed", "err", err)
				a.journal(deduper, env, dispatch.ResultFailed)
				return dispatch.ResultFailed, true
			}
		}
		a.journal(deduper, env, dispatch.ResultOK)
		return dispatch.ResultOK, true
	}
	return dispatch.ResultOK, false
}

// joinGCMember returns (isMember, transientFailure). Unresolved invite/member
// surfaces never grant access; a probe error stays retryable. Membership is
// compared in each JID's own namespace (PN vs LID are never interchangeable).
func (a *App) joinGCMember(ctx context.Context, dispatcher *dispatch.Dispatcher, env ingest.Envelope, snap *config.FileConfig) (bool, bool) {
	if len(snap.Cfg.GCURLs) == 0 {
		return true, false // v1 skips the gate when no invite links exist
	}
	inviter, okInvite := dispatcher.Groups.(accessInviteSource)
	lister, okMembers := dispatcher.Groups.(accessMemberSource)
	if !okInvite || !okMembers {
		return false, true
	}
	senderKey, ok := personalJIDKey(env.SenderJID)
	if !ok {
		senderKey, ok = personalJIDKey(env.SenderLID)
		if !ok {
			return false, false
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, accessProbeTimeout)
	defer cancel()
	for _, link := range snap.Cfg.GCURLs {
		code := accessInviteCode(link)
		if code == "" {
			continue
		}
		info, err := inviter.InviteInfo(probeCtx, code)
		if err != nil || info.JID == "" {
			return false, true
		}
		members, err := lister.GroupMembers(probeCtx, info.JID)
		if err != nil {
			return false, true
		}
		for _, member := range members {
			if key, ok := personalJIDKey(member); ok && key == senderKey {
				return true, false
			}
		}
	}
	return false, false
}

// accessInviteCode accepts only the v1 chat.whatsapp.com HTTPS invite shape.
func accessInviteCode(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || !strings.EqualFold(u.Hostname(), "chat.whatsapp.com") {
		return ""
	}
	code := strings.Trim(u.EscapedPath(), "/")
	if code == "" || len(code) > 64 || strings.Contains(code, "/") {
		return ""
	}
	for _, r := range code {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-", r) {
			return ""
		}
	}
	return code
}

func (a *App) reserveJoinNotice(sender string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	wiring := a.pending
	if wiring == nil {
		return false
	}
	if wiring.joinNotice == nil {
		wiring.joinNotice = make(map[string]time.Time)
	}
	if len(wiring.joinNotice) >= maxJoinNoticeKeys {
		for key, at := range wiring.joinNotice {
			if now.Sub(at) >= joinNoticeCooldown {
				delete(wiring.joinNotice, key)
			}
		}
		if len(wiring.joinNotice) >= maxJoinNoticeKeys {
			return false
		}
	}
	if at, ok := wiring.joinNotice[sender]; ok && now.Sub(at) < joinNoticeCooldown {
		return false
	}
	wiring.joinNotice[sender] = now
	return true
}

const maxJoinGCNoticeLinks = 20

func onlyJoinGCNotice(ctx context.Context, reply dispatch.ReplyMessenger, env ingest.Envelope, links []string) error {
	// This runs before admission. A command-backed picker would be gated again.
	var actions []interactive.CTA
	seen := make(map[string]bool)
	for _, link := range links {
		code := accessInviteCode(link)
		// Any one group opens access, so a long list only needs its first entries.
		if code == "" || seen[code] || len(actions) == maxJoinGCNoticeLinks {
			continue
		}
		seen[code] = true
		actions = append(actions, interactive.CTA{Text: fmt.Sprintf("Buka Grup %d", len(actions)+1), URL: "https://chat.whatsapp.com/" + code})
	}
	if len(actions) == 0 {
		return reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "undangannya belum bisa gua tampilkan. minta bantuan pemilik bot ya.")
	}
	msg, err := interactive.BuildNativeFlowActions("Undangan Grup", "Bergabunglah dengan salah satu grup. Tunggu dua menit, lalu coba perintahnya lagi.", "", nil, actions)
	if err != nil {
		return err
	}
	return reply.Send(ctx, env.ChatJID, msg)
}

// scheduleJob wraps the admitted pipeline so a panic OUTSIDE the dispatcher's
// own recovery still records the terminal failed-retry-once dedupe status (an
// in-flight entry must never strand) before the panic reaches the scheduler's
// logger. Panic values propagate; only the journaling is guaranteed here.
func (a *App) scheduleJob(dispatcher *dispatch.Dispatcher, deduper *ingest.Deduper, env ingest.Envelope, offline bool) (job func(context.Context), busy func(context.Context)) {
	return a.scheduleJobWithAdmission(dispatcher, deduper, env, offline, nil)
}

// scheduleJobWithAdmission is scheduleJob plus the trusted passive cost
// admission chosen by HandleInboundMessage. The busy fallback never reserves,
// so it keeps the nil admission.
func (a *App) scheduleJobWithAdmission(dispatcher *dispatch.Dispatcher, deduper *ingest.Deduper, env ingest.Envelope, offline bool, admission *dispatch.Admission) (job func(context.Context), busy func(context.Context)) {
	job = func(ctx context.Context) {
		defer a.recoverAdmitted(env, deduper)
		a.dispatchAdmittedWith(ctx, dispatcher, env, offline, admission)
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

// dispatchAdmittedWith adds the trusted passive admission for this frame. A nil
// admission keeps the normal typed route cost unchanged.
func (a *App) dispatchAdmittedWith(ctx context.Context, dispatcher *dispatch.Dispatcher, env ingest.Envelope, offline bool, admission *dispatch.Admission) dispatch.Result {
	if offline {
		ctx = context.WithValue(ctx, offlineTurnKey{}, true)
	}
	if admission != nil {
		return dispatcher.DispatchAdmittedWith(ctx, env, time.Now(), *admission)
	}
	return dispatcher.DispatchAdmitted(ctx, env, time.Now())
}

type offlineAdmission uint8

const (
	offlineNone offlineAdmission = iota
	offlineAccepted
	offlineCapped
)

// offlineCandidate is the read-only half of the admission check, used before
// auto-AI promotion so v1's offline switch wins over cfg.ai_interactive.private.
func (a *App) offlineCandidate(env ingest.Envelope) bool {
	if env.Command != "" || env.IsGroup || env.IsFromMe || env.SenderJID == "" || a.ConfigMgr == nil {
		return false
	}
	snap := a.ConfigMgr.Snapshot()
	if snap == nil || snap.Cfg.Offline == nil {
		return false
	}
	a.mu.Lock()
	owner := a.ownerCheck
	a.mu.Unlock()
	return owner == nil || !owner(env.SenderJID, env.SenderLID)
}

// admitOfflineDM bumps the per-sender counter once for an admitted, eligible
// DM. A new OfflineCfg snapshot pointer (.offline/.online/config reload) clears
// the table, matching v1's offresponse reset; the table stays bounded.
func (a *App) admitOfflineDM(env ingest.Envelope) offlineAdmission {
	if !a.offlineCandidate(env) {
		return offlineNone
	}
	off := a.ConfigMgr.Snapshot().Cfg.Offline
	key := credits.CanonicalUserJID(env.SenderJID)
	if key == "" {
		return offlineNone
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	wiring := a.pending
	if wiring == nil {
		return offlineNone
	}
	if wiring.offlineCfg != off {
		wiring.offlineCfg = off
		wiring.offlineCounts = make(map[string]int, 8)
		wiring.offlineOrder = nil
	}
	if wiring.offlineCounts == nil {
		wiring.offlineCounts = make(map[string]int, 8)
	}
	for len(wiring.offlineCounts) >= maxOfflineSenders && len(wiring.offlineOrder) > 0 {
		oldest := wiring.offlineOrder[0]
		wiring.offlineOrder = wiring.offlineOrder[1:]
		delete(wiring.offlineCounts, oldest)
	}
	max := off.Max
	if max < 0 {
		max = 0
	}
	if _, seen := wiring.offlineCounts[key]; !seen {
		wiring.offlineOrder = append(wiring.offlineOrder, key)
	}
	n := wiring.offlineCounts[key]
	if n <= max {
		n++
		wiring.offlineCounts[key] = n
	}
	if n > max {
		return offlineCapped
	}
	return offlineAccepted
}

// offlineTurn is the rhin route's offline branch (v1 interactive.js:1205-1311):
// same history, credit lease and accepted-reply accounting, but the offline
// persona with reason/time and no tool/web-search path.
func (a *App) offlineTurn(ctx context.Context, cc *dispatch.CommandContext, deps *commands.Deps) error {
	if deps == nil || deps.AI == nil || deps.DB == nil {
		return &dispatch.UsageError{Message: "fitur AI lagi offline, coba lagi nanti."}
	}
	if cc.Reply == nil {
		return errors.New("offline: reply transport unavailable")
	}
	var off *config.OfflineCfg
	if a.ConfigMgr != nil {
		if snap := a.ConfigMgr.Snapshot(); snap != nil {
			off = snap.Cfg.Offline
		}
	}
	if off == nil {
		return &dispatch.UsageError{Message: "mode offline sudah dimatikan."}
	}
	env := cc.Envelope
	text := strings.TrimSpace(env.RawText)
	hasImage := env.Media.Kind == ingest.MediaImage || (env.Quoted != nil && env.Quoted.Media.Kind == ingest.MediaImage)
	// v1 transcribes the CURRENT voice note before prepareAIInput/AI
	// (interactive.js:1217-1222). Any caption is replaced by the transcript.
	if env.Media.Kind == ingest.MediaAudio || env.Media.Kind == ingest.MediaVoiceNote {
		a.mu.Lock()
		wiring := a.pending
		a.mu.Unlock()
		var transcriber func(context.Context, ingest.Envelope, []byte) (string, error)
		if wiring != nil {
			transcriber = wiring.transcribeAudio
		}
		if transcriber == nil {
			return &dispatch.UsageError{Message: "fitur transkrip audio belum siap."}
		}
		if deps.DownloadMedia == nil {
			return &dispatch.UsageError{Message: "koneksi WhatsApp-nya belum siap nih, coba bentar lagi ya."}
		}
		data, _, err := deps.DownloadMedia(ctx, env)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("offline audio download: %w", err)
		}
		transcript, err := transcriber(ctx, env, data)
		if err != nil {
			var usageErr *dispatch.UsageError
			if errors.As(err, &usageErr) {
				return err
			}
			cc.MarkMediaFailed()
			return fmt.Errorf("offline audio transcribe: %w", err)
		}
		text = strings.TrimSpace(transcript)
	}
	text = ai.SanitizeInputText(ai.SanitizeQuotedText(text), a.Env.AIInputMaxChars)
	images, mediaErr := a.offlineImages(ctx, deps, env, hasImage)
	if mediaErr != nil {
		var usageErr *dispatch.UsageError
		if errors.As(mediaErr, &usageErr) {
			return mediaErr
		}
		cc.MarkMediaFailed()
		return mediaErr
	}
	if text == "" && len(images) == 0 {
		return &dispatch.UsageError{Message: "mau ngobrol apa? kirim pesan atau gambar."}
	}
	since := ""
	if off.Time > 0 {
		since = time.UnixMilli(off.Time).In(composer.JakartaLocation).Format("02/01/2006 15:04:05")
	}
	req := pel.TurnRequest{
		ChatJID:       env.ChatJID,
		SenderJID:     env.SenderJID,
		Text:          text,
		Images:        images,
		Offline:       true,
		OfflineReason: off.Reason,
		OfflineSince:  since,
		ToolContext: ai.ToolContext{
			ChatJID:   env.ChatJID,
			SenderJID: env.SenderJID,
			IsGroup:   env.IsGroup,
			IsOwner:   cc.IsOwner,
			HasMedia:  hasImage,
		},
		Turn: pel.TurnContext{Quoted: a.offlineQuote(ctx, env, deps.BotJID)},
	}
	result, err := deps.AI.RunTurn(ctx, req)
	if err != nil {
		return fmt.Errorf("offline ai: %w", err)
	}
	if strings.TrimSpace(result.Text) == "" {
		return errors.New("offline: empty generated reply")
	}
	if err := cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, result.Text); err != nil {
		return fmt.Errorf("offline reply: %w", err)
	}
	cc.MarkEffect()
	accountCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return deps.DB.RecordAITurn(accountCtx, env.SenderJID, 3)
}

// offlineImages reuses the same vision input contract as the rhin command: a
// quoted image wins, unusable bytes are a full-refund UsageError and a real
// download failure keeps its cause with the media-failure refund ratio.
func (a *App) offlineImages(ctx context.Context, deps *commands.Deps, env ingest.Envelope, hasImage bool) ([]ai.MediaPart, error) {
	if !hasImage {
		return nil, nil
	}
	if deps.DownloadMedia == nil {
		return nil, &dispatch.UsageError{Message: "butuh gambar dari pesan atau reply, tapi koneksi WhatsApp-nya belum siap nih."}
	}
	data, mime, err := deps.DownloadMedia(ctx, env)
	if err != nil {
		return nil, fmt.Errorf("offline media download: %w", err)
	}
	if len(data) == 0 {
		return nil, &dispatch.UsageError{Message: "gambarnya kosong atau ga kebaca, kirim ulang ya."}
	}
	if len(data) > vision.MaxImageBytes {
		return nil, &dispatch.UsageError{Message: media.SizeHint(uint64(len(data)), vision.MaxImageBytes)}
	}
	if mime, err = vision.ValidateImage(data, mime); err != nil {
		return nil, &dispatch.UsageError{Message: "gambarnya ga didukung, pakai JPEG/PNG/WebP ya."}
	}
	return []ai.MediaPart{{MimeType: mime, Data: data}}, nil
}

// offlineQuote carries the current quoted bubble as untrusted context; LIDs
// stay opaque and the phone form is preferred for the visible speaker tag. The
// speaker name is resolved only from the quoted envelope's proven identity.
func (a *App) offlineQuote(ctx context.Context, env ingest.Envelope, botJID string) *pel.QuotedContext {
	q := env.Quoted
	if q == nil {
		return nil
	}
	special := ingest.DescribeQuotedSpecialContent(q.RawQuoted)
	who := q.Participant
	if env.QuotedParticipantAlt != "" {
		who = env.QuotedParticipantAlt
	}
	tag := jidUserPart(who)
	name, _ := a.aiDisplayName(ctx, env, who, nil)
	if name == "" {
		name = tag
	}
	text := q.Text
	if strings.TrimSpace(text) == "" {
		text = special
	}
	return &pel.QuotedContext{
		StanzaID:           q.StanzaID,
		SenderName:         name,
		SenderTag:          tag,
		IsBot:              tag != "" && credits.CanonicalUserJID(who) == credits.CanonicalUserJID(botJID),
		ContentUnavailable: text == "" && q.Media.Kind == ingest.MediaNone,
		Text:               ai.SanitizeQuotedText(text),
		MediaType:          offlineMediaLabel(q.Media.Kind),
	}
}

func offlineMediaLabel(k ingest.MediaKind) string {
	switch k {
	case ingest.MediaImage:
		return "image"
	case ingest.MediaVideo:
		return "video"
	case ingest.MediaGif:
		return "gif"
	case ingest.MediaSticker, ingest.MediaAnimatedSticker:
		return "sticker"
	case ingest.MediaAudio:
		return "audio"
	case ingest.MediaVoiceNote:
		return "voice"
	case ingest.MediaDocument:
		return "document"
	default:
		return "none"
	}
}

// applyCustomAdmitted reuses the per-chat store; mapped commands return to the
// dispatcher with the invoking sender's permissions, never the creator's.
func (a *App) applyCustomAdmitted(ctx context.Context, dispatcher *dispatch.Dispatcher, env ingest.Envelope, alreadyRecorded, fresh bool) (ingest.Envelope, bool, dispatch.Result) {
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.DB == nil {
		return env, false, dispatch.ResultOK
	}
	hit, err := commands.TryCustom(ctx, wiring.cmdDeps.DB, env)
	if err != nil {
		a.Logger.Warn("custom_lookup_failed", "msg_id", env.MessageID, "err", err)
		return env, true, dispatch.ResultFailed
	}
	switch hit.Kind {
	case commands.CustomMediaCommand:
		// A custom trigger resolved to a command: record the interaction once
		// (unless the frame was already captured at dedupe) before it returns to
		// the common dispatch, which never records inbound again.
		a.recordResolved(ctx, env, hit.Command, map[string]string{"custom": "media"}, alreadyRecorded, fresh)
		env.Command, env.RawArgs = hit.Command, hit.Args
		env.Args = strings.Fields(hit.Args)
		return env, false, dispatch.ResultOK
	case commands.CustomResponse:
		// Record BEFORE any gate or send so a failure (missing reply surface or a
		// failed send) still leaves a matching inbound record.
		a.recordResolved(ctx, env, "custom", map[string]string{"custom": "response"}, alreadyRecorded, fresh)
		if hit.Reply == nil || dispatcher.Reply == nil {
			return env, true, dispatch.ResultFailed
		}
		sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := dispatcher.Reply.Send(sendCtx, env.ChatJID, hit.Reply); err != nil {
			a.Logger.Warn("custom_response_send_failed", "msg_id", env.MessageID, "err", err)
			return env, true, dispatch.ResultFailed
		}
		return env, true, dispatch.ResultOK
	default:
		return env, false, dispatch.ResultOK
	}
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
		"lagi ramai, coba lagi sebentar."); err != nil {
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
	// `broadcast` (`bc`) is registered in the owner category for its menu, but
	// its handler runs a long INLINE batch over every group; on control it would
	// block menu/status/owner traffic for the whole batch. Pin it ordinary.
	if route.Spec.Name == "broadcast" {
		return laneOrdinary
	}
	// ai_confirm must NOT share the target chat's AI lane: its bulk reset
	// barrier waits for that lane's FIFO, and waiting on itself would deadlock.
	if route.Spec.Name == "ai_confirm" {
		return laneOrdinary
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

// groupIngress applies the sender-level gates BEFORE any group effect
// (moderation, AFK counting, antidelete capture, auto-content routing): the
// owner exemption, private mode (v1 client.js:231) and an active user ban
// (v1 client.js:182). A blocked sender must never delete/kick, bump an AFK
// counter, retain a leaf or reach provider work.
//
// effects=false means "blocked command frame": the frame still goes to the
// dispatcher, which re-checks these gates and owns the rejection reply/journal.
// handled=true means the frame ends here — an ambient frame from a blocked
// sender is a journaled policy drop, and a guard READ error fails CLOSED as
// ResultFailed instead of silently passing the frame through.
func (a *App) groupIngress(ctx context.Context, dispatcher *dispatch.Dispatcher, env ingest.Envelope) (effects bool, result dispatch.Result, handled bool) {
	if env.IsFromMe {
		return true, dispatch.ResultOK, false
	}
	a.mu.Lock()
	owner := a.ownerCheck
	a.mu.Unlock()
	if owner != nil && owner(env.SenderJID, env.SenderLID) {
		return true, dispatch.ResultOK, false
	}
	if dispatcher.Config != nil && !dispatcher.Config() {
		return a.blockGroupIngress(env, "private_mode")
	}
	if dispatcher.DB != nil {
		banned, err := dispatcher.DB.UserBanned(ctx, credits.CanonicalUserJID(env.SenderJID), time.Now().UnixMilli())
		if err != nil {
			a.Logger.Warn("ingress_ban_check_failed", "err", err)
			return false, dispatch.ResultFailed, true
		}
		if banned {
			return a.blockGroupIngress(env, "user_banned")
		}
	}
	// Per-group command ban (v1 admin-blocked command): a banned COMMAND frame
	// must not run moderation/AFK either. The dispatcher re-checks and owns the
	// rejection reply; a blocked read still lets it decide.
	if dispatcher.Groups != nil && env.Command != "" && dispatcher.Router != nil {
		if route, ok := dispatcher.Router.Lookup(env.Command); ok {
			if banned, err := dispatcher.Groups.IsCommandBanned(ctx, env.ChatJID, route.Spec.Name); err != nil {
				a.Logger.Warn("ingress_group_ban_check_failed", "err", err)
			} else if banned {
				return false, dispatch.ResultOK, false
			}
		}
	}
	return true, dispatch.ResultOK, false
}

// blockGroupIngress settles a gate rejection: a command frame proceeds to the
// dispatcher (it rejects + replies), an ambient frame is dropped here.
func (a *App) blockGroupIngress(env ingest.Envelope, reason string) (effects bool, result dispatch.Result, handled bool) {
	if env.Command != "" {
		return false, dispatch.ResultOK, false
	}
	a.Logger.Info("group_ingress_drop",
		"reason", reason, "chat", env.ChatJID, "msg_id", env.MessageID)
	return false, dispatch.ResultOK, true
}

// enforceBlacklist deletes a blacklisted member's group frame and reports
// handled=true so NOTHING else runs (no command, no feature). It runs before the
// group-ingress gates (user ban, command ban) so they cannot skip it, but AFTER
// the global public-mode gate (v1 client.js:219-230: public before interactive),
// which retains precedence. Deletion needs the bot to hold admin; a missing
// inspector, a metadata error, or a failed delete is an honest FAILED
// (retry-once), never a fake success.
func (a *App) enforceBlacklist(ctx context.Context, env ingest.Envelope) (dispatch.Result, bool) {
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.DB == nil || env.IsFromMe || !env.IsGroup {
		return dispatch.ResultOK, false
	}
	features, err := wiring.cmdDeps.DB.GetGroupFeatures(ctx, env.ChatJID)
	if err != nil {
		a.Logger.Warn("moderation_features_load_failed", "err", err)
		return dispatch.ResultFailed, true
	}
	if !blacklistContains(features.Blacklist, env.SenderJID) {
		return dispatch.ResultOK, false
	}
	a.Logger.Warn("moderation_hit",
		"chat", env.ChatJID, "action", "delete", "reason", "blacklist", "msg_id", env.MessageID)
	insp := wiring.dispatcher.Groups
	if insp == nil {
		a.Logger.Warn("moderation_missing_adapter")
		return dispatch.ResultFailed, true
	}
	_, botAdmin, err := insp.IsGroupAdmin(ctx, env.ChatJID, env.SenderJID)
	if err != nil {
		a.Logger.Warn("moderation_admin_check_failed", "err", err)
		return dispatch.ResultFailed, true
	}
	if !botAdmin {
		a.Logger.Warn("moderation_blacklist_bot_not_admin", "chat", env.ChatJID, "msg_id", env.MessageID)
		return dispatch.ResultFailed, true
	}
	runner, ok := wiring.cmdDeps.Media.(dispatch.ReplyMessenger)
	if !ok {
		a.Logger.Warn("moderation_missing_adapter")
		return dispatch.ResultFailed, true
	}
	if err := runner.RevokeMessage(ctx, env.ChatJID, env.SenderJID, env.MessageID); err != nil {
		a.Logger.Warn("moderation_delete_failed", "err", err.Error())
		return dispatch.ResultFailed, true
	}
	return dispatch.ResultOK, true
}

// moderateGroup runs the group feature-moderation checks for an admitted group
// frame, using the PERSISTED GroupFeatures document (not just the legacy
// scalars). handled=true means moderation already decided the outcome.
//
// Permission facts come from real state: the sender's admin status and the
// bot's admin status from the live GroupInspector (metadata round-trip only
// when a feature is armed), the owner flag from the shared owner matcher, and
// the antilink mode from the legacy scalar. Enforcement mirrors v1
// interactive.js: delete the offending message; kick removes the sender.
//
// Any error loading metadata fails CLOSED and HANDLED (ResultFailed, true): the
// frame is not dispatched as if moderation had passed, and the honest failure is
// journaled as retry-once rather than fabricated into a success.
func (a *App) moderateGroup(ctx context.Context, env ingest.Envelope, evt *events.Message) (dispatch.Result, bool) {
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.DB == nil {
		return dispatch.ResultOK, false
	}
	features, err := wiring.cmdDeps.DB.GetGroupFeatures(ctx, env.ChatJID)
	if err != nil {
		// Fail CLOSED and HANDLED: a feature state we cannot read must not fall
		// through to dispatch (that would run the frame as if moderation passed).
		a.Logger.Warn("moderation_features_load_failed", "err", err)
		return dispatch.ResultFailed, true
	}
	// antidelete capture rides this one features read (v1 utils.js:610-616):
	// a leaf is retained only while the toggle is ON and moderation did not
	// delete/kick the frame. Folding it here reuses the admin facts, so a group
	// does not pay a second features read + metadata round-trip per message.
	g, err := groups.Settings(ctx, wiring.cmdDeps.DB, env.ChatJID)
	if err != nil {
		a.Logger.Warn("moderation_settings_load_failed", "err", err)
		return dispatch.ResultFailed, true // fail closed + handled
	}
	gate := groupGate{AntilinkMode: g.AntilinkMode}
	a.mu.Lock()
	owner := a.ownerCheck
	a.mu.Unlock()
	if owner != nil {
		gate.SenderIsOwner = owner(env.SenderJID, env.SenderLID)
	}
	if env.IsFromMe {
		gate.SenderIsOwner = true // v1 is.owner includes is.me
	}
	// Metadata round-trip ONLY when this frame could actually change the
	// outcome: the delete/kick family with an optimistically admin bot, or the
	// antidelete retention whose owner/admin exclusion needs the sender's flag.
	// A plain text frame in a group that only armed antiimg pays no round-trip.
	if needsLiveGroupAdmin(features, env, gate) && !gate.SenderIsOwner {
		if insp := wiring.dispatcher.Groups; insp != nil {
			// The pump is serial: bound the metadata IQ so one stalled group
			// cannot block every other chat (whatsmeow's own request timeout is
			// 75s). A timeout fails closed below like any other probe error.
			actx, cancel := context.WithTimeout(ctx, groupAdminProbeTimeout)
			ua, ba, err := insp.IsGroupAdmin(actx, env.ChatJID, env.SenderJID)
			cancel()
			if err != nil {
				a.Logger.Warn("moderation_admin_check_failed", "err", err)
				return dispatch.ResultFailed, true // fail closed + handled
			}
			gate.SenderIsAdmin, gate.BotIsAdmin = ua, ba
		}
	}

	verdict := EvaluateGroupFeatures(features, env, gate)
	// v1 switch order (interactive.js:944+): the mute/onlyadmin drop wins, then
	// the AFK cases, then the delete/kick family. AFK is independent of the
	// feature toggles, so it is evaluated even when no feature is armed — but
	// ONLY when moderation itself takes no action. An armed delete/kick frame
	// must not also AFK-count or ban the sender.
	if verdict.Action == groups.ActionIgnore {
		a.Logger.Warn("moderation_mute",
			"chat", env.ChatJID, "reason", verdict.Reason, "msg_id", env.MessageID)
		return dispatch.ResultOK, true
	}
	if verdict.Action == groups.ActionNone {
		a.captureAntidelete(wiring, features, gate, env, evt)
		if result, handled := a.handleAFK(ctx, env); handled {
			return result, true
		}
		return dispatch.ResultOK, false
	}
	a.Logger.Warn("moderation_hit",
		"chat", env.ChatJID, "action", string(verdict.Action),
		"reason", verdict.Reason,
		"msg_id", env.MessageID)
	// Enforcement needs the live adapter (wired with WhatsApp). A REAL failure
	// here is an honest failed outcome (retry-once), never a fake success: a
	// switch arm that missed is logged, and the frame is not journaled as served.
	switch verdict.Action {
	case groups.ActionIgnore:
		// Already handled above; unreachable but kept exhaustive.
	case groups.ActionDelete:
		runner, ok := wiring.cmdDeps.Media.(dispatch.ReplyMessenger)
		if !ok {
			a.Logger.Warn("moderation_missing_adapter")
			return dispatch.ResultFailed, true
		}
		if err := runner.RevokeMessage(ctx, env.ChatJID, env.SenderJID, env.MessageID); err != nil {
			a.Logger.Warn("moderation_delete_failed", "err", err.Error())
			return dispatch.ResultFailed, true
		}
		// The warning ladder (v1 utils.js warnGc) runs only AFTER the delete
		// succeeded: each DELETE-family hit bumps a 24h (group,sender,type)
		// counter and escalates to a kick past the ceiling. A ladder/kick miss is
		// reported honestly (never a fake kick line).
		if !a.applyWarnLadder(ctx, env, verdict, wiring) {
			return dispatch.ResultFailed, true
		}
	case groups.ActionKick:
		transport := wiring.cmdDeps.GroupsTransport
		if transport == nil {
			a.Logger.Warn("moderation_missing_adapter")
			return dispatch.ResultFailed, true
		}
		if err := transport.GroupKick(ctx, env.ChatJID, env.SenderJID); err != nil {
			a.Logger.Warn("moderation_kick_failed", "err", err.Error())
			return dispatch.ResultFailed, true
		}
	}
	return dispatch.ResultOK, true
}

// captureAntidelete retains one allowed group leaf in RAM while the toggle is
// ON. It is the antidelete half of v1's is.antidelete (utils.js:610-616): owner,
// group-admins, the bot itself and the bot's own frame are excluded, and the
// privacy gate (view-once ANY wrapper incl. a quote, ephemeral/disappearing,
// unsupported/protocol leaves) refuses the rest. Nothing is ever persisted.
func (a *App) captureAntidelete(wiring *pendingWiring, features store.GroupFeatures, gate groupGate, env ingest.Envelope, evt *events.Message) {
	if wiring == nil || wiring.antidelete == nil || evt == nil || evt.Message == nil {
		return
	}
	if !features.Antidelete {
		// Toggle OFF: drop this chat's retained history (cache only while ON,
		// never an always-on group archive).
		wiring.antidelete.purgeChat(env.ChatJID)
		return
	}
	if env.IsFromMe || evt.IsViewOnce || evt.IsEphemeral {
		return
	}
	if gate.SenderIsOwner || gate.SenderIsAdmin || sameJID(env.SenderJID, wiring.cmdDeps.BotJID) {
		return
	}
	leaf := prepareAntidelete(evt.Message)
	if leaf == nil {
		return
	}
	size := proto.Size(leaf)
	if !antideleteCapture(features, env.IsGroup, leaf, size) {
		return
	}
	wiring.antidelete.capture(env.ChatJID, env.MessageID, env.SenderJID, env.SenderLID, env.PushName, leaf, size, time.Now())
}

// handleAntiDeleteRevoke answers a protocol REVOKE: v1 (interactive.js:1004-1052)
// re-sends the deleted message with an "*anti delete*" header. It is OPT-IN
// (the toggle must be ON), group-only, and fails closed on unknown provenance.
// Owner/admin/bot/from-me revokes and unknown-originals are ignored. The retained
// leaf was cloned at capture time, so nothing from the live frame is echoed.
func (a *App) handleAntiDeleteRevoke(ctx context.Context, env ingest.Envelope) dispatch.Result {
	a.mu.Lock()
	wiring := a.pending
	owner := a.ownerCheck
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.DB == nil || wiring.antidelete == nil || env.RevokeTargetID == "" {
		return dispatch.ResultOK
	}
	features, err := wiring.cmdDeps.DB.GetGroupFeatures(ctx, env.ChatJID)
	if err != nil {
		a.Logger.Warn("antidelete_features_load_failed", "err", err)
		return dispatch.ResultFailed // fail closed: unknown toggle state
	}
	if !features.Antidelete || env.IsFromMe {
		return dispatch.ResultOK
	}
	if owner != nil && owner(env.SenderJID, env.SenderLID) {
		return dispatch.ResultOK
	}
	if sameJID(env.SenderJID, wiring.cmdDeps.BotJID) {
		return dispatch.ResultOK
	}
	// The revoker's admin status is live metadata; an error fails closed.
	if insp := wiring.dispatcher.Groups; insp != nil {
		ua, _, err := insp.IsGroupAdmin(ctx, env.ChatJID, env.SenderJID)
		if err != nil {
			a.Logger.Warn("antidelete_admin_check_failed", "err", err)
			return dispatch.ResultFailed
		}
		if ua {
			return dispatch.ResultOK
		}
	} else {
		return dispatch.ResultOK // cannot prove non-admin => fail closed
	}
	entry := wiring.antidelete.take(env.ChatJID, env.RevokeTargetID, time.Now())
	if entry == nil {
		return dispatch.ResultOK // unknown or expired original: never fabricate one
	}
	if !a.sendAntiDelete(ctx, wiring, env, entry) {
		return dispatch.ResultFailed // honest: the resurrection did not reach the chat
	}
	return dispatch.ResultOK
}

// resolveDisplayPrefix resolves the live command prefix for hints rendered
// outside a command handler. A nil prefix list keeps ingest's "." default; an
// explicit empty list is no-prefix mode.
func resolveDisplayPrefix(mgr *config.Manager, envPrefix string) string {
	if p := strings.TrimSpace(envPrefix); p != "" {
		return p
	}
	if mgr != nil {
		if snap := mgr.Snapshot(); snap != nil {
			if snap.Cfg.Prefixes == nil {
				return "."
			}
			if len(snap.Cfg.Prefixes) == 0 {
				return ""
			}
			return strings.TrimSpace(snap.Cfg.Prefixes[0])
		}
	}
	return "."
}

// sendAntiDelete mirrors v1's intent (interactive.js:1016-1051): a short notice,
// then the resurrected leaf as a forward. It returns false when a send failed so
// the caller journals an honest failed outcome instead of a fake success.
func (a *App) sendAntiDelete(ctx context.Context, wiring *pendingWiring, env ingest.Envelope, entry *antideleteEntry) bool {
	reply := wiring.dispatcher.Reply
	if reply == nil {
		if m, ok := wiring.cmdDeps.Media.(dispatch.ReplyMessenger); ok {
			reply = m
		}
	}
	if reply == nil {
		a.Logger.Warn("antidelete_missing_adapter")
		return false
	}
	notice := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(antideleteBody(entry.sender, entry.push, entry.leaf) + "\n\n" + antideleteNoteText(resolveDisplayPrefix(a.ConfigMgr, env.Prefix))),
	}}
	if err := reply.Send(ctx, env.ChatJID, notice); err != nil {
		a.Logger.Warn("antidelete_notice_failed", "err", err)
		return false
	}
	resurrected := proto.Clone(entry.leaf).(*waE2E.Message)
	markForwarded(resurrected)
	if err := reply.Send(ctx, env.ChatJID, resurrected); err != nil {
		a.Logger.Warn("antidelete_resend_failed", "err", err)
		return false
	}
	return true
}

// sameJID compares two JIDs by their non-AD, namespace-preserving form. A
// malformed input FAILS CLOSED (false) rather than comparing a discarded-error
// partial parse, and the Server (namespace) is part of the key, so the same
// digits under @s.whatsapp.net (PN) and @lid (LID) are never the same identity
// (opaque LID; never derive identity from matching digits). ToNonAD strips only
// the agent/device suffix.
func sameJID(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ja, err := types.ParseJID(a)
	if err != nil {
		return false
	}
	jb, err := types.ParseJID(b)
	if err != nil {
		return false
	}
	return ja.ToNonAD() == jb.ToNonAD()
}

// applyWarnLadder implements v1's warnGc (utils.js:797-819; interactive.js warn
// call sites): bump the (group,sender,type) counter capped at WarnCeiling; when
// it is exceeded, send the kick line and remove the member, otherwise send the
// warn bubble. The counter lives in the store so a restart never loses it.
//
// It returns false when a required step failed (counter write, or the kick at
// the ceiling): the caller then reports an honest failed outcome instead of a
// fake success. A missing transport also fails: no fake kick line is sent.
func (a *App) applyWarnLadder(ctx context.Context, env ingest.Envelope, verdict groups.ModerationVerdict, wiring *pendingWiring) bool {
	warnType := verdict.Reason
	if warnType == "" {
		return true
	}
	reply, _ := wiring.cmdDeps.Media.(dispatch.ReplyMessenger)
	max := groups.WarnCeiling(warnType)
	v, err := wiring.cmdDeps.DB.WarnUpsert(ctx, env.ChatJID, env.SenderJID, warnType, max, time.Now().UnixMilli())
	if err != nil {
		a.Logger.Warn("warn_ladder_failed", "err", err)
		return false
	}
	if v.Kick {
		transport := wiring.cmdDeps.GroupsTransport
		if transport == nil {
			a.Logger.Warn("moderation_missing_adapter")
			return false
		}
		if err := transport.GroupKick(ctx, env.ChatJID, env.SenderJID); err != nil {
			a.Logger.Warn("warn_kick_failed", "err", err.Error())
			return false
		}
		// Only claim the kick after it actually happened.
		if reply != nil {
			_ = reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, groups.WarnKickText(warnType))
		}
		return true
	}
	if reply != nil {
		_ = reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			groups.WarnNoticeText(warnType, v.Count))
	}
	return true
}

// routeAutoFeature turns an ambient group frame into the command v1's
// autosticker/autodownload would emit (interactive.js:2684-2718). ok=false means
// nothing to route. It only ever rewrites to a command this build registers, so
// it can never promise a resolver it does not have.
//
//   - autosticker (utils.js:617-618): an image/video frame becomes `.s`.
//   - autodownload (utils.js:634-635): a frame whose first URL maps to a
//     SUPPORTED platform becomes that platform's download command
//     (downloadFlow.js:48-87); custom-only/unsupported platforms are skipped.
func (a *App) routeAutoFeature(ctx context.Context, env ingest.Envelope) (ingest.Envelope, bool) {
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.DB == nil {
		return env, false
	}
	if env.IsFromMe {
		return env, false
	}
	features, err := wiring.cmdDeps.DB.GetGroupFeatures(ctx, env.ChatJID)
	if err != nil {
		a.Logger.Warn("auto_feature_features_load_failed", "err", err)
		return env, false
	}
	if features.AutoDownload {
		for _, u := range env.URLs {
			if cmd := groups.AutoDownloadCommand(u); cmd != "" {
				env.Command = cmd
				env.RawArgs = u
				env.Args = []string{u}
				return env, true
			}
		}
	}
	if features.AutoSticker && groups.AutoStickerEligible(mediaClassOf(env.Media.Kind)) {
		env.Command = "s"
		env.RawArgs = ""
		env.Args = nil
		return env, true
	}
	return env, false
}

// needsLiveGroupAdmin reports whether this frame's live admin flags could
// change the moderation outcome, so a frame no armed feature can act on pays no
// group-metadata round-trip:
//
//   - antidelete retention excludes group admins, so it always needs the
//     sender's live flag;
//   - otherwise the verdict is probed optimistically (sender not admin, bot
//     admin). Sender-admin only widens the bypass and bot-admin only disables
//     the delete/kick family, so an optimistic ActionNone stays None for every
//     real combination; anything else must fetch the real facts.
func needsLiveGroupAdmin(features store.GroupFeatures, env ingest.Envelope, gate groupGate) bool {
	if features.Antidelete {
		return true
	}
	probe := gate
	probe.SenderIsAdmin = false
	probe.BotIsAdmin = true
	return EvaluateGroupFeatures(features, env, probe).Action != groups.ActionNone
}

// blacklistContains reports whether sender matches any stored blacklist entry.
// Identity uses the app's namespace-preserving comparison (sameJID): the device
// suffix is stripped and the server is part of the key, so a LID never matches
// a phone JID by shared digits. A migrated v1 entry that is a phone JID while
// the group is LID-addressed therefore does not match — a known limit.
func blacklistContains(list []string, sender string) bool {
	if sender == "" {
		return false
	}
	for _, e := range list {
		if sameJID(e, sender) {
			return true
		}
	}
	return false
}

// handleAFK ports v1's AFK cases (interactive.js:945-991) for one group frame:
//
//   - the sender returning from AFK (isAfkBack) gets a notice and their AFK
//     state is cleared;
//   - tagging an AFK member bumps a bounded (target,tagger) counter; at the
//     v1 ceiling (10) the tagger is banned 1 day and notified in DM.
//
// handled=true means the frame was consumed. All identities are opaque: the
// AFK target and tagger are canonical JIDs from the envelope/store, never
// derived from LID digits. Missing metadata fails closed (no counter, no ban).
func (a *App) handleAFK(ctx context.Context, env ingest.Envelope) (dispatch.Result, bool) {
	a.mu.Lock()
	wiring := a.pending
	owner := a.ownerCheck
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.DB == nil {
		return dispatch.ResultOK, false
	}
	if env.IsFromMe || env.SenderJID == "" {
		return dispatch.ResultOK, false
	}
	// The bot's owner/coowner never trips the AFK rules (v1 !is.owner &&
	// !is.coowner, interactive.js:915-916). is.me is already excluded above.
	if owner != nil && owner(env.SenderJID, env.SenderLID) {
		return dispatch.ResultOK, false
	}
	db := wiring.cmdDeps.DB

	// isTagAfk (v1:911-917): mention of an AFK member other than the sender,
	// with the message carrying "@" (or a quote).
	target, ok := a.afkTagTarget(ctx, db, wiring.cmdDeps.GroupLister, env)
	if ok {
		return a.handleAFKTag(ctx, db, env, target)
	}

	// isAfkBack (v1:930, 983-991): the sender was away and speaks again. A
	// cheap read first so an ordinary group message never opens a write
	// transaction just to discover it is not AFK.
	if _, away, err := db.GetAFK(ctx, env.SenderJID); err != nil {
		a.Logger.Warn("afk_get_failed", "err", err)
		return dispatch.ResultOK, false
	} else if !away {
		return dispatch.ResultOK, false
	}
	elapsed, was, err := db.ClearAFK(ctx, env.SenderJID, time.Now().UnixMilli())
	if err != nil {
		a.Logger.Warn("afk_clear_failed", "err", err)
		return dispatch.ResultOK, false
	}
	if was {
		a.sendAFKBack(ctx, wiring, env, elapsed)
		return dispatch.ResultOK, true
	}
	return dispatch.ResultOK, false
}

// afkTagTarget returns the store key of the first candidate who is currently
// AFK and is not the sender (v1 interactive.js:913). Candidates are the frame's
// explicit mentions plus the quoted participant's own provenance when the
// stanza carries it (Participant + paired alt), never the unrelated original
// sender and never a digit-derived JID. Each candidate keeps its PN/LID
// namespace with any device suffix stripped.
//
// A direct GetAFK hit is authoritative. On a miss, ONE bounded roster read (the
// same chat, verified PN/LID pairs only) may resolve the other form of the same
// participant — the AFK state may have been saved under the paired form. No
// roster means exact matches only (fail closed); the roster call uses the
// caller's context and never runs for an ordinary message without a candidate.
func (a *App) afkTagTarget(ctx context.Context, db *store.DB, lister commands.GroupLister, env ingest.Envelope) (string, bool) {
	if !strings.Contains(env.RawText, "@") && env.Quoted == nil {
		return "", false
	}
	candidates := afkTargetCandidates(env)
	if len(candidates) == 0 {
		return "", false
	}
	self := afkSelfKeys(env)
	var roster []commands.GroupMemberName
	rosterLoaded := false
	for _, key := range candidates {
		if _, isSelf := self[key]; isSelf {
			continue // the sender's own PN/LID is never a tag target
		}
		away, err := afkAway(ctx, db, key)
		if err != nil {
			a.Logger.Warn("afk_get_failed", "err", err)
			return "", false
		}
		if away {
			return key, true
		}
		// Direct miss: try the participant's verified other form once.
		if !rosterLoaded {
			rosterLoaded = true
			roster = afkRoster(ctx, lister, env.ChatJID)
		}
		pair, ok := afkRosterPair(roster, key)
		if !ok {
			continue
		}
		if _, isSelf := self[pair]; isSelf {
			continue
		}
		away, err = afkAway(ctx, db, pair)
		if err != nil {
			a.Logger.Warn("afk_get_failed", "err", err)
			return "", false
		}
		if away {
			return pair, true
		}
	}
	return "", false
}

// afkTargetCandidates normalizes the frame's real target provenance to
// canonical personal JIDs: mentions first, then the quoted participant and its
// stanza-paired alternate. Group/newsletter/unknown servers are dropped, and
// the result is deduped by canonical key.
func afkTargetCandidates(env ingest.Envelope) []string {
	raw := make([]string, 0, len(env.MentionedJIDs)+2)
	raw = append(raw, env.MentionedJIDs...)
	if env.Quoted != nil {
		raw = append(raw, env.Quoted.Participant, env.QuotedParticipantAlt)
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, r := range raw {
		key, ok := personalJIDKey(r)
		if !ok {
			continue // opaqueness: only 1:1 identities can hold AFK state
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	return out
}

// afkSelfKeys is the sender's own identity in every namespace the frame proves:
// canonical PN, LID and original wire address. A candidate matching any of
// them is self tagging, never an AFK target.
func afkSelfKeys(env ingest.Envelope) map[string]struct{} {
	out := make(map[string]struct{}, 3)
	for _, raw := range []string{env.SenderJID, env.SenderLID, env.SenderAddress} {
		if key, ok := personalJIDKey(raw); ok {
			out[key] = struct{}{}
		}
	}
	return out
}

// afkAway reads one canonical store key.
func afkAway(ctx context.Context, db *store.DB, key string) (bool, error) {
	_, away, err := db.GetAFK(ctx, key)
	return away, err
}

// afkRoster returns one bounded roster read for this chat when the lister
// exposes verified PN/LID pairs. An unavailable roster is nil (exact matches
// only), never an inferred mapping.
func afkRoster(ctx context.Context, lister commands.GroupLister, chat string) []commands.GroupMemberName {
	if lister == nil {
		return nil
	}
	dir, ok := lister.(commands.GroupMemberDirectory)
	if !ok {
		return nil
	}
	roster, err := dir.GroupMemberNames(ctx, chat)
	if err != nil {
		return nil
	}
	return roster
}

// afkRosterPair returns the participant's other verified form when key matches
// the primary or AltJID of one roster entry. Same-namespace or digit-only
// coincidences never produce a pair.
func afkRosterPair(roster []commands.GroupMemberName, key string) (string, bool) {
	for _, m := range roster {
		primary, okP := personalJIDKey(m.JID)
		alt, okA := personalJIDKey(m.AltJID)
		if okP && primary == key && okA && alt != key {
			return alt, true
		}
		if okA && alt == key && okP && primary != key {
			return primary, true
		}
	}
	return "", false
}

// handleAFKTag applies v1's tag-AFK rule for one frame whose target is away
// (interactive.js:945-982).
func (a *App) handleAFKTag(ctx context.Context, db *store.DB, env ingest.Envelope, target string) (dispatch.Result, bool) {
	entry, away, err := db.GetAFK(ctx, target)
	if err != nil || !away {
		return dispatch.ResultOK, false // fail closed: no counter without AFK state
	}
	nowMS := time.Now().UnixMilli()
	count, err := db.IncrementAFKTag(ctx, target, env.SenderJID, nowMS)
	if err != nil {
		a.Logger.Warn("afk_tag_increment_failed", "err", err)
		return dispatch.ResultOK, false
	}
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	reply, _ := wiring.cmdDeps.Media.(dispatch.ReplyMessenger)

	if count >= groups.AFKTagLimit {
		// v1: ban the tagger 1 day. The ban MUST land first: only then clear the
		// counter and claim it in-group/DM. A failed ban is an honest failure
		// (retry-once), never a fake "kena ban" line.
		if _, err := db.ExtendBan(ctx, env.SenderJID, 24*time.Hour, nowMS); err != nil {
			a.Logger.Warn("afk_tag_ban_failed", "err", err)
			return dispatch.ResultFailed, true
		}
		_ = db.ClearAFKTag(ctx, target, env.SenderJID)
		if reply != nil {
			_ = reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				groups.AFKBanText(groups.AFKTagLimit))
		}
		if reply != nil {
			_ = reply.ReplyText(ctx, env.SenderJID, "", env.SenderJID,
				groups.AFKBanPMText("1 Hari", groups.AFKTagLimit))
		}
		return dispatch.ResultOK, true
	}
	if reply != nil {
		_ = reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			groups.AFKTaggedText(entry.Reason, groups.FormatJakartaTime(entry.SinceAt), count, groups.AFKTagLimit))
	}
	return dispatch.ResultOK, true
}

// jidUserPart returns the user portion of a JID for display only (v1
// sender.split("@")[0]); it is never used to derive identity.
func jidUserPart(jid string) string {
	if i := strings.IndexByte(jid, '@'); i >= 0 {
		return jid[:i]
	}
	return jid
}

// ResolveAutoAI reports whether a prefix-less message should run the AI chat.
//
// Private (v1 cfg.cfg.ai_interactive.private + privateAutoAiGuard: OTP/code and
// machine-generated traffic skip the lane; owners bypass the guard).
//
// Group (v1 client.js:195 + interactive.js:762-789): the global group flag or an
// explicit per-group `.on ai_interactive` arms the lane, but ONLY a real trigger
// routes the frame — the bot's nickname as a prefix, a bot mention, or a reply
// to the bot. An untriggered group frame is NOT a ghost AI turn; it falls
// through to moderation/AFK instead.
func (a *App) ResolveAutoAI(ctx context.Context, env ingest.Envelope) bool {
	if env.Command != "" {
		return false
	}
	if a.ConfigMgr == nil {
		return false
	}
	cfg := a.ConfigMgr.Snapshot()
	a.mu.Lock()
	owner := a.ownerCheck
	a.mu.Unlock()
	isOwner := owner != nil && owner(env.SenderJID, env.SenderLID)

	if env.IsGroup {
		return a.resolveGroupAutoAI(ctx, env, cfg, isOwner)
	}
	// A validated PN sender may carry an explicit `.on/.off ai` override in
	// their own profile; unset inherits the configured default. A LID-only
	// frame has no trusted PN key, so it inherits too. A corrupt/unreadable
	// profile fails closed instead of guessing.
	enabled := cfg.Cfg.AIInteractive.Private
	if key, ok := credits.PhoneUserJID(env.SenderJID); ok && a.Store != nil {
		v, set, err := a.Store.GetAIInteractiveOverride(ctx, key)
		if err != nil {
			return false
		}
		if set {
			enabled = v
		}
	}
	if !enabled {
		return false
	}
	// Owners bypass the OTP/machine guard: an owner's plain DM always reaches
	// the AI.
	if isOwner {
		return true
	}
	return a.autoAIGuardReason(env.RawText) == ""
}

// resolveGroupAutoAI implements the group branch of ResolveAutoAI with the real
// per-group toggle and trigger (see ResolveAutoAI). Never leaks private fields:
// it only reads the public nickname and the frame's own mention/quote.
func (a *App) resolveGroupAutoAI(ctx context.Context, env ingest.Envelope, snap *config.FileConfig, isOwner bool) bool {
	features, err := a.Store.GetGroupFeatures(ctx, env.ChatJID)
	if err != nil {
		// Corrupt/unreadable state: fail closed, never a ghost AI turn.
		a.Logger.Warn("group_features_load_failed", "err", err)
		return false
	}
	if !features.AIInteractiveEnabled(snap.Cfg.AIInteractive.Group) {
		return false
	}
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	botJID := ""
	botLID := ""
	if wiring != nil {
		if wiring.cmdDeps != nil {
			botJID = wiring.cmdDeps.BotJID
		}
		botLID = wiring.botLID
	}
	// Same nickname fallback the runtime used to build the engine identity
	// (wireRuntime: an empty configured nickname defaults to "rhin").
	nickname := snap.BotNickname
	if nickname == "" {
		nickname = "rhin"
	}
	if !groupAITriggered(env, nickname, botJID, botLID) {
		return false
	}
	// Same OTP/machine guard as private; owners bypass it.
	if isOwner {
		return true
	}
	return a.autoAIGuardReason(env.RawText) == ""
}

// groupAITriggered reports v1's real group trigger: a nickname prefix, a bot
// mention, or a reply to the bot's own message (interactive.js:768-779). The
// bot may be addressed by PN or by LID depending on the group; both are tried,
// namespace-preserving.
func groupAITriggered(env ingest.Envelope, nickname, botJID, botLID string) bool {
	nick := strings.ToLower(strings.TrimSpace(nickname))
	if nick != "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(env.RawText)), nick) {
		return true
	}
	if mentionsBot(env, botJID, botLID) {
		return true
	}
	if env.Quoted != nil && env.Quoted.Participant != "" {
		key, ok := personalJIDKey(env.Quoted.Participant)
		if !ok {
			return false
		}
		for _, id := range []string{botJID, botLID} {
			if bot, ok2 := personalJIDKey(id); ok2 && key == bot {
				return true
			}
		}
	}
	return false
}
