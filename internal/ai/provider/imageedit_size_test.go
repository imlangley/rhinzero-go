package provider

import (
	"bytes"
	"image"
	"image/png"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func TestEditKeepsTheSourceSize(t *testing.T) {
	const gemini = "ag/gemini-3.1-flash-image"
	square, auto := "1024x1024", "auto"
	for _, tc := range []struct {
		name, model, size string
		w, h              int
		gen               *ai.ImageGenerationOptions
		want              string
	}{
		{"photo", gemini, "auto", 1920, 2560, nil, "original"},
		{"combo", "image-combo", "", 90, 160, nil, "original"},
		{"too big for a PNG result", gemini, "auto", 3000, 4000, nil, "auto"},
		{"model asked for auto", gemini, "auto", 90, 160, &ai.ImageGenerationOptions{Size: &auto}, "original"},
		{"explicit size wins", gemini, "auto", 90, 160, &ai.ImageGenerationOptions{Size: &square}, "1024x1024"},
		{"operator size wins", gemini, "1536x1024", 90, 160, nil, "1536x1024"},
		{"gpt has no original", "cx/gpt-5.5-image", "auto", 90, 160, nil, "auto"},
	} {
		var buf bytes.Buffer
		if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, tc.w, tc.h))); err != nil {
			t.Fatal(err)
		}
		req := buildImageRequest(tc.model, "p", ai.MediaPart{Data: buf.Bytes()}, imageOptions{size: tc.size, maxOutput: 16 << 20}, tc.gen)
		if req.Size != tc.want {
			t.Errorf("%s: size = %q, want %q", tc.name, req.Size, tc.want)
		}
	}
	if req := buildImageRequest(gemini, "p", ai.MediaPart{}, imageOptions{size: "auto"}, nil); req.Size != "auto" || req.Image != "" {
		t.Errorf("text only: size = %q", req.Size)
	}
}
