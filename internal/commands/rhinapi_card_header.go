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
	"golang.org/x/image/math/fixed"
)

const (
	rhinapiHeaderWidth  = 1000
	rhinapiHeaderHeight = 750
	rhinapiHeaderTextW  = 700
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
// kicker and the section title as the main visual. Only identity and title are
// drawn; all result body copy stays in the card body.
func rhinapiCardHeaderJPEG(theme, title string, brand ...string) ([]byte, error) {
	boldFont, regularFont, err := rhinapiHeaderFonts()
	if err != nil {
		return nil, err
	}
	theme = strings.Join(strings.Fields(theme), " ")
	title = strings.Join(strings.Fields(title), " ")
	if theme == "" {
		theme = "HASIL"
	}
	if title == "" {
		title = theme
	}
	brandName := "Rhinzero"
	if len(brand) > 0 && strings.TrimSpace(brand[0]) != "" {
		brandName = strings.Join(strings.Fields(brand[0]), " ")
	}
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
	rhinapiHeaderRect(img, 96, 120, 104, 630, palette.accent)
	rhinapiHeaderRect(img, rhinapiHeaderWidth/2-30, 210, rhinapiHeaderWidth/2+30, 216, palette.accent)
	for i := -1; i <= 1; i++ {
		rhinapiHeaderCircle(img, float64(rhinapiHeaderWidth/2+i*18), 620, 3.5, rhinapiHeaderWithAlpha(palette.accent, 190))
	}

	kickerFace, err := rhinapiHeaderFace(regularFont, 27)
	if err != nil {
		return nil, err
	}
	kickerLines, trunc := rhinapiHeaderWrap(theme, kickerFace, 760, 1)
	if trunc {
		kickerLines = rhinapiHeaderEllipsize(kickerLines, kickerFace, 760)
	}
	if len(kickerLines) > 0 && kickerLines[0] != "" {
		rhinapiHeaderCentered(img, kickerFace, kickerLines[0], 170, color.NRGBA{235, 245, 255, 230}, true)
	}
	brandFace, err := rhinapiHeaderFace(boldFont, 20)
	if err != nil {
		return nil, err
	}
	rhinapiHeaderCentered(img, brandFace, strings.ToUpper(brandName), 690, color.NRGBA{230, 245, 255, 225}, false)

	var face font.Face
	var lines []string
	truncated := false
	for _, size := range []float64{54, 48, 42, 36} {
		face, err = rhinapiHeaderFace(boldFont, size)
		if err != nil {
			return nil, err
		}
		lines, truncated = rhinapiHeaderWrap(title, face, rhinapiHeaderTextW, 5)
		if !truncated {
			break
		}
	}
	if truncated {
		lines = rhinapiHeaderEllipsize(lines, face, rhinapiHeaderTextW)
	}
	metrics := face.Metrics()
	lineH := metrics.Height.Ceil() + 8
	blockH := len(lines)*lineH - 8
	top := 250 + (350-blockH)/2
	for i, line := range lines {
		baseline := top + metrics.Ascent.Ceil() + i*lineH
		rhinapiHeaderCentered(img, face, line, baseline, color.NRGBA{255, 255, 255, 255}, true)
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func rhinapiHeaderMeasure(face font.Face, text string) int {
	d := &font.Drawer{Face: face}
	return d.MeasureString(text).Round()
}

func rhinapiHeaderCentered(dst *image.NRGBA, face font.Face, text string, baseline int, col color.NRGBA, shadow bool) {
	x := rhinapiHeaderWidth/2 - rhinapiHeaderMeasure(face, text)/2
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
