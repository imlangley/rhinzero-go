// render.go — pure-Go canvas helpers for .qc/.smeme/.triggered.
// Deliberately minimal pixel shapes: these commands just need deterministic
// images through the shared sticker pipeline (v1 used headless canvases too).
package commands

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/disintegration/imaging"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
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
	// memeFacesMu guards the cache and drawing: a font.Face is not safe for
	// concurrent use.
	memeFacesMu sync.Mutex
	memeFaces   = map[int]font.Face{}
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

// memeFontFace returns the cached face; the caller holds memeFacesMu.
func memeFontFace(size int) (font.Face, error) {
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

// Meme layout in pixels of the 512 sticker canvas. One caption never takes more
// than a third of it, so the picture stays visible even with two captions.
const (
	memeMargin      = 20
	memeBlockHeight = 512 / 3
	memeMaxFont     = 64
	memeMinFont     = 16
	// memeEasyFont is still easy to read in a chat: text stays on fewer lines
	// as long as its font does not drop below this.
	memeEasyFont = 40
	// memeMaxRunes is above what the smallest font can show; the rest is cut
	// before measuring.
	memeMaxRunes = 1000
)

// memeLayout is one fitted caption: baselines are step pixels apart and capH is
// the height of its capital letters.
type memeLayout struct {
	face       font.Face
	size       int
	lines      []string
	capH, step int
}

func (l memeLayout) height() int { return l.capH + (len(l.lines)-1)*l.step }

// fitMemeText picks the font from the measured text: the largest font on the
// fewest lines that is still easy to read, else the largest that fits the block.
// Text too long even for the smallest font ends in an ellipsis.
func fitMemeText(text string, width int) (memeLayout, error) {
	if r := []rune(text); len(r) > memeMaxRunes {
		text = string(r[:memeMaxRunes])
	}
	var best memeLayout
	for size := memeMaxFont; size >= memeMinFont; size -= 2 {
		face, err := memeFontFace(size)
		if err != nil {
			return memeLayout{}, err
		}
		capBounds, _, _ := face.GlyphBounds('H')
		l := memeLayout{face: face, size: size, capH: -capBounds.Min.Y.Floor()}
		l.step = l.capH + max(4, size/4)
		var broken bool
		l.lines, broken = wrapMemeLines(face, text, width)
		if size == memeMinFont && best.face == nil {
			if maxLines := (memeBlockHeight-l.capH)/l.step + 1; len(l.lines) > maxLines {
				l.lines = l.lines[:maxLines]
				l.lines[maxLines-1] = ellipsize(face, l.lines[maxLines-1], width)
			}
			return l, nil
		}
		if broken || l.height() > memeBlockHeight {
			continue
		}
		if best.face == nil || size >= memeEasyFont && len(l.lines) < len(best.lines) {
			best = l
		}
	}
	// Narrow the block while the line count holds, so no word is left alone.
	for w := width - 8; w > 0; w -= 8 {
		lines, broken := wrapMemeLines(best.face, text, w)
		if broken || len(lines) > len(best.lines) {
			break
		}
		best.lines = lines
	}
	return best, nil
}

// wrapMemeLines wraps text at the measured pixel width. A word wider than a
// line is split between characters and reported as broken.
func wrapMemeLines(face font.Face, text string, width int) (lines []string, broken bool) {
	fits := func(s string) bool { return font.MeasureString(face, s).Ceil() <= width }
	line := ""
	for _, word := range strings.Fields(text) {
		if line != "" && fits(line+" "+word) {
			line += " " + word
			continue
		}
		if line != "" {
			lines = append(lines, line)
		}
		line = ""
		for _, r := range word {
			if line != "" && !fits(line+string(r)) {
				lines, line, broken = append(lines, line), "", true
			}
			line += string(r)
		}
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines, broken
}

func ellipsize(face font.Face, line string, width int) string {
	r := []rune(line)
	for len(r) > 0 && font.MeasureString(face, string(r)+"...").Ceil() > width {
		r = r[:len(r)-1]
	}
	return strings.TrimSpace(string(r)) + "..."
}

// drawMemeText draws uppercase Impact-style captions on the 512 canvas: white
// fill, black outline, centered, the same visible gap above and below.
func drawMemeText(img image.Image, top, bottom string) *image.NRGBA {
	out := imaging.Clone(img)
	memeFacesMu.Lock()
	defer memeFacesMu.Unlock()
	drawMemeCaption(out, top, true)
	drawMemeCaption(out, bottom, false)
	return out
}

func drawMemeCaption(dst *image.NRGBA, text string, top bool) {
	if strings.TrimSpace(text) == "" {
		return
	}
	b := dst.Bounds()
	l, err := fitMemeText(strings.ToUpper(text), b.Dx()-2*memeMargin)
	if err != nil {
		return
	}
	baseline := memeMargin + l.capH
	if !top {
		baseline = b.Dy() - memeMargin - (len(l.lines)-1)*l.step
	}
	d := &font.Drawer{Dst: dst, Face: l.face}
	outline := max(1, l.size/20)
	for _, line := range l.lines {
		x := (b.Dx() - d.MeasureString(line).Round()) / 2
		d.Src = image.NewUniform(color.Black)
		for dx := -outline; dx <= outline; dx += outline {
			for dy := -outline; dy <= outline; dy += outline {
				d.Dot = fixed.P(x+dx, baseline+dy)
				d.DrawString(line)
			}
		}
		d.Src = image.NewUniform(color.White)
		d.Dot = fixed.P(x, baseline)
		d.DrawString(line)
		baseline += l.step
	}
}

// renderTriggered flattens the input through the classic v1 "triggered"
// look — a red-tinted tilted frame — as a still. The caller runs the result
// through ffmpeg.ConvertToSticker (matching v1's fallback shape).
func renderTriggered(img image.Image) []byte {
	shook := imaging.Blur(imaging.Rotate(img, -6, color.NRGBA{R: 178, G: 26, B: 44, A: 90}), 0.6)
	var buf bytes.Buffer
	// Only ffmpeg reads this PNG, so skip compression whenever it stays small.
	enc := png.Encoder{CompressionLevel: ffmpeg.StagingPNGCompression(shook.Bounds())}
	_ = enc.Encode(&buf, shook)
	return buf.Bytes()
}
