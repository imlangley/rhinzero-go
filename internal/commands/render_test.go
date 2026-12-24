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

// inkRows returns the first and last canvas row that carries any text.
func inkRows(img *image.NRGBA) (first, last int) {
	first, last = -1, -1
	for y := 0; y < 512; y++ {
		for x := 0; x < 512; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0 {
				if first < 0 {
					first = y
				}
				last = y
				break
			}
		}
	}
	return first, last
}

func inkCols(img *image.NRGBA) (first, last int) {
	first, last = 512, -1
	for y := 0; y < 512; y++ {
		for x := 0; x < 512; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0 {
				first, last = min(first, x), max(last, x)
			}
		}
	}
	return first, last
}

// Line limits are for the embedded fallback font, which is wider than Impact.
var memeLengths = []struct {
	name, text string
	maxLines   int
}{
	{"word", "HAI", 1},
	{"short", "AKIBAT KURANG TIDUR", 2},
	{"medium", "KETIKA TUGASNYA DIKUMPUL BESOK PAGI TAPI BARU MULAI", 4},
	{"long", strings.TrimSpace(strings.Repeat("SATU DUA TIGA EMPAT ", 10)), 7},
	{"huge", strings.TrimSpace(strings.Repeat("LIMA ENAM TUJUH DELAPAN ", 60)), 10},
	{"one long word", strings.Repeat("WKWK", 60), 10},
}

func TestMemeFontShrinksAsTextGrows(t *testing.T) {
	memeFacesMu.Lock()
	defer memeFacesMu.Unlock()
	prev := memeMaxFont + 1
	for _, tc := range memeLengths[:5] {
		l, err := fitMemeText(tc.text, 512-2*memeMargin)
		if err != nil {
			t.Fatal(err)
		}
		if l.size > prev || len(l.lines) > tc.maxLines || l.height() > memeBlockHeight {
			t.Errorf("%s: size %d after %d, %d lines, height %d", tc.name, l.size, prev, len(l.lines), l.height())
		}
		// Everything but the oversized text is drawn in full.
		if got := strings.Join(l.lines, " "); tc.name != "huge" && got != tc.text {
			t.Errorf("%s: text cut to %q", tc.name, got)
		} else if tc.name == "huge" && !strings.HasSuffix(got, "...") {
			t.Errorf("huge: no ellipsis in %q", got)
		}
		prev = l.size
	}
}

func TestMemeTextStaysInsideBalancedMargins(t *testing.T) {
	for _, tc := range memeLengths {
		t.Run(tc.name, func(t *testing.T) {
			canvas := image.NewNRGBA(image.Rect(0, 0, 512, 512))
			topFirst, topLast := inkRows(drawMemeText(canvas, tc.text, ""))
			botFirst, botLast := inkRows(drawMemeText(canvas, "", tc.text))
			if d := topFirst - (511 - botLast); d < -3 || d > 3 {
				t.Errorf("gaps differ: top %d, bottom %d", topFirst, 511-botLast)
			}
			if topFirst < memeMargin-5 || topLast > 512/3+memeMargin+5 || botFirst < 512*2/3-memeMargin-5 {
				t.Errorf("text leaves its third: top %d-%d, bottom %d-%d", topFirst, topLast, botFirst, botLast)
			}
			if l, r := inkCols(drawMemeText(canvas, tc.text, "")); l < memeMargin-5 || r > 512-memeMargin+5 {
				t.Errorf("text leaves the side margins: %d-%d", l, r)
			}
		})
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
