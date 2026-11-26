package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
)

// pngFixture returns a small real PNG (used to drive the image-edit round trip).
func pngFixture(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// reasoningEnv is testEnv plus a thinking-effort setting.
func reasoningEnv(baseURL, effort string) config.Env {
	env := testEnv(baseURL)
	env.ThinkingEffort = effort
	return env
}

// lastWireRequest decodes the exact JSON body the provider sent.
func decodeWire(t *testing.T, r *http.Request) wireRequest {
	t.Helper()
	var got wireRequest
	if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
		t.Fatalf("decode wire request: %v", err)
	}
	return got
}

// TestThinkingEffortSentOnlyForReasoningModels pins v1 chatClient.js:292-297 +
// 395-397: reasoning_effort is attached only for o1..o9/mini (never Gemini) and
// only when the configured value is one of low/medium/high.
func TestThinkingEffortSentOnlyForReasoningModels(t *testing.T) {
	cases := []struct {
		name   string
		model  string
		effort string
		want   string
	}{
		{"mini model gets effort", "gpt-5-mini", "high", "high"},
		{"o-family model gets effort", "o3", "low", "low"},
		{"o-family with prefix gets effort", "openai/o4-mini", "medium", "medium"},
		{"plain model drops effort", "claude-sonnet-4.5", "high", ""},
		{"gemini drops effort", "gemini-2.5-pro-mini", "high", ""},
		{"unset effort sends nothing", "gpt-5-mini", "", ""},
		{"bogus effort sends nothing", "gpt-5-mini", "extreme", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got atomic.Value
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got.Store(decodeWire(t, r).ReasoningEffort)
				_, _ = w.Write([]byte(completionBody(tc.model, "ok")))
			}))
			defer srv.Close()

			env := reasoningEnv(srv.URL, tc.effort)
			env.Model = tc.model
			c := New(env)
			if _, err := c.Complete(context.Background(), ai.ChatRequest{Tier: ai.TierMain}); err != nil {
				t.Fatalf("complete: %v", err)
			}
			if v := got.Load().(string); v != tc.want {
				t.Fatalf("reasoning_effort = %q, want %q", v, tc.want)
			}
		})
	}
}

// TestThinkingEffortOmittedFromJSONWhenUnset proves the field is absent from the
// wire body (not merely empty), so no upstream sees a null/empty option.
func TestThinkingEffortOmittedFromJSONWhenUnset(t *testing.T) {
	body, err := json.Marshal(wireRequest{Model: "m", ReasoningEffort: ""})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "reasoning_effort") {
		t.Fatalf("unset reasoning_effort leaked into body: %s", body)
	}
}

// TestThinkingEffortRetriedWithoutFieldOnRejection mirrors v1 chatClient.js:461-467:
// a 400 that blames reasoning/effort makes the client retry once without it.
func TestThinkingEffortRetriedWithoutFieldOnRejection(t *testing.T) {
	var calls int32
	var secondHadField atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		req := decodeWire(t, r)
		if n == 1 {
			if req.ReasoningEffort != "high" {
				t.Errorf("first call effort = %q, want high", req.ReasoningEffort)
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"model does not support reasoning_effort"}`))
			return
		}
		secondHadField.Store(req.ReasoningEffort != "")
		_, _ = w.Write([]byte(completionBody("gpt-5-mini", "retried")))
	}))
	defer srv.Close()

	env := reasoningEnv(srv.URL, "high")
	env.Model = "gpt-5-mini"
	resp, err := New(env).Complete(context.Background(), ai.ChatRequest{Tier: ai.TierMain})
	if err != nil {
		t.Fatalf("retry should recover, got %v", err)
	}
	if resp.Text != "retried" {
		t.Fatalf("text = %q", resp.Text)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("calls = %d, want 2 (reject + retry)", got)
	}
	if secondHadField.Load() {
		t.Fatal("retry still sent reasoning_effort")
	}
}

// TestUnrelated400IsNotRetried: a 400 that does not mention reasoning must be a
// hard error (no silent retry loop, no leaked body).
func TestUnrelated400IsNotRetried(t *testing.T) {
	const secret = "private-user-prompt-and-key"
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(secret))
	}))
	defer srv.Close()

	env := reasoningEnv(srv.URL, "high")
	env.Model = "gpt-5-mini"
	_, err := New(env).Complete(context.Background(), ai.ChatRequest{Tier: ai.TierMain})
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("unsafe or missing error: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls = %d, want 1 (no retry for unrelated 400)", got)
	}
}

// TestSupportsReasoningEffortClassifier documents the model-tag rule directly.
func TestSupportsReasoningEffortClassifier(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  bool
	}{
		{"gpt-5-mini", true},
		{"o1", true},
		{"o9-preview", true},
		{"o10", true}, // /o[1-9]/ matches the leading "o1", exactly like v1
		{"gemini-2.5-pro", false},
		{"claude-sonnet-4.5", false},
		{"llama-3.3-70b", false},
	} {
		if got := supportsReasoningEffort(tc.model); got != tc.want {
			t.Errorf("supportsReasoningEffort(%q) = %v, want %v", tc.model, got, tc.want)
		}
	}
}

// TestThinkingEffortEnvNameReachesWire proves the env NAME (not just a struct
// field) is consumed end to end: LoadEnv(THINKING_EFFORT) -> provider.New ->
// reasoning_effort on the wire. This is the consumer-coverage guard for the
// newly supported variable.
func TestThinkingEffortEnvNameReachesWire(t *testing.T) {
	var got atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(decodeWire(t, r).ReasoningEffort)
		_, _ = w.Write([]byte(completionBody("gpt-5-mini", "ok")))
	}))
	defer srv.Close()

	env := config.LoadEnv(func(k string) (string, bool) {
		switch k {
		case "THINKING_EFFORT":
			return "medium", true
		case "RHIN_API_BASE_URL":
			return srv.URL, true
		case "AI_MODEL":
			return "gpt-5-mini", true
		}
		return "", false
	})
	if _, err := New(env).Complete(context.Background(), ai.ChatRequest{Tier: ai.TierMain}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if v := got.Load().(string); v != "medium" {
		t.Fatalf("THINKING_EFFORT env did not reach the wire: reasoning_effort=%q", v)
	}
}

// TestChatWireMatchesNodeContract pins the actual v1 request body contract
// (chatClient.js:382-398) field by field rather than only asserting absences:
//
//	model, max_tokens, stream:false, messages always;
//	tools + tool_choice only when tools are advertised;
//	reasoning_effort only for a reasoning model with a valid effort;
//	temperature never sent unless the caller set one (o-series rejects it).
func TestChatWireMatchesNodeContract(t *testing.T) {
	cases := []struct {
		name        string
		model       string
		effort      string
		tools       bool
		temperature float64
		wantKeys    []string
		dropKeys    []string
	}{
		{
			name:     "plain model, no tools, no effort",
			model:    "claude-sonnet-4.5",
			wantKeys: []string{"model", "max_tokens", "stream", "messages"},
			dropKeys: []string{"tools", "tool_choice", "reasoning_effort", "temperature"},
		},
		{
			name:  "reasoning model with effort",
			model: "gpt-5-mini", effort: "high",
			wantKeys: []string{"model", "max_tokens", "stream", "messages", "reasoning_effort"},
			dropKeys: []string{"tools", "tool_choice", "temperature"},
		},
		{
			name:  "tools add tool_choice auto",
			model: "claude-sonnet-4.5", tools: true,
			wantKeys: []string{"model", "max_tokens", "stream", "messages", "tools", "tool_choice"},
			dropKeys: []string{"reasoning_effort", "temperature"},
		},
		{
			name:  "explicit temperature is forwarded",
			model: "claude-sonnet-4.5", temperature: 0.4,
			wantKeys: []string{"model", "max_tokens", "stream", "messages", "temperature"},
			dropKeys: []string{"tools", "tool_choice", "reasoning_effort"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw atomic.Value
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				raw.Store(string(b))
				_, _ = w.Write([]byte(completionBody(tc.model, "ok")))
			}))
			defer srv.Close()

			env := reasoningEnv(srv.URL, tc.effort)
			env.Model = tc.model
			req := ai.ChatRequest{Tier: ai.TierMain, Temperature: tc.temperature}
			if tc.tools {
				req.Tools = []ai.ToolSpec{{
					Name: "web_search", Description: "d",
					Parameters: json.RawMessage(`{"type":"object"}`),
				}}
			}
			if _, err := New(env).Complete(context.Background(), req); err != nil {
				t.Fatalf("complete: %v", err)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal([]byte(raw.Load().(string)), &body); err != nil {
				t.Fatalf("body not JSON: %v", err)
			}
			for _, k := range tc.wantKeys {
				if _, ok := body[k]; !ok {
					t.Errorf("missing required wire field %q; body=%v", k, keysOf(body))
				}
			}
			for _, k := range tc.dropKeys {
				if _, ok := body[k]; ok {
					t.Errorf("unexpected wire field %q; body=%v", k, keysOf(body))
				}
			}
			// stream must be the literal false, per v1.
			if s, ok := body["stream"]; ok && string(s) != "false" {
				t.Errorf("stream = %s, want false", s)
			}
			// tool_choice must be "auto" when present, matching v1's default.
			if tc_ := body["tool_choice"]; len(tc_) > 0 && string(tc_) != `"auto"` {
				t.Errorf("tool_choice = %s, want \"auto\"", tc_)
			}
		})
	}
}

// keysOf returns the body's keys for a failure message (never values: a prompt
// or credential must not reach test logs).
func keysOf(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestEditImageGenerationContract is the endpoint regression: EditImage must
// POST /images/generations (v1 rhinImageEdit.js:315) carrying the exact
// generation field set, NOT /chat/completions. This replaces the prior chat
// round-trip assertion, which encoded the wrong backend.
func TestEditImageGenerationContract(t *testing.T) {
	var path atomic.Value
	var rawBody atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path.Store(r.URL.Path)
		b, _ := io.ReadAll(r.Body)
		rawBody.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + base64Encode(pngFixture(t)) + `"}]}`))
	}))
	defer srv.Close()

	env := testEnv(srv.URL)
	env.ImageEditModel = "edit-model"
	c := New(env)
	out, err := c.EditImage(context.Background(), ai.ImageEditRequest{
		Prompt: "make it chibi",
		Image:  ai.MediaPart{MimeType: "image/png", Data: pngFixture(t)},
	})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	if string(out.Data) != string(pngFixture(t)) || out.MimeType != "image/png" {
		t.Fatalf("image bytes/mime mismatch: mime=%q", out.MimeType)
	}
	if got := path.Load().(string); got != "/images/generations" {
		t.Fatalf("EditImage path = %q, want /images/generations (source contract)", got)
	}
	var req map[string]json.RawMessage
	if err := json.Unmarshal([]byte(rawBody.Load().(string)), &req); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	// Every field v1 rhinImageEdit.js:168-212 sends must be present.
	for _, k := range []string{
		"model", "prompt", "n", "size", "quality", "background", "image_detail",
		"output_format", "codec", "response_format", "watermark",
		"image", "image_url", "images",
	} {
		if _, ok := req[k]; !ok {
			t.Errorf("missing generation field %q; body keys=%v", k, keysOf(req))
		}
	}
	// PNG codec must NOT carry output_compression (v1:179-181).
	if _, ok := req["output_compression"]; ok {
		t.Error("output_compression sent for png codec")
	}
	if string(req["model"]) != `"edit-model"` {
		t.Errorf("model = %s", req["model"])
	}
	if string(req["n"]) != "1" || string(req["watermark"]) != "false" {
		t.Errorf("n/watermark = %s/%s", req["n"], req["watermark"])
	}
	if string(req["response_format"]) != `"b64_json"` {
		t.Errorf("response_format = %s, want b64_json", req["response_format"])
	}
	var images []string
	if err := json.Unmarshal(req["images"], &images); err != nil || len(images) != 1 ||
		!strings.HasPrefix(images[0], "data:image/png;base64,") {
		t.Fatalf("images not a data URI: %s", req["images"])
	}
}

// TestGenerationOptionsReachRequest drives typed IMAGE_EDIT_* env values through
// New -> the /images/generations body, proving each source-validated option
// reaches the wire and output_compression appears only for a non-PNG codec
// (v1 rhinImageEdit.js:168-181).
func TestGenerationOptionsReachRequest(t *testing.T) {
	var body atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + base64Encode(pngFixture(t)) + `"}]}`))
	}))
	defer srv.Close()

	env := testEnv(srv.URL)
	env.ImageEditModel = "edit-model"
	env.ImageEditSize = "1536x1024"
	env.ImageEditQuality = "high"
	env.ImageEditBackground = "transparent"
	env.ImageEditDetail = "original"
	env.ImageEditCodec = "jpeg"
	env.ImageEditResponseFmt = "json" // resolved to b64_json on the wire
	env.ImageEditCompression = 42
	env.ImageEditMaxOutputMB = 16

	if _, err := New(env).EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	var req map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body.Load().(string)), &req); err != nil {
		t.Fatalf("body: %v", err)
	}
	for k, want := range map[string]string{
		"size":            `"1536x1024"`,
		"quality":         `"high"`,
		"background":      `"transparent"`,
		"image_detail":    `"original"`,
		"output_format":   `"jpeg"`,
		"codec":           `"jpeg"`,
		"response_format": `"b64_json"`,
	} {
		if string(req[k]) != want {
			t.Errorf("%s = %s, want %s", k, req[k], want)
		}
	}
	if string(req["output_compression"]) != "42" {
		t.Errorf("output_compression = %s, want 42 for jpeg", req["output_compression"])
	}
}

// TestMaxOutputBytesBoundsDecode proves IMAGE_EDIT_MAX_OUTPUT_MB caps the
// decoded result: an oversized base64 payload is rejected, not allocated.
func TestMaxOutputBytesBoundsDecode(t *testing.T) {
	huge := make([]byte, (1<<20)+1) // > 1 MiB cap after decode
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + base64Encode(huge) + `"}]}`))
	}))
	defer srv.Close()

	env := testEnv(srv.URL)
	env.ImageEditModel = "edit-model"
	env.ImageEditMaxOutputMB = 1
	if _, err := New(env).EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"}); err == nil {
		t.Fatal("oversized image result should be rejected")
	}
}

// TestEditImageResultURLGoesThroughGuard proves a JSON envelope carrying a url
// (not inline bytes) is routed through the installed SSRF guard: a loopback
// target is refused, and the error never echoes the URL. A real external fetch
// cannot run in tests, so the guard-engagement is what is asserted.
func TestEditImageResultURLGoesThroughGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Loopback result URL: must be blocked by SafeFetch, not fetched.
		_, _ = w.Write([]byte(`{"data":[{"url":"http://127.0.0.1:9/secret-key-in-url.png"}]}`))
	}))
	defer srv.Close()

	env := testEnv(srv.URL)
	env.ImageEditModel = "edit-model"
	_, err := New(env).EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"})
	if err == nil {
		t.Fatal("loopback result URL should be blocked by the SSRF guard")
	}
	if !errors.Is(err, aitools.ErrPrivateAddress) {
		t.Fatalf("guard cause not preserved: %v", err)
	}
	if strings.Contains(err.Error(), "secret-key-in-url") {
		t.Fatalf("error leaked the result URL path: %v", err)
	}
}

// TestEditImageRelativeResultURLResolvesToProvider guards the provider-relative
// URL branch: a "/path" result is fetched against the provider origin (still
// bounded and SSRF-checked), never an arbitrary host.
func TestEditImageResultURLRelativeResolves(t *testing.T) {
	// The provider origin is a loopback httptest server, so SafeFetch blocks it;
	// the point is that a relative URL is joined to baseURL before the guard runs,
	// not passed as a scheme-relative host.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"url":"/files/out.png"}]}`))
	}))
	defer srv.Close()

	env := testEnv(srv.URL)
	env.ImageEditModel = "edit-model"
	_, err := New(env).EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"})
	if err == nil || !strings.Contains(err.Error(), "image result fetch failed") {
		t.Fatalf("relative result URL should be joined then blocked by the guard: %v", err)
	}
}
