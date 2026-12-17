package provider

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

// TestEditImageNoFallbackOnServerError proves a 5xx primary failure is terminal
// (RhinAI may have billed work), so it never calls the RhinAPI fallback.
func TestEditImageNoFallbackOnServerError(t *testing.T) {
	var gatewayHits atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()

	langley := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/images/generations" {
			t.Errorf("langley path = %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer langley.Close()

	rc, err := rhinapi.New(gateway.URL, "rhinapi-key", nil)
	if err != nil {
		t.Fatalf("rhinapi.New: %v", err)
	}
	c := New(testEnv(langley.URL))
	c.RhinAPI = rc
	_, err = c.EditImage(context.Background(), ai.ImageEditRequest{
		Prompt: "p",
		Image:  ai.MediaPart{Data: tinyPNG(t), MimeType: "image/png"},
	})
	if err == nil {
		t.Fatal("expected 5xx error, got nil")
	}
	if gatewayHits.Load() != 0 {
		t.Fatalf("gateway hits = %d, want 0 (5xx is not proof of no work)", gatewayHits.Load())
	}
}

// TestEditImageNoFallbackOnFixedError proves a 400 answer stops without the
// RhinAPI fallback.
func TestEditImageNoFallbackOnFixedError(t *testing.T) {
	var gatewayHits atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()

	langley := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer langley.Close()

	rc, err := rhinapi.New(gateway.URL, "rhinapi-key", nil)
	if err != nil {
		t.Fatalf("rhinapi.New: %v", err)
	}
	c := New(testEnv(langley.URL))
	c.RhinAPI = rc
	_, err = c.EditImage(context.Background(), ai.ImageEditRequest{
		Prompt: "p",
		Image:  ai.MediaPart{Data: tinyPNG(t), MimeType: "image/png"},
	})
	if err == nil {
		t.Fatal("expected fixed error, got nil")
	}
	if gatewayHits.Load() != 0 {
		t.Fatalf("gateway hits = %d, want 0 (no fallback on 4xx)", gatewayHits.Load())
	}
}

// TestCompleteUnsetBaseReportsConfiguration proves an empty RHIN_API_BASE_URL
// surfaces the sentinel so handlers can answer "API belum di set" instead of a
// generic failure (it used to build an unroutable relative request).
func TestCompleteUnsetBaseReportsConfiguration(t *testing.T) {
	c := New(config.Env{Model: "m"})
	_, err := c.Complete(context.Background(), ai.ChatRequest{Tier: ai.TierMain})
	if !errors.Is(err, ErrAPINotConfigured) {
		t.Fatalf("err = %v, want ErrAPINotConfigured", err)
	}
	if !strings.Contains(err.Error(), "RHIN_API_BASE_URL") {
		t.Fatalf("error should name the unset env: %v", err)
	}
}
