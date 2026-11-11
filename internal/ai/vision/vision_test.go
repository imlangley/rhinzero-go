package vision

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// 1x1 transparent PNG (valid magic bytes for DetectContentType).
var pngBytes = []byte{
	0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R',
	0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0, 0x1f, 0x15, 0xc4, 0x89,
}

type editProviderFunc func(context.Context, ai.ImageEditRequest) (ai.ImageEditResponse, error)

func (f editProviderFunc) EditImage(ctx context.Context, req ai.ImageEditRequest) (ai.ImageEditResponse, error) {
	return f(ctx, req)
}

func TestValidateImage(t *testing.T) {
	if _, err := ValidateImage(pngBytes, ""); err != nil {
		t.Fatalf("png rejected: %v", err)
	}
	if _, err := ValidateImage(nil, ""); err == nil {
		t.Fatal("empty accepted")
	}
	if _, err := ValidateImage(make([]byte, MaxImageBytes+1), ""); err == nil {
		t.Fatal("oversized accepted")
	}
	// Text bytes must be rejected (not a real image).
	if _, err := ValidateImage([]byte("hello world this is not an image"), ""); err == nil {
		t.Fatal("text accepted")
	}
	// GIF is deliberately not in the allowed set.
	gif := []byte("GIF89a" + strings.Repeat("\x00", 20))
	if _, err := ValidateImage(gif, ""); err == nil {
		t.Fatal("gif accepted")
	}
}

func TestRunImageEditPresetAndFilter(t *testing.T) {
	var gotPrompt string
	var gotImage ai.MediaPart
	ep := editProviderFunc(func(_ context.Context, req ai.ImageEditRequest) (ai.ImageEditResponse, error) {
		gotPrompt, gotImage = req.Prompt, req.Image
		return ai.ImageEditResponse{Data: pngBytes, MimeType: "image/png"}, nil
	})

	// Catalog preset by name.
	out, err := RunImageEdit(context.Background(), ep, "chibi", "", pngBytes)
	if err != nil {
		t.Fatalf("chibi edit: %v", err)
	}
	if !strings.Contains(gotPrompt, "chibi anime style") {
		t.Fatalf("chibi prompt: %q", gotPrompt)
	}
	if string(out.Data) != string(pngBytes) {
		t.Fatal("output bytes mismatch")
	}
	_ = gotImage

	// Catalog edit by alias name (jadifigur = tofigur prompt).
	if _, err := RunImageEdit(context.Background(), ep, "jadifigur", "", pngBytes); err != nil {
		t.Fatalf("jadifigur: %v", err)
	}
	if !strings.Contains(gotPrompt, "1/7 scale figure") {
		t.Fatalf("jadifigur prompt: %q", gotPrompt)
	}

	// Free text passes through when no catalog name matches.
	if _, err := RunImageEdit(context.Background(), ep, "unknown-name", "make it sparkly", pngBytes); err != nil {
		t.Fatalf("free text: %v", err)
	}
	if gotPrompt != "make it sparkly" {
		t.Fatalf("free text prompt: %q", gotPrompt)
	}

	// txt2img: no image.
	if _, err := RunImageEdit(context.Background(), ep, "", "a red fox in snow", nil); err != nil {
		t.Fatalf("txt2img: %v", err)
	}
	if gotImage.Data != nil {
		t.Fatal("txt2img carried an image")
	}

	// Both empty → error.
	if _, err := RunImageEdit(context.Background(), ep, "", "", nil); err == nil {
		t.Fatal("empty prompt accepted")
	}
}

// TestRunImageEditRejectsBadProviderOutput proves the provider's OUTPUT is
// validated by magic bytes, not trusted: arbitrary binary, empty data, and
// oversized payloads must all be rejected before a caller can send them.
func TestRunImageEditRejectsBadProviderOutput(t *testing.T) {
	cases := []struct {
		name string
		resp ai.ImageEditResponse
	}{
		{"arbitrary binary with lying mime", ai.ImageEditResponse{Data: []byte("#!/bin/sh\nrm -rf /\n"), MimeType: "image/jpeg"}},
		{"empty data", ai.ImageEditResponse{Data: nil, MimeType: "image/png"}},
		{"oversized", ai.ImageEditResponse{Data: make([]byte, MaxImageBytes+1), MimeType: "image/png"}},
		{"gif rejected", ai.ImageEditResponse{Data: append([]byte("GIF89a"), make([]byte, 20)...), MimeType: "image/gif"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ep := editProviderFunc(func(context.Context, ai.ImageEditRequest) (ai.ImageEditResponse, error) {
				return tc.resp, nil
			})
			if _, err := RunImageEdit(context.Background(), ep, "", "make it blue", nil); err == nil {
				t.Fatal("bad provider output was accepted")
			}
		})
	}
}

// TestRunImageEditSniffsOutputMime: a truthful-looking MIME claim is replaced
// with the sniffed one so downstream senders never carry a lie.
func TestRunImageEditSniffsOutputMime(t *testing.T) {
	ep := editProviderFunc(func(context.Context, ai.ImageEditRequest) (ai.ImageEditResponse, error) {
		return ai.ImageEditResponse{Data: pngBytes, MimeType: "image/jpeg"}, nil // lie
	})
	out, err := RunImageEdit(context.Background(), ep, "", "make it blue", nil)
	if err != nil {
		t.Fatalf("valid png rejected: %v", err)
	}
	if out.MimeType != "image/png" {
		t.Errorf("mime = %q, want sniffed image/png", out.MimeType)
	}
}

func TestCatalogLists(t *testing.T) {
	for _, want := range []string{"naruto", "luffy", "cyberpunk", "disney"} {
		if _, ok := FindPreset(want); !ok {
			t.Errorf("preset %q missing", want)
		}
	}
	// v1 aifilters has no ghibli key — it lives only in the edits map.
	if _, ok := FindPreset("ghibli"); ok {
		t.Error("ghibli must not be a preset (v1 aifilters has no ghibli)")
	}
	for _, want := range []string{"hitamkan", "chibi", "ironman", "jadifigur", "hd", "remove_bg", "ghibli"} {
		if _, ok := FindEdit(want); !ok {
			t.Errorf("edit %q missing", want)
		}
	}
	// Case-insensitive + list renderers work.
	if _, ok := FindPreset("NARUTO"); !ok {
		t.Error("preset lookup not case-insensitive")
	}
	// The list still displays ghibli (v1 hardcodes it in the text).
	if !strings.Contains(PresetList(), "naruto") || !strings.Contains(PresetList(), "ghibli") {
		t.Error("preset list missing entries")
	}
	if !strings.Contains(EditList(), "ironman") {
		t.Error("list renderers missing entries")
	}
}

type providerFunc func(context.Context, ai.ChatRequest) (ai.ChatResponse, error)

func (f providerFunc) Complete(ctx context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	return f(ctx, req)
}
