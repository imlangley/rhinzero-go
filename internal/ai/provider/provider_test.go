package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/config"
)

func TestEmptyCaptionAndToolContent(t *testing.T) {
	msg := ai.Message{ToolCalls: []ai.ToolCall{{ID: "call_1"}}}
	if got := string(textOrParts(msg)); got != `""` {
		t.Fatalf("tool content = %s", got)
	}
	msg.ImageInputs = []ai.MediaPart{{URL: "first"}, {URL: "second"}}
	want := `[{"image_url":{"url":"first"},"type":"image_url"},{"image_url":{"url":"second"},"type":"image_url"},{"text":"","type":"text"}]`
	if got := string(textOrParts(msg)); got != want {
		t.Fatalf("vision content = %s", got)
	}
}

func TestToolArgumentsObjectBoundary(t *testing.T) {
	for _, raw := range []string{"", " \n{}\t", `{"a":[null,1e999],"a":{}}`, " ", "\u00a0{}", "{}{}", "null", "[]", "{]"} {
		var obj map[string]json.RawMessage
		want := raw == "" || (json.Unmarshal([]byte(raw), &obj) == nil && obj != nil)
		if got := validToolArguments([]byte(raw)); got != want {
			t.Errorf("validToolArguments(%q) = %v, want %v", raw, got, want)
		}
	}
}

func testEnv(baseURL string) config.Env {
	env := config.LoadEnv(func(string) (string, bool) { return "", false })
	env.APIBaseURL = baseURL
	env.APIKey = "test-key"
	env.Model = "main-model"
	env.FastModel = "fast-model"
	env.FallbackModel = "fallback-model"
	env.VisionModel = "vision-model"
	env.ImageEditModel = "edit-model"
	return env
}

func completionBody(model, text string, toolCalls ...map[string]any) string {
	msg := map[string]any{"content": text}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
		msg["content"] = nil
	}
	body := map[string]any{
		"choices": []any{map[string]any{
			"message":       msg,
			"finish_reason": "stop",
		}},
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		"model": model,
	}
	b, _ := json.Marshal(body)
	return string(b)
}

func TestCompletionExplicitlyDisablesStreaming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if string(payload["stream"]) != "false" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"halo\"}}]}\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(completionBody("main-model", "halo")))
	}))
	defer srv.Close()

	resp, err := New(testEnv(srv.URL)).Complete(context.Background(), ai.ChatRequest{Tier: ai.TierMain})
	if err != nil {
		t.Fatalf("explicit non-streaming completion: %v", err)
	}
	if resp.Text != "halo" {
		t.Fatalf("completion text = %q, want halo", resp.Text)
	}
}

func TestTierRouting(t *testing.T) {
	var gotModel atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req wireRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotModel.Store(req.Model)
		_, _ = w.Write([]byte(completionBody(req.Model, "halo")))
	}))
	defer srv.Close()

	c := New(testEnv(srv.URL))
	for _, tc := range []struct {
		tier ai.ModelTier
		want string
	}{
		{ai.TierMain, "main-model"},
		{ai.TierFast, "fast-model"},
		{ai.TierFallback, "fallback-model"},
		{ai.TierVision, "vision-model"},
		{ai.TierSearch, "main-model"},
		{ai.TierWebFetch, "main-model"},
		{ai.TierImageEdit, "edit-model"},
	} {
		resp, err := c.Complete(context.Background(), ai.ChatRequest{Tier: tc.tier})
		if err != nil {
			t.Fatalf("tier %d: %v", tc.tier, err)
		}
		if resp.Text != "halo" || resp.Model != tc.want {
			t.Fatalf("tier %d: got model=%q text=%q, want %q", tc.tier, resp.Model, resp.Text, tc.want)
		}
		if m := gotModel.Load().(string); m != tc.want {
			t.Fatalf("tier %d: wire model=%q want %q", tc.tier, m, tc.want)
		}
	}
}

func TestToolCallRoundTrip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req wireRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Tools) == 0 {
			t.Errorf("expected tools advertised, got none")
		}
		_, _ = w.Write([]byte(completionBody("main-model", "", map[string]any{
			"id":   "call_1",
			"type": "function",
			"function": map[string]any{
				"name":      "web_search",
				"arguments": `{"query":"go runtime"}`,
			},
		})))
	}))
	defer srv.Close()

	c := New(testEnv(srv.URL))
	resp, err := c.Complete(context.Background(), ai.ChatRequest{
		Tier: ai.TierMain,
		Tools: []ai.ToolSpec{{
			Name:        "web_search",
			Description: "search the web",
			Parameters:  json.RawMessage(`{"type":"object"}`),
		}},
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if resp.FinishReason != "stop" {
		t.Fatalf("finish reason: %q", resp.FinishReason)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("tool calls: %+v", resp.ToolCalls)
	}
	tc := resp.ToolCalls[0]
	if tc.Name != "web_search" || tc.ID != "call_1" {
		t.Fatalf("parsed call: %+v", tc)
	}
	var args map[string]any
	if err := json.Unmarshal(tc.Arguments, &args); err != nil || args["query"] != "go runtime" {
		t.Fatalf("arguments: %s (%v)", tc.Arguments, err)
	}
}

func TestVisionMultimodalPayload(t *testing.T) {
	var gotContent atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req wireRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotContent.Store(string(req.Messages[0].Content))
		_, _ = w.Write([]byte(completionBody("vision-model", "kucing oren")))
	}))
	defer srv.Close()

	c := New(testEnv(srv.URL))
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R'}
	resp, err := c.Complete(context.Background(), ai.ChatRequest{
		Tier: ai.TierVision,
		Messages: []ai.Message{{
			Role: ai.RoleUser,
			Text: "apa ini?",
			ImageInputs: []ai.MediaPart{{
				MimeType: "image/png",
				Data:     png,
			}},
		}},
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if resp.Text != "kucing oren" {
		t.Fatalf("text: %q", resp.Text)
	}
	content := gotContent.Load().(string)
	var parts []map[string]any
	if err := json.Unmarshal([]byte(content), &parts); err != nil {
		t.Fatalf("content not parts array: %s", content)
	}
	if len(parts) != 2 || parts[0]["type"] != "image_url" || parts[1]["type"] != "text" {
		t.Fatalf("parts: %s", content)
	}
	imgURL := parts[0]["image_url"].(map[string]any)["url"].(string)
	if !strings.HasPrefix(imgURL, "data:image/png;base64,") {
		t.Fatalf("data URI missing: %q", imgURL[:min(len(imgURL), 40)])
	}
}

func TestFailoverOn5xx(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req wireRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		n := atomic.AddInt32(&calls, 1)
		if req.Model != "fallback-model" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("upstream down"))
			return
		}
		_ = n
		_, _ = w.Write([]byte(completionBody(req.Model, "fallback ok")))
	}))
	defer srv.Close()

	c := New(testEnv(srv.URL))
	resp, err := c.Complete(context.Background(), ai.ChatRequest{Tier: ai.TierMain})
	if err != nil {
		t.Fatalf("failover: %v", err)
	}
	if resp.Text != "fallback ok" || resp.Model != "fallback-model" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if got := atomic.LoadInt32(&calls); got != 7 {
		t.Fatalf("call count = %d, want 7 (3 main + 3 fast + fallback)", got)
	}
}

func TestFailoverOn429(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req wireRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		atomic.AddInt32(&calls, 1)
		if req.Model != "fallback-model" {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(completionBody(req.Model, "ok dari fallback")))
	}))
	defer srv.Close()

	c := New(testEnv(srv.URL))
	resp, err := c.Complete(context.Background(), ai.ChatRequest{Tier: ai.TierFast})
	if err != nil {
		t.Fatalf("failover: %v", err)
	}
	if resp.Model != "fallback-model" {
		t.Fatalf("model: %q", resp.Model)
	}
	if got := atomic.LoadInt32(&calls); got != 7 {
		t.Fatalf("call count = %d, want 7 (3 fast + 3 main + fallback)", got)
	}
}

func TestNonFailableTierNoFailover(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	c := New(testEnv(srv.URL))
	if _, err := c.Complete(context.Background(), ai.ChatRequest{Tier: ai.TierFallback}); err == nil {
		t.Fatal("expected error on 503 final fallback tier")
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Fatalf("call count = %d, want 3 (same alias retry, no further fallback)", got)
	}
}

// TestEditImageRoundTrip exercises the real /images/generations endpoint
// (v1 rhinImageEdit.js:315): JSON envelope in, decoded image out.
func TestEditImageRoundTrip(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	pngData := encoded.Bytes()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/images/generations" {
			t.Errorf("path = %q, want /images/generations", r.URL.Path)
		}
		var req struct {
			Model  string `json:"model"`
			Prompt string `json:"prompt"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model != "edit-model" || req.Prompt != "make it chibi" {
			t.Errorf("model/prompt = %q/%q", req.Model, req.Prompt)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + base64Encode(pngData) + `"}]}`))
	}))
	defer srv.Close()

	c := New(testEnv(srv.URL))
	out, err := c.EditImage(context.Background(), ai.ImageEditRequest{
		Prompt: "make it chibi",
		Image:  ai.MediaPart{MimeType: "image/png", Data: pngData},
	})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	if string(out.Data) != string(pngData) || out.MimeType != "image/png" {
		t.Fatalf("image bytes/mime mismatch: mime=%q", out.MimeType)
	}
}

// TestImageDataURISharedSerializer pins the one serializer used by both the
// chat vision payload and the image-edit body: URL wins, else explicit MIME,
// else a sniffed MIME, then base64.
func TestImageDataURISharedSerializer(t *testing.T) {
	if got := imageDataURI(ai.MediaPart{URL: "https://x.example/a.png", MimeType: "image/png", Data: []byte("ignored")}); got != "https://x.example/a.png" {
		t.Fatalf("url-first = %q", got)
	}
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	if got := imageDataURI(ai.MediaPart{Data: png}); !strings.HasPrefix(got, "data:image/png;base64,") {
		t.Fatalf("sniffed MIME = %q", got)
	}
	if got := imageDataURI(ai.MediaPart{MimeType: "image/webp", Data: []byte("x")}); !strings.HasPrefix(got, "data:image/webp;base64,") {
		t.Fatalf("explicit MIME = %q", got)
	}
}

// base64Encode is only used by tests above; keep it package-local.
func base64Encode(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
