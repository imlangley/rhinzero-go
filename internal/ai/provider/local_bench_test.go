package provider

// Local-only benchmarks for the OpenAI-compatible wire layer. The fake
// RoundTripper returns a fixed JSON envelope; this measures request
// serialization and response decoding, never provider latency or the network.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/config"
)

// localBenchRoundTripper validates the OpenAI-compatible request before
// returning a fixed envelope: the benchmark must never silently measure the
// wrong endpoint or model.
type localBenchRoundTripper struct {
	body      string
	wantModel string
}

func (rt localBenchRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost {
		return nil, fmt.Errorf("benchmark provider: method = %s, want POST", r.Method)
	}
	if r.URL.Path != "/chat/completions" {
		return nil, fmt.Errorf("benchmark provider: path = %q, want /chat/completions", r.URL.Path)
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, fmt.Errorf("benchmark provider: read request: %w", err)
	}
	var payload struct {
		Model    string                     `json:"model"`
		Messages []json.RawMessage          `json:"messages"`
		Images   map[string]json.RawMessage `json:"images"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("benchmark provider: decode request: %w", err)
	}
	if payload.Model != rt.wantModel {
		return nil, fmt.Errorf("benchmark provider: model = %q, want %q", payload.Model, rt.wantModel)
	}
	if payload.Messages == nil {
		return nil, fmt.Errorf("benchmark provider: request has no messages")
	}
	if payload.Images != nil {
		return nil, fmt.Errorf("benchmark provider: chat request carried images[] (imageedit payload)")
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(rt.body)),
	}, nil
}

func localBenchEnv() config.Env {
	return config.Env{
		APIBaseURL: "https://gateway.example", APIKey: "synthetic-key",
		Model: "ai-chat-combo", FastModel: "fast-combo", FallbackModel: "chat-fallback-combo",
		ImageEditModel: "ag/gemini-3.1-flash-image",
		MaxTokens:      4096, ThinkingEffort: "medium",
	}
}

// TestLocalProviderSyntheticRoles locks the benchmark fixture to the four
// requested roles. Vision has no mandatory model and must fall back to the
// actual main alias; image-edit stays on its dedicated endpoint model.
func TestLocalProviderSyntheticRoles(t *testing.T) {
	c := New(localBenchEnv())
	want := map[ai.ModelTier]string{
		ai.TierMain:      "ai-chat-combo",
		ai.TierFast:      "fast-combo",
		ai.TierFallback:  "chat-fallback-combo",
		ai.TierVision:    "ai-chat-combo",
		ai.TierImageEdit: "ag/gemini-3.1-flash-image",
	}
	for tier, model := range want {
		if got := c.models[tier]; got != model {
			t.Fatalf("tier %d model = %q, want %q", tier, got, model)
		}
	}
	if c.models[ai.TierVision] == c.models[ai.TierImageEdit] {
		t.Fatal("vision role must not become the image-edit model")
	}
}

func localBenchMessages() []ai.Message {
	return []ai.Message{
		{Role: ai.RoleSystem, Text: strings.Repeat("system persona sintetis. ", 200)},
		{Role: ai.RoleUser, Text: "apa isi gambar ini?", ImageInputs: []ai.MediaPart{{
			MimeType: "image/png", Data: []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'},
		}}},
		{Role: ai.RoleAssistant, Text: "sebentar", ToolCalls: []ai.ToolCall{{
			ID: "call_1", Name: "web_search", Arguments: json.RawMessage(`{"query":"synthetic topic"}`),
		}}},
		{Role: ai.RoleTool, ToolCallID: "call_1", Name: "web_search", Text: strings.Repeat("evidence ", 100)},
	}
}

func BenchmarkLocalProviderToWireMessages(b *testing.B) {
	msgs := localBenchMessages()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(toWireMessages(msgs)) != len(msgs) {
			b.Fatal("message count changed")
		}
	}
}

func BenchmarkLocalProviderTextOrParts(b *testing.B) {
	text := ai.Message{Role: ai.RoleUser, Text: "halo dunia sintetis"}
	parts := ai.Message{Role: ai.RoleUser, Text: "apa ini?", ImageInputs: []ai.MediaPart{
		{MimeType: "image/png", Data: bytes.Repeat([]byte{0x01}, 512)},
	}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(textOrParts(text)) == 0 || len(textOrParts(parts)) == 0 {
			b.Fatal("empty content")
		}
	}
}

func BenchmarkLocalProviderComplete(b *testing.B) {
	body := `{"choices":[{"message":{"content":"jawaban sintetis"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15},"model":"ai-chat-combo"}`
	req := ai.ChatRequest{
		Tier: ai.TierMain, Messages: localBenchMessages(), MaxTokens: 4096,
		Tools: []ai.ToolSpec{{
			Name: "web_search", Description: "search", Parameters: json.RawMessage(`{"type":"object"}`),
		}},
	}
	for _, tt := range []struct {
		name      string
		tier      ai.ModelTier
		wantModel string
	}{
		{"main", ai.TierMain, "ai-chat-combo"},
		{"fast", ai.TierFast, "fast-combo"},
		{"fallback", ai.TierFallback, "chat-fallback-combo"},
		{"vision", ai.TierVision, "ai-chat-combo"},
	} {
		b.Run(tt.name, func(b *testing.B) {
			c := New(localBenchEnv())
			c.http = &http.Client{Transport: localBenchRoundTripper{body: body, wantModel: tt.wantModel}}
			tierReq := req
			tierReq.Tier = tt.tier
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				resp, err := c.Complete(context.Background(), tierReq)
				if err != nil || resp.Text != "jawaban sintetis" || resp.Model != tt.wantModel {
					b.Fatalf("complete tier %d: %v %+v", tt.tier, err, resp)
				}
			}
		})
	}
}

func localBenchPNG(b *testing.B) []byte {
	b.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		b.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func BenchmarkLocalProviderImageRequest(b *testing.B) {
	img := ai.MediaPart{MimeType: "image/png", Data: localBenchPNG(b)}
	o := stableOptions(imageOptionEnv{
		size: "1024x1024", quality: "low", background: "auto", detail: "low",
		codec: "png", responseFmt: "b64_json", compression: 80, maxOutputMB: 8,
	})
	size := "16:9"
	gen := &ai.ImageGenerationOptions{Size: &size}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if buildImageRequest("edit-model", "make it synthetic", img, o, gen).Image == "" {
			b.Fatal("missing data URI")
		}
	}
}

func BenchmarkLocalProviderDecodeImageResult(b *testing.B) {
	payload, err := json.Marshal(map[string]any{"data": []map[string]string{
		{"b64_json": base64.StdEncoding.EncodeToString(localBenchPNG(b))},
	}})
	if err != nil {
		b.Fatalf("encode envelope: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		data, mime, ok := decodeProviderImage(payload, 8<<20)
		if !ok || mime != "image/png" || len(data) == 0 {
			b.Fatalf("decode failed: mime=%q ok=%v", mime, ok)
		}
	}
}

func BenchmarkLocalProviderSupportsReasoningEffort(b *testing.B) {
	models := []string{"main-model", "o3-mini", "gpt-4o", "gemini-3-flash", "some-mini"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, model := range models {
			_ = supportsReasoningEffort(model)
		}
	}
}

func BenchmarkLocalProviderReasoningEffort(b *testing.B) {
	c := New(localBenchEnv())
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if c.reasoningEffort("o3-mini") == "" {
			b.Fatal("missing effort")
		}
	}
}

func BenchmarkLocalProviderBodyRejectsReasoning(b *testing.B) {
	body := []byte(`{"error":{"message":"model does not support reasoning_effort"}}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !bodyRejectsReasoning(body) {
			b.Fatal("heuristic missed")
		}
	}
}
