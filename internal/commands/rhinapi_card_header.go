// rhinapi_card_header.go - deterministic thin header images for carousel cards
// that have no real media. WhatsApp rejects text-only carousel cards, so each
// such card gets a designed gradient banner while its body stays copyable text.
package commands

import (
	"bytes"
	"errors"
	"hash/fnv"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

const (
	rhinapiHeaderWidth  = 1000
	rhinapiHeaderHeight = 750
	rhinapiHeaderTextW  = 840
)

type rhinapiHeaderPalette struct {
	start  color.NRGBA
	end    color.NRGBA
	accent color.NRGBA
}

// Dark enough end colors keep white copy readable on every theme.
var rhinapiHeaderPalettes = []rhinapiHeaderPalette{
	{color.NRGBA{10, 20, 40, 255}, color.NRGBA{10, 92, 110, 255}, color.NRGBA{94, 234, 212, 255}},
	{color.NRGBA{20, 18, 48, 255}, color.NRGBA{62, 54, 150, 255}, color.NRGBA{196, 181, 253, 255}},
	{color.NRGBA{40, 16, 48, 255}, color.NRGBA{125, 32, 82, 255}, color.NRGBA{251, 182, 206, 255}},
	{color.NRGBA{8, 35, 30, 255}, color.NRGBA{22, 101, 52, 255}, color.NRGBA{134, 239, 172, 255}},
	{color.NRGBA{35, 20, 12, 255}, color.NRGBA{133, 63, 20, 255}, color.NRGBA{253, 186, 116, 255}},
	{color.NRGBA{10, 25, 47, 255}, color.NRGBA{15, 93, 132, 255}, color.NRGBA{125, 211, 252, 255}},
}

var (
	rhinapiHeaderFontsOnce sync.Once
	rhinapiHeaderBold      *opentype.Font
	rhinapiHeaderRegular   *opentype.Font
	rhinapiHeaderFontErr   error
)

func rhinapiHeaderFonts() (*opentype.Font, *opentype.Font, error) {
	rhinapiHeaderFontsOnce.Do(func() {
		rhinapiHeaderBold, rhinapiHeaderFontErr = opentype.Parse(gobold.TTF)
		if rhinapiHeaderFontErr != nil {
			rhinapiHeaderFontErr = errors.New("kartu header: font bold tidak tersedia")
			return
		}
		rhinapiHeaderRegular, rhinapiHeaderFontErr = opentype.Parse(goregular.TTF)
		if rhinapiHeaderFontErr != nil {
			rhinapiHeaderFontErr = errors.New("kartu header: font regular tidak tersedia")
		}
	})
	return rhinapiHeaderBold, rhinapiHeaderRegular, rhinapiHeaderFontErr
}

func rhinapiHeaderFace(f *opentype.Font, size float64) (font.Face, error) {
	return opentype.NewFace(f, &opentype.FaceOptions{
		Size: size, DPI: 72, Hinting: font.HintingFull,
	})
}

func rhinapiHeaderPaletteFor(theme string) rhinapiHeaderPalette {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(theme))))
	return rhinapiHeaderPalettes[int(h.Sum32())%len(rhinapiHeaderPalettes)]
}

// rhinapiCardHeaderJPEG renders a tall themed banner with the outer heading as
// kicker and the section title as the main visual. Result facts stay copyable
// in the card body.
func rhinapiCardHeaderJPEG(theme, title string, brand ...string) ([]byte, error) {
	data, _, err := rhinapiCardPanelJPEG(theme, title, brand, "")
	return data, err
}

// rhinapiCardHighlights picks up to three short numeric facts for the panel.
// The complete facts always stay in the card body.
func rhinapiCardHighlights(facts string) [][2]string {
	var out [][2]string
	for line := range strings.SplitSeq(facts, "\n") {
		label, value, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(line, "- ")), "*"), "*: ")
		if !ok || utf8.RuneCountInString(label) > 18 || utf8.RuneCountInString(value) > 12 || !strings.ContainsAny(value, "0123456789") {
			continue
		}
		switch strings.ToLower(label) {
		case "nama", "username", "id", "id akun", "server", "bio":
			continue
		}
		if out = append(out, [2]string{label, value}); len(out) == 3 {
			break
		}
	}
	return out
}

// rhinapiHeaderDrawable drops runes the embedded font cannot draw (emoji, CJK)
// so the panel never shows empty boxes. ok=false means text was dropped.
func rhinapiHeaderDrawable(f *opentype.Font, text string) (clean string, ok bool) {
	var buf sfnt.Buffer
	ok = true
	clean = strings.Map(func(r rune) rune {
		if idx, err := f.GlyphIndex(&buf, r); err != nil || idx == 0 {
			ok = false
			return ' '
		}
		return r
	}, strings.Join(strings.Fields(text), " "))
	return strings.Join(strings.Fields(clean), " "), ok
}

// rhinapiCardPanelJPEG draws the section title plus its key numbers.
// titleDrawn=false means the title was shortened or undrawable, so the caller
// must keep it in the card body.
func rhinapiCardPanelJPEG(theme, title string, brand []string, facts string) (data []byte, titleDrawn bool, err error) {
	boldFont, regularFont, err := rhinapiHeaderFonts()
	if err != nil {
		return nil, false, err
	}
	theme, _ = rhinapiHeaderDrawable(regularFont, theme)
	title, titleDrawn = rhinapiHeaderDrawable(boldFont, title)
	if theme == "" {
		theme = "HASIL"
	}
	if title == "" {
		title = theme
	}
	brandName := "Rhinzero"
	if len(brand) > 0 {
		if name, _ := rhinapiHeaderDrawable(boldFont, brand[0]); name != "" {
			brandName = name
		}
	}
	highlights := rhinapiCardHighlights(facts)
	theme = strings.ToUpper(theme)
	palette := rhinapiHeaderPaletteFor(theme)
	img := image.NewNRGBA(image.Rect(0, 0, rhinapiHeaderWidth, rhinapiHeaderHeight))

	for y := 0; y < rhinapiHeaderHeight; y++ {
		for x := 0; x < rhinapiHeaderWidth; x++ {
			t := 0.58*float64(x)/float64(rhinapiHeaderWidth-1) + 0.42*float64(y)/float64(rhinapiHeaderHeight-1)
			img.SetNRGBA(x, y, rhinapiHeaderLerp(palette.start, palette.end, t))
		}
	}
	rhinapiHeaderCircle(img, float64(rhinapiHeaderWidth)*0.88, float64(rhinapiHeaderHeight)*0.08, 280, rhinapiHeaderWithAlpha(palette.accent, 34))
	rhinapiHeaderCircle(img, float64(rhinapiHeaderWidth)*0.08, float64(rhinapiHeaderHeight)*0.94, 210, rhinapiHeaderWithAlpha(palette.accent, 22))
	rhinapiHeaderRect(img, rhinapiHeaderWidth/2-30, 128, rhinapiHeaderWidth/2+30, 134, palette.accent)

	kickerFace, err := rhinapiHeaderFace(regularFont, 27)
	if err != nil {
		return nil, false, err
	}
	kickerLines, trunc := rhinapiHeaderWrap(theme, kickerFace, 760, 1)
	if trunc {
		kickerLines = rhinapiHeaderEllipsize(kickerLines, kickerFace, 760)
	}
	if !strings.EqualFold(theme, title) && len(kickerLines) > 0 && kickerLines[0] != "" {
		rhinapiHeaderCentered(img, kickerFace, kickerLines[0], 100, color.NRGBA{235, 245, 255, 230}, true)
	}
	brandFace, err := rhinapiHeaderFace(boldFont, 20)
	if err != nil {
		return nil, false, err
	}
	rhinapiHeaderCentered(img, brandFace, strings.ToUpper(brandName), 690, color.NRGBA{230, 245, 255, 225}, false)

	// The title is centred in the free area above the highlight tiles.
	titleLines, titleBottom := 5, 640
	if len(highlights) > 0 {
		titleLines, titleBottom = 3, 420
	}
	var face font.Face
	var lines []string
	truncated := false
	for _, size := range []float64{76, 64, 54, 44, 36} {
		face, err = rhinapiHeaderFace(boldFont, size)
		if err != nil {
			return nil, false, err
		}
		lines, truncated = rhinapiHeaderWrap(title, face, rhinapiHeaderTextW, titleLines)
		if !truncated {
			break
		}
	}
	if truncated {
		lines = rhinapiHeaderEllipsize(lines, face, rhinapiHeaderTextW)
		titleDrawn = false
	}
	metrics := face.Metrics()
	lineH := metrics.Height.Ceil() + 8
	blockH := len(lines)*lineH - 8
	top := 150 + (titleBottom-150-blockH)/2
	for i, line := range lines {
		baseline := top + metrics.Ascent.Ceil() + i*lineH
		rhinapiHeaderCentered(img, face, line, baseline, color.NRGBA{255, 255, 255, 255}, true)
	}
	if err := rhinapiHeaderTiles(img, boldFont, regularFont, palette, highlights); err != nil {
		return nil, false, err
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 90}); err != nil {
		return nil, false, err
	}
	return out.Bytes(), titleDrawn, nil
}

// rhinapiHeaderTiles draws each highlight as a large value over its label.
func rhinapiHeaderTiles(img *image.NRGBA, boldFont, regularFont *opentype.Font, palette rhinapiHeaderPalette, highlights [][2]string) error {
	if len(highlights) == 0 {
		return nil
	}
	const gap, top, bottom, margin = 24, 430, 630, 70
	width := min(418, (rhinapiHeaderWidth-2*margin-gap*(len(highlights)-1))/len(highlights))
	labelFace, err := rhinapiHeaderFace(regularFont, 28)
	if err != nil {
		return err
	}
	for i, item := range highlights {
		left := (rhinapiHeaderWidth-len(highlights)*(width+gap)+gap)/2 + i*(width+gap)
		for y := top; y < bottom; y++ {
			for x := left; x < left+width; x++ {
				rhinapiHeaderBlend(img, x, y, color.NRGBA{255, 255, 255, 255}, 0.10)
			}
		}
		rhinapiHeaderRect(img, left, top, left+width, top+5, palette.accent)
		value, _ := rhinapiHeaderDrawable(boldFont, item[1])
		var valueFace font.Face
		for _, size := range []float64{68, 58, 48, 38, 30} {
			if valueFace, err = rhinapiHeaderFace(boldFont, size); err != nil {
				return err
			}
			if rhinapiHeaderMeasure(valueFace, value) <= width-28 {
				break
			}
		}
		label, _ := rhinapiHeaderDrawable(regularFont, item[0])
		center := left + width/2
		rhinapiHeaderText(img, valueFace, value, center, top+108, color.NRGBA{255, 255, 255, 255}, true)
		rhinapiHeaderText(img, labelFace, label, center, top+164, color.NRGBA{225, 238, 250, 255}, false)
	}
	return nil
}

func rhinapiHeaderMeasure(face font.Face, text string) int {
	d := &font.Drawer{Face: face}
	return d.MeasureString(text).Round()
}

func rhinapiHeaderCentered(dst *image.NRGBA, face font.Face, text string, baseline int, col color.NRGBA, shadow bool) {
	rhinapiHeaderText(dst, face, text, rhinapiHeaderWidth/2, baseline, col, shadow)
}

func rhinapiHeaderText(dst *image.NRGBA, face font.Face, text string, center, baseline int, col color.NRGBA, shadow bool) {
	x := center - rhinapiHeaderMeasure(face, text)/2
	if shadow {
		d := &font.Drawer{Dst: dst, Src: image.NewUniform(color.NRGBA{0, 0, 0, 95}), Face: face}
		d.Dot = fixed.P(x+2, baseline+2)
		d.DrawString(text)
	}
	d := &font.Drawer{Dst: dst, Src: image.NewUniform(col), Face: face}
	d.Dot = fixed.P(x, baseline)
	d.DrawString(text)
}

func rhinapiHeaderWrap(text string, face font.Face, maxWidth, maxLines int) ([]string, bool) {
	words := strings.Fields(text)
	if len(words) == 0 {
		return []string{""}, false
	}
	var lines []string
	cur := ""
	truncated := false
	appendLine := func(line string) bool {
		if len(lines) >= maxLines {
			truncated = true
			return false
		}
		lines = append(lines, line)
		return true
	}
	for _, word := range words {
		if cur != "" {
			candidate := cur + " " + word
			if rhinapiHeaderMeasure(face, candidate) <= maxWidth {
				cur = candidate
				continue
			}
			if !appendLine(cur) {
				return lines, true
			}
			cur = ""
		}
		for rhinapiHeaderMeasure(face, word) > maxWidth && utf8.RuneCountInString(word) > 1 {
			r := []rune(word)
			n := len(r) - 1
			for n > 1 && rhinapiHeaderMeasure(face, string(r[:n])) > maxWidth {
				n--
			}
			if !appendLine(string(r[:n])) {
				return lines, true
			}
			word = string(r[n:])
		}
		if word == "" {
			continue
		}
		if len(lines) >= maxLines {
			return lines, true
		}
		cur = word
	}
	if cur != "" {
		if len(lines) >= maxLines {
			truncated = true
		} else {
			lines = append(lines, cur)
		}
	}
	if len(lines) == 0 {
		lines = []string{""}
	}
	return lines, truncated
}

func rhinapiHeaderEllipsize(lines []string, face font.Face, maxWidth int) []string {
	if len(lines) == 0 {
		return []string{"…"}
	}
	last := []rune(lines[len(lines)-1])
	for len(last) > 0 && rhinapiHeaderMeasure(face, string(last)+"…") > maxWidth {
		last = last[:len(last)-1]
	}
	lines[len(lines)-1] = strings.TrimSpace(string(last)) + "…"
	return lines
}

func rhinapiHeaderLerp(a, b color.NRGBA, t float64) color.NRGBA {
	t = math.Max(0, math.Min(1, t))
	return color.NRGBA{
		R: uint8(math.Round(float64(a.R) + (float64(b.R)-float64(a.R))*t)),
		G: uint8(math.Round(float64(a.G) + (float64(b.G)-float64(a.G))*t)),
		B: uint8(math.Round(float64(a.B) + (float64(b.B)-float64(a.B))*t)),
		A: 255,
	}
}

func rhinapiHeaderWithAlpha(c color.NRGBA, alpha uint8) color.NRGBA {
	c.A = alpha
	return c
}

func rhinapiHeaderBlend(dst *image.NRGBA, x, y int, src color.NRGBA, alpha float64) {
	if !image.Pt(x, y).In(dst.Bounds()) || alpha <= 0 {
		return
	}
	if alpha > 1 {
		alpha = 1
	}
	d := dst.NRGBAAt(x, y)
	out := color.NRGBA{
		R: uint8(math.Round(float64(src.R)*alpha + float64(d.R)*(1-alpha))),
		G: uint8(math.Round(float64(src.G)*alpha + float64(d.G)*(1-alpha))),
		B: uint8(math.Round(float64(src.B)*alpha + float64(d.B)*(1-alpha))),
		A: 255,
	}
	dst.SetNRGBA(x, y, out)
}

func rhinapiHeaderRect(dst *image.NRGBA, x0, y0, x1, y1 int, col color.NRGBA) {
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if image.Pt(x, y).In(dst.Bounds()) {
				dst.SetNRGBA(x, y, col)
			}
		}
	}
}

func rhinapiHeaderCircle(dst *image.NRGBA, cx, cy, radius float64, col color.NRGBA) {
	if radius <= 0 {
		return
	}
	minX := max(dst.Bounds().Min.X, int(math.Floor(cx-radius)))
	maxX := min(dst.Bounds().Max.X-1, int(math.Ceil(cx+radius)))
	minY := max(dst.Bounds().Min.Y, int(math.Floor(cy-radius)))
	maxY := min(dst.Bounds().Max.Y-1, int(math.Ceil(cy+radius)))
	baseAlpha := float64(col.A) / 255
	for y := minY; y <= maxY; y++ {
		for x := minX; x <= maxX; x++ {
			dx := float64(x) + 0.5 - cx
			dy := float64(y) + 0.5 - cy
			dist := math.Sqrt(dx*dx + dy*dy)
			if dist > radius {
				continue
			}
			coverage := math.Min(1, (radius-dist)/1.5)
			rhinapiHeaderBlend(dst, x, y, col, baseAlpha*coverage)
		}
	}
}
