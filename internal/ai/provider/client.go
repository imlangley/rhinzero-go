// Package provider implements the OpenAI-compatible chat client (v1
// services/ai/chatClient.js): tier→model routing, 429/5xx/timeout failover
// to the fallback model, and multimodal + tool-call message serialization.
package provider

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// DefaultTimeout bounds one completion when the request carries none
// (v1 CHAT_COMPLETION_TIMEOUT_MS).
const DefaultTimeout = 90 * time.Second

// ErrAPINotConfigured means RHIN_API_BASE_URL was not set. It is a distinct
// sentinel so handlers can answer "API belum di set" instead of a generic
// failure; empty base silently produced unroutable requests before.
var ErrAPINotConfigured = errors.New("provider: RHIN_API_BASE_URL belum diset")

// Client is an OpenAI-compatible ai.Provider with automatic failover.
type Client struct {
	baseURL      string
	apiKey       string
	models       map[ai.ModelTier]string
	http         *http.Client
	sttModel     string       // STT_MODEL
	fetchClient  *http.Client // SSRF-guarded client for result-URL fetches
	thinkingEfrt string       // THINKING_EFFORT (v1 chatClient.js:395)
	maxTokens    int          // AI_MAX_TOKENS (v1 chatClient.js:383 default 4096)
	imageOpts    imageOptions // IMAGE_EDIT_* generation options
	imageTimeout time.Duration
	// RhinAPI, when set, is the no-work-only fallback for image generation/edit.
	RhinAPI *rhinapi.Client
	// Logger, when set, gets one "completion_attempt" record per real c.call
	// attempt. It never carries message bodies, keys, URLs, error text, names or
	// JIDs; nil disables diagnostic logging.
	Logger *slog.Logger
	// OnUsage receives the model and tokens of every answered request.
	OnUsage func(model string, tokens int)
	// OnCall receives whether a request was answered. One the caller cancelled
	// says nothing about the service and is left out.
	OnCall func(ok bool, took time.Duration)
}

// New builds a Client from env; an unset RHIN_API_BASE_URL fails closed.
// Empty model names resolve to the fallback model (TierMain/
// TierFast fall back through FastModel then FallbackModel, matching v1
// modelForRole resolution order).
func New(env config.Env) *Client {
	c := &Client{
		baseURL: strings.TrimRight(env.APIBaseURL, "/"),
		apiKey:  env.APIKey,
		models: map[ai.ModelTier]string{
			ai.TierMain:      cmp.Or(env.Model, env.FastModel, env.FallbackModel),
			ai.TierFast:      cmp.Or(env.FastModel, env.FallbackModel),
			ai.TierFallback:  cmp.Or(env.FallbackModel, env.Model),
			ai.TierVision:    cmp.Or(env.VisionModel, env.Model, env.FallbackModel),
			ai.TierSearch:    cmp.Or(env.SearchModel, env.Model, env.FallbackModel),
			ai.TierWebFetch:  cmp.Or(env.WebFetchModel, env.Model, env.FallbackModel),
			ai.TierImageEdit: cmp.Or(env.ImageEditModel, defaultImageEditModel),
		},
		http:         &http.Client{},
		sttModel:     env.STTModel,
		fetchClient:  aitools.NewPublicHTTPClient(nil),
		thinkingEfrt: env.ThinkingEffort,
		maxTokens:    env.MaxTokens,
		imageOpts: stableOptions(imageOptionEnv{
			size:        env.ImageEditSize,
			quality:     env.ImageEditQuality,
			background:  env.ImageEditBackground,
			detail:      env.ImageEditDetail,
			codec:       env.ImageEditCodec,
			responseFmt: env.ImageEditResponseFmt,
			compression: env.ImageEditCompression,
			maxOutputMB: env.ImageEditMaxOutputMB,
		}),
		imageTimeout: defaultImageTimeout,
	}
	return c
}

// supportsReasoningEffort mirrors v1 chatClient.js:292: the regex is exactly
// /o[1-9]|mini/i, so it also excludes Gemini models explicitly.
func supportsReasoningEffort(model string) bool {
	m := strings.ToLower(model)
	if strings.Contains(m, "gemini") {
		return false
	}
	if strings.Contains(m, "mini") {
		return true
	}
	for i := 0; i+1 < len(m); i++ {
		if m[i] == 'o' && m[i+1] >= '1' && m[i+1] <= '9' {
			return true
		}
	}
	return false
}

// ── Wire types (OpenAI /chat/completions shape) ────────────────────────────

type wireMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content,omitempty"`
	ToolCalls  []wireToolCall  `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name,omitempty"`
}

type wireToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"` // always "function"
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type wireFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type wireRequest struct {
	Model           string        `json:"model"`
	Messages        []wireMessage `json:"messages"`
	MaxTokens       int           `json:"max_tokens"`
	Stream          bool          `json:"stream"`
	Temperature     *float64      `json:"temperature,omitempty"`
	Tools           []wireTool    `json:"tools,omitempty"`
	ToolChoice      string        `json:"tool_choice,omitempty"`
	ReasoningEffort string        `json:"reasoning_effort,omitempty"`
}

type wireTool struct {
	Type     string       `json:"type"` // "function"
	Function wireFunction `json:"function"`
}

type wireResponse struct {
	Choices []struct {
		Message struct {
			Content   *string        `json:"content"`
			ToolCalls []wireToolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
	Model string `json:"model"`
}

// ── Serialization ──────────────────────────────────────────────────────────

// textOrParts renders one message's content: plain string for text-only,
// multimodal parts array when images are attached (vision payload).
func textOrParts(m ai.Message) json.RawMessage {
	if len(m.ImageInputs) == 0 {
		if m.Text == "" && len(m.ToolCalls) != 0 {
			return json.RawMessage(`""`)
		}
		b, _ := json.Marshal(m.Text)
		return b
	}
	// Keep the old JSON key order and the text part even for an empty caption.
	type imageURL struct {
		URL string `json:"url"`
	}
	type part struct {
		Image *imageURL `json:"image_url,omitempty"`
		Text  *string   `json:"text,omitempty"`
		Type  string    `json:"type"`
	}
	parts := make([]part, 0, len(m.ImageInputs)+1)
	for _, img := range m.ImageInputs {
		parts = append(parts, part{Image: &imageURL{URL: imageDataURI(img)}, Type: "image_url"})
	}
	text := m.Text
	parts = append(parts, part{Text: &text, Type: "text"})
	b, _ := json.Marshal(parts)
	return b
}

func toWireMessages(msgs []ai.Message) []wireMessage {
	out := make([]wireMessage, 0, len(msgs))
	for _, m := range msgs {
		wm := wireMessage{Role: string(m.Role), Content: textOrParts(m), ToolCallID: m.ToolCallID, Name: m.Name}
		for _, tc := range m.ToolCalls {
			args := string(tc.Arguments)
			if args == "" {
				args = "{}"
			}
			var wtc wireToolCall
			wtc.ID = tc.ID
			wtc.Type = "function"
			wtc.Function.Name = tc.Name
			wtc.Function.Arguments = args
			wm.ToolCalls = append(wm.ToolCalls, wtc)
		}
		out = append(out, wm)
	}
	return out
}

// ── Complete + failover ────────────────────────────────────────────────────

// Complete tries the v1 ordered chat model chain without replaying tools or
// effects. Permanent request/auth failures and caller cancellation stop it.
func (c *Client) Complete(ctx context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	started := time.Now()
	resp, err := c.complete(ctx, req)
	if c.OnCall != nil && !errors.Is(ctx.Err(), context.Canceled) {
		c.OnCall(err == nil, time.Since(started))
	}
	if c.OnUsage != nil && err == nil {
		c.OnUsage(resp.Model, resp.Usage.TotalTokens)
	}
	return resp, err
}

func (c *Client) complete(ctx context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	if err := ctx.Err(); err != nil {
		return ai.ChatResponse{}, err
	}
	if strings.TrimSpace(c.baseURL) == "" {
		return ai.ChatResponse{}, ErrAPINotConfigured
	}
	model := req.Model
	if model == "" {
		model = c.models[req.Tier]
	}
	if model == "" {
		return ai.ChatResponse{}, fmt.Errorf("provider: no model configured for tier %d", req.Tier)
	}
	tiers := req.FallbackTiers
	if tiers == nil {
		switch {
		case req.Model != "":
			if req.Tier == ai.TierMain || req.Tier == ai.TierFast || req.Tier == ai.TierVision {
				tiers = []ai.ModelTier{ai.TierFallback}
			}
		case req.Tier == ai.TierMain:
			tiers = []ai.ModelTier{ai.TierFast, ai.TierFallback}
		case req.Tier == ai.TierFast:
			tiers = []ai.ModelTier{ai.TierMain, ai.TierFallback}
		case req.Tier == ai.TierVision:
			tiers = []ai.ModelTier{ai.TierMain, ai.TierFast, ai.TierFallback}
		}
	}
	models := []string{model}
	seen := map[string]bool{model: true}
	for _, tier := range tiers {
		candidate := c.models[tier]
		if candidate != "" && !seen[candidate] {
			models = append(models, candidate)
			seen[candidate] = true
		}
	}
	var lastErr error
	maxAttempts := req.MaxAttempts
	if maxAttempts <= 0 || maxAttempts > 3 {
		maxAttempts = 3
	}
	for _, candidate := range models {
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			if err := ctx.Err(); err != nil {
				return ai.ChatResponse{}, err
			}
			start := time.Now()
			resp, err := c.call(ctx, candidate, req)
			c.logAttempt(ctx, req.Tier, candidate, attempt, time.Since(start), err)
			if err == nil {
				if err := ctx.Err(); err != nil {
					return ai.ChatResponse{}, err
				}
				// Keep the gateway alias, not an underlying backend model name.
				resp.Model = candidate
				return resp, nil
			}
			lastErr = err
			if ctx.Err() != nil {
				return ai.ChatResponse{}, fmt.Errorf("provider: completion canceled: %w", ctx.Err())
			}
			if !isTransient(err) {
				return ai.ChatResponse{}, err
			}
			var transient *TransientError
			limit := maxAttempts
			if errors.Is(err, context.DeadlineExceeded) {
				limit = min(limit, 2) // v1 timeouts retry once, not three full waits.
			}
			if attempt >= limit || (errors.As(err, &transient) && transient.Status == http.StatusNotFound) {
				break
			}
			timer := time.NewTimer(time.Second << (attempt - 1))
			select {
			case <-ctx.Done():
				timer.Stop()
				return ai.ChatResponse{}, fmt.Errorf("provider: retry canceled: %w", ctx.Err())
			case <-timer.C:
			}
		}
	}
	return ai.ChatResponse{}, lastErr
}

// logAttempt emits one safe completion_attempt diagnostic for a finished
// c.call. It never logs request/response bodies, credentials, raw provider
// error text, names or JIDs; status is a numeric HTTP code when one is known,
// "ok" / "timeout" / "canceled" / "error" otherwise.
func (c *Client) logAttempt(ctx context.Context, tier ai.ModelTier, model string, attempt int, elapsed time.Duration, err error) {
	if c.Logger == nil {
		return
	}
	status := "ok"
	switch {
	case err == nil:
	case errors.Is(err, context.Canceled):
		status = "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		status = "timeout"
	default:
		var transient *TransientError
		if errors.As(err, &transient) && transient.Status != 0 {
			status = strconv.Itoa(transient.Status)
		} else {
			status = "error"
		}
	}
	c.Logger.InfoContext(ctx, "completion_attempt",
		slog.Int("tier", int(tier)),
		slog.String("model", model),
		slog.Int("attempt", attempt),
		slog.Int64("duration_ms", elapsed.Milliseconds()),
		slog.String("status", status),
	)
}

// EditImage implements ai.ImageEditProvider via the real v1 image endpoint:
// POST {RHIN_BASE_URL}/images/generations (/images/edits with a source) with the IMAGE_EDIT_* generation
// options (rhinImageEdit.js:164-212,315). Prompt-only when no image is attached.
// On safe no-work failure (unconfigured or 401/403/429 rejection) with a
// compatible request it falls back once to RhinAPI; every other failure stays
// terminal so billed generation work is never duplicated.
func (c *Client) EditImage(ctx context.Context, req ai.ImageEditRequest) (ai.ImageEditResponse, error) {
	gen, err := ai.NormalizeImageGeneration(req.Generation)
	if err != nil {
		// Trust-boundary validation: no HTTP request and no fallback.
		return ai.ImageEditResponse{}, err
	}
	prompt := req.Prompt
	if req.Preset != "" {
		prompt = req.Preset + "\n\n" + req.Prompt
	}
	if err := ctx.Err(); err != nil {
		return ai.ImageEditResponse{}, err
	}
	var primaryErr error
	primaryUnconfigured := false
	if strings.TrimSpace(c.baseURL) == "" {
		primaryUnconfigured = true
		primaryErr = ErrAPINotConfigured
	} else {
		model := c.models[ai.TierImageEdit]
		if model == "" {
			model = defaultImageEditModel // v1:22 falls back to this exact model
		}
		resp, gerr := c.generateImage(ctx, model, prompt, req.Image, gen)
		if gerr == nil {
			return resp, nil
		}
		primaryErr = gerr
	}
	if ctx.Err() != nil || !imageFallbackEligible(primaryErr) || c.RhinAPI == nil ||
		strings.TrimSpace(req.Preset) != "" || !c.rhinAPIImageCompatible(prompt, gen) {
		return ai.ImageEditResponse{}, primaryErr
	}
	resp, ferr := c.rhinAPIImageFallback(ctx, req.Image, prompt)
	if ferr != nil {
		if primaryUnconfigured {
			// The fallback was actually attempted: its real failure must not be
			// hidden behind the primary-unset config hint. Only an unconfigured
			// fallback itself remains a no-work config error.
			if errors.Is(ferr, rhinapi.ErrNotConfigured) {
				return ai.ImageEditResponse{}, ErrAPINotConfigured
			}
			return ai.ImageEditResponse{}, ferr
		}
		return ai.ImageEditResponse{}, errors.Join(primaryErr, ferr)
	}
	return resp, nil
}

// call does one HTTP round-trip (no failover inside).
func (c *Client) call(ctx context.Context, model string, req ai.ChatRequest) (ai.ChatResponse, error) {
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	tools := make([]wireTool, 0, len(req.Tools))
	for _, t := range req.Tools {
		tools = append(tools, wireTool{Type: "function", Function: wireFunction{
			Name: t.Name, Description: t.Description, Parameters: t.Parameters,
		}})
	}
	temp := req.Temperature
	effort := c.reasoningEffort(model)
	// Serialize messages once; the reasoning-effort retry changes only that field.
	messages := toWireMessages(req.Messages)

	// v1 chatClient.js:382-398 builds: model, max_tokens, stream:false, messages,
	// tools+tool_choice only when tools exist, and reasoning_effort. Temperature is
	// NOT part of that contract (o-series reasoning models reject it), so it is
	// only forwarded when a caller explicitly set a non-zero value.
	var tempPtr *float64
	if req.Temperature != 0 {
		tempPtr = &temp
	}
	toolChoice := ""
	if len(tools) > 0 {
		toolChoice = "auto" // v1 default toolChoice = "auto"
	}
	// v1 always sends max_tokens (chatClient.js:383, requestChatCompletion default
	// 4096). Keep the caller's value when set, else fall back to the env default.
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = c.maxTokens
	}

	buildBody := func(includeEffort string) ([]byte, error) {
		return json.Marshal(wireRequest{
			Model:           model,
			Messages:        messages,
			MaxTokens:       maxTokens,
			Stream:          false,
			Temperature:     tempPtr,
			Tools:           tools,
			ToolChoice:      toolChoice,
			ReasoningEffort: includeEffort,
		})
	}
	body, err := buildBody(effort)
	if err != nil {
		return ai.ChatResponse{}, fmt.Errorf("provider: encode: %w", err)
	}

	b, status, err := c.postChat(ctx, model, body)
	if err != nil {
		return ai.ChatResponse{}, err
	}
	// v1 chatClient.js:461-467: when the endpoint rejects reasoning_effort on a
	// model that looked reasoning-capable, retry once without the field.
	if status == http.StatusBadRequest && effort != "" && bodyRejectsReasoning(b) {
		if body, err = buildBody(""); err != nil {
			return ai.ChatResponse{}, fmt.Errorf("provider: encode: %w", err)
		}
		if b, status, err = c.postChat(ctx, model, body); err != nil {
			return ai.ChatResponse{}, err
		}
	}
	if status >= 400 {
		// Provider error bodies can contain keys and private request text.
		serr := fmt.Errorf("provider: %s: HTTP %d", model, status)
		if isTransientStatus(status) || status == http.StatusNotFound {
			return ai.ChatResponse{}, &TransientError{Cause: serr, Status: status}
		}
		return ai.ChatResponse{}, serr
	}

	var parsed wireResponse
	if err := json.Unmarshal(b, &parsed); err != nil {
		return ai.ChatResponse{}, fmt.Errorf("provider: %s: decode: %w", model, err)
	}
	if len(parsed.Choices) == 0 {
		return ai.ChatResponse{}, &TransientError{Cause: fmt.Errorf("provider: %s: empty choices", model)}
	}
	choice := parsed.Choices[0]
	out := ai.ChatResponse{
		FinishReason: choice.FinishReason,
		Usage: ai.TokenUsage{
			InputTokens:  parsed.Usage.PromptTokens,
			OutputTokens: parsed.Usage.CompletionTokens,
			TotalTokens:  parsed.Usage.TotalTokens,
		},
		Model: cmp.Or(parsed.Model, model),
	}
	if choice.Message.Content != nil {
		out.Text = *choice.Message.Content
	}
	for _, tc := range choice.Message.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, ai.ToolCall{
			ID:        tc.ID,
			Name:      tc.Function.Name,
			Arguments: json.RawMessage(tc.Function.Arguments),
		})
	}
	if err := validateToolCallResponse(model, out.FinishReason, out.ToolCalls); err != nil {
		return ai.ChatResponse{}, err
	}
	if len(out.ToolCalls) > 0 && out.FinishReason == "" {
		out.FinishReason = "tool_calls"
	}
	return out, nil
}

// validateToolCallResponse fails the whole completion when any parsed call is
// unusable, so a caller never executes a partial batch. The error is permanent
// (no retry/failover) and never carries argument text, names or IDs.
func validateToolCallResponse(model, finish string, calls []ai.ToolCall) error {
	if len(calls) == 0 {
		return nil
	}
	if strings.EqualFold(finish, "length") {
		return fmt.Errorf("provider: %s: incomplete tool call response (finish_reason=length)", model)
	}
	seen := make(map[string]bool, len(calls))
	for i, tc := range calls {
		id := strings.TrimSpace(tc.ID)
		if id == "" {
			return fmt.Errorf("provider: %s: tool call %d: missing id", model, i)
		}
		if seen[id] {
			return fmt.Errorf("provider: %s: tool call %d: duplicate id", model, i)
		}
		seen[id] = true
		if strings.TrimSpace(tc.Name) == "" {
			return fmt.Errorf("provider: %s: tool call %d: missing name", model, i)
		}
		if !validToolArguments(tc.Arguments) {
			return fmt.Errorf("provider: %s: tool call %d: invalid arguments", model, i)
		}
	}
	return nil
}

// validToolArguments accepts an empty arguments string (no-arg callers keep
// their existing "" semantics) or one JSON object; arrays, scalars and null are
// not executable tool arguments.
func validToolArguments(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	// Validate the original bytes; trimming first would accept non-JSON space.
	return json.Valid(raw) && bytes.TrimSpace(raw)[0] == '{'
}

// postChat performs one /chat/completions POST and returns the bounded body
// plus status. Network failures become TransientError so failover can act.
func (c *Client) postChat(ctx context.Context, model string, body []byte) ([]byte, int, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("provider: request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	httpReq.Header.Set("User-Agent", "rhinzero-go")

	httpResp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, 0, &TransientError{Cause: fmt.Errorf("provider: %s: %w", model, err)}
	}
	defer httpResp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(httpResp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, &TransientError{Cause: fmt.Errorf("provider: read body: %w", err)}
	}
	if len(b) > maxResponseBytes {
		return nil, 0, fmt.Errorf("provider: response exceeds %d bytes", maxResponseBytes)
	}
	return b, httpResp.StatusCode, nil
}

// bodyRejectsReasoning matches v1's heuristic for "this model does not support
// reasoning_effort": a 400 whose body mentions support/reasoning/effort.
func bodyRejectsReasoning(body []byte) bool {
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "support") ||
		strings.Contains(lower, "reasoning") ||
		strings.Contains(lower, "effort")
}

// maxResponseBytes bounds one completion body (v1 MAX_RESPONSE_BYTES 4 MiB).
const maxResponseBytes = 4 << 20

// reasoningEffort returns the value to send as reasoning_effort, or "" to omit
// it entirely. It matches v1 chatClient.js:395-397: the configured effort must
// be low/medium/high AND the model must accept reasoning_effort. When an
// upstream rejects the field anyway, the retry drops it (see call()).
func (c *Client) reasoningEffort(model string) string {
	switch c.thinkingEfrt {
	case "low", "medium", "high":
	default:
		return ""
	}
	if !supportsReasoningEffort(model) {
		return ""
	}
	return c.thinkingEfrt
}

// TransientError marks failures eligible for fallback-model failover.
type TransientError struct {
	Cause  error
	Status int
}

func (e *TransientError) Error() string { return e.Cause.Error() }
func (e *TransientError) Unwrap() error { return e.Cause }

func isTransientStatus(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

func isTransient(err error) bool {
	var t *TransientError
	return errors.As(err, &t)
}
