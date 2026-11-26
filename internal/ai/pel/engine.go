// Package pel runs the Plan-Evidence Loop (v1 services/ai/webTools.js +
// pelEvidence.js + pelRecovery.js), owns turn persistence/accounting, and
// contains leaked tool-call syntax before the final reply reaches the caller.
package pel

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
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
	// OfflineReason/OfflineSince fill the offline persona placeholders when
	// Offline is true (v1 promptData.offlineReason/offlineSince).
	OfflineReason string
	OfflineSince  string
	ForcePEL      bool // default false follows Env.PELEnabled; tests/callers may force

	// Turn carries per-turn prompt context (speaker profile, affinity, quoted
	// attribution). The engine overlays it on a COPY of Engine.Prompt for every
	// path — the shared base prompt is never mutated, so concurrent turns
	// cannot bleed one user's context into another's.
	Turn TurnContext
}

// TurnContext is the immutable per-turn prompt overlay built by the caller
// (commands/ai_cmds.go) from the live envelope, sender profile and affinity.
// Group turns must leave Profile.Plan/Credits empty — the composer's
// BuildSelfProfileBlock drops them by construction when IsGroup is set.
type TurnContext struct {
	Profile  *composer.ProfileBlockInput
	Affinity *composer.AffinityBlockInput
	// Quoted is the replied-to bubble, attributed as UNTRUSTED context (never
	// system instructions). Nil when the turn is not a reply.
	Quoted *QuotedContext
}

// QuotedContext is one replied-to bubble for prompt attribution.
type QuotedContext struct {
	SenderName string
	SenderTag  string
	IsBot      bool
	Text       string
	MediaType  string
	// MediaOrigin/Forwarded/QuotedMediaMeta come from the normalized envelope;
	// the composer renders them as untrusted reference metadata.
	MediaOrigin     string
	Forwarded       bool
	QuotedMediaMeta composer.QuotedMediaMeta
}

// TurnResult is one completed response, with audit-friendly metadata.
type TurnResult struct {
	Text         string
	ToolRounds   int
	ToolsInvoked int
	Evidence     composer.EvidenceSummary
	Path         ai.PromptPath
	Usage        ai.TokenUsage
}

// RunTurn generates and preserves history; the caller accounts only after delivery acceptance.
func (e *Engine) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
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
	req.ToolContext.UserText = req.Text

	turnCtx := ctx
	cancel := func() {}
	if e.Config.TurnBudget > 0 {
		turnCtx, cancel = context.WithTimeout(ctx, e.Config.TurnBudget)
	}
	defer cancel()

	// Load previous chat history, persist the user turn, and add the new
	// message to the in-memory request context. A failed generation still
	// keeps the user's message for recovery on the next turn.
	rows, err := e.DB.ListAIMessages(turnCtx, req.ChatJID, 0)
	if err != nil {
		return TurnResult{}, fmt.Errorf("pel: load history: %w", err)
	}
	history := make([]ai.Message, 0, len(rows)+1)
	for _, row := range rows {
		// v1 stored assistant turns with role "model" (rhinService.js:346);
		// normalize to the OpenAI-compatible role at the read boundary so the
		// provider never receives an unknown role. The stored row is left
		// untouched (no destructive rewrite).
		history = append(history, ai.Message{Role: normalizeStoredRole(row.Role), Text: row.Content})
	}
	userMsg := ai.Message{Role: ai.RoleUser, Text: req.Text, ImageInputs: req.Images}
	if err := e.DB.AppendAIMessage(turnCtx, req.ChatJID, req.SenderJID, string(ai.RoleUser), req.Text, int64(compaction.EstimateTokens(req.Text))); err != nil {
		return TurnResult{}, fmt.Errorf("pel: persist user message: %w", err)
	}
	history = append(history, userMsg)

	short := len(req.Images) == 0 && tools.IsShortReply(req.Text)
	useDirect := req.Offline || short || (!e.Config.PELEnabled && !req.ForcePEL)
	if useDirect {
		// Short casual pings and PEL-disabled turns: tool-free direct reply.
		// Offline (owner AFK) turns use the offline prompt path. Both run on
		// the cheap/fast tier (v1 shortReplyMode + promptMode=offline).
		path := ai.PathDirectDefault
		tier := ai.TierMain
		switch {
		case req.Offline:
			path, tier = ai.PathDirectOffline, ai.TierFast
		case short:
			tier = ai.TierFast
		}
		return e.runDirect(turnCtx, req, history, path, tier, now)
	}
	return e.runPEL(turnCtx, req, history, now)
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
	if err := e.persistCompletion(ctx, req, text, now); err != nil {
		return TurnResult{}, err
	}
	return TurnResult{Text: text, Path: path, Usage: resp.Usage}, nil
}

func (e *Engine) runPEL(ctx context.Context, req TurnRequest, history []ai.Message, now func() time.Time) (TurnResult, error) {
	maxRounds := e.Config.MaxToolRounds
	if maxRounds <= 0 {
		maxRounds = 15
	}
	maxSearch := e.Config.PELMaxSearch
	if maxSearch <= 0 {
		maxSearch = 5
	}
	maxFetch := e.Config.PELMaxFetch
	if maxFetch <= 0 {
		maxFetch = 6
	}

	state := tools.NewTurnState()
	plan := e.turnPrompt(req)
	plan.Path = ai.PathToolPlanning
	plan.Now = now
	system, err := composer.Compose(plan)
	if err != nil {
		return TurnResult{}, fmt.Errorf("pel: compose planning prompt: %w", err)
	}
	messages := append(append([]ai.Message{}, system...), history...)
	available := e.Tools.AvailableTools(req.ToolContext)
	var runs []composer.ToolRun
	var evidenceParts []string
	var totals ai.TokenUsage
	searchCalls, fetchCalls := 0, 0
	toolRounds, toolsInvoked := 0, 0
	recoveryUsed := false
	var lastText string

	for toolRounds < maxRounds {
		if err := ctx.Err(); err != nil {
			return TurnResult{}, fmt.Errorf("pel: turn budget exhausted: %w", err)
		}
		resp, err := e.Provider.Complete(ctx, ai.ChatRequest{
			Tier:      ai.TierFast,
			Messages:  messages,
			Tools:     available,
			MaxTokens: e.Config.MaxTokens,
		})
		if err != nil {
			return TurnResult{}, fmt.Errorf("pel: planning completion: %w", err)
		}
		totals = addUsage(totals, resp.Usage)
		lastText = resp.Text
		if len(resp.ToolCalls) == 0 {
			// Recovery once when a model prints tool syntax instead of
			// structured calls; never pass that output to the user.
			if !recoveryUsed && looksLikeInvalidToolHandoff(resp.Text) {
				recoveryUsed = true
				messages = append(messages,
					ai.Message{Role: ai.RoleAssistant, Text: resp.Text},
					ai.Message{Role: ai.RoleUser, Text: "That was plain text, not a tool call. Either call one advertised tool using the structured tool interface, or answer the user directly. Do not print tool JSON or tool syntax."},
				)
				toolRounds++
				continue
			}
			break
		}

		toolRounds++
		messages = append(messages, ai.Message{Role: ai.RoleAssistant, Text: resp.Text, ToolCalls: resp.ToolCalls})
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
			result, execErr := e.Tools.ExecuteCall(ctx, req.ToolContext, state, call)
			if execErr != nil {
				result = ai.ToolResult{Content: execErr.Error(), IsError: true}
			}
			messages = append(messages, toolMessage(call, result))
			toolsInvoked++
			runs = append(runs, composer.ToolRun{Name: call.Name, OK: !result.IsError && execErr == nil, ResponseChar: len(result.Content)})
			evidenceParts = append(evidenceParts, formatEvidence(call.Name, result))
		}
	}

	ev := composer.EvidenceSummary{Runs: runs}
	var final string
	if toolsInvoked == 0 {
		final = SanitizeFinalReply(lastText)
	} else {
		final, err = e.synthesize(ctx, req, history, evidenceParts, ev, totals, now)
		if err != nil {
			return TurnResult{}, err
		}
		// Synthesis usage is included in the result, not double-recorded.
		// (Usage/cost accounting is outside this task; RecordAITurn is the
		// sole XP/count writer below.)
	}
	if final == "" {
		// An empty final answer is an ACTUAL provider failure on every path:
		// never persist a canned apology and never account the turn.
		return TurnResult{}, fmt.Errorf("%w (synthesis)", ErrEmptyCompletion)
	}
	if err := e.persistCompletion(ctx, req, final, now); err != nil {
		return TurnResult{}, err
	}
	return TurnResult{
		Text: final, ToolRounds: toolRounds, ToolsInvoked: toolsInvoked,
		Evidence: ev, Path: ai.PathFinalSynthesis, Usage: totals,
	}, nil
}

func (e *Engine) synthesize(ctx context.Context, req TurnRequest, history []ai.Message, evidenceParts []string, ev composer.EvidenceSummary, totals ai.TokenUsage, now func() time.Time) (string, error) {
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
		return "", fmt.Errorf("pel: compose synthesis prompt: %w", err)
	}
	// v1 keeps a short tail of the conversation (webTools.js:2735-2752: drop
	// tool blobs, keep the last 6 messages with a strong packet, else 10) so
	// the model retains intent and pronouns. history is this chat's own rows
	// including the current user turn (which carries the vision inputs), so no
	// cross-chat context can leak and the image still reaches synthesis.
	msgs := append([]ai.Message{}, system...)
	msgs = append(msgs, synthesisTail(history)...)
	if strings.TrimSpace(packet) != "" {
		msgs = append(msgs, composer.FinalEvidenceMessage(packet))
	}
	resp, err := e.Provider.Complete(ctx, ai.ChatRequest{
		Tier:      ai.TierMain,
		Messages:  msgs,
		MaxTokens: e.Config.MaxTokens,
	})
	if err != nil {
		return "", fmt.Errorf("pel: synthesis completion: %w", err)
	}
	return SanitizeFinalReply(resp.Text), nil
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

func (e *Engine) persistCompletion(ctx context.Context, req TurnRequest, text string, now func() time.Time) error {
	if err := e.DB.AppendAIMessage(ctx, req.ChatJID, req.SenderJID, string(ai.RoleAssistant), text, int64(compaction.EstimateTokens(text))); err != nil {
		return fmt.Errorf("pel: persist assistant message: %w", err)
	}
	if err := e.compactHistory(ctx, req, now); err != nil {
		return err
	}
	return nil
}

func (e *Engine) compactHistory(ctx context.Context, req TurnRequest, now func() time.Time) error {
	rows, err := e.DB.ListAIMessages(ctx, req.ChatJID, 0)
	if err != nil {
		return fmt.Errorf("pel: reload history for compaction: %w", err)
	}
	history := make([]ai.Message, 0, len(rows))
	for _, row := range rows {
		history = append(history, ai.Message{Role: normalizeStoredRole(row.Role), Text: row.Content})
	}
	plan := compaction.PlanCompaction(history, compaction.Config{})
	if plan.Action == compaction.ActionNone {
		return nil
	}
	var summarize compaction.SummarizeFunc
	if plan.Action == compaction.ActionSummarize {
		summarize = func(ctx context.Context, old []ai.Message) (string, error) {
			var b strings.Builder
			for _, m := range old {
				fmt.Fprintf(&b, "%s: %s\n", m.Role, m.Text)
			}
			resp, err := e.Provider.Complete(ctx, ai.ChatRequest{
				Tier: ai.TierFast,
				Messages: []ai.Message{
					{Role: ai.RoleSystem, Text: "Summarize this conversation faithfully. Preserve explicit facts and preferences; do not invent."},
					{Role: ai.RoleUser, Text: b.String()},
				},
				MaxTokens: 1200,
			})
			if err != nil {
				return "", err
			}
			return resp.Text, nil
		}
	}
	compacted := compaction.Apply(ctx, history, plan, summarize)
	var summary string
	if len(compacted) > 0 && strings.HasPrefix(compacted[0].Text, compaction.SummaryMarker) {
		summary = compacted[0].Text
		compacted = compacted[1:]
	}
	retained := make([]store.AIMessage, 0, len(compacted))
	for _, m := range compacted {
		retained = append(retained, store.AIMessage{
			ChatJID: req.ChatJID, SenderJID: req.SenderJID,
			Role: string(m.Role), Content: m.Text,
			TokenEst:  int64(compaction.EstimateTokens(m.Text)),
			CreatedAt: now().UnixMilli(),
		})
	}
	if err := e.DB.ReplaceCompactedHistory(ctx, req.ChatJID, summary, retained); err != nil {
		return fmt.Errorf("pel: persist compaction: %w", err)
	}
	return nil
}

// turnPrompt overlays the per-turn context on a COPY of the shared base
// prompt. Engine.Prompt keeps the cached persona/base fields; the copy carries
// only this turn's speaker profile, affinity and quoted attribution, plus the
// live operator names resolved fresh from the config manager.
func (e *Engine) turnPrompt(req TurnRequest) composer.ComposeInput {
	prompt := e.PromptWithLiveNames()
	prompt.Profile = req.Turn.Profile
	prompt.Affinity = req.Turn.Affinity
	prompt.Reply = replyBlockInput(req.Turn.Quoted)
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
		SenderName:  q.SenderName,
		SenderTag:   q.SenderTag,
		IsBot:       q.IsBot,
		Text:        q.Text,
		MediaType:   q.MediaType,
		MediaOrigin: q.MediaOrigin,
		Forwarded:   q.Forwarded,
		Meta:        q.QuotedMediaMeta,
	}
}

// normalizeStoredRole maps a persisted role onto the OpenAI-compatible set.
// v1 wrote assistant turns as "model" (rhinService.js:346); anything unknown
// falls back to user so a provider never receives an invalid role.
func normalizeStoredRole(role string) ai.Role {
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

func formatEvidence(name string, result ai.ToolResult) string {
	if result.IsError {
		return "[TOOL FAILED: " + name + "]\n" + result.Content
	}
	return "[TOOL RESULT: " + name + "]\n" + result.Content
}

func addUsage(a, b ai.TokenUsage) ai.TokenUsage {
	return ai.TokenUsage{
		InputTokens:  a.InputTokens + b.InputTokens,
		OutputTokens: a.OutputTokens + b.OutputTokens,
		TotalTokens:  a.TotalTokens + b.TotalTokens,
	}
}

var (
	toolJSONRe     = regexp.MustCompile(`(?is)\{\s*"tool_calls"\s*:\s*\[[\s\S]*?\]\s*\}`)
	functionJSONRe = regexp.MustCompile(`(?is)\{\s*"name"\s*:\s*"[^"]+"\s*,\s*"arguments"\s*:\s*\{[^{}]*\}\s*\}`)
	toolCallTagRe  = regexp.MustCompile(`(?is)<tool_call\b[^>]*>[\s\S]*?</tool_call\s*>`)
	toolSyntaxRe   = regexp.MustCompile("(?is)" + "```" + `(?:json)?\s*\{\s*"(?:tool_calls|name)"[\s\S]*?` + "```" + `|\bto=functions\.[\w.-]+`)
	spaceLinesRe   = regexp.MustCompile(`\n{3,}`)
)

// SanitizeFinalReply contains leaked raw tool-call structures and normalizes
// Markdown bold to WhatsApp's single-asterisk convention (v1 responseFormatting).
func SanitizeFinalReply(text string) string {
	text = strings.TrimSpace(text)
	text = toolCallTagRe.ReplaceAllString(text, " ")
	text = toolJSONRe.ReplaceAllString(text, " ")
	text = functionJSONRe.ReplaceAllString(text, " ")
	text = toolSyntaxRe.ReplaceAllString(text, " ")
	text = strings.ReplaceAll(text, "**", "*")
	text = spaceLinesRe.ReplaceAllString(text, "\n\n")
	return strings.TrimSpace(text)
}

func looksLikeInvalidToolHandoff(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasPrefix(text, "{") && (strings.Contains(text, `"tool_calls"`) || strings.Contains(text, `"name"`) && strings.Contains(text, `"arguments"`)) || strings.Contains(text, "<tool_call") || strings.Contains(text, "to=functions.")
}
