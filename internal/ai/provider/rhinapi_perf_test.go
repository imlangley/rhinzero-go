package provider

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

func mediaPerfProviderPNG(b *testing.B) []byte {
	b.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		b.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func mediaPerfProviderClient(b *testing.B, handler func(*http.Request) (*http.Response, error)) *rhinapi.Client {
	b.Helper()
	rc, err := rhinapi.New("http://rhinapi.perf.test", "perf-key", &http.Client{
		Transport: mediaPerfProviderRT(handler),
	})
	if err != nil {
		b.Fatalf("rhinapi client: %v", err)
	}
	return rc
}

type mediaPerfProviderRT func(*http.Request) (*http.Response, error)

func (f mediaPerfProviderRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mediaPerfProviderJSON(r *http.Request, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     h,
		Request:    r,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func mediaPerfProviderBinary(r *http.Request, contentType string, body []byte) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", contentType)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     h,
		Request:    r,
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
}

func BenchmarkRhinAPIPerfImageFallback(b *testing.B) {
	pngBytes := mediaPerfProviderPNG(b)
	cases := []struct {
		name      string
		req       func() ai.ImageEditRequest
		wantCalls int
	}{
		{
			name: "generate",
			req: func() ai.ImageEditRequest {
				return ai.ImageEditRequest{Prompt: "a cat"}
			},
			wantCalls: 1,
		},
		{
			name: "edit",
			req: func() ai.ImageEditRequest {
				return ai.ImageEditRequest{
					Prompt: "edit a cat",
					Image:  ai.MediaPart{MimeType: "image/png", Data: pngBytes},
				}
			},
			wantCalls: 2,
		},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			calls := 0
			rc := mediaPerfProviderClient(b, func(r *http.Request) (*http.Response, error) {
				calls++
				switch r.URL.Path {
				case "/v1/tools/tourl":
					return mediaPerfProviderJSON(r, `{"data":{"url":"https://93.184.216.34/staged.png"},"meta":{"provider":"perf"}}`), nil
				case "/v1/ai/image", "/v1/ai/image-edit":
					return mediaPerfProviderBinary(r, "image/png", pngBytes), nil
				default:
					return mediaPerfProviderJSON(r, `{"error":{"code":"not_found"}}`), nil
				}
			})
			c := New(config.Env{})
			c.RhinAPI = rc
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				out, err := c.EditImage(context.Background(), tc.req())
				if err != nil {
					b.Fatalf("EditImage: %v", err)
				}
				if len(out.Data) != len(pngBytes) || out.MimeType != "image/png" {
					b.Fatalf("output = mime %q len %d, want image/png %d", out.MimeType, len(out.Data), len(pngBytes))
				}
			}
			b.StopTimer()
			if calls != b.N*tc.wantCalls {
				b.Fatalf("RhinAPI calls = %d, want %d", calls, b.N*tc.wantCalls)
			}
		})
	}
}
