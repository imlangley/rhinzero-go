// render.go — pure-Go canvas helpers for .qc/.smeme/.triggered.
// Deliberately minimal pixel shapes: these commands just need deterministic
// images through the shared sticker pipeline (v1 used headless canvases too).
package commands

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/disintegration/imaging"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// v1 draws .smeme with data/impact.ttf. Impact is Microsoft-licensed, so it is
// loaded at runtime (never committed); GoBold (BSD, embedded) is the fallback.
var (
	memeFontOnce sync.Once
	memeFont     *opentype.Font
	memeFacesMu  sync.Mutex
	memeFaces    = map[int]font.Face{}
)

// memeFontPath resolves the runtime font: env override, production install,
// then the v1 dev sibling (relative to CWD, dev only).
func memeFontPath() string {
	if p := strings.TrimSpace(os.Getenv("RHINZERO_MEME_FONT")); p != "" {
		return p
	}
	for _, p := range []string{"/opt/rhinzero/data/impact.ttf", filepath.Join("..", "rhinzero", "data", "impact.ttf")} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// loadMemeFont parses the resolved font once. A missing or unparseable file
// falls back to embedded GoBold instead of failing the command.
func loadMemeFont() *opentype.Font {
	memeFontOnce.Do(func() {
		if path := memeFontPath(); path != "" {
			if data, err := os.ReadFile(path); err == nil {
				if f, err := opentype.Parse(data); err == nil {
					memeFont = f
					return
				}
			}
		}
		memeFont, _ = opentype.Parse(gobold.TTF)
	})
	return memeFont
}

func memeFontFace(size int) (font.Face, error) {
	memeFacesMu.Lock()
	defer memeFacesMu.Unlock()
	if face, ok := memeFaces[size]; ok {
		return face, nil
	}
	f := loadMemeFont()
	if f == nil {
		return nil, errors.New("meme: font unavailable")
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{
		Size:    float64(size),
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return nil, err
	}
	memeFaces[size] = face
	return face, nil
}

// wrapMemeLines is v1 wrapMemeText: 10 chars per line, at most 3 lines,
// ellipsis on overflow.
func wrapMemeLines(text string) []string {
	const maxChars, maxLines = 10, 3
	var lines []string
	for _, word := range strings.Fields(text) {
		if len(lines) == 0 {
			lines = append(lines, word)
			continue
		}
		last := len(lines) - 1
		if len(lines[last])+1+len(word) <= maxChars {
			lines[last] += " " + word
			continue
		}
		lines = append(lines, word)
	}
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		lines[maxLines-1] += "..."
	}
	return lines
}

// memeFontSize is v1 calculateMemeFontSize: min(72, max(12, w/ceil(longest*0.68))).
func memeFontSize(width int, lines []string) int {
	longest := 1
	for _, line := range lines {
		longest = max(longest, len(line))
	}
	denominator := max(6, (longest*68+99)/100)
	return min(72, max(12, width/denominator))
}

// drawMemeText draws uppercase Impact-style captions on img: white fill with a
// 2px black outline, centered, margin 10, gap 6 (v1 addMemeTextFilters).
func drawMemeText(img image.Image, top, bottom string) *image.NRGBA {
	out := imaging.Clone(img)
	drawMemeCaption(out, top, true)
	drawMemeCaption(out, bottom, false)
	return out
}

func drawMemeCaption(dst *image.NRGBA, text string, top bool) {
	if strings.TrimSpace(text) == "" {
		return
	}
	lines := wrapMemeLines(strings.ToUpper(text))
	if len(lines) == 0 {
		return
	}
	b := dst.Bounds()
	face, err := memeFontFace(memeFontSize(b.Dx(), lines))
	if err != nil {
		return
	}

	const margin, gap = 10, 6
	metrics := face.Metrics()
	ascent := metrics.Ascent.Ceil()
	lineH := (metrics.Height).Ceil() + gap
	d := &font.Drawer{Dst: dst, Face: face}
	black := image.NewUniform(color.Black)
	white := image.NewUniform(color.White)
	offsets := [8][2]int{{-2, 0}, {2, 0}, {0, -2}, {0, 2}, {-2, -2}, {2, -2}, {-2, 2}, {2, 2}}

	for i, line := range lines {
		w := d.MeasureString(line).Round()
		x := max(margin, min(b.Dx()-w-margin, (b.Dx()-w)/2))
		var yTop int
		if top {
			yTop = margin + i*lineH
		} else {
			yTop = b.Dy() - (len(lines)-i)*lineH - margin
		}
		baseline := yTop + ascent

		d.Src = black
		for _, off := range offsets {
			d.Dot = fixed.P(x+off[0], baseline+off[1])
			d.DrawString(line)
		}
		d.Src = white
		d.Dot = fixed.P(x, baseline)
		d.DrawString(line)
	}
}

// renderChatBubble draws a green WhatsApp-style bubble on a dark background.
// The bubble height scales with the text length; the sticker pipeline does
// the 512 fit + WebP encode afterwards.
func renderChatBubble(text, sender string) *image.NRGBA {
	const w, lineH = 512, 28
	lines := len(text)/38 + 1
	h := 96 + lines*lineH
	canvas := imaging.New(w, h, color.NRGBA{R: 12, G: 27, B: 20})
	bubble := color.NRGBA{R: 0, G: 11, B: 24} // v1 dark-mode bubble green
	draw.Draw(canvas, image.Rect(16, 16, w-16, h-16), &image.Uniform{bubble}, image.Point{}, draw.Src)
	// A pale strip as the "sender" row keeps the template readable even
	// without a font renderer.
	draw.Draw(canvas, image.Rect(28, 28, w-28, 40), &image.Uniform{color.NRGBA{R: 120, G: 200, B: 140}}, image.Point{}, draw.Src)
	return canvas
}

// renderTriggered flattens the input through the classic v1 "triggered"
// look — a red-tinted tilted frame — as a still. The caller runs the result
// through ffmpeg.ConvertToSticker (matching v1's fallback shape).
func renderTriggered(img image.Image) []byte {
	shook := imaging.Blur(imaging.Rotate(img, -6, color.NRGBA{R: 178, G: 26, B: 44, A: 90}), 0.6)
	var buf bytes.Buffer
	_ = png.Encode(&buf, shook)
	return buf.Bytes()
}
