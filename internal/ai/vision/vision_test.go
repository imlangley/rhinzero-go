package vision

import (
	"context"
	"encoding/base64"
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

func TestDataURI(t *testing.T) {
	uri, err := DataURI(pngBytes)
	if err != nil {
		t.Fatalf("DataURI: %v", err)
	}
	if !strings.HasPrefix(uri, "data:image/png;base64,") {
		t.Fatalf("uri prefix: %q", uri[:min(30, len(uri))])
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, "data:image/png;base64,"))
	if err != nil || string(decoded) != string(pngBytes) {
		t.Fatalf("roundtrip: %v", err)
	}
}

func TestRunVisionTurn(t *testing.T) {
	var gotReq ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		gotReq = req
		return ai.ChatResponse{Text: " kucing oren "}, nil
	})
	out, err := RunVisionTurn(context.Background(), p, pngBytes, "apa ini?")
	if err != nil {
		t.Fatalf("RunVisionTurn: %v", err)
	}
	if out != "kucing oren" {
		t.Fatalf("text: %q", out)
	}
	if gotReq.Tier != ai.TierVision || len(gotReq.Messages) != 1 {
		t.Fatalf("request: %+v", gotReq)
	}
	msg := gotReq.Messages[0]
	if len(msg.ImageInputs) != 1 || msg.ImageInputs[0].MimeType != "image/png" {
		t.Fatalf("image inputs: %+v", msg.ImageInputs)
	}
	if msg.Text != "apa ini?" {
		t.Fatalf("question: %q", msg.Text)
	}
	// Default question.
	if _, err := RunVisionTurn(context.Background(), p, pngBytes, "  "); err != nil {
		t.Fatalf("default question: %v", err)
	}
	if gotReq.Messages[0].Text != "Describe this image" {
		t.Fatalf("default question text: %q", gotReq.Messages[0].Text)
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

func TestCatalogLists(t *testing.T) {
	for _, want := range []string{"naruto", "luffy", "cyberpunk", "ghibli", "disney"} {
		if _, ok := FindPreset(want); !ok {
			t.Errorf("preset %q missing", want)
		}
	}
	for _, want := range []string{"hitamkan", "chibi", "ironman", "jadifigur", "hd", "remove_bg"} {
		if _, ok := FindEdit(want); !ok {
			t.Errorf("edit %q missing", want)
		}
	}
	// Case-insensitive + list renderers work.
	if _, ok := FindPreset("NARUTO"); !ok {
		t.Error("preset lookup not case-insensitive")
	}
	if !strings.Contains(PresetList(), "naruto") || !strings.Contains(EditList(), "ironman") {
		t.Error("list renderers missing entries")
	}
}

type providerFunc func(context.Context, ai.ChatRequest) (ai.ChatResponse, error)

func (f providerFunc) Complete(ctx context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	return f(ctx, req)
}
