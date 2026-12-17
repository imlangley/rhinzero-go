package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// rhinAPIImageGateway is a deterministic fake RhinAPI service for image tests.
type rhinAPIImageGateway struct {
	mu          sync.Mutex
	paths       []string
	queries     []url.Values
	bodies      [][]byte
	image       []byte
	contentType string
	tourlURL    string
	failStatus  int
	failCode    string
}

func (g *rhinAPIImageGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body []byte
	if r.Method == http.MethodPost {
		body, _ = io.ReadAll(r.Body)
	}
	g.mu.Lock()
	g.paths = append(g.paths, r.URL.Path)
	g.queries = append(g.queries, r.URL.Query())
	g.bodies = append(g.bodies, body)
	image, contentType, tourlURL := g.image, g.contentType, g.tourlURL
	failStatus, failCode := g.failStatus, g.failCode
	g.mu.Unlock()

	if failStatus != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(failStatus)
		if failCode != "" {
			_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"retryable":true,"outcome_unknown":false}}`, failCode)
		}
		return
	}
	if r.URL.Path == "/v1/tools/tourl" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"data":{"url":%q,"filename":"staged.png","size":%d},"meta":{"request_id":"req-tourl","provider":"catbox","attempts":1}}`,
			tourlURL, len(body))
		return
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(image)
}

func (g *rhinAPIImageGateway) snapshot() ([]string, []url.Values, [][]byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.paths...),
		append([]url.Values(nil), g.queries...),
		append([][]byte(nil), g.bodies...)
}

func startRhinAPIImageGateway(t *testing.T, g *rhinAPIImageGateway) *rhinapi.Client {
	t.Helper()
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	rc, err := rhinapi.New(srv.URL, "rhinapi-key", nil)
	if err != nil {
		t.Fatalf("rhinapi.New: %v", err)
	}
	return rc
}

func startPrimaryImageStatus(t *testing.T, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func testJPEG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

// TestRhinAPIImagePrimarySuccessNoGateway proves a successful primary response
// never touches the RhinAPI fallback.
func TestRhinAPIImagePrimarySuccessNoGateway(t *testing.T) {
	img := pngFixture(t)
	gateway := &rhinAPIImageGateway{image: img, contentType: "image/png"}
	rc := startRhinAPIImageGateway(t, gateway)
	var primaryBody atomic.Value
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/images/generations" {
			t.Errorf("primary path = %q", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		primaryBody.Store(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + base64Encode(img) + `"}]}`))
	}))
	t.Cleanup(primary.Close)

	c := New(testEnv(primary.URL))
	c.RhinAPI = rc
	out, err := c.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "cat", Preset: "style"})
	if err != nil {
		t.Fatalf("EditImage: %v", err)
	}
	var sent struct {
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(primaryBody.Load().([]byte), &sent); err != nil || sent.Prompt != "style\n\ncat" {
		t.Fatalf("primary prompt = %q (err %v), want preset concatenation", sent.Prompt, err)
	}
	if out.MimeType != "image/png" || !bytes.Equal(out.Data, img) {
		t.Fatalf("primary output = mime %q len %d", out.MimeType, len(out.Data))
	}
	if paths, _, _ := gateway.snapshot(); len(paths) != 0 {
		t.Fatalf("gateway calls = %v, want 0", paths)
	}
}

// TestRhinAPIImageSafeNoWorkFallback proves only unconfigured or explicit
// 401/403/429 primary rejections fall back once to prompt-only generation with
// style=auto and no negative_prompt.
func TestRhinAPIImageSafeNoWorkFallback(t *testing.T) {
	img := pngFixture(t)
	cases := []struct {
		name         string
		status       int
		unconfigured bool
	}{
		{"429", http.StatusTooManyRequests, false},
		{"401", http.StatusUnauthorized, false},
		{"403", http.StatusForbidden, false},
		{"unconfigured", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gateway := &rhinAPIImageGateway{
				image: img, contentType: "image/png", tourlURL: "https://93.184.216.34/staged.png",
			}
			rc := startRhinAPIImageGateway(t, gateway)
			var primaryURL string
			if !tc.unconfigured {
				primaryURL = startPrimaryImageStatus(t, tc.status).URL
			}
			c := New(testEnv(primaryURL))
			c.RhinAPI = rc
			req := ai.ImageEditRequest{Prompt: "cat"}
			out, err := c.EditImage(context.Background(), req)
			if err != nil {
				t.Fatalf("EditImage: %v", err)
			}
			if out.MimeType != "image/png" || !bytes.Equal(out.Data, img) {
				t.Fatalf("fallback output = mime %q len %d", out.MimeType, len(out.Data))
			}
			paths, queries, _ := gateway.snapshot()
			if len(paths) != 1 || paths[0] != "/v1/ai/image" {
				t.Fatalf("gateway paths = %v, want [/v1/ai/image]", paths)
			}
			q := queries[0]
			if q.Get("prompt") != "cat" || q.Get("style") != "auto" {
				t.Fatalf("generation query prompt=%q style=%q", q.Get("prompt"), q.Get("style"))
			}
			if q.Has("negative_prompt") {
				t.Fatal("negative_prompt sent with style=auto")
			}
		})
	}
}

// TestRhinAPIImageSourceHandling proves source bytes are staged once via
// tools.tourl, a validated public HTTPS URL is used directly without upload,
// and a private URL is never sent to the public provider.
func TestRhinAPIImageSourceHandling(t *testing.T) {
	source := tinyPNG(t)
	output := pngFixture(t)

	t.Run("bytes staged once", func(t *testing.T) {
		gateway := &rhinAPIImageGateway{
			image: output, contentType: "image/png", tourlURL: "https://93.184.216.34/staged.png",
		}
		rc := startRhinAPIImageGateway(t, gateway)
		primary := startPrimaryImageStatus(t, http.StatusTooManyRequests)
		c := New(testEnv(primary.URL))
		c.RhinAPI = rc
		out, err := c.EditImage(context.Background(), ai.ImageEditRequest{
			Prompt: "edit",
			Image:  ai.MediaPart{MimeType: "image/png", Data: source},
		})
		if err != nil {
			t.Fatalf("EditImage: %v", err)
		}
		if out.MimeType != "image/png" || !bytes.Equal(out.Data, output) {
			t.Fatalf("edit output = mime %q len %d", out.MimeType, len(out.Data))
		}
		paths, queries, bodies := gateway.snapshot()
		if len(paths) != 2 || paths[0] != "/v1/tools/tourl" || paths[1] != "/v1/ai/image-edit" {
			t.Fatalf("gateway paths = %v", paths)
		}
		if !bytes.Equal(bodies[0], source) {
			t.Fatalf("uploaded %d bytes, want source %d", len(bodies[0]), len(source))
		}
		q := queries[1]
		if q.Get("image_url") != "https://93.184.216.34/staged.png" ||
			q.Get("style") != "edit" || q.Get("prompt") != "edit" {
			t.Fatalf("edit query = %v", q)
		}
	})

	t.Run("upload failure not retried", func(t *testing.T) {
		gateway := &rhinAPIImageGateway{
			image: output, contentType: "image/png",
			tourlURL:   "https://93.184.216.34/staged.png",
			failStatus: http.StatusInternalServerError,
		}
		rc := startRhinAPIImageGateway(t, gateway)
		primary := startPrimaryImageStatus(t, http.StatusTooManyRequests)
		c := New(testEnv(primary.URL))
		c.RhinAPI = rc
		_, err := c.EditImage(context.Background(), ai.ImageEditRequest{
			Prompt: "edit",
			Image:  ai.MediaPart{MimeType: "image/png", Data: source},
		})
		if err == nil {
			t.Fatal("expected upload failure")
		}
		var apiErr *rhinapi.Error
		if !errors.As(err, &apiErr) || !apiErr.OutcomeUnknown {
			t.Fatalf("ambiguous upload error not preserved: %v", err)
		}
		paths, _, _ := gateway.snapshot()
		if len(paths) != 1 || paths[0] != "/v1/tools/tourl" {
			t.Fatalf("gateway paths = %v, want one upload and no replay/edit", paths)
		}
	})

	t.Run("public URL direct", func(t *testing.T) {
		gateway := &rhinAPIImageGateway{image: output, contentType: "image/png"}
		rc := startRhinAPIImageGateway(t, gateway)
		primary := startPrimaryImageStatus(t, http.StatusTooManyRequests)
		c := New(testEnv(primary.URL))
		c.RhinAPI = rc
		out, err := c.EditImage(context.Background(), ai.ImageEditRequest{
			Prompt: "edit",
			Image:  ai.MediaPart{URL: "https://93.184.216.34/source.png"},
		})
		if err != nil {
			t.Fatalf("EditImage: %v", err)
		}
		if out.MimeType != "image/png" || !bytes.Equal(out.Data, output) {
			t.Fatalf("edit output = mime %q len %d", out.MimeType, len(out.Data))
		}
		paths, queries, _ := gateway.snapshot()
		if len(paths) != 1 || paths[0] != "/v1/ai/image-edit" {
			t.Fatalf("gateway paths = %v, want only image-edit", paths)
		}
		q := queries[0]
		if q.Get("image_url") != "https://93.184.216.34/source.png" ||
			q.Get("style") != "edit" || q.Get("prompt") != "edit" {
			t.Fatalf("edit query = %v", q)
		}
	})

	t.Run("private URL rejected", func(t *testing.T) {
		gateway := &rhinAPIImageGateway{image: output, contentType: "image/png"}
		rc := startRhinAPIImageGateway(t, gateway)
		primary := startPrimaryImageStatus(t, http.StatusTooManyRequests)
		c := New(testEnv(primary.URL))
		c.RhinAPI = rc
		_, err := c.EditImage(context.Background(), ai.ImageEditRequest{
			Prompt: "edit",
			Image:  ai.MediaPart{URL: "https://127.0.0.1/private.png"},
		})
		if err == nil {
			t.Fatal("private image URL accepted")
		}
		if strings.Contains(err.Error(), "127.0.0.1") {
			t.Fatalf("error leaked private URL: %v", err)
		}
		var he *imageHTTPError
		if !errors.As(err, &he) || he.status != http.StatusTooManyRequests {
			t.Fatalf("primary error not preserved: %v", err)
		}
		if paths, _, _ := gateway.snapshot(); len(paths) != 0 {
			t.Fatalf("gateway calls = %v, want 0", paths)
		}
	})
}

// TestRhinAPIImageIncompatibleOptionsSkipFallback proves explicit unsupported
// generation overlays (including NegativePrompt without explicit anime style)
// and non-default primary output options skip the fallback and preserve the
// primary error; invalid options make no request at all.
func TestRhinAPIImageIncompatibleOptionsSkipFallback(t *testing.T) {
	cases := []struct {
		name        string
		gen         *ai.ImageGenerationOptions
		preset      string
		env         func(*config.Env)
		wantInvalid bool
	}{
		{"size", &ai.ImageGenerationOptions{Size: imageGenStringPtr("1024x1024")}, "", nil, false},
		{"negative prompt", &ai.ImageGenerationOptions{NegativePrompt: imageGenStringPtr("blur")}, "", nil, false},
		{"seed", &ai.ImageGenerationOptions{Seed: imageGenInt64Ptr(7)}, "", nil, false},
		{"prompt extend", &ai.ImageGenerationOptions{PromptExtend: imageGenBoolPtr(false)}, "", nil, false},
		{"watermark", &ai.ImageGenerationOptions{Watermark: imageGenBoolPtr(false)}, "", nil, false},
		{"prompt extend mode", &ai.ImageGenerationOptions{PromptExtendMode: imageGenStringPtr("direct")}, "", nil, false},
		{"enable thinking", &ai.ImageGenerationOptions{EnableThinking: imageGenBoolPtr(true)}, "", nil, false},
		{"thinking mode", &ai.ImageGenerationOptions{ThinkingMode: imageGenBoolPtr(false)}, "", nil, false},
		{"preset", nil, "style", nil, false},
		{"invalid size", &ai.ImageGenerationOptions{Size: imageGenStringPtr("huge")}, "", nil, true},
		{"env codec", nil, "", func(e *config.Env) { e.ImageEditCodec = "jpeg" }, false},
		{"env background", nil, "", func(e *config.Env) { e.ImageEditBackground = "transparent" }, false},
		{"env size", nil, "", func(e *config.Env) { e.ImageEditSize = "1024x1024" }, false},
		{"env quality", nil, "", func(e *config.Env) { e.ImageEditQuality = "high" }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gateway := &rhinAPIImageGateway{
				image: pngFixture(t), contentType: "image/png", tourlURL: "https://93.184.216.34/staged.png",
			}
			rc := startRhinAPIImageGateway(t, gateway)
			env := testEnv(startPrimaryImageStatus(t, http.StatusTooManyRequests).URL)
			if tc.env != nil {
				tc.env(&env)
			}
			c := New(env)
			c.RhinAPI = rc
			_, err := c.EditImage(context.Background(), ai.ImageEditRequest{
				Prompt: "cat", Preset: tc.preset, Generation: tc.gen,
			})
			if err == nil {
				t.Fatal("expected primary error")
			}
			if tc.wantInvalid {
				if !errors.Is(err, ai.ErrInvalidImageGenerationOptions) {
					t.Fatalf("err = %v, want ErrInvalidImageGenerationOptions", err)
				}
			} else {
				var he *imageHTTPError
				if !errors.As(err, &he) || he.status != http.StatusTooManyRequests {
					t.Fatalf("primary error not preserved: %v", err)
				}
			}
			if paths, _, _ := gateway.snapshot(); len(paths) != 0 {
				t.Fatalf("gateway calls = %v, want 0", paths)
			}
		})
	}
}

// TestRhinAPIImageTerminalFailuresNoGateway proves every post-dispatch or
// ambiguous primary failure stays terminal (no duplicate generation).
func TestRhinAPIImageTerminalFailuresNoGateway(t *testing.T) {
	sentinel := errors.New("transport-boom")
	cases := []struct {
		name   string
		mode   string
		status int
	}{
		{"500", "status", http.StatusInternalServerError},
		{"400", "status", http.StatusBadRequest},
		{"422", "status", http.StatusUnprocessableEntity},
		{"malformed", "malformed", 0},
		{"result fetch", "resultfetch", 0},
		{"transport", "transport", 0},
		{"timeout", "timeout", 0},
		{"cancel", "cancel", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gateway := &rhinAPIImageGateway{
				image: pngFixture(t), contentType: "image/png", tourlURL: "https://93.184.216.34/staged.png",
			}
			rc := startRhinAPIImageGateway(t, gateway)
			ctx := context.Background()
			var c *Client
			switch tc.mode {
			case "status":
				c = New(testEnv(startPrimaryImageStatus(t, tc.status).URL))
			case "malformed":
				primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{not json`))
				}))
				t.Cleanup(primary.Close)
				c = New(testEnv(primary.URL))
			case "resultfetch":
				primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"data":[{"url":"http://127.0.0.1:9/x.png"}]}`))
				}))
				t.Cleanup(primary.Close)
				c = New(testEnv(primary.URL))
			case "transport":
				c = New(testEnv("http://provider.invalid"))
				c.http = &http.Client{Transport: failingTransport{func(*http.Request) (*http.Response, error) {
					return nil, sentinel
				}}}
			case "timeout":
				c = New(testEnv("http://provider.invalid"))
				c.imageTimeout = 20 * time.Millisecond
				c.http = &http.Client{Transport: failingTransport{func(r *http.Request) (*http.Response, error) {
					<-r.Context().Done()
					return nil, r.Context().Err()
				}}}
			case "cancel":
				c = New(testEnv("http://provider.invalid"))
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(context.Background())
				cancel()
			}
			c.RhinAPI = rc
			_, err := c.EditImage(ctx, ai.ImageEditRequest{Prompt: "cat"})
			if err == nil {
				t.Fatal("expected error")
			}
			switch tc.mode {
			case "status":
				var he *imageHTTPError
				if !errors.As(err, &he) || he.status != tc.status {
					t.Fatalf("status error = %v, want %d", err, tc.status)
				}
			case "resultfetch":
				if !errors.Is(err, aitools.ErrPrivateAddress) {
					t.Fatalf("result fetch error cause not preserved: %v", err)
				}
			case "transport":
				if !errors.Is(err, sentinel) {
					t.Fatalf("transport cause not preserved: %v", err)
				}
			case "timeout":
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("err = %v, want DeadlineExceeded", err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("err = %v, want Canceled", err)
				}
			}
			if paths, _, _ := gateway.snapshot(); len(paths) != 0 {
				t.Fatalf("gateway calls = %v, want 0", paths)
			}
		})
	}
}

// TestRhinAPIImageOutputValidationAndCaps proves fallback output is sniffed and
// decoded (declared Content-Type is not proof) and the configured output cap is
// enforced without retrying.
func TestRhinAPIImageOutputValidationAndCaps(t *testing.T) {
	t.Run("declared type not trusted", func(t *testing.T) {
		jpegBytes := testJPEG(t)
		gateway := &rhinAPIImageGateway{image: jpegBytes, contentType: "image/png"}
		rc := startRhinAPIImageGateway(t, gateway)
		c := New(testEnv(startPrimaryImageStatus(t, http.StatusTooManyRequests).URL))
		c.RhinAPI = rc
		out, err := c.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "cat"})
		if err != nil {
			t.Fatalf("EditImage: %v", err)
		}
		if out.MimeType != "image/jpeg" || !bytes.Equal(out.Data, jpegBytes) {
			t.Fatalf("output = mime %q len %d, want sniffed jpeg", out.MimeType, len(out.Data))
		}
		if paths, _, _ := gateway.snapshot(); len(paths) != 1 {
			t.Fatalf("gateway calls = %v, want 1", paths)
		}
	})

	t.Run("non image rejected", func(t *testing.T) {
		gateway := &rhinAPIImageGateway{image: []byte("not an image"), contentType: "image/png"}
		rc := startRhinAPIImageGateway(t, gateway)
		c := New(testEnv(startPrimaryImageStatus(t, http.StatusTooManyRequests).URL))
		c.RhinAPI = rc
		if _, err := c.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "cat"}); err == nil {
			t.Fatal("non-image fallback output accepted")
		}
		if paths, _, _ := gateway.snapshot(); len(paths) != 1 {
			t.Fatalf("gateway calls = %v, want 1", paths)
		}
	})

	t.Run("over output cap rejected", func(t *testing.T) {
		gateway := &rhinAPIImageGateway{
			image: paddedPNG(t, (1<<20)+1), contentType: "image/png",
		}
		rc := startRhinAPIImageGateway(t, gateway)
		env := testEnv(startPrimaryImageStatus(t, http.StatusTooManyRequests).URL)
		env.ImageEditMaxOutputMB = 1
		c := New(env)
		c.RhinAPI = rc
		_, err := c.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "cat"})
		if err == nil {
			t.Fatal("oversized fallback output accepted")
		}
		var apiErr *rhinapi.Error
		if !errors.As(err, &apiErr) || apiErr.Code != "response_too_large" {
			t.Fatalf("cap error = %v, want rhinapi response_too_large", err)
		}
		if paths, _, _ := gateway.snapshot(); len(paths) != 1 {
			t.Fatalf("gateway calls = %v, want 1 (no retry)", paths)
		}
	})
}

// TestRhinAPIImageUnconfiguredPrimaryFallbackFailureIsNotConfigError proves
// that when the primary is unset but the RhinAPI fallback was actually
// attempted and failed, the real fallback failure is returned instead of the
// primary-unset sentinel (which commands map to a no-work UsageError). A nil
// fallback still returns ErrAPINotConfigured for the config hint.
func TestRhinAPIImageUnconfiguredPrimaryFallbackFailureIsNotConfigError(t *testing.T) {
	source := tinyPNG(t)
	cases := []struct {
		name    string
		gateway *rhinAPIImageGateway
		req     ai.ImageEditRequest
		check   func(*testing.T, error)
	}{
		{
			name: "service 503",
			gateway: &rhinAPIImageGateway{
				image: pngFixture(t), contentType: "image/png",
				failStatus: http.StatusServiceUnavailable, failCode: "upstream_unavailable",
			},
			req: ai.ImageEditRequest{Prompt: "cat"},
			check: func(t *testing.T, err error) {
				var apiErr *rhinapi.Error
				if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable ||
					apiErr.Code != "upstream_unavailable" {
					t.Fatalf("service error not preserved: %v", err)
				}
			},
		},
		{
			name: "quota",
			gateway: &rhinAPIImageGateway{
				image: pngFixture(t), contentType: "image/png",
				failStatus: http.StatusTooManyRequests, failCode: "rate_limited",
			},
			req: ai.ImageEditRequest{Prompt: "cat"},
			check: func(t *testing.T, err error) {
				var apiErr *rhinapi.Error
				if !errors.As(err, &apiErr) || apiErr.Code != "rate_limited" {
					t.Fatalf("quota error not preserved: %v", err)
				}
			},
		},
		{
			name:    "output",
			gateway: &rhinAPIImageGateway{image: []byte("not an image"), contentType: "image/png"},
			req:     ai.ImageEditRequest{Prompt: "cat"},
			check: func(t *testing.T, err error) {
				if !strings.Contains(err.Error(), "supported image") {
					t.Fatalf("output validation error not preserved: %v", err)
				}
			},
		},
		{
			name:    "source",
			gateway: &rhinAPIImageGateway{image: pngFixture(t), contentType: "image/png"},
			req: ai.ImageEditRequest{
				Prompt: "edit",
				Image:  ai.MediaPart{URL: "https://127.0.0.1/private.png"},
			},
			check: func(t *testing.T, err error) {
				if !strings.Contains(err.Error(), "source URL rejected") {
					t.Fatalf("source rejection error not preserved: %v", err)
				}
			},
		},
		{
			name: "upload",
			gateway: &rhinAPIImageGateway{
				image: pngFixture(t), contentType: "image/png",
				failStatus: http.StatusInternalServerError,
			},
			req: ai.ImageEditRequest{
				Prompt: "edit",
				Image:  ai.MediaPart{MimeType: "image/png", Data: source},
			},
			check: func(t *testing.T, err error) {
				var apiErr *rhinapi.Error
				if !errors.As(err, &apiErr) || !apiErr.OutcomeUnknown {
					t.Fatalf("ambiguous upload error not preserved: %v", err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc := startRhinAPIImageGateway(t, tc.gateway)
			c := New(testEnv("")) // primary unset
			c.RhinAPI = rc
			_, err := c.EditImage(context.Background(), tc.req)
			if err == nil {
				t.Fatal("expected fallback failure")
			}
			if errors.Is(err, ErrAPINotConfigured) {
				t.Fatalf("actual fallback failure classified as ErrAPINotConfigured: %v", err)
			}
			tc.check(t, err)
		})
	}

	t.Run("cancel cause", func(t *testing.T) {
		rc, err := rhinapi.New("http://rhinapi.invalid", "rhinapi-key", &http.Client{
			Transport: failingTransport{func(*http.Request) (*http.Response, error) {
				return nil, context.Canceled
			}},
		})
		if err != nil {
			t.Fatalf("rhinapi.New: %v", err)
		}
		c := New(testEnv(""))
		c.RhinAPI = rc
		_, err = c.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "cat"})
		if err == nil {
			t.Fatal("expected cancel failure")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel cause not preserved: %v", err)
		}
		if errors.Is(err, ErrAPINotConfigured) {
			t.Fatalf("cancel cause classified as ErrAPINotConfigured: %v", err)
		}
	})

	t.Run("nil fallback stays config hint", func(t *testing.T) {
		c := New(testEnv(""))
		_, err := c.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "cat"})
		if !errors.Is(err, ErrAPINotConfigured) {
			t.Fatalf("err = %v, want ErrAPINotConfigured for nil fallback", err)
		}
	})
}

// TestRhinAPIImageTypedErrorPreservedNoRetry proves a typed RhinAPI failure
// stays reachable via errors.As alongside the primary error and is not retried.
func TestRhinAPIImageTypedErrorPreservedNoRetry(t *testing.T) {
	gateway := &rhinAPIImageGateway{
		image: pngFixture(t), contentType: "image/png",
		failStatus: http.StatusTooManyRequests, failCode: "rate_limited",
	}
	rc := startRhinAPIImageGateway(t, gateway)
	c := New(testEnv(startPrimaryImageStatus(t, http.StatusTooManyRequests).URL))
	c.RhinAPI = rc
	_, err := c.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "cat"})
	if err == nil {
		t.Fatal("expected error")
	}
	var he *imageHTTPError
	if !errors.As(err, &he) || he.status != http.StatusTooManyRequests {
		t.Fatalf("primary error not preserved: %v", err)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "rate_limited" || apiErr.Status != http.StatusTooManyRequests {
		t.Fatalf("rhinapi typed error not preserved: %v", err)
	}
	paths, _, _ := gateway.snapshot()
	if len(paths) != 1 || paths[0] != "/v1/ai/image" {
		t.Fatalf("gateway calls = %v, want one generation", paths)
	}
}
