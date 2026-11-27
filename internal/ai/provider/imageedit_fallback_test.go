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
)

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

// TestEditImageFallbackOnTransient proves a 5xx Langley failure falls back to
// the Termai img2img endpoint (v1 rhinImageEdit.js:355-365) and returns the
// fallback bytes.
func TestEditImageFallbackOnTransient(t *testing.T) {
	var termaiHits atomic.Int32
	termai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		termaiHits.Add(1)
		if r.URL.Path != "/api/img2img/edit" || r.URL.Query().Get("key") != "termai-key" {
			t.Errorf("termai request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(tinyPNG(t))
	}))
	defer termai.Close()

	langley := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/images/generations" {
			t.Errorf("langley path = %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer langley.Close()

	c := New(config.Env{
		APIBaseURL:  langley.URL,
		XTermAPIURL: termai.URL,
		XTermAPIKey: "termai-key",
	})
	out, err := c.EditImage(context.Background(), ai.ImageEditRequest{
		Prompt: "p",
		Image:  ai.MediaPart{Data: tinyPNG(t), MimeType: "image/png"},
	})
	if err != nil {
		t.Fatalf("EditImage with fallback: %v", err)
	}
	if termaiHits.Load() != 1 {
		t.Fatalf("termai hits = %d, want 1", termaiHits.Load())
	}
	if out.MimeType != "image/png" || len(out.Data) == 0 {
		t.Fatalf("fallback output = %+v", out)
	}
}

// TestEditImageNoFallbackOnFixedError proves a 400 answer stops without the
// Termai fallback (v1 rhinImageEdit.js:350-354).
func TestEditImageNoFallbackOnFixedError(t *testing.T) {
	var termaiHits atomic.Int32
	termai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		termaiHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer termai.Close()

	langley := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer langley.Close()

	c := New(config.Env{
		APIBaseURL:  langley.URL,
		XTermAPIURL: termai.URL,
		XTermAPIKey: "termai-key",
	})
	_, err := c.EditImage(context.Background(), ai.ImageEditRequest{
		Prompt: "p",
		Image:  ai.MediaPart{Data: tinyPNG(t), MimeType: "image/png"},
	})
	if err == nil {
		t.Fatal("expected fixed error, got nil")
	}
	if termaiHits.Load() != 0 {
		t.Fatalf("termai hits = %d, want 0 (no fallback on 4xx)", termaiHits.Load())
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
