// Package quote renders a square, iOS-style WhatsApp chat bubble entirely in
// Go. It exists so .qc/.iqc can produce a sticker locally: no browser, no
// provider call and no per-request process. The layout follows the supplied
// wa_ios_studio reference (1:1 canvas, uniform contain fit), not its DOM.
package quote

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/disintegration/imaging"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

const (
	canvasSize = 1024
	// Bubble typography at 1024px. The final sticker pipeline downscales the
	// square PNG to 512, so these stay readable after the halving.
	bodySize   = 46
	quoteSize  = 38
	metaSize   = 32
	headerSize = 36
	padX       = 44
	padY       = 34
	radius     = 42
	accentBar  = 6
)

var (
	fontOnce   sync.Once
	parsedFont *opentype.Font
	fontErr    error

	// The chat backdrop never changes, so it is drawn and blurred once per
	// process instead of per sticker (the blur alone costs ~700ms).
	backgroundOnce sync.Once
	background     *image.NRGBA
)

// Input is one quote sticker request. All strings are user/model data, never
// instructions.
type Input struct {
	Text       string
	SenderName string
	Group      bool
	Quote      *Quote
	Timestamp  string
}

// Quote is the replied-to bubble shown inside the sticker.
type Quote struct {
	SenderName string
	Text       string
}

// Render returns a 1024x1024 PNG.
func Render(in Input) ([]byte, error) {
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return nil, errors.New("quote: empty text")
	}
	body, err := face(bodySize)
	if err != nil {
		return nil, err
	}
	quoteFace, err := face(quoteSize)
	if err != nil {
		return nil, err
	}
	metaFace, err := face(metaSize)
	if err != nil {
		return nil, err
	}
	headerFace, err := face(headerSize)
	if err != nil {
		return nil, err
	}

	bodyLines := wrap(body, text, 760)
	var quoteLines []string
	quoteName := ""
	if in.Quote != nil {
		quoteName = sanitize(in.Quote.SenderName)
		if t := strings.TrimSpace(in.Quote.Text); t != "" {
			quoteLines = wrap(quoteFace, t, 700)
			if len(quoteLines) > 2 {
				quoteLines = append(quoteLines[:2], "…")
			}
		}
	}

	textW := 0
	for _, line := range bodyLines {
		if w := measure(body, line); w > textW {
			textW = w
		}
	}
	for _, line := range quoteLines {
		if w := measure(quoteFace, line) + accentBar + 18; w > textW {
			textW = w
		}
	}
	if quoteName != "" {
		if w := measure(quoteFace, quoteName) + accentBar + 18; w > textW {
			textW = w
		}
	}
	if in.Group {
		if w := measure(headerFace, sanitize(in.SenderName)); w > textW {
			textW = w
		}
	}

	origW := textW + padX*2
	if origW < 320 {
		origW = 320
	}
	if origW > 860 {
		origW = 860
	}
	lineH := lineHeight(body)
	origH := padY * 2
	if in.Group && sanitize(in.SenderName) != "" {
		origH += lineHeight(headerFace) + 10
	}
	if in.Quote != nil {
		origH += 34
		if quoteName != "" {
			origH += lineHeight(quoteFace) + 4
		}
		origH += lineHeight(quoteFace) * len(quoteLines)
		if len(quoteLines) > 0 {
			origH += 12
		}
	}
	origH += lineH * len(bodyLines)
	origH += lineHeight(metaFace) + 18

	canvas := image.NewNRGBA(image.Rect(0, 0, canvasSize, canvasSize))
	backgroundOnce.Do(func() {
		background = image.NewNRGBA(image.Rect(0, 0, canvasSize, canvasSize))
		drawBackground(background)
	})
	draw.Draw(canvas, canvas.Bounds(), background, image.Point{}, draw.Src)

	// Uniform contain fit: the whole bubble cluster scales together, never
	// stretches or crops (the supplied renderer's 1:1 behavior).
	scale := math.Min(1, math.Min(880/float64(origW), 880/float64(origH)))
	cluster := image.NewNRGBA(image.Rect(0, 0, origW, origH))
	drawBubble(cluster, in, body, quoteFace, metaFace, headerFace, bodyLines, quoteLines, quoteName)
	if scale < 1 {
		cluster = imaging.Resize(cluster, int(float64(origW)*scale), int(float64(origH)*scale), imaging.Lanczos)
	}
	cb := cluster.Bounds()
	x := (canvasSize - cb.Dx()) / 2
	y := (canvasSize - cb.Dy()) / 2
	draw.Draw(canvas, image.Rect(x, y, x+cb.Dx(), y+cb.Dy()), cluster, image.Point{}, draw.Over)

	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		return nil, fmt.Errorf("quote: encode: %w", err)
	}
	return buf.Bytes(), nil
}

func drawBackground(dst *image.NRGBA) {
	// Dark WhatsApp chat backdrop. A few soft blurred blobs replace the
	// reference's wallpaper + blur filter without a browser.
	base := color.NRGBA{R: 11, G: 20, B: 26, A: 255}
	draw.Draw(dst, dst.Bounds(), &image.Uniform{base}, image.Point{}, draw.Src)
	layer := image.NewNRGBA(dst.Bounds())
	blobs := []struct {
		x, y, r int
		c       color.NRGBA
	}{
		{210, 250, 260, color.NRGBA{R: 37, G: 211, B: 102, A: 46}},
		{820, 760, 300, color.NRGBA{R: 0, G: 92, B: 75, A: 60}},
		{760, 210, 220, color.NRGBA{R: 83, G: 189, B: 235, A: 30}},
	}
	for _, b := range blobs {
		for y := b.y - b.r; y < b.y+b.r; y++ {
			for x := b.x - b.r; x < b.x+b.r; x++ {
				dx, dy := x-b.x, y-b.y
				if dx*dx+dy*dy > b.r*b.r || !image.Pt(x, y).In(layer.Bounds()) {
					continue
				}
				layer.SetNRGBA(x, y, b.c)
			}
		}
	}
	layer = imaging.Blur(layer, 45)
	draw.Draw(dst, dst.Bounds(), layer, image.Point{}, draw.Over)
}

func drawBubble(dst *image.NRGBA, in Input, body, quoteFace, metaFace, headerFace font.Face, bodyLines, quoteLines []string, quoteName string) {
	b := dst.Bounds()
	roundedRect(dst, b, radius, color.NRGBA{R: 38, G: 38, B: 40, A: 255})

	y := padY
	if in.Group && sanitize(in.SenderName) != "" {
		drawText(dst, headerFace, sanitize(in.SenderName), padX, y+lineHeight(headerFace), color.NRGBA{R: 83, G: 189, B: 235, A: 255})
		y += lineHeight(headerFace) + 10
	}

	if in.Quote != nil {
		qh := 34 + lineHeight(quoteFace)*len(quoteLines)
		if quoteName != "" {
			qh += lineHeight(quoteFace) + 4
		}
		if len(quoteLines) > 0 {
			qh += 12
		}
		qb := image.Rect(padX, y, b.Dx()-padX, y+qh)
		roundedRect(dst, qb, 18, color.NRGBA{R: 28, G: 45, B: 51, A: 255})
		draw.Draw(dst, image.Rect(qb.Min.X, qb.Min.Y, qb.Min.X+accentBar, qb.Max.Y), &image.Uniform{color.NRGBA{R: 37, G: 211, B: 102, A: 255}}, image.Point{}, draw.Src)
		qy := y + 14
		if quoteName != "" {
			drawText(dst, quoteFace, quoteName, padX+accentBar+14, qy+lineHeight(quoteFace), color.NRGBA{R: 37, G: 211, B: 102, A: 255})
			qy += lineHeight(quoteFace) + 4
		}
		for _, line := range quoteLines {
			drawText(dst, quoteFace, line, padX+accentBar+14, qy+lineHeight(quoteFace), color.NRGBA{R: 190, G: 200, B: 205, A: 255})
			qy += lineHeight(quoteFace)
		}
		y += qh + 18
	}

	for _, line := range bodyLines {
		drawText(dst, body, line, padX, y+lineHeight(body), color.NRGBA{R: 240, G: 242, B: 243, A: 255})
		y += lineHeight(body)
	}

	ts := strings.TrimSpace(in.Timestamp)
	if ts == "" {
		ts = time.Now().In(time.FixedZone("WIB", 7*60*60)).Format("15:04")
	}
	tw := measure(metaFace, ts)
	drawText(dst, metaFace, ts, b.Dx()-padX-tw, b.Dy()-padY, color.NRGBA{R: 134, G: 150, B: 160, A: 255})
}

func roundedRect(dst *image.NRGBA, r image.Rectangle, radius int, c color.NRGBA) {
	if radius*2 > r.Dx() {
		radius = r.Dx() / 2
	}
	if radius*2 > r.Dy() {
		radius = r.Dy() / 2
	}
	u := &image.Uniform{c}
	draw.Draw(dst, image.Rect(r.Min.X+radius, r.Min.Y, r.Max.X-radius, r.Max.Y), u, image.Point{}, draw.Src)
	draw.Draw(dst, image.Rect(r.Min.X, r.Min.Y+radius, r.Max.X, r.Max.Y-radius), u, image.Point{}, draw.Src)
	for i := 0; i < radius; i++ {
		dy := radius - i
		dx := int(math.Sqrt(float64(radius*radius - dy*dy)))
		draw.Draw(dst, image.Rect(r.Min.X+radius-dx, r.Min.Y+i, r.Min.X+radius+dx, r.Min.Y+i+1), u, image.Point{}, draw.Src)
		draw.Draw(dst, image.Rect(r.Min.X+radius-dx, r.Max.Y-i-1, r.Min.X+radius+dx, r.Max.Y-i), u, image.Point{}, draw.Src)
		draw.Draw(dst, image.Rect(r.Max.X-radius-dx, r.Min.Y+i, r.Max.X-radius+dx, r.Min.Y+i+1), u, image.Point{}, draw.Src)
		draw.Draw(dst, image.Rect(r.Max.X-radius-dx, r.Max.Y-i-1, r.Max.X-radius+dx, r.Max.Y-i), u, image.Point{}, draw.Src)
	}
}

func drawText(dst *image.NRGBA, face font.Face, text string, x, baseline int, c color.NRGBA) {
	text = supported(face, text)
	d := &font.Drawer{Dst: dst, Src: &image.Uniform{c}, Face: face, Dot: fixed.P(x, baseline)}
	d.DrawString(text)
}

func measure(face font.Face, text string) int {
	return font.MeasureString(face, supported(face, text)).Round()
}

// supported drops runes the face cannot draw (notably color emoji) so the
// sticker never shows tofu boxes. Missing glyphs become spaces.
func supported(face font.Face, text string) string {
	var b strings.Builder
	for _, r := range text {
		if _, ok := face.GlyphAdvance(r); ok {
			b.WriteRune(r)
		} else {
			b.WriteRune(' ')
		}
	}
	return b.String()
}

func wrap(face font.Face, text string, max int) []string {
	var out []string
	for _, para := range strings.Split(text, "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			out = append(out, "")
			continue
		}
		line := words[0]
		for _, w := range words[1:] {
			try := line + " " + w
			if measure(face, try) <= max {
				line = try
				continue
			}
			out = append(out, line)
			line = w
		}
		out = append(out, line)
	}
	if len(out) == 0 {
		out = []string{""}
	}
	return out
}

func lineHeight(face font.Face) int {
	m := face.Metrics()
	return (m.Ascent + m.Descent).Ceil()
}

func face(size int) (font.Face, error) {
	f, err := loadFont()
	if err != nil {
		return nil, err
	}
	return opentype.NewFace(f, &opentype.FaceOptions{Size: float64(size), DPI: 72, Hinting: font.HintingFull})
}

func loadFont() (*opentype.Font, error) {
	fontOnce.Do(func() {
		for _, p := range fontPaths() {
			if p == "" {
				continue
			}
			data, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			if f, err := opentype.Parse(data); err == nil {
				parsedFont = f
				return
			}
		}
		parsedFont, fontErr = opentype.Parse(gobold.TTF)
	})
	if fontErr != nil {
		return nil, fontErr
	}
	if parsedFont == nil {
		return nil, errors.New("quote: no font available")
	}
	return parsedFont, nil
}

func fontPaths() []string {
	var out []string
	if p := strings.TrimSpace(os.Getenv("RHINZERO_IOS_FONT")); p != "" {
		out = append(out, p)
	}
	if exe, err := os.Executable(); err == nil {
		out = append(out, filepath.Join(filepath.Dir(exe), "data", "SF-Pro.ttf"))
	}
	return append(out,
		"/opt/rhinzero/data/SF-Pro.ttf",
		filepath.Join("data", "SF-Pro.ttf"),
		filepath.Join("..", "rhinzero-go", "data", "SF-Pro.ttf"),
	)
}

func sanitize(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
