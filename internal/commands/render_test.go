package commands

import (
	"image"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
)

func TestWrapMemeLinesMatchesV1(t *testing.T) {
	lines := wrapMemeLines("ONE TWO THREE FOUR FIVE SIX SEVEN EIGHT")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3: %q", len(lines), lines)
	}
	if !strings.HasSuffix(lines[2], "...") {
		t.Fatalf("overflow line must carry the ellipsis: %q", lines[2])
	}
	for _, line := range lines {
		if len(line) > 13 { // 10 chars + "..." on the last line
			t.Fatalf("line too long: %q", line)
		}
	}
}

func TestMemeFontSizeMatchesV1(t *testing.T) {
	// longest=10 -> denominator 7 -> 512/7 = 73 -> capped at 72.
	if got := memeFontSize(512, []string{"ABCDEFGHIJ"}); got != 72 {
		t.Fatalf("font size = %d, want 72", got)
	}
	// longest=1 -> denominator 6 -> 512/6=85 -> still capped at 72.
	if got := memeFontSize(512, []string{"A"}); got != 72 {
		t.Fatalf("font size = %d, want 72", got)
	}
}

func TestDrawMemeTextPaintsWhitePixels(t *testing.T) {
	canvas := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	out := drawMemeText(canvas, "TOP TEXT", "")
	white := 0
	for y := 0; y < 200; y++ {
		for x := 0; x < 512; x++ {
			r, g, b, _ := out.At(x, y).RGBA()
			if r > 0xf000 && g > 0xf000 && b > 0xf000 {
				white++
			}
		}
	}
	if white == 0 {
		t.Fatal("drawMemeText left no white pixels in the top text area")
	}
}

// resetMemeFont clears the once-cached runtime font so a test can exercise a
// different RHINZERO_MEME_FONT.
func resetMemeFont(t *testing.T) {
	t.Helper()
	memeFacesMu.Lock()
	memeFaces = map[int]font.Face{}
	memeFacesMu.Unlock()
	memeFontOnce = sync.Once{}
	memeFont = nil
	t.Cleanup(func() {
		memeFacesMu.Lock()
		memeFaces = map[int]font.Face{}
		memeFacesMu.Unlock()
		memeFontOnce = sync.Once{}
		memeFont = nil
	})
}

func TestMemeFontValidCustomPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "custom.ttf")
	if err := os.WriteFile(path, gobold.TTF, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RHINZERO_MEME_FONT", path)
	resetMemeFont(t)

	if got := memeFontPath(); got != path {
		t.Fatalf("resolved font path = %q, want %q", got, path)
	}
	if loadMemeFont() == nil {
		t.Fatal("custom font did not parse")
	}
	canvas := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	out := drawMemeText(canvas, "CUSTOM", "")
	if !hasWhite(out) {
		t.Fatal("custom font rendered no text")
	}
}

func TestMemeFontInvalidPathFallsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.ttf")
	if err := os.WriteFile(path, []byte("not a font"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RHINZERO_MEME_FONT", path)
	resetMemeFont(t)

	canvas := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	out := drawMemeText(canvas, "FALLBACK", "")
	if !hasWhite(out) {
		t.Fatal("GoBold fallback rendered no text for an invalid custom font")
	}
}

func hasWhite(img *image.NRGBA) bool {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			if r > 0xf000 && g > 0xf000 && bl > 0xf000 {
				return true
			}
		}
	}
	return false
}
