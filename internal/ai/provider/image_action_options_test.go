package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
)

func imageGenStringPtr(s string) *string { return &s }
func imageGenBoolPtr(b bool) *bool       { return &b }
func imageGenInt64Ptr(n int64) *int64    { return &n }

func imageGenServer(t *testing.T, body *atomic.Value) *httptest.Server {
	t.Helper()
	img := base64Encode(pngFixture(t))
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + img + `"}]}`))
	}))
}

func decodeImageBody(t *testing.T, raw string) map[string]json.RawMessage {
	t.Helper()
	var req map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	return req
}

func TestAIParityImageGenerationPerRequestWire(t *testing.T) {
	var body atomic.Value
	srv := imageGenServer(t, &body)
	defer srv.Close()
	env := testEnv(srv.URL)
	env.ImageEditSize = "1536x1024"
	env.ImageEditQuality = "high"
	env.ImageEditBackground = "transparent"
	env.ImageEditDetail = "original"
	env.ImageEditCodec = "jpeg"
	env.ImageEditCompression = 42
	env.ImageEditResponseFmt = "json"
	c := New(env)

	_, err := c.EditImage(context.Background(), ai.ImageEditRequest{
		Prompt: "p",
		Generation: &ai.ImageGenerationOptions{
			Size:             imageGenStringPtr("1024 x 1024"),
			NegativePrompt:   imageGenStringPtr("  blur  "),
			Seed:             imageGenInt64Ptr(42),
			PromptExtend:     imageGenBoolPtr(false),
			Watermark:        imageGenBoolPtr(true),
			PromptExtendMode: imageGenStringPtr("AGENT"),
			EnableThinking:   imageGenBoolPtr(true),
			ThinkingMode:     imageGenBoolPtr(true),
		},
	})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	req := decodeImageBody(t, body.Load().(string))
	for k, want := range map[string]string{
		"size":               `"1024x1024"`,
		"negative_prompt":    `"blur"`,
		"seed":               `42`,
		"prompt_extend":      `false`,
		"watermark":          `true`,
		"prompt_extend_mode": `"agent"`,
		"thinking_mode":      `true`,
		"quality":            `"high"`,
		"background":         `"transparent"`,
		"image_detail":       `"original"`,
		"codec":              `"jpeg"`,
	} {
		if string(req[k]) != want {
			t.Errorf("%s = %s, want %s", k, req[k], want)
		}
	}
	if _, ok := req["enable_thinking"]; ok {
		t.Error("enable_thinking must be dropped when prompt_extend is explicitly false")
	}
	if _, ok := req["output_compression"]; !ok {
		t.Error("output_compression missing for jpeg codec")
	}

	// A later request without an overlay must see the operator/env defaults:
	// per-request options never mutate c.imageOpts.
	if _, err := c.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p2"}); err != nil {
		t.Fatalf("second edit: %v", err)
	}
	req = decodeImageBody(t, body.Load().(string))
	if string(req["size"]) != `"1536x1024"` {
		t.Errorf("second request size = %s, want env default", req["size"])
	}
	if _, ok := req["negative_prompt"]; ok {
		t.Error("second request leaked per-request negative_prompt")
	}
}

func TestAIParityImageGenerationUnsetPreservesEnv(t *testing.T) {
	var body atomic.Value
	srv := imageGenServer(t, &body)
	defer srv.Close()
	env := testEnv(srv.URL)
	env.ImageEditSize = "1536x1024"

	if _, err := New(env).EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	req := decodeImageBody(t, body.Load().(string))
	if string(req["size"]) != `"1536x1024"` {
		t.Errorf("size = %s, want env default", req["size"])
	}
	for _, absent := range []string{"negative_prompt", "seed", "prompt_extend", "prompt_extend_mode", "enable_thinking", "thinking_mode", "output_compression"} {
		if _, ok := req[absent]; ok {
			t.Errorf("%s must be absent when unset", absent)
		}
	}
	if string(req["watermark"]) != "false" {
		t.Errorf("watermark = %s, want default false", req["watermark"])
	}
}

func TestAIParityImageGenerationExplicitFalseAndZero(t *testing.T) {
	var body atomic.Value
	srv := imageGenServer(t, &body)
	defer srv.Close()
	env := testEnv(srv.URL)

	_, err := New(env).EditImage(context.Background(), ai.ImageEditRequest{
		Prompt: "p",
		Generation: &ai.ImageGenerationOptions{
			Size:             imageGenStringPtr("1K"),
			Seed:             imageGenInt64Ptr(0),
			PromptExtend:     imageGenBoolPtr(true),
			Watermark:        imageGenBoolPtr(false),
			PromptExtendMode: imageGenStringPtr("direct"),
			EnableThinking:   imageGenBoolPtr(false),
			ThinkingMode:     imageGenBoolPtr(false),
		},
	})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	req := decodeImageBody(t, body.Load().(string))
	for k, want := range map[string]string{
		"size":               `"1K"`,
		"seed":               `0`,
		"prompt_extend":      `true`,
		"watermark":          `false`,
		"prompt_extend_mode": `"direct"`,
		"enable_thinking":    `false`,
		"thinking_mode":      `false`,
	} {
		if string(req[k]) != want {
			t.Errorf("%s = %s, want %s", k, req[k], want)
		}
	}
}

func TestAIParityImageGenerationConcurrentIsolation(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	img := base64Encode(pngFixture(t))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req map[string]json.RawMessage
		_ = json.Unmarshal(b, &req)
		var prompt string
		_ = json.Unmarshal(req["prompt"], &prompt)
		mu.Lock()
		got[prompt] = string(req["size"])
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + img + `"}]}`))
	}))
	defer srv.Close()
	c := New(testEnv(srv.URL))

	var wg sync.WaitGroup
	for _, tc := range []struct {
		prompt string
		size   string
	}{
		{"a", "1024x1024"},
		{"b", "512x512"},
	} {
		tc := tc
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.EditImage(context.Background(), ai.ImageEditRequest{
				Prompt: tc.prompt,
				Generation: &ai.ImageGenerationOptions{
					Size: imageGenStringPtr(tc.size),
					Seed: imageGenInt64Ptr(int64(len(tc.prompt))),
				},
			})
			if err != nil {
				t.Errorf("%s edit: %v", tc.prompt, err)
			}
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if got["a"] != `"1024x1024"` || got["b"] != `"512x512"` {
		t.Fatalf("concurrent sizes = %+v", got)
	}
}

func TestAIParityImageGenerationInvalidNoRequest(t *testing.T) {
	var mainCalls, fallbackCalls atomic.Int64
	img := base64Encode(pngFixture(t))
	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mainCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + img + `"}]}`))
	}))
	defer main.Close()
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer fallback.Close()

	env := testEnv(main.URL)
	env.XTermAPIURL = fallback.URL
	env.XTermAPIKey = "k"
	c := New(env)
	image := pngFixture(t)
	cases := []struct {
		name string
		gen  *ai.ImageGenerationOptions
		leak string
	}{
		{"size", &ai.ImageGenerationOptions{Size: imageGenStringPtr("huge")}, "huge"},
		{"seed low", &ai.ImageGenerationOptions{Seed: imageGenInt64Ptr(-1)}, "-1"},
		{"seed high", &ai.ImageGenerationOptions{Seed: imageGenInt64Ptr(2147483648)}, "2147483648"},
		{"mode", &ai.ImageGenerationOptions{PromptExtendMode: imageGenStringPtr("turbo")}, "turbo"},
	}
	for _, tc := range cases {
		_, err := c.EditImage(context.Background(), ai.ImageEditRequest{
			Prompt: "p", Image: ai.MediaPart{MimeType: "image/png", Data: image}, Generation: tc.gen,
		})
		if !errors.Is(err, ai.ErrInvalidImageGenerationOptions) {
			t.Fatalf("%s err = %v, want ErrInvalidImageGenerationOptions", tc.name, err)
		}
		if strings.Contains(err.Error(), tc.leak) {
			t.Errorf("%s error leaked raw value: %v", tc.name, err)
		}
	}
	if mainCalls.Load() != 0 || fallbackCalls.Load() != 0 {
		t.Fatalf("invalid options made requests: main=%d fallback=%d", mainCalls.Load(), fallbackCalls.Load())
	}
}

func TestAIParityImageGenerationVisionContext(t *testing.T) {
	var body atomic.Value
	srv := imageGenServer(t, &body)
	defer srv.Close()
	env := testEnv(srv.URL)
	c := New(env)

	ctx := ai.WithImageGeneration(context.Background(), ai.ImageGenerationOptions{
		Size: imageGenStringPtr("2K"),
		Seed: imageGenInt64Ptr(9),
	})
	if _, err := vision.RunImageEdit(ctx, c, "", "cat", nil); err != nil {
		t.Fatalf("vision edit: %v", err)
	}
	req := decodeImageBody(t, body.Load().(string))
	if string(req["size"]) != `"2K"` || string(req["seed"]) != `9` {
		t.Fatalf("vision context body = size %s seed %s", req["size"], req["seed"])
	}
}
