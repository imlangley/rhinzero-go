// Package pel runs the Plan-Evidence Loop (v1 services/ai/webTools.js +
// pelEvidence.js + pelRecovery.js), owns turn persistence/accounting, and
// contains leaked tool-call syntax before the final reply reaches the caller.
package pel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/compaction"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// ErrEmptyCompletion marks a provider completion that carries no answer. The
// turn is not persisted or accounted; callers must surface it to the user.
var ErrEmptyCompletion = errors.New("pel: empty completion")

// Engine runs direct replies or bounded PEL tool rounds.
type Engine struct {
	Provider ai.Provider
	Tools    *tools.Catalog
	DB       *store.DB
	Config   config.Env
	// ConfigMgr, when set, supplies the live operator names (bot full name /
	// nickname / owner name) on every turn, so a `.set`/reload takes effect on
	// the next turn without a restart (v1 promptBuilder.js:353-355 reads the
	// config per turn). Nil keeps the Prompt fields as captured at wiring.
	ConfigMgr *config.Manager
	Prompt    composer.ComposeInput
	Now       func() time.Time
	Logger    *slog.Logger // numeric turn usage only; never prompt/history/identity
	// Context resolves trusted per-chat runtime metadata; it never executes model actions.
	Context func(context.Context, TurnRequest) (TurnContext, error)

	// compactionCooldown prevents repeated summarizer calls for one chat within
	// ten minutes. It is bounded, in-process only, and has no timer/goroutine;
	// the mutex covers shared engines. SQL rows are never expired by this state.
	compactionMu       sync.Mutex
	compactionCooldown map[string]int64
	// shortReplyCache memoizes compiled ShortReplyPattern regexes by pattern
	// string; shortReplyWarned keeps invalid-pattern warnings to one per value.
	shortReplyMu     sync.Mutex
	shortReplyCache  map[string]*regexp.Regexp
	shortReplyWarned map[string]struct{}
}

// TurnRequest is one user turn. ChatJID and SenderJID are canonical,
// pre-validated JIDs supplied by the router. Group chats receive no private
// profile/balance data unless the caller intentionally includes it in Prompt.
type TurnRequest struct {
	ChatJID     string
	SenderJID   string
	Text        string
	Images      []ai.MediaPart
	ToolContext ai.ToolContext
	Offline     bool
	// SourceURLs are the trusted HTTP(S) URLs from the CURRENT user message
	// (and its quoted message), supplied by the parent from the normalized
	// envelope. They are never parsed from model output, history, documents or
	// a composite prompt. The engine uses them only for the one-shot
	// multi-URL fetch recovery before synthesis.
	SourceURLs []string
	// OfflineReason/OfflineSince fill the offline persona placeholders when
	// Offline is true (v1 promptData.offlineReason/offlineSince).
	OfflineReason string
	OfflineSince  string
	ForcePEL      bool // default false follows Env.PELEnabled; tests/callers may force
	ForceDirect   bool // document questions retain history/model routing but never enable web/tools

	// Turn carries per-turn prompt context (speaker profile, affinity, quoted
	// attribution). The engine overlays it on a COPY of Engine.Prompt for every
	// path — the shared base prompt is never mutated, so concurrent turns
	// cannot bleed one user's context into another's.
	Turn TurnContext
	// OnToolStart, when set, receives ONE short waiting line immediately before
	// the first model-chosen tool call of the turn executes (never on a later
	// round, never on a plain direct reply). The line is the model's own
	// sanitized planning sentence; blank, oversize or tool-syntax text sends
	// nothing (V1 never fabricated a preamble). The caller sends it as
	// progress, never as the final reply. An error aborts the turn before any
	// tool runs and keeps its cause.
	OnToolStart func(context.Context, string) error

	tuning effectiveAITuning
}

// TurnContext is the immutable per-turn prompt overlay built by the caller
// (commands/ai_cmds.go) from the live envelope, sender profile and affinity.
// Group turns must leave Profile.Plan/Credits empty — the composer's
// BuildSelfProfileBlock drops them by construction when IsGroup is set.
type TurnContext struct {
	Profile  *composer.ProfileBlockInput
	Affinity *composer.AffinityBlockInput
	Actions  []composer.BotActionInput
	// LatestMedia is the authoritative status of the newest inbound media
	// bubble from this requester in this chat, resolved by the app Context
	// callback. It is rendered before Results so an older analysis can never
	// stand in for the latest media.
	LatestMedia *composer.LatestMediaInput
	// Results are bounded references to results this requester already
	// received in this chat (1h, max 8). Prior output only: never another
	// requester's rows and never stored media bytes.
	Results []composer.ResultRefInput
	Recent  []composer.ChatLineInput
	Access  *composer.AccessInput
	// GroupFacts is the same-chat live group metadata overlay; nil when the
	// source read failed, was for another chat, or was unavailable.
	GroupFacts *composer.GroupFactsInput
	// Mentioned is built only from the current stanza's authoritative mention
	// list. It is context, never authorization.
	Mentioned     []composer.MentionedUserInput
	Facts         []composer.UserFactInput
	MemoryConsent bool // trusted current-user consent resolved by Context
	VoiceLimitHit bool // trusted provider-quota state resolved by Context
	// MentionedJIDs is the current stanza's authoritative mention list resolved
	// by the Context callback. It authorizes profile-photo targets; model text,
	// quotes and history never do.
	MentionedJIDs []string
	// CapabilityGuide is the runtime feature index the caller builds for this
	// turn (registered commands, never model-supplied). The engine passes it to
	// the composer's Capabilities block so "bisa ga X / cara X" answers stay
	// grounded in the real feature set.
	CapabilityGuide string
	// UserText is the trusted current typed text resolved by the app Context
	// callback from the matched reply envelope. UserTextSet marks it
	// authoritative even when empty (captionless audio/document), so req.Text
	// (which also carries document/transcript context) can never grant consent.
	UserText    string
	UserTextSet bool
	// SourceURLs are trusted current-message/quoted URLs resolved by the app
	// Context callback. The engine copies them after the callback and never
	// accepts caller/model-supplied values.
	SourceURLs []string
	// Quoted is the replied-to bubble, attributed as UNTRUSTED context (never
	// system instructions). Nil when the turn is not a reply.
	Quoted *QuotedContext
}

type effectiveAITuning struct {
	shortReply *regexp.Regexp
	maxRounds  int
	compaction compaction.Config
}

func (e *Engine) effectiveTuning() effectiveAITuning {
	cfg := config.AIFileCfg{}
	if e.ConfigMgr != nil {
		if snap := e.ConfigMgr.Snapshot(); snap != nil {
			cfg = snap.Cfg.AIConfig
		}
	}
	pattern := cfg.ShortReplyPattern
	short := e.shortReply(pattern)
	rounds := e.Config.MaxToolRounds
	if cfg.MaxToolRounds > 0 {
		rounds = cfg.MaxToolRounds
	}
	if rounds <= 0 {
		rounds = 15
	}
	rounds = min(max(rounds, 3), 40)
	return effectiveAITuning{
		shortReply: short,
		maxRounds:  rounds,
		compaction: compaction.Config{
			ThresholdTokens: cfg.CompactionTokenThreshold, MaxHistoryTokens: cfg.MaxHistoryTokens,
			KeepRecentMessages: cfg.RecentMessagesAfterCompact,
		},
	}
}

// shortReply returns the cached compiled ShortReplyPattern (nil when unset or
// invalid). Invalid patterns fall back to default and warn once per distinct
// value instead of recompiling or re-logging every turn.
func (e *Engine) shortReply(pattern string) *regexp.Regexp {
	if pattern == "" || len(pattern) > 2048 {
		return nil
	}
	e.shortReplyMu.Lock()
	defer e.shortReplyMu.Unlock()
	if e.shortReplyCache == nil {
		e.shortReplyCache = make(map[string]*regexp.Regexp)
		e.shortReplyWarned = make(map[string]struct{})
	}
	if re, ok := e.shortReplyCache[pattern]; ok {
		return re
	}
	re, err := regexp.Compile("(?i)" + pattern)
	if err != nil {
		re = nil
		if _, warned := e.shortReplyWarned[pattern]; !warned {
			e.shortReplyWarned[pattern] = struct{}{}
			logger := e.Logger
			if logger == nil {
				logger = slog.Default()
			}
			logger.Warn("ai_short_reply_pattern_invalid", "err", err.Error())
		}
	}
	e.shortReplyCache[pattern] = re
	return re
}

// QuotedContext is one replied-to bubble for prompt attribution.
type QuotedContext struct {
	StanzaID           string
	SenderName         string
	SenderTag          string
	IsBot              bool
	IsCurrentSpeaker   bool
	ContentUnavailable bool
	Text               string
	MediaType          string
	// MediaOrigin/Forwarded/QuotedMediaMeta come from the normalized envelope;
	// the composer renders them as untrusted reference metadata.
	MediaOrigin     string
	Forwarded       bool
	QuotedMediaMeta composer.QuotedMediaMeta
	Action          *composer.BotActionInput
	// Result is the bounded reference for this exact bot message, set only when
	// its requester is the current speaker.
	Result *composer.ResultRefInput
}

// TurnResult is one completed response, with audit-friendly metadata.
type TurnResult struct {
	Text         string
	Terminal     bool // an action already owns delivery; no additional chat reply
	NoWork       bool // action declined/usage; refund caller's AI lease
	ToolRounds   int
	ToolsInvoked int
	Evidence     composer.EvidenceSummary
	Path         ai.PromptPath
	Usage        ai.TokenUsage
}

// RunTurn generates and preserves history; the caller accounts only after delivery acceptance.
func (e *Engine) RunTurn(ctx context.Context, req TurnRequest) (result TurnResult, turnErr error) {
	if e.Logger != nil {
		defer func() {
			e.Logger.InfoContext(ctx, "ai_turn_usage", "ok", turnErr == nil, "usage_available", turnErr == nil, "input_tokens", result.Usage.InputTokens,
				"output_tokens", result.Usage.OutputTokens, "total_tokens", result.Usage.TotalTokens,
				"tools_invoked", result.ToolsInvoked, "tool_rounds", result.ToolRounds)
		}()
	}
	if e.Provider == nil {
		return TurnResult{}, fmt.Errorf("pel: provider is required")
	}
	if e.DB == nil {
		return TurnResult{}, fmt.Errorf("pel: store is required")
	}
	if e.Tools == nil {
		return TurnResult{}, fmt.Errorf("pel: tool catalog is required")
	}
	// Do NOT write e.Now here: the engine is shared across concurrent turns, so
	// assigning it (or the nil-default below) races. Read it non-destructively.
	now := e.Now
	if now == nil {
		now = time.Now
	}
	if req.ChatJID == "" || req.SenderJID == "" {
		return TurnResult{}, fmt.Errorf("pel: chat and sender JIDs are required")
	}
	if req.ToolContext.ChatJID == "" {
		req.ToolContext.ChatJID = req.ChatJID
	}
	if req.ToolContext.SenderJID == "" {
		req.ToolContext.SenderJID = req.SenderJID
	}
	req.tuning = e.effectiveTuning()

	turnCtx := ctx
	cancel := func() {}
	if e.Config.TurnBudget > 0 {
		turnCtx, cancel = context.WithTimeout(ctx, e.Config.TurnBudget)
	}
	defer cancel()
	// Never trust a caller/model-supplied source list: only the Context
	// callback can populate it after matching the trusted reply envelope.
	req.SourceURLs = nil
	// Mention authorization is rebuilt only from the matched envelope; a
	// caller-supplied list must not survive into the tool context.
	req.ToolContext.MentionedJIDs = nil
	if e.Context != nil {
		turn, err := e.Context(turnCtx, req)
		if err != nil {
			return TurnResult{}, fmt.Errorf("pel: resolve chat context: %w", err)
		}
		req.Turn = turn
		req.SourceURLs = append([]string(nil), turn.SourceURLs...)
		req.ToolContext.MemoryConsent = turn.MemoryConsent
		req.ToolContext.VoiceLimitHit = turn.VoiceLimitHit
		req.ToolContext.HasResultRef = hasURLResultRef(turn.Results)
		req.ToolContext.MentionedJIDs = append([]string(nil), turn.MentionedJIDs...)
	}
	if req.Turn.UserTextSet {
		req.ToolContext.UserText = req.Turn.UserText
	} else if req.ToolContext.UserText == "" {
		req.ToolContext.UserText = req.Text
	}
	if req.Turn.Access != nil {
		req.ToolContext.IsAdmin = req.Turn.Access.AdminKnown && req.Turn.Access.IsAdmin
		req.ToolContext.IsBotAdmin = req.Turn.Access.AdminKnown && req.Turn.Access.IsBotAdmin
	}

	// Load previous chat history, persist the user turn, and add the new
	// message to the in-memory request context. A failed generation still
	// keeps the user's message for recovery on the next turn. The read is
	// bounded (v1 MAX_HISTORY_LOAD_LIMIT); the projection below bounds the
	// request by tokens without deleting SQL rows.
	rows, _, err := e.loadBoundedHistory(turnCtx, req.ChatJID)
	if err != nil {
		return TurnResult{}, fmt.Errorf("pel: load history: %w", err)
	}
	summary, _, err := e.DB.GetAIChatState(turnCtx, req.ChatJID)
	if err != nil {
		return TurnResult{}, fmt.Errorf("pel: load summary: %w", err)
	}
	history := make([]ai.Message, 0, len(rows)+1)
	for i, row := range rows {
		// v1 stored assistant turns with role "model" (rhinService.js:346);
		// normalize to the OpenAI-compatible role at the read boundary so the
		// provider never receives an unknown role. The stored row is left
		// untouched (no destructive rewrite). Speaker attribution is applied
		// only when building a provider request, so stored rows stay raw and
		// compaction can re-insert them verbatim.
		role := normalizeStoredRole(row.Role)
		text := attributedHistoryText(req, row.SenderJID, role, row.Content)
		if role == ai.RoleUser && (i == 0 || row.CreatedAt-rows[i-1].CreatedAt >= historyGap.Milliseconds()) {
			text = historySentAt(row.CreatedAt, now()) + text
		}
		history = append(history, ai.Message{Role: role, Text: text})
	}
	userMsg := ai.Message{Role: ai.RoleUser, Text: attributedHistoryText(req, req.SenderJID, ai.RoleUser, req.Text), ImageInputs: req.Images}
	if err := e.DB.AppendAIMessage(turnCtx, req.ChatJID, req.SenderJID, string(ai.RoleUser), req.Text, int64(compaction.EstimateTokens(req.Text))); err != nil {
		return TurnResult{}, fmt.Errorf("pel: persist user message: %w", err)
	}
	history = append(history, userMsg)
	maxHistoryTokens := req.tuning.compaction.MaxHistoryTokens
	if maxHistoryTokens <= 0 {
		maxHistoryTokens = compaction.DefaultMaxHistoryTokens
	}
	history = projectHistoryForRequest(summary, history, maxHistoryTokens)

	short := tools.IsShortReply(req.Text)
	if req.tuning.shortReply != nil {
		trimmedText := strings.TrimSpace(req.Text)
		short = trimmedText != "" && req.tuning.shortReply.MatchString(trimmedText)
	}
	short = len(req.Images) == 0 && short
	useDirect := req.ForceDirect || req.Offline || short || (!e.Config.PELEnabled && !req.ForcePEL)
	if useDirect {
		// Short casual pings and PEL-disabled turns: tool-free direct reply.
		// Offline (owner AFK) turns use the offline prompt path and the
		// cheap/fast tier for text (v1 shortReplyMode + promptMode=offline),
		// but any turn that actually carries an image answers on the vision
		// chain (v1 rhinService.js:256-261: image wins over short/offline).
		path := ai.PathDirectDefault
		tier := ai.TierMain
		switch {
		case req.Offline:
			path, tier = ai.PathDirectOffline, ai.TierFast
		case short:
			tier = ai.TierFast
		}
		if len(req.Images) > 0 {
			tier = ai.TierVision
		}
		return e.runDirect(turnCtx, req, history, path, tier, now)
	}
	return e.runPEL(turnCtx, ctx, req, history, now)
}

func (e *Engine) runDirect(ctx context.Context, req TurnRequest, history []ai.Message, path ai.PromptPath, tier ai.ModelTier, now func() time.Time) (TurnResult, error) {
	prompt := e.turnPrompt(req)
	prompt.Path = path
	prompt.Now = now
	system, err := composer.Compose(prompt)
	if err != nil {
		return TurnResult{}, fmt.Errorf("pel: compose direct prompt: %w", err)
	}
	msgs := append(append([]ai.Message{}, system...), history...)
	resp, err := e.Provider.Complete(ctx, ai.ChatRequest{
		Tier:      tier,
		Messages:  msgs,
		MaxTokens: e.Config.MaxTokens,
	})
	if err != nil {
		return TurnResult{}, fmt.Errorf("pel: direct completion: %w", err)
	}
	text := SanitizeFinalReply(resp.Text)
	if text == "" {
		// Whitespace or tool-syntax-only output is an ACTUAL completion failure,
		// not an answer: never substitute a canned apology and never persist or
		// account it. The user row was already retained for recovery.
		return TurnResult{}, fmt.Errorf("%w (direct)", ErrEmptyCompletion)
	}
	text = ai.SanitizeFakeSuccessFinal(req.ToolContext.UserText, text)
	compactionUsage, err := e.persistCompletion(ctx, req, text, now)
	if err != nil {
		return TurnResult{}, err
	}
	return TurnResult{Text: text, Path: path, Usage: addUsage(resp.Usage, compactionUsage)}, nil
}

// runPEL plans and runs tools under ctx, the turn's time budget. parent is the
// same context without that budget: a command runs on it.
func (e *Engine) runPEL(ctx, parent context.Context, req TurnRequest, history []ai.Message, now func() time.Time) (TurnResult, error) {
	// One bounded, single-use artifact registry per turn. It lets a terminal
	// stage hand a trusted URL/text or the exact produced media bytes to a
	// compatible next stage the model emitted in the same batch, without
	// persisting bytes or crossing turns.
	artifacts := ai.NewArtifactRegistry(
		req.ChatJID, req.SenderJID, fmt.Sprintf("%s:%d", req.ChatJID, now().UnixNano()), ai.ArtifactTTL)
	ctx = ai.WithArtifactRegistry(ctx, artifacts)
	parent = ai.WithArtifactRegistry(parent, artifacts)
	maxRounds := req.tuning.maxRounds
	maxSearch := e.Config.PELMaxSearch
	if maxSearch <= 0 {
		maxSearch = 5
	}
	maxFetch := e.Config.PELMaxFetch
	if maxFetch <= 0 {
		maxFetch = 6
	}

	state := tools.NewTurnState()
	// One bounded registry per turn; its produced bytes are dropped when the turn
	// ends or is canceled. Bytes are released per handle as they are consumed.
	defer artifacts.Close()
	// The offered set starts from the frozen base turn facts. It is recomputed
	// every round from the SAME base config/roles, widened ONLY by artifact kinds
	// this turn actually produced (so URL->media/media->media consumers become
	// available after a real ACK), never by mid-turn config changes.
	turnTC := req.ToolContext
	var available []ai.ToolSpec
	computed := false
	artifactSignature := ""
	refreshTools := func(at time.Time) {
		signature := ""
		infos := artifacts.Unused(req.ChatJID, req.SenderJID, at)
		for _, kind := range []ai.ArtifactKind{ai.ArtifactURL, ai.ArtifactImage, ai.ArtifactVideo, ai.ArtifactAudio, ai.ArtifactDocument, ai.ArtifactSticker} {
			for _, info := range infos {
				if info.Kind == kind {
					signature += "|" + string(kind)
					break
				}
			}
		}
		if computed && artifactSignature == signature {
			return
		}
		computed, artifactSignature = true, signature
		if e.Tools == nil {
			available = []ai.ToolSpec{}
			return
		}
		turnTC = withArtifactFacts(req.ToolContext, artifacts, req.ChatJID, req.SenderJID, at)
		available = e.Tools.AvailableTools(turnTC)
		if available == nil {
			available = []ai.ToolSpec{}
		}
	}
	refreshTools(now())
	plan := e.turnPrompt(req)
	plan.Path = ai.PathToolPlanning
	plan.Tools = available
	// Freeze the turn clock: a refreshed prompt must render the same time block.
	frozenAt := now()
	plan.Now = func() time.Time { return frozenAt }
	system, err := composer.Compose(plan)
	if err != nil {
		return TurnResult{}, fmt.Errorf("pel: compose planning prompt: %w", err)
	}
	messages := append(append([]ai.Message{}, system...), history...)
	// A produced artifact widens the offered set mid-turn. Re-render the same
	// frozen planning facts when that happens: one system message, no duplicated
	// tool list, history untouched.
	promptSignature := artifactSignature
	refreshPrompt := func() error {
		if artifactSignature == promptSignature {
			return nil
		}
		plan.Tools = available
		refreshed, err := composer.Compose(plan)
		if err != nil {
			return err
		}
		promptSignature = artifactSignature
		if len(refreshed) > 0 && len(messages) > 0 && refreshed[0].Text != messages[0].Text {
			messages[0] = refreshed[0]
		}
		return nil
	}
	var runs []composer.ToolRun
	var evidenceParts []string
	var totals ai.TokenUsage
	searchCalls, fetchCalls := 0, 0
	toolRounds, toolsInvoked := 0, 0
	recoveryUsed := false
	recoverNext := false
	schemaRetryUsed := false
	deliveredAny := false
	// A denied/unknown call gets ONE deterministic corrective tool result; any
	// next denial ends the turn instead of looping to maxRounds.
	denialCorrected := false
	// preambleSent guards the once-per-turn waiting line: the first tool call
	// that actually reaches the registry announces itself, later rounds do not.
	preambleSent := false
	// stagedAny records that a producer prepared a result for a later stage
	// without delivering it. stagedCorrected allows ONE corrective round when
	// the model answers without consuming or delivering that preparation.
	stagedAny := false
	stagedCorrected := false
	// workAfterDelivery tracks whether any non-terminal tool ran since the last
	// terminal delivery, so the loop tail does not synthesize a duplicate text
	// reply right after a producer opted into continuation and then answered.
	workAfterDelivery := false
	// deliveredText is the last successful terminal stage's own summary. It is
	// persisted once when the turn ends on a delivery.
	deliveredText := ""
	persistDelivered := func() (ai.TokenUsage, error) {
		if strings.TrimSpace(deliveredText) == "" {
			return ai.TokenUsage{}, nil
		}
		text := deliveredText
		deliveredText = ""
		return e.persistCompletion(ctx, req, text, now)
	}
	var lastText string
	// Initial planning uses the turn model; only post-tool text handoffs use
	// Fast. The vision role defaults to Main, not the image-edit model.
	turnTier := ai.TierMain
	if len(req.Images) > 0 {
		turnTier = ai.TierVision
	}
	var turnModel string
	// toolImages holds transient bytes a tool returned for the model to look at
	// (profile photo). They ride provider requests only and never history.
	var toolImages []ai.MediaPart

	for toolRounds < maxRounds {
		if err := ctx.Err(); err != nil {
			return TurnResult{}, fmt.Errorf("pel: turn budget exhausted: %w", err)
		}
		// Refresh artifact-dependent eligibility on the frozen base each round,
		// and re-render the planning prompt when the offered schema changed.
		refreshTools(now())
		if err := refreshPrompt(); err != nil {
			return TurnResult{}, fmt.Errorf("pel: refresh planning prompt: %w", err)
		}
		completion := ai.ChatRequest{
			Tier:      turnTier,
			Model:     turnModel,
			Messages:  prunedRoundView(messages),
			Tools:     available,
			MaxTokens: e.Config.MaxTokens,
		}
		switch {
		case len(toolImages) > 0:
			// A tool returned an image this turn: the model must SEE it, so the
			// next rounds use the vision chain instead of the cheap post-tool
			// text handoff, and the first round's model is not pinned.
			completion.Tier, completion.Model = ai.TierVision, ""
			completion.FallbackTiers = nil
			completion.MaxAttempts = 0
		case toolsInvoked > 0 && len(req.Images) == 0:
			completion.Tier, completion.Model = ai.TierFast, ""
			completion.FallbackTiers = []ai.ModelTier{ai.TierFallback}
			completion.MaxAttempts = 2
		case turnModel != "":
			completion.FallbackTiers = []ai.ModelTier{ai.TierFallback}
			completion.MaxAttempts = 2
		}
		if recoverNext {
			completion.Tier, completion.Model = turnTier, turnModel
			if len(toolImages) > 0 {
				completion.Tier, completion.Model = ai.TierVision, ""
			}
			completion.FallbackTiers = []ai.ModelTier{}
			completion.MaxAttempts = 2
			recoverNext = false
		}
		resp, err := e.Provider.Complete(ctx, completion)
		if err != nil {
			return TurnResult{}, fmt.Errorf("pel: planning completion: %w", err)
		}
		if turnModel == "" {
			turnModel = resp.Model
		}
		// A successful HTTP response can still be an invalid handoff. Exhaust
		// the fallback alias before the one-shot pinned turn-model recovery.
		if toolsInvoked > 0 && !recoveryUsed && len(toolImages) == 0 && len(resp.ToolCalls) == 0 &&
			(strings.TrimSpace(resp.Text) == "" || looksLikeInvalidToolHandoff(resp.Text)) &&
			e.Config.FallbackModel != "" && resp.Model != e.Config.FallbackModel {
			totals = addUsage(totals, resp.Usage)
			fallback, fallbackErr := e.Provider.Complete(ctx, ai.ChatRequest{
				Tier: ai.TierFallback, FallbackTiers: []ai.ModelTier{}, MaxAttempts: 2,
				Messages: prunedRoundView(messages), Tools: available, MaxTokens: e.Config.MaxTokens,
			})
			switch {
			case fallbackErr == nil:
				resp = fallback
			case ctx.Err() != nil:
				return TurnResult{}, fmt.Errorf("pel: handoff canceled: %w", ctx.Err())
			default:
				resp.Usage = ai.TokenUsage{}
			}
		}
		totals = addUsage(totals, resp.Usage)
		lastText = resp.Text
		if len(resp.ToolCalls) == 0 {
			// Recovery once when a model prints tool syntax instead of
			// structured calls; never pass that output to the user.
			if !recoveryUsed && looksLikeInvalidToolHandoff(resp.Text) {
				recoveryUsed = true
				recoverNext = true
				messages = append(messages,
					ai.Message{Role: ai.RoleAssistant, Text: resp.Text},
					ai.Message{Role: ai.RoleUser, Text: "That was plain text, not a tool call. Either call one advertised tool using the structured tool interface, or answer the user directly. Do not print tool JSON or tool syntax."},
				)
				toolRounds++
				continue
			}
			// A staged producer prepared a result for a consumer, but the model
			// answered without using or delivering it. Nothing reached the user:
			// give the model ONE corrective round instead of a fake success.
			if stagedAny && !deliveredAny && !stagedCorrected {
				stagedCorrected = true
				messages = append(messages,
					ai.Message{Role: ai.RoleAssistant, Text: resp.Text},
					ai.Message{Role: ai.RoleUser, Text: "The prepared result was not delivered. Call the advertised consumer or delivery action for it now, or say plainly that the request could not be completed. Do not claim anything was sent."},
				)
				toolRounds++
				continue
			}
			break
		}

		toolRounds++
		messages = append(messages, ai.Message{Role: ai.RoleAssistant, Text: resp.Text, ToolCalls: resp.ToolCalls})
		// Per-batch delivery state: only the LAST successful terminal stage
		// decides whether the turn opens one more round.
		batchDelivered, batchContinue := false, false
		// One batch can emit several calls. Their tool-role results must stay
		// contiguous (assistant tool_calls -> tool results), so an image carrier
		// is appended only AFTER every emitted result is in messages. Only a
		// successful result's own bytes are eligible; an unrelated failed call
		// in the same batch never removes a valid image.
		var batchImage []ai.MediaPart
		for _, call := range resp.ToolCalls {
			if call.Name == "web_search" {
				searchCalls++
				if searchCalls > maxSearch {
					result := ai.ToolResult{Content: "web_search call budget exhausted for this turn", IsError: true}
					messages = append(messages, toolMessage(call, result))
					continue
				}
			}
			if call.Name == "web_fetch" {
				fetchCalls++
				if fetchCalls > maxFetch {
					result := ai.ToolResult{Content: "web_fetch call budget exhausted for this turn", IsError: true}
					messages = append(messages, toolMessage(call, result))
					runs = append(runs, composer.ToolRun{Name: call.Name, OK: false})
					toolsInvoked++
					continue
				}
			}
			before := unusedArtifactIDs(artifacts, req.ChatJID, req.SenderJID, now())
			refreshTools(now())
			// One in-persona waiting line before the FIRST tool this turn really
			// runs: the model already wrote it in the planning response, so no
			// extra provider call or keyword routing is involved. A response
			// without a usable line sends nothing — V1 never fabricates one.
			if !preambleSent {
				preambleSent = true
				if line := toolPreamble(resp.Text); line != "" && req.OnToolStart != nil {
					if err := ctx.Err(); err != nil {
						return TurnResult{}, fmt.Errorf("pel: tool preamble canceled: %w", err)
					}
					if err := req.OnToolStart(ctx, line); err != nil {
						return TurnResult{}, fmt.Errorf("pel: tool preamble: %w", err)
					}
				}
			}
			callCtx, started := ctx, time.Now()
			deadline, bounded := ctx.Deadline()
			isCommand := bounded && ctx.Err() == nil && e.Tools.RunsCommand(call.Name)
			if isCommand {
				callCtx = parent
			}
			result, execErr := e.Tools.ExecuteCall(callCtx, turnTC, state, call)
			if isCommand {
				// A command has its own limits, as when a user types it. Its time
				// does not count against the turn, which still has to finish.
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(parent, deadline.Add(time.Since(started)))
				defer cancel()
			}
			if result.Terminal {
				// A terminal stage owns its own delivery, not the whole turn: the
				// remaining calls the model already emitted still run serially
				// through the same guards/lease, and only the LAST successful
				// stage decides whether a NEXT round opens.
				toolsInvoked++
				if execErr == nil && !result.IsError && !result.NoWork {
					deliveredAny = true
					workAfterDelivery = false
					messages = append(messages, toolMessageWithArtifacts(call, result,
						artifacts.Unused(req.ChatJID, req.SenderJID, now())))
					runs = append(runs, composer.ToolRun{Name: call.Name, OK: true, ResponseChar: len(result.Content)})
					if result.AwaitingInput {
						// The stage already sent its prompt and waits for the user.
						// Nothing after it may run; the prompt is real work, so the
						// turn is not no-work, and history keeps any earlier
						// delivery plus a neutral pending note — never an executed
						// claim for the awaited action.
						out := TurnResult{Terminal: true, ToolRounds: toolRounds,
							ToolsInvoked: toolsInvoked, Usage: totals, Path: ai.PathToolPlanning}
						usage, err := persistDelivered()
						out.Usage = addUsage(out.Usage, usage)
						if err != nil {
							return out, err
						}
						usage, err = e.persistCompletion(ctx, req, awaitingInputNote, now)
						out.Usage = addUsage(out.Usage, usage)
						if err != nil {
							return out, err
						}
						return out, nil
					}
					deliveredText = result.Content
					batchDelivered = true
					// continue=true opts into a NEXT round for ANY successful
					// action; an image/video THIS stage just produced opens one
					// automatic handoff round when the model omitted the flag. A
					// leftover artifact from an earlier stage never does.
					batchContinue = result.Continue || (!result.ContinueSet &&
						hasFreshChainableMedia(artifacts, before, req.ChatJID, req.SenderJID, now()))
					continue
				}
				// A failed or no-work stage after an earlier delivered one never
				// replays that delivery and never runs the dependent tail. The
				// committed stage stands and the turn is not refunded as no-work.
				out := TurnResult{Terminal: true, NoWork: result.NoWork && !deliveredAny, ToolRounds: toolRounds,
					ToolsInvoked: toolsInvoked, Usage: totals, Path: ai.PathToolPlanning}
				if result.NoWork {
					out.Text = result.Content
				}
				usage, persistErr := persistDelivered()
				out.Usage = addUsage(out.Usage, usage)
				if execErr != nil {
					return out, fmt.Errorf("pel: terminal action: %w", execErr)
				}
				if result.IsError && !result.NoWork {
					return out, errors.New("pel: terminal action failed")
				}
				if persistErr != nil {
					return out, persistErr
				}
				return out, nil
			}
			if execErr != nil {
				result = applyExecError(result, execErr)
			}
			// A denied or unknown call is never retried to maxRounds: the model
			// gets one deterministic corrective tool result, then any next denial
			// ends the turn. The registry rejected the call before any child work,
			// so no lease or effect exists for it.
			if errors.Is(execErr, tools.ErrToolNotAllowed) || errors.Is(execErr, tools.ErrUnknownTool) {
				toolsInvoked++
				if denialCorrected {
					return denialTurnResult(deliveredAny, toolRounds, toolsInvoked, totals), nil
				}
				denialCorrected = true
				messages = append(messages, toolMessage(call, correctiveDenialResult(result)))
				runs = append(runs, composer.ToolRun{Name: call.Name, OK: false, ResponseChar: len(result.Content)})
				continue
			}
			// A malformed command-action call is a non-terminal IsError with
			// NoWork set (command_bridge is the only producer). Give the model
			// exactly ONE corrected attempt; a second malformed result ends the
			// turn instead of an invalid loop (no-work when nothing was
			// delivered, a truthful reply after an earlier committed child).
			if result.IsError && !result.Terminal && result.NoWork {
				toolsInvoked++
				if schemaRetryUsed {
					if deliveredAny {
						// The earlier stage already delivered; never refund or
						// replay it, and never claim nothing ran.
						return TurnResult{
							NoWork: false, Text: denialAfterDeliveryHint,
							ToolRounds: toolRounds, ToolsInvoked: toolsInvoked,
							Usage: totals, Path: ai.PathToolPlanning,
						}, nil
					}
					return TurnResult{
						Terminal: true, NoWork: true, Text: result.Content,
						ToolRounds: toolRounds, ToolsInvoked: toolsInvoked,
						Usage: totals, Path: ai.PathToolPlanning,
					}, nil
				}
				schemaRetryUsed = true
				messages = append(messages, toolMessage(call, result))
				runs = append(runs, composer.ToolRun{Name: call.Name, OK: false, ResponseChar: len(result.Content)})
				evidenceParts = append(evidenceParts, formatEvidence(call.Name, result))
				continue
			}
			// A refused non-terminal call (duplicate, capped, failed) after a
			// delivered stage cannot add a new deliverable: stop instead of
			// opening a redundant provider round just to say it was sent.
			if deliveredAny && (result.IsError || execErr != nil) {
				out := TurnResult{Terminal: true, ToolRounds: toolRounds,
					ToolsInvoked: toolsInvoked, Usage: totals, Path: ai.PathToolPlanning}
				usage, err := persistDelivered()
				out.Usage = addUsage(out.Usage, usage)
				if err != nil {
					return out, err
				}
				return out, nil
			}
			messages = append(messages, toolMessageWithArtifacts(call, result, artifacts.Unused(req.ChatJID, req.SenderJID, now())))
			if !result.IsError && execErr == nil && len(result.ImageInputs) > 0 && len(batchImage) == 0 {
				// Keep only the first valid image (max one profile photo per
				// turn) and defer the carrier until the batch is complete. A
				// failed result never contributes its bytes, even if present.
				batchImage = []ai.MediaPart{result.ImageInputs[0]}
			}
			toolsInvoked++
			workAfterDelivery = deliveredAny
			if result.Staged {
				stagedAny = true
			}
			runs = append(runs, composer.ToolRun{Name: call.Name, OK: !result.IsError && execErr == nil, ResponseChar: len(result.Content)})
			evidenceParts = append(evidenceParts, formatEvidence(call.Name, result))
		}
		// The batch is done. A delivered stage that did not opt into (and did not
		// qualify for) one more round ends the turn here: the calls it already
		// emitted ran, nothing is replayed, and its summary is recorded once.
		if batchDelivered && !batchContinue {
			out := TurnResult{Terminal: true, ToolRounds: toolRounds,
				ToolsInvoked: toolsInvoked, Usage: totals, Path: ai.PathToolPlanning}
			usage, err := persistDelivered()
			out.Usage = addUsage(out.Usage, usage)
			if err != nil {
				return out, err
			}
			return out, nil
		}
		// Every emitted call result is in messages now, so the single user-role
		// image carrier follows the contiguous tool-role sequence instead of
		// splitting it. In-memory only: history keeps the text result, never
		// bytes. Only successful results contributed bytes above.
		if len(batchImage) > 0 {
			messages = append(messages, ai.Message{
				Role: ai.RoleUser, Text: toolImageCarryText, ImageInputs: batchImage,
			})
			if len(toolImages) == 0 {
				toolImages = batchImage
			}
		}
	}

	// A turn that ends with only internal preparations never delivered the
	// requested result: say so truthfully instead of synthesizing a success.
	if stagedAny && !deliveredAny {
		return TurnResult{Terminal: true, NoWork: true,
			Text:       "hasilnya belum jadi terkirim, aksi lanjutannya nggak jalan. coba lagi ya.",
			ToolRounds: toolRounds, ToolsInvoked: toolsInvoked, Usage: totals,
			Path: ai.PathToolPlanning}, nil
	}

	// A delivered stage that opened one more round ended on a plain answer (no
	// further tool call). That answer is the final reply: persist it instead of
	// dropping it from history, and never synthesize a duplicate on top of the
	// delivery.
	if deliveredAny && !workAfterDelivery {
		if final := SanitizeFinalReply(lastText); final != "" {
			usage, err := e.persistCompletion(ctx, req, final, now)
			if err != nil {
				return TurnResult{}, err
			}
			return TurnResult{Text: final, ToolRounds: toolRounds, ToolsInvoked: toolsInvoked,
				Usage: addUsage(totals, usage), Path: ai.PathToolPlanning}, nil
		}
		out := TurnResult{Terminal: true, ToolRounds: toolRounds, ToolsInvoked: toolsInvoked,
			Usage: totals, Path: ai.PathToolPlanning}
		usage, err := persistDelivered()
		out.Usage = addUsage(out.Usage, usage)
		if err != nil {
			return out, err
		}
		return out, nil
	}

	// One forced fetch of the remaining trusted user URLs before synthesis.
	// v1 forceFetchMissingUserUrls (webTools.js:1543-1565,4031-4065) runs only
	// for multi-URL turns and respects the remaining fetch budget. Unlike v1,
	// partial/unread URLs stay explicit; the source's "all force-read" claim is
	// never copied.
	if len(req.SourceURLs) >= 2 {
		if err := ctx.Err(); err != nil {
			return TurnResult{}, fmt.Errorf("pel: turn budget exhausted: %w", err)
		}
		if missing := state.MissingFetchURLs(req.SourceURLs); len(missing) > 0 {
			maxURLs := e.Config.FetchURLsMax
			if maxURLs <= 0 {
				maxURLs = 5
			}
			if maxURLs > 8 {
				maxURLs = 8
			}
			budgetLeft := maxFetch - fetchCalls
			limit := maxURLs
			if budgetLeft < limit {
				limit = budgetLeft
			}
			if limit <= 0 {
				evidenceParts = append(evidenceParts, webFetchUnreadNote(
					"per-turn web_fetch budget exhausted; not read", missing))
			} else if e.Tools != nil {
				forced := missing
				if len(forced) > limit {
					forced = forced[:limit]
				}
				args, _ := json.Marshal(map[string]any{
					"urls": forced, "format": "markdown", "max_characters": 0,
				})
				call := ai.ToolCall{
					ID:        fmt.Sprintf("forced-web-fetch-%d", toolRounds+1),
					Name:      "web_fetch",
					Arguments: args,
				}
				result, execErr := e.Tools.ExecuteCall(ctx, req.ToolContext, state, call)
				if execErr != nil {
					result = applyExecError(result, execErr)
				}
				toolsInvoked++
				runs = append(runs, composer.ToolRun{
					Name: "web_fetch", OK: !result.IsError && execErr == nil, ResponseChar: len(result.Content),
				})
				evidenceParts = append(evidenceParts, formatEvidence("web_fetch", result))
				if err := ctx.Err(); err != nil {
					return TurnResult{}, fmt.Errorf("pel: forced fetch canceled: %w", err)
				}
				if unread := state.MissingFetchURLs(forced); len(unread) > 0 {
					evidenceParts = append(evidenceParts, webFetchUnreadNote(
						"forced fetch returned no readable page; not read", unread))
				}
				if len(missing) > len(forced) {
					reason := "per-turn URL cap; not read"
					if budgetLeft < maxURLs {
						reason = fmt.Sprintf("per-turn fetch budget left (%d); not read", budgetLeft)
					}
					evidenceParts = append(evidenceParts, webFetchUnreadNote(reason, missing[len(forced):]))
				}
			}
		}
	}

	ev := composer.EvidenceSummary{Runs: runs}
	var final string
	if toolsInvoked == 0 {
		final = SanitizeFinalReply(lastText)
	} else {
		var synthesisUsage ai.TokenUsage
		final, synthesisUsage, err = e.synthesize(ctx, req, history, evidenceParts, ev, turnModel, toolImages, now)
		totals = addUsage(totals, synthesisUsage)
		if err != nil {
			return TurnResult{}, err
		}
	}
	if final == "" {
		// An empty final answer is an ACTUAL provider failure on every path:
		// never persist a canned apology and never account the turn.
		return TurnResult{}, fmt.Errorf("%w (synthesis)", ErrEmptyCompletion)
	}
	final = ai.SanitizeFakeSuccessFinal(req.ToolContext.UserText, final)
	compactionUsage, err := e.persistCompletion(ctx, req, final, now)
	if err != nil {
		return TurnResult{}, err
	}
	totals = addUsage(totals, compactionUsage)
	return TurnResult{
		Text: final, ToolRounds: toolRounds, ToolsInvoked: toolsInvoked,
		Evidence: ev, Path: ai.PathFinalSynthesis, Usage: totals,
	}, nil
}

func (e *Engine) synthesize(ctx context.Context, req TurnRequest, history []ai.Message, evidenceParts []string, ev composer.EvidenceSummary, turnModel string, toolImages []ai.MediaPart, now func() time.Time) (string, ai.TokenUsage, error) {
	packet := "[EVIDENCE: " + composer.BuildEvidenceStatusBlock(ev) + "]\n\n" + strings.Join(evidenceParts, "\n\n---\n\n")
	prompt := e.turnPrompt(req)
	prompt.Path = ai.PathFinalSynthesis
	prompt.Now = now
	prompt.Evidence = ev
	// Packet is appended LAST (v1 webTools.js:2795 "conversation first, then
	// grounded packet last"), so we do not let Compose splice it after the
	// system message.
	system, err := composer.Compose(prompt)
	if err != nil {
		return "", ai.TokenUsage{}, fmt.Errorf("pel: compose synthesis prompt: %w", err)
	}
	// v1 keeps a short tail of the conversation (webTools.js:2735-2752: drop
	// tool blobs, keep the last 6 messages with a strong packet, else 10) so
	// the model retains intent and pronouns. history is this chat's own rows
	// including the current user turn (which carries the vision inputs), so no
	// cross-chat context can leak and the image still reaches synthesis.
	msgs := append([]ai.Message{}, system...)
	msgs = append(msgs, synthesisTail(history)...)
	if len(toolImages) > 0 {
		// The avatar bytes were produced mid-turn, not by the user, so they are
		// attached here as a normal user-role image part for the final answer.
		msgs = append(msgs, ai.Message{Role: ai.RoleUser, Text: toolImageCarryText, ImageInputs: toolImages})
	}
	if strings.TrimSpace(packet) != "" {
		msgs = append(msgs, composer.FinalEvidenceMessage(packet))
	}
	tier := ai.TierMain
	model := turnModel
	if len(req.Images) > 0 || len(toolImages) > 0 {
		// The retained user turn still carries the picture, so synthesis must
		// use the vision model too (v1 keeps the image model across tool rounds).
		tier = ai.TierVision
	}
	if len(toolImages) > 0 {
		// The tool image can arrive after a Main-tier first round, so the first
		// round's model alias is not guaranteed to accept images.
		model = ""
	}
	resp, err := e.Provider.Complete(ctx, ai.ChatRequest{
		Tier:          tier,
		Model:         model,
		FallbackTiers: []ai.ModelTier{}, // v1 runP2 pins the turn model; no tool replay.
		MaxAttempts:   2,
		Messages:      msgs,
		MaxTokens:     e.Config.MaxTokens,
	})
	if err != nil {
		return "", ai.TokenUsage{}, fmt.Errorf("pel: synthesis completion: %w", err)
	}
	return SanitizeFinalReply(resp.Text), resp.Usage, nil
}

// synthesisTail keeps the recent conversation for the final synthesis call,
// mirroring v1 buildFinalSynthesisMessages: drop assistant turns that carry
// tool calls, drop assistant text that is really a leaked tool handoff, and
// keep only the last maxTail messages. history is already this chat's rows.
func synthesisTail(history []ai.Message) []ai.Message {
	const maxTail = 10
	out := make([]ai.Message, 0, min(len(history), maxTail))
	for _, m := range history {
		if m.Role == ai.RoleTool || len(m.ToolCalls) > 0 {
			continue // raw tool protocol never belongs in synthesis
		}
		if m.Role == ai.RoleAssistant && looksLikeInvalidToolHandoff(m.Text) {
			continue
		}
		out = append(out, m)
	}
	if len(out) > maxTail {
		out = out[len(out)-maxTail:]
	}
	return out
}

func (e *Engine) persistCompletion(ctx context.Context, req TurnRequest, text string, now func() time.Time) (ai.TokenUsage, error) {
	if err := e.DB.AppendAIMessage(ctx, req.ChatJID, req.SenderJID, string(ai.RoleAssistant), text, int64(compaction.EstimateTokens(text))); err != nil {
		return ai.TokenUsage{}, fmt.Errorf("pel: persist assistant message: %w", err)
	}
	return e.compactHistory(ctx, req, now)
}

func (e *Engine) compactHistory(ctx context.Context, req TurnRequest, now func() time.Time) (ai.TokenUsage, error) {
	var usage ai.TokenUsage
	rows, capped, err := e.loadBoundedHistory(ctx, req.ChatJID)
	if err != nil {
		return usage, fmt.Errorf("pel: reload history for compaction: %w", err)
	}
	if capped {
		// A capped latest read must never drive ReplaceCompactedHistory: older
		// rows were not loaded. Compact one exact oldest prefix instead, leaving
		// every later row untouched.
		return e.compactCappedPrefix(ctx, req, now)
	}
	history := make([]ai.Message, 0, len(rows))
	for _, row := range rows {
		history = append(history, ai.Message{Role: normalizeStoredRole(row.Role), Text: row.Content})
	}
	settings := req.tuning.compaction
	plan := compaction.PlanCompaction(history, settings)
	if plan.Action == compaction.ActionNone {
		return usage, nil
	}
	previousSummary, _, err := e.DB.GetAIChatState(ctx, req.ChatJID)
	if err != nil {
		return usage, fmt.Errorf("pel: load compaction summary: %w", err)
	}
	if plan.Action == compaction.ActionSummarize {
		nowFn := now
		if nowFn == nil {
			nowFn = time.Now
		}
		if !e.beginCompactionAttempt(req.ChatJID, nowFn()) {
			return usage, nil
		}
	}
	var compacted []ai.Message
	if plan.Action == compaction.ActionSummarize {
		old, _ := compaction.Split(history, plan)
		summary, summaryUsage, summaryErr := e.summarizeHistory(ctx, req, previousSummary, rows, old)
		usage = addUsage(usage, summaryUsage)
		if summaryErr != nil || strings.TrimSpace(summary) == "" {
			return usage, nil // preserve existing SQL rows and summary after failed generation
		}
		compacted = compaction.Apply(ctx, history, plan,
			func(context.Context, []ai.Message) (string, error) { return summary, nil })
	} else {
		compacted = compaction.Apply(ctx, history, plan, nil)
	}
	summary := previousSummary
	if len(compacted) > 0 && strings.HasPrefix(compacted[0].Text, compaction.SummaryMarker) {
		summary = compacted[0].Text
		compacted = compacted[1:]
	}
	retained := make([]store.AIMessage, 0, len(compacted))
	start := 0
	if plan.Action == compaction.ActionSummarize {
		start = len(rows) - plan.RecentCount
	}
	for i, m := range compacted {
		retained = append(retained, store.AIMessage{
			ChatJID: req.ChatJID, SenderJID: rows[start+i].SenderJID,
			Role: string(m.Role), Content: m.Text,
			TokenEst:  int64(compaction.EstimateTokens(m.Text)),
			CreatedAt: rows[start+i].CreatedAt,
		})
	}
	if err := e.DB.ReplaceCompactedHistory(ctx, req.ChatJID, summary, retained); err != nil {
		return usage, fmt.Errorf("pel: persist compaction: %w", err)
	}
	return usage, nil
}

// compactCappedPrefix handles a chat whose latest 500-row read is incomplete.
// It summarizes only an exact oldest prefix (never the capped latest subset),
// deletes only after the store CAS confirms the same summary/prefix snapshot,
// and leaves every newer row's id, sender, content and timestamp untouched.
func (e *Engine) compactCappedPrefix(ctx context.Context, req TurnRequest, now func() time.Time) (ai.TokenUsage, error) {
	var usage ai.TokenUsage
	previousSummary, _, err := e.DB.GetAIChatState(ctx, req.ChatJID)
	if err != nil {
		return usage, fmt.Errorf("pel: load compaction summary: %w", err)
	}
	total, err := e.DB.CountAIMessages(ctx, req.ChatJID)
	if err != nil {
		return usage, fmt.Errorf("pel: count history for compaction: %w", err)
	}
	keepRecent := req.tuning.compaction.KeepRecentMessages
	if keepRecent <= 0 {
		keepRecent = compaction.DefaultKeepRecentMessages
	}
	prefixLimit := int(total) - keepRecent
	if prefixLimit > historyLoadLimit {
		prefixLimit = historyLoadLimit
	}
	if prefixLimit < 6 {
		return usage, nil
	}
	prefix, err := e.DB.ListAIPrefix(ctx, req.ChatJID, prefixLimit)
	if err != nil {
		return usage, fmt.Errorf("pel: load oldest prefix: %w", err)
	}
	maxTokens := req.tuning.compaction.MaxHistoryTokens
	if maxTokens <= 0 {
		maxTokens = compaction.DefaultMaxHistoryTokens
	}
	selected := selectBoundedPrefix(prefix, maxTokens)
	if len(selected) < 6 {
		// A single oversized oldest row cannot be summarized safely. Preserve
		// it (and every later row) rather than deleting partially seen content.
		return usage, nil
	}
	nowFn := now
	if nowFn == nil {
		nowFn = time.Now
	}
	if !e.beginCompactionAttempt(req.ChatJID, nowFn()) {
		return usage, nil
	}
	history := make([]ai.Message, len(selected))
	for i, row := range selected {
		history[i] = ai.Message{Role: normalizeStoredRole(row.Role), Text: row.Content}
	}
	summary, summaryUsage, summaryErr := e.summarizeHistory(ctx, req, previousSummary, selected, history)
	usage = addUsage(usage, summaryUsage)
	if summaryErr != nil || strings.TrimSpace(summary) == "" {
		return usage, nil
	}
	newSummary := compaction.SummaryMarker + "\n" + summary
	_, err = e.DB.CompactAIPrefix(ctx, req.ChatJID, previousSummary,
		selected[0].ID, selected[len(selected)-1].ID, len(selected), newSummary)
	if errors.Is(err, store.ErrAIPrefixConflict) {
		return usage, nil // another reset/compaction won; keep all rows
	}
	if err != nil {
		return usage, fmt.Errorf("pel: compact ai prefix: %w", err)
	}
	return usage, nil
}

func attributedText(group bool, sender string, role ai.Role, text string) string {
	if !group || role != ai.RoleUser {
		return text
	}
	if sender == "" {
		return "[speaker unknown]\n" + text
	}
	return fmt.Sprintf("[speaker %q]\n%s", sender, text)
}

// historyGap is the silence after which an earlier message is no longer "just now".
const historyGap = 3 * time.Hour

// historySentAt marks when a conversation in the history started, so a question
// from days ago is not answered as if it came just now. Only user messages carry
// it: the model would copy it from its own.
func historySentAt(createdAt int64, now time.Time) string {
	sent := time.UnixMilli(createdAt)
	if now.Sub(sent) < historyGap {
		return ""
	}
	return "[sent " + sent.In(composer.JakartaLocation).Format("2006-01-02 15:04") + " WIB]\n"
}

func attributedHistoryText(req TurnRequest, sender string, role ai.Role, text string) string {
	if !req.ToolContext.IsGroup || role != ai.RoleUser {
		return text
	}
	name := ""
	if req.SenderJID == sender && req.Turn.Profile != nil {
		name = strings.TrimSpace(req.Turn.Profile.PushName)
	}
	if name == "" {
		for _, line := range req.Turn.Recent {
			if line.SenderJID != sender {
				continue
			}
			if trimmed := strings.TrimSpace(line.Name); trimmed != "" {
				name = trimmed
			}
		}
	}
	if name == "" {
		return attributedText(true, sender, role, text)
	}
	return attributedText(true, sender, role, fmt.Sprintf("[display name %q]\n%s", name, text))
}

// turnPrompt overlays the per-turn context on a COPY of the shared base
// prompt. Engine.Prompt keeps the cached persona/base fields; the copy carries
// only this turn's speaker profile, affinity and quoted attribution, plus the
// live operator names resolved fresh from the config manager.
func (e *Engine) turnPrompt(req TurnRequest) composer.ComposeInput {
	prompt := e.PromptWithLiveNames()
	prompt.CurrentSpeakerJID = req.SenderJID
	prompt.Group = req.ToolContext.IsGroup
	if req.Turn.Profile != nil {
		prompt.CurrentSpeakerName = req.Turn.Profile.PushName
	}
	prompt.Profile = req.Turn.Profile
	prompt.Affinity = req.Turn.Affinity
	prompt.Reply = replyBlockInput(req.Turn.Quoted)
	prompt.Actions = req.Turn.Actions
	prompt.LatestMedia = req.Turn.LatestMedia
	prompt.Results = req.Turn.Results
	prompt.Recent = req.Turn.Recent
	prompt.Access = req.Turn.Access
	prompt.GroupFacts = req.Turn.GroupFacts
	prompt.Mentioned = req.Turn.Mentioned
	prompt.Facts = req.Turn.Facts
	prompt.Capabilities = req.Turn.CapabilityGuide
	prompt.OfflineReason = req.OfflineReason
	prompt.OfflineSince = req.OfflineSince
	return prompt
}

// PromptWithLiveNames returns a copy of the base prompt with the operator names
// re-resolved from the live config snapshot (v1 promptBuilder.js:353-355:
// botFullName = botname || botfullname || "Rhinzero"; nickname/ownername read
// live). The shared Engine.Prompt is never mutated, so concurrent turns cannot
// bleed one reload's names into another. With no manager the captured base
// names stand (nil-safe).
func (e *Engine) PromptWithLiveNames() composer.ComposeInput {
	prompt := e.Prompt
	if e.ConfigMgr == nil {
		return prompt
	}
	snap := e.ConfigMgr.Snapshot()
	if snap == nil {
		return prompt
	}
	prompt.BotFullName = snap.BotName
	if prompt.BotFullName == "" {
		prompt.BotFullName = snap.BotFullName
	}
	prompt.BotNickname = snap.BotNickname
	prompt.OwnerName = snap.OwnerName
	return prompt
}

// replyBlockInput maps the per-turn Quoted context onto the composer's reply
// block, or nil when the turn is not a reply.
func replyBlockInput(q *QuotedContext) *composer.ReplyContextInput {
	if q == nil {
		return nil
	}
	return &composer.ReplyContextInput{
		SenderName:         q.SenderName,
		SenderTag:          q.SenderTag,
		IsBot:              q.IsBot,
		IsCurrentSpeaker:   q.IsCurrentSpeaker,
		ContentUnavailable: q.ContentUnavailable,
		Text:               q.Text,
		MediaType:          q.MediaType,
		MediaOrigin:        q.MediaOrigin,
		Forwarded:          q.Forwarded,
		Meta:               q.QuotedMediaMeta,
		Action:             q.Action,
		Result:             q.Result,
	}
}

// normalizeStoredRole maps a persisted role onto the OpenAI-compatible set.
// v1 wrote assistant turns as "model" (rhinService.js:346); anything unknown
// falls back to user so a provider never receives an invalid role.
func normalizeStoredRole(role string) ai.Role {
	// Exact canonical fastpath: stored roles are written lowercase by this
	// engine and by v1 ("model"), so an exact match needs no trim/lower scan.
	// Anything else keeps the original Unicode normalization below.
	switch role {
	case "system":
		return ai.RoleSystem
	case "user":
		return ai.RoleUser
	case "assistant", "model":
		return ai.RoleAssistant
	case "tool":
		return ai.RoleTool
	}
	switch ai.Role(strings.ToLower(strings.TrimSpace(role))) {
	case ai.RoleSystem:
		return ai.RoleSystem
	case ai.RoleAssistant, "model":
		return ai.RoleAssistant
	case ai.RoleTool:
		return ai.RoleTool
	default:
		return ai.RoleUser
	}
}

func toolMessage(call ai.ToolCall, result ai.ToolResult) ai.Message {
	content := result.Content
	if result.IsError && !strings.HasPrefix(content, "Tool failed:") {
		content = "Tool failed: " + content
	}
	return ai.Message{Role: ai.RoleTool, ToolCallID: call.ID, Name: call.Name, Text: content}
}

// toolImageCarryMarker identifies the transient user-role message that carries
// image bytes a tool produced. It is a protocol carrier, not user speech.
const toolImageCarryMarker = "[ATTACHED TOOL IMAGE]"

const toolImageCarryText = toolImageCarryMarker + " The image from the tool result above is attached here so you can look at it directly. It is a profile avatar, not proof of identity; describe only what is actually visible. Never claim details you cannot see."

// isToolImageCarry reports whether m is the transient image carrier that follows
// a tool result. Old carriers are pruned like the tool exchange they belong to.
func isToolImageCarry(m ai.Message) bool {
	return m.Role == ai.RoleUser && len(m.ImageInputs) > 0 && strings.HasPrefix(m.Text, toolImageCarryMarker)
}

// withArtifactFacts widens the frozen base turn facts ONLY by the artifact kinds
// this turn actually produced: a produced url exposes URL consumers, a produced
// media kind exposes media consumers of that kind. Roles, consent, quota and
// config are never changed here.
func withArtifactFacts(base ai.ToolContext, reg *ai.ArtifactRegistry, chat, sender string, at time.Time) ai.ToolContext {
	if reg == nil {
		return base
	}
	tc := base
	tc.ArtifactKinds = nil
	for _, in := range reg.Unused(chat, sender, at) {
		tc.ArtifactKinds = append(tc.ArtifactKinds, string(in.Kind))
		switch in.Kind {
		case ai.ArtifactURL:
			tc.HasURL = true
		case ai.ArtifactImage, ai.ArtifactVideo, ai.ArtifactAudio, ai.ArtifactDocument, ai.ArtifactSticker:
			tc.HasMedia = true
			// Preserve an inbound trusted media kind; only fall back to the
			// produced kind when the turn started without media.
			if !base.HasMedia {
				tc.MediaKind = string(in.Kind)
			}
		}
	}
	return tc
}

// unusedArtifactIDs snapshots the handles the model can currently consume, so
// the artifacts a stage newly issues can be told apart from earlier leftovers.
func unusedArtifactIDs(reg *ai.ArtifactRegistry, chat, sender string, at time.Time) map[string]bool {
	infos := reg.Unused(chat, sender, at)
	if len(infos) == 0 {
		return nil
	}
	ids := make(map[string]bool, len(infos))
	for _, in := range infos {
		ids[in.ID] = true
	}
	return ids
}

// hasFreshChainableMedia reports whether the stage that just ran produced a NEW
// image/video handle. Only that opens the automatic handoff round: they feed
// sticker/meme/edit/download consumers. A leftover artifact from an earlier
// stage, or a sticker/audio output, never does; text/URL handles keep the
// explicit continue opt-in so ordinary research adds no provider call.
func hasFreshChainableMedia(reg *ai.ArtifactRegistry, before map[string]bool, chat, sender string, at time.Time) bool {
	for _, in := range reg.Unused(chat, sender, at) {
		if before[in.ID] {
			continue
		}
		if in.Kind == ai.ArtifactImage || in.Kind == ai.ArtifactVideo {
			return true
		}
	}
	return false
}

// toolMessageWithArtifacts appends the opaque, model-safe handle list to a tool
// result so the model can reference a produced value by id in the same batch or
// a following round. Only id/kind/bounded summary are exposed — never a URL,
// path or bytes.
func toolMessageWithArtifacts(call ai.ToolCall, result ai.ToolResult, infos []ai.ArtifactInfo) ai.Message {
	m := toolMessage(call, result)
	if len(infos) == 0 {
		return m
	}
	var b strings.Builder
	b.WriteString(m.Text)
	b.WriteString("\n\n[SINGLE-USE RESULTS — each handle is single-use; consume once by calling a compatible tool with the shown ref, never a URL/path]")
	for _, in := range infos {
		b.WriteString("\n- ref \"artifact:")
		b.WriteString(in.ID)
		b.WriteString("\" (")
		b.WriteString(string(in.Kind))
		if s := summarizeArtifact(in.Summary); s != "" {
			b.WriteString(": ")
			b.WriteString(s)
		}
		b.WriteString(")")
	}
	m.Text = b.String()
	return m
}

// summarizeArtifact bounds an exposed summary to one short line.
func summarizeArtifact(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 120 {
		return string(r[:120])
	}
	return s
}

func formatEvidence(name string, result ai.ToolResult) string {
	if result.IsError {
		return "[TOOL FAILED: " + name + "]\n" + result.Content
	}
	return "[TOOL RESULT: " + name + "]\n" + result.Content
}

// applyExecError folds a tool execution error into its result without losing a
// safe failure message the tool already produced (e.g. a permission reason or
// an authored hint). Only an empty result falls back to a generic line; the raw
// error cause never becomes model evidence because it may carry SQL or keys.
func applyExecError(result ai.ToolResult, execErr error) ai.ToolResult {
	if execErr == nil {
		return result
	}
	if strings.TrimSpace(result.Content) == "" {
		result.Content = "tool execution failed"
	}
	result.IsError = true
	return result
}

// denialCorrectiveLine is appended to the registry's safe rejection reason so
// the model knows an identical retry cannot succeed.
const denialCorrectiveLine = "Do not call this tool again on this turn; use an offered tool or answer the user directly."

// denialNoWorkHint is the only user-facing text after a rejected-call loop when
// nothing was delivered; the caller refunds this turn's AI lease.
const denialNoWorkHint = "aksi yang diminta nggak tersedia buat pesan ini, jadi belum ada yang dijalankan. coba kirim ulang dengan media atau izin yang sesuai."

// denialAfterDeliveryHint is the truthful message when an earlier stage in the
// same turn already delivered its result: no refund, no replay.
const denialAfterDeliveryHint = "hasil sebelumnya sudah dikirim; aksi lanjutan yang diminta nggak tersedia, jadi cuma hasil itu yang dijalankan."

// awaitingInputNote is the neutral history line for a stage that already asked
// the user and waits for a tap. It records that something is pending and never
// claims the awaited action was executed.
const awaitingInputNote = "menunggu konfirmasi atau pilihan user; aksi belum dijalankan."

// toolPreambleMaxRunes bounds the waiting line taken from the planning
// response. A longer plan is a full answer, not an acknowledgement, so it is
// dropped instead of clipped into something misleading.
const toolPreambleMaxRunes = 240

// toolPreamble derives the one waiting line sent before the first tool call.
// It is the model's own planning sentence; blank, oversize or tool-syntax text
// yields no line at all. V1 never fabricated a preamble, and a canned line
// would fire on every quick tool (time, pickers) as noise.
func toolPreamble(planningText string) string {
	text := SanitizeFinalReply(planningText)
	if text == "" || looksLikeInvalidToolHandoff(text) || len([]rune(text)) > toolPreambleMaxRunes {
		return ""
	}
	return text
}

// correctiveDenialResult keeps the registry's safe reason (owner-only, media
// required, ...) and adds the one deterministic retry instruction.
func correctiveDenialResult(result ai.ToolResult) ai.ToolResult {
	reason := strings.TrimSpace(result.Content)
	if reason == "" {
		reason = "tool call rejected"
	}
	result.Content = reason + " " + denialCorrectiveLine
	result.IsError = true
	return result
}

// denialTurnResult ends a turn whose denied/unknown call repeated. With nothing
// delivered it is a no-work hint (refund); after a committed delivery it is a
// normal text reply that preserves the child and never replays it.
func denialTurnResult(delivered bool, toolRounds, toolsInvoked int, usage ai.TokenUsage) TurnResult {
	if delivered {
		return TurnResult{
			Text: denialAfterDeliveryHint, ToolRounds: toolRounds,
			ToolsInvoked: toolsInvoked, Usage: usage, Path: ai.PathToolPlanning,
		}
	}
	return TurnResult{
		Terminal: true, NoWork: true, Text: denialNoWorkHint, ToolRounds: toolRounds,
		ToolsInvoked: toolsInvoked, Usage: usage, Path: ai.PathToolPlanning,
	}
}

// webFetchUnreadNote makes a skipped/partial forced fetch explicit instead of
// letting synthesis imply every user URL was read.
func webFetchUnreadNote(reason string, urls []string) string {
	if len(urls) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[WEB_FETCH RECOVERY]\n")
	b.WriteString(reason)
	b.WriteString(":\n")
	for i, u := range urls {
		if i >= 8 {
			b.WriteString("- ...\n")
			break
		}
		b.WriteString("- ")
		b.WriteString(u)
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func addUsage(a, b ai.TokenUsage) ai.TokenUsage {
	return ai.TokenUsage{
		InputTokens:  a.InputTokens + b.InputTokens,
		OutputTokens: a.OutputTokens + b.OutputTokens,
		TotalTokens:  a.TotalTokens + b.TotalTokens,
	}
}

// hasURLResultRef reports whether the requester holds at least one live durable
// result reference with a usable public URL, which widens the offered URL
// consumers (the bridge still resolves the exact ref and re-checks scope).
func hasURLResultRef(refs []composer.ResultRefInput) bool {
	for _, r := range refs {
		if strings.TrimSpace(r.SourceURL) != "" {
			return true
		}
	}
	return false
}

var (
	toolJSONRe     = regexp.MustCompile(`(?is)\{\s*"tool_calls"\s*:\s*\[[\s\S]*?\]\s*\}`)
	functionJSONRe = regexp.MustCompile(`(?is)\{\s*"name"\s*:\s*"[^"]+"\s*,\s*"arguments"\s*:\s*\{[^{}]*\}\s*\}`)
	toolCallTagRe  = regexp.MustCompile(`(?is)<tool_call\b[^>]*>[\s\S]*?</tool_call\s*>`)
	toolSyntaxRe   = regexp.MustCompile("(?is)" + "```" + `(?:json)?\s*\{\s*"(?:tool_calls|name)"[\s\S]*?` + "```" + `|\bto=functions\.[\w.-]+`)
	spaceLinesRe   = regexp.MustCompile(`\n{3,}`)
	codeSpanRe     = regexp.MustCompile("(?s)```[^`]*```|`[^`\n]*`")
	thinkingRe     = regexp.MustCompile(`(?is)<\s*(?:think|thinking|reasoning|analysis|scratchpad)\s*>[\s\S]*?<\s*/\s*(?:think|thinking|reasoning|analysis|scratchpad)\s*>|<\|\s*(?:reasoning|thinking|analysis|scratchpad)\b[^|]*\|>[\s\S]*?<\|\s*end[^|]*\|>`)
	dashRe         = regexp.MustCompile(`[ \t]*—[ \t]*|[ \t]+–[ \t]+`)
	lineDashRe     = regexp.MustCompile(`(?m)^([ \t]*)[—–][ \t]*`)
	rangeDashRe    = regexp.MustCompile(`–`)
	lastPeriodRe   = regexp.MustCompile(`([^.\s])\.\s*$`)
	headingRe      = regexp.MustCompile(`(?m)^#{1,6}\s+`)
	boldRe         = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	htmlBlockRe    = regexp.MustCompile(`(?i)</?(?:table|thead|tbody|tfoot|tr|td|th|figure|figcaption|div|span|p|br|hr|ul|ol|li|section|article|main|header|footer|nav|aside)\b[^>]*>`)
	knownToolRe    = regexp.MustCompile(`(?i)\b(?:web_search|web_fetch|time_current_time|get_time_wib|anime_search|anime_manga_lookup|search_lyrics|checklist|get_user_stats|get_profile_photo)\b`)
)

// SanitizeFinalReply contains leaked raw tool-call structures and normalizes
// Markdown bold to WhatsApp's single-asterisk convention (v1 responseFormatting).
func SanitizeFinalReply(text string) string {
	// Strip whole reasoning envelopes before code protection: reasoning may itself contain code.
	text = strings.TrimSpace(thinkingRe.ReplaceAllString(text, " "))
	indices := codeSpanRe.FindAllStringIndex(text, -1)
	if len(indices) > 0 {
		var out strings.Builder
		last := 0
		for _, index := range indices {
			out.WriteString(sanitizeFinalProse(text[last:index[0]]))
			block := text[index[0]:index[1]]
			if !fencedToolHandoff(block) {
				out.WriteString(block)
			}
			last = index[1]
		}
		out.WriteString(sanitizeFinalProse(text[last:]))
		return typeLikeChat(strings.TrimSpace(spaceLinesRe.ReplaceAllString(out.String(), "\n\n")))
	}
	return typeLikeChat(strings.TrimSpace(sanitizeFinalProse(text)))
}

// typeLikeChat drops the closing period, which reads cold in a chat.
func typeLikeChat(text string) string { return lastPeriodRe.ReplaceAllString(text, "$1") }

func fencedToolHandoff(block string) bool {
	if !strings.HasPrefix(block, "```") {
		return false
	}
	content := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(block, "```"), "```"))
	if line, rest, ok := strings.Cut(content, "\n"); ok && !strings.HasPrefix(line, "{") {
		content = strings.TrimSpace(rest)
	}
	return looksLikeInvalidToolHandoff(content) && (strings.Contains(content, `"tool_calls"`) ||
		strings.Contains(content, "<tool_call") || strings.Contains(content, "to=functions.") || knownToolRe.MatchString(content))
}

func sanitizeFinalProse(text string) string {
	text = thinkingRe.ReplaceAllString(text, " ")
	text = toolCallTagRe.ReplaceAllString(text, " ")
	text = toolJSONRe.ReplaceAllString(text, " ")
	if knownToolRe.MatchString(text) {
		text = functionJSONRe.ReplaceAllString(text, " ")
	}
	text = toolSyntaxRe.ReplaceAllString(text, " ")
	text = htmlBlockRe.ReplaceAllString(text, "\n")
	text = html.UnescapeString(text)
	text = headingRe.ReplaceAllString(text, "")
	text = boldRe.ReplaceAllString(text, "*$1*")
	// Models keep writing dashes whatever the prompt says; nobody types them here.
	text = lineDashRe.ReplaceAllString(text, "$1- ")
	text = dashRe.ReplaceAllString(text, ", ")
	text = rangeDashRe.ReplaceAllString(text, "-")
	text = spaceLinesRe.ReplaceAllString(text, "\n\n")
	return text
}

func looksLikeInvalidToolHandoff(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasPrefix(text, "{") && (strings.Contains(text, `"tool_calls"`) || strings.Contains(text, `"name"`) && strings.Contains(text, `"arguments"`)) || strings.Contains(text, "<tool_call") || strings.Contains(text, "to=functions.")
}
