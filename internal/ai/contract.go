// Package ai holds the foundational AI contracts shared by the provider
// adapters (M3.1), tool registry (M3.2), router (M3.3) and composer (M3.4+).
// Pure data + interfaces only — no network, no side effects.
package ai

import (
	"context"
	"encoding/json"
	"time"
)

// Role is a chat message role (OpenAI-style set).
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// MediaPart is one inline media attachment on a user message (vision input).
type MediaPart struct {
	MimeType string `json:"mimeType,omitempty"`
	Data     []byte `json:"data,omitempty"` // raw bytes; URL-based inputs carry Data==nil and URL!=""
	URL      string `json:"url,omitempty"`
}

// ToolCall is a model-emitted tool invocation (or a caller's record of one).
type ToolCall struct {
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// Message is one turn in a chat conversation. Text is the only required field;
// tool-result messages set Role=RoleTool plus ToolCallID/Name.
type Message struct {
	Role        Role        `json:"role"`
	Text        string      `json:"text"`
	ImageInputs []MediaPart `json:"imageInputs,omitempty"`
	ToolCalls   []ToolCall  `json:"toolCalls,omitempty"`
	ToolCallID  string      `json:"toolCallId,omitempty"`
	Name        string      `json:"name,omitempty"`
}

// ModelTier classifies a model by the job it serves. A provider may map
// several tiers to the same underlying model.
type ModelTier int

const (
	TierMain      ModelTier = iota // default conversational model
	TierFast                       // cheap/fast (tool rounds, compaction)
	TierFallback                   // last-resort availability model
	TierVision                     // image understanding
	TierSearch                     // web search backend
	TierWebFetch                   // web fetch/crawl backend
	TierImageEdit                  // image generation/editing
)

// ChatRequest is one completion request. Tools, when non-empty, are offered
// to the model for function calling.
type ChatRequest struct {
	Model       string        `json:"model,omitempty"`
	Tier        ModelTier     `json:"tier,omitempty"`
	Messages    []Message     `json:"messages"`
	MaxTokens   int           `json:"maxTokens,omitempty"`
	Temperature float64       `json:"temperature,omitempty"`
	Tools       []ToolSpec    `json:"tools,omitempty"`
	Timeout     time.Duration `json:"timeout,omitempty"`
	// FallbackTiers overrides the default chat model chain. Nil uses the tier's
	// initial-turn chain; a non-nil empty slice pins the requested model.
	FallbackTiers []ModelTier `json:"-"`
	MaxAttempts   int         `json:"-"` // per model: default/cap 3; PEL handoff/recovery/synthesis use 2
}

// TokenUsage reports billed usage from a completion.
type TokenUsage struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
	TotalTokens  int `json:"totalTokens"`
}

// ChatResponse is one completion result.
type ChatResponse struct {
	Text         string     `json:"text"`
	FinishReason string     `json:"finishReason,omitempty"` // stop | tool_calls | length | error
	ToolCalls    []ToolCall `json:"toolCalls,omitempty"`
	Usage        TokenUsage `json:"usage"`
	Model        string     `json:"model,omitempty"` // successful request alias, required for phase pinning
}

// Provider is a chat-completion backend.
type Provider interface {
	Complete(ctx context.Context, req ChatRequest) (ChatResponse, error)
}

// ImageEditRequest describes one image edit/generation job.
type ImageEditRequest struct {
	Prompt     string                  `json:"prompt"`
	Image      MediaPart               `json:"image,omitempty"` // empty = generate from prompt
	Preset     string                  `json:"preset,omitempty"`
	Generation *ImageGenerationOptions `json:"generation,omitempty"` // per-request overlay; nil preserves env defaults
}

// ImageEditResponse returns the produced image bytes.
type ImageEditResponse struct {
	Data     []byte `json:"data"`
	MimeType string `json:"mimeType"`
}

// ImageEditProvider is an image generation/editing backend.
type ImageEditProvider interface {
	EditImage(ctx context.Context, req ImageEditRequest) (ImageEditResponse, error)
}

// TranscribeProvider turns one audio file into text.
type TranscribeProvider interface {
	Transcribe(ctx context.Context, audio []byte) (string, error)
}

// ToolSpec declares a tool to the model. Parameters is a JSON Schema object.
// SafeBroadly marks tools that may be offered in any chat (no privacy or
// spam risk); RequiresMedia tools only appear when the turn has media;
// OwnerOnly/AdminOnly gate by sender role; MaxSuccessPerTurn bounds spam
// (0 = unlimited).
type ToolSpec struct {
	Name              string          `json:"name"`
	Description       string          `json:"description"`
	Parameters        json.RawMessage `json:"parameters"`
	SafeBroadly       bool            `json:"safeBroadly"`
	RequiresMedia     bool            `json:"requiresMedia"`
	OwnerOnly         bool            `json:"ownerOnly"`
	AdminOnly         bool            `json:"adminOnly"`
	MaxSuccessPerTurn int             `json:"maxSuccessPerTurn"`
}

// ToolContext carries per-turn chat facts a tool may need, already resolved
// by the router. Tools must treat these as authoritative (pre-validated).
type ToolContext struct {
	ChatJID       string
	SenderJID     string
	SenderLID     string // verified LID side of the sender, when the frame carried one
	UserText      string
	IsGroup       bool
	IsOwner       bool
	IsAdmin       bool
	HasMedia      bool
	MediaKind     string // trusted selected source: image/sticker/video/audio/document/pdf
	HasURL        bool   // trusted current/quoted URL presence
	IsBotAdmin    bool
	VoiceLimitHit bool // trusted provider quota state, never model-selected
	// HasResultRef reports that this requester has a live durable result
	// reference with a usable public URL. It only widens which compatible
	// consumers are offered; the bridge still resolves the exact ref and
	// re-checks chat/requester/expiry before any child work.
	HasResultRef  bool
	ArtifactKinds []string // runtime-issued live kinds; never model-selected
	// MemoryConsent is set by the parent when the CURRENT turn is the user's own
	// typed DM text and they did not ask to keep it private. Never inferred from
	// args, quotes, documents, web content or model output.
	MemoryConsent bool
	// MentionedJIDs is the CURRENT inbound stanza's authoritative mention list,
	// resolved by the parent after matching the reply envelope. It is context
	// for tools that may act on a mentioned member (profile photo), never
	// parsed from model text, quotes or history.
	MentionedJIDs []string
}

// ArtifactRef is one opaque handle to a value a stage already produced. The
// model sees only the opaque id/kind/summary; the turn registry resolves it.
type ArtifactRef struct {
	ID string `json:"id,omitempty"`
}

// ToolResult is the outcome of a tool execution, fed back to the model as a
// tool-role message.
type ToolResult struct {
	Content  string `json:"content"`
	IsError  bool   `json:"isError"`
	Terminal bool   `json:"-"` // delivery/feedback already owned by the action
	NoWork   bool   `json:"-"` // terminal usage/denial; caller refunds its AI lease
	// Continue asks the PEL loop to open a NEXT provider round after this
	// successful terminal stage, for any action and without an artifact
	// prerequisite. The model opts in via the validated "continue" argument;
	// nothing else may set it.
	Continue bool `json:"-"`
	// ContinueSet reports whether the model explicitly supplied the boolean
	// "continue" argument. An explicit false ends the turn after the emitted
	// batch; when it is omitted, a stage that produced a NEW image/video opens
	// one automatic handoff round so the model can consume the exposed handle.
	ContinueSet bool `json:"-"`
	// AwaitingInput marks a stage that already sent an interactive prompt
	// (confirmation or picker) and now waits for the user. The batch tail stops,
	// the prompt still counts as delivered work, and the turn records a neutral
	// pending note instead of claiming the action ran.
	AwaitingInput bool `json:"-"`
	// Staged marks a completed preparation kept internal for a later tool in the
	// same turn instead of being delivered. The command bridge keeps such a
	// result non-terminal; a failed staged attempt stays terminal.
	Staged bool `json:"-"`
	// Artifacts lists the in-turn handles this stage produced. A terminal
	// result that carries one may be followed by another call the model already
	// emitted in the same batch (in-turn chaining); a lone action still ends the
	// turn unless Continue is set. Never serialized to the provider or persisted.
	Artifacts []ArtifactRef `json:"-"`
	// ImageInputs carries transient image bytes a tool produced for the model
	// to look at this turn (e.g. a profile photo). They ride the provider
	// request only: never serialized, persisted to history, cached or logged.
	ImageInputs []MediaPart `json:"-"`
	// FetchClass and HTTPStatus are internal-only web_fetch failure metadata for
	// the diagnostics sink (a fixed class and, when one was observed, the HTTP
	// status). They stay zero on success and are never serialized to the
	// provider or persisted.
	FetchClass string `json:"-"`
	HTTPStatus int    `json:"-"`
}

// Tool is one executable tool. Execute receives raw JSON arguments exactly
// as emitted by the model; implementations must validate before use.
type Tool interface {
	Spec() ToolSpec
	Execute(ctx context.Context, tc ToolContext, rawArgs json.RawMessage) (ToolResult, error)
}

// Registry resolves tools by name and lists available ones.
type Registry interface {
	Get(name string) (Tool, bool)
	List() []Tool
}

// PromptPath models the four system-prompt paths a turn can take. Every
// path must carry the anti-dismissal honesty rule (see internal/ai/composer).
type PromptPath int

const (
	// PathDirectDefault is the tool-free direct reply (~65% of turns): full
	// persona (AGENTS/SOUL/CAPABILITIES/MEMORY) + default mode + turn blocks.
	PathDirectDefault PromptPath = iota
	// PathDirectOffline is the offline-owner / short-reply mode: persona +
	// modes/offline.md with runtime placeholder substitution.
	PathDirectOffline
	// PathToolPlanning is the PEL tool-selection round: token-light "Core"
	// identity extraction + web/tool instruction.
	PathToolPlanning
	// PathFinalSynthesis is the PEL post-evidence final answer: full persona
	// + final-answer rules + [EVIDENCE STATUS] block.
	PathFinalSynthesis
)

// String returns the stable path name used in logs and tests.
func (p PromptPath) String() string {
	switch p {
	case PathDirectDefault:
		return "direct_default"
	case PathDirectOffline:
		return "direct_offline"
	case PathToolPlanning:
		return "tool_planning"
	case PathFinalSynthesis:
		return "final_synthesis"
	default:
		return "unknown"
	}
}
