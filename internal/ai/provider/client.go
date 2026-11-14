// Package provider implements the OpenAI-compatible chat client (v1
// services/ai/chatClient.js): tier→model routing, 429/5xx/timeout failover
// to the fallback model, and multimodal + tool-call message serialization.
package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/config"
)

// DefaultTimeout bounds one completion when the request carries none
// (v1 CHAT_COMPLETION_TIMEOUT_MS).
const DefaultTimeout = 90 * time.Second

// Client is an OpenAI-compatible ai.Provider with automatic failover.
type Client struct {
	baseURL string
	apiKey  string
	models  map[ai.ModelTier]string
	http    *http.Client
	now     func() time.Time
}

// New builds a Client from env. RHIN_API_BASE_URL defaults to the v1
// server; empty model names resolve to the fallback model (TierMain/
// TierFast fall back through FastModel then FallbackModel, matching v1
// modelForRole resolution order).
func New(env config.Env) *Client {
	c := &Client{
		baseURL: strings.TrimRight(env.APIBaseURL, "/"),
		apiKey:  env.APIKey,
		models: map[ai.ModelTier]string{
			ai.TierMain:      firstNonEmpty(env.Model, env.FastModel, env.FallbackModel),
			ai.TierFast:      firstNonEmpty(env.FastModel, env.FallbackModel),
			ai.TierFallback:  firstNonEmpty(env.FallbackModel, env.Model),
			ai.TierVision:    firstNonEmpty(env.VisionModel, env.Model, env.FallbackModel),
			ai.TierSearch:    firstNonEmpty(env.SearchModel, env.Model, env.FallbackModel),
			ai.TierWebFetch:  firstNonEmpty(env.WebFetchModel, env.Model, env.FallbackModel),
			ai.TierImageEdit: firstNonEmpty(env.ImageEditModel, env.Model, env.FallbackModel),
		},
		http: &http.Client{},
		now:  time.Now,
	}
	return c
}

// WithHTTP overrides the transport (tests inject httptest servers through
// the base URL instead; this exists for custom timeouts/proxies).
func (c *Client) WithHTTP(h *http.Client) *Client {
	c.http = h
	return c
}

// ModelForTier exposes the router mapping (diagnostics + tests).
func (c *Client) ModelForTier(tier ai.ModelTier) string { return c.models[tier] }

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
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
	Model       string        `json:"model"`
	Messages    []wireMessage `json:"messages"`
	Stream      bool          `json:"stream"`
	MaxTokens   int           `json:"max_tokens,omitempty"`
	Temperature *float64      `json:"temperature,omitempty"`
	Tools       []wireTool    `json:"tools,omitempty"`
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
		b, _ := json.Marshal(m.Text)
		return b
	}
	parts := make([]map[string]any, 0, len(m.ImageInputs)+1)
	for _, img := range m.ImageInputs {
		parts = append(parts, map[string]any{
			"type": "image_url",
			"image_url": map[string]string{
				"url": dataURLOrURL(img),
			},
		})
	}
	parts = append(parts, map[string]any{"type": "text", "text": m.Text})
	b, _ := json.Marshal(parts)
	return b
}

func dataURLOrURL(img ai.MediaPart) string {
	if img.URL != "" {
		return img.URL
	}
	mime := img.MimeType
	if mime == "" {
		mime = http.DetectContentType(img.Data)
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(img.Data)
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

// Complete performs one completion on the tier's model. TierMain/TierFast
// transparently retry once on TierFallback when the primary fails with
// 429/5xx/timeout and the caller's context is still alive (v1
// retryWithFallback behavior, condensed to one hop).
func (c *Client) Complete(ctx context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	model := req.Model
	if model == "" {
		model = c.models[req.Tier]
	}
	if model == "" {
		return ai.ChatResponse{}, fmt.Errorf("provider: no model configured for tier %d", req.Tier)
	}
	resp, err := c.call(ctx, model, req)
	if err == nil {
		return resp, nil
	}
	if req.Tier != ai.TierMain && req.Tier != ai.TierFast {
		return ai.ChatResponse{}, err
	}
	if !isTransient(err) || !alive(ctx) {
		return ai.ChatResponse{}, err
	}
	fb := c.models[ai.TierFallback]
	if fb == "" || fb == model {
		return ai.ChatResponse{}, err
	}
	return c.call(ctx, fb, req)
}

// EditImage implements ai.ImageEditProvider: images.edit-compatible JSON
// round-trip on the image-edit model, prompt-only when no image attached.
func (c *Client) EditImage(ctx context.Context, req ai.ImageEditRequest) (ai.ImageEditResponse, error) {
	model := c.models[ai.TierImageEdit]
	if model == "" {
		return ai.ImageEditResponse{}, errors.New("provider: IMAGE_EDIT_MODEL not configured")
	}
	prompt := req.Prompt
	if req.Preset != "" {
		prompt = req.Preset + "\n\n" + req.Prompt
	}
	resp, err := c.call(ctx, model, ai.ChatRequest{
		Messages: []ai.Message{newImageEditMessage(prompt, req.Image)},
		Timeout:  5 * time.Minute,
	})
	if err != nil {
		return ai.ImageEditResponse{}, err
	}
	data, mime, ok := decodeImagePayload(resp.Text)
	if !ok {
		return ai.ImageEditResponse{}, errors.New("provider: image-edit response carried no decoded image")
	}
	return ai.ImageEditResponse{Data: data, MimeType: mime}, nil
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

	body, err := json.Marshal(wireRequest{
		Model:       model,
		Messages:    toWireMessages(req.Messages),
		MaxTokens:   req.MaxTokens,
		Temperature: &temp,
		Tools:       tools,
	})
	if err != nil {
		return ai.ChatResponse{}, fmt.Errorf("provider: encode: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return ai.ChatResponse{}, fmt.Errorf("provider: request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	httpReq.Header.Set("User-Agent", "rhinzero-go")

	httpResp, err := c.http.Do(httpReq)
	if err != nil {
		return ai.ChatResponse{}, &TransientError{Cause: fmt.Errorf("provider: %s: %w", model, err)}
	}
	defer httpResp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(httpResp.Body, maxResponseBytes))
	if err != nil {
		return ai.ChatResponse{}, &TransientError{Cause: fmt.Errorf("provider: read body: %w", err)}
	}
	if httpResp.StatusCode >= 400 {
		serr := fmt.Errorf("provider: %s: HTTP %d: %s", model, httpResp.StatusCode, truncate(string(b), 200))
		if isTransientStatus(httpResp.StatusCode) {
			return ai.ChatResponse{}, &TransientError{Cause: serr, Status: httpResp.StatusCode}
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
		Model: firstNonEmpty(parsed.Model, model),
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
	if len(out.ToolCalls) > 0 && out.FinishReason == "" {
		out.FinishReason = "tool_calls"
	}
	return out, nil
}

// maxResponseBytes bounds one completion body (v1 MAX_RESPONSE_BYTES 4 MiB).
const maxResponseBytes = 4 << 20

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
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

func alive(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	default:
		return true
	}
}
