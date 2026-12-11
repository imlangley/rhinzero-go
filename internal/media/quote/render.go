// Package quote renders a square, iOS-style WhatsApp chat sticker entirely in
// Go. It follows the wa_ios_studio Canvas2D export path (renderCompositeToCanvas,
// 1:1 mode) rather than its preview DOM: blurred wallpaper, liquid-glass
// reaction pill, incoming chat bubble with quote, and a liquid-glass context
// menu. No browser, provider call or external process is involved.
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

	"github.com/disintegration/imaging"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

const (
	canvasSize = 1024
	// Reference: logical 400 -> 1024, S = 2.56, stickerScale 94.
	S            = float64(canvasSize) / 400.0
	stickerScale = 0.94
)

// Pre-fit pixel dimensions (logical pt * S), mirroring the reference's
// measurement pass before ctx.scale(fitScale).
var (
	pillH     = 54 * S
	pillEmoji = 31 * S
	pillGap   = 12 * S
	plusSize  = 34 * S
	pillPadL  = 11 * S
	pillPadR  = 8 * S
	rightArea = pillEmoji - 10*S + plusSize
	pillW     = pillPadL + 6*pillEmoji + 5*pillGap + pillGap + rightArea + pillPadR

	padL = 14 * S
	padR = 12 * S
	padT = 7 * S
	padB = 7.5 * S

	menuRowH = 40 * S
	menuPadV = 9 * S
	dividerH = 19 * S
	menuW    = 246 * S
	menuTop  = 5
	menuH    = menuPadV*2 + float64(menuTop)*menuRowH + dividerH + menuRowH

	// Released iOS reaction tray: six fixed defaults then the "100" most-used
	// slot that peeks behind the plus (the Canvas mock used 🧐).
	emojis = []string{"👍", "❤️", "😂", "😮", "😢", "🙏", "💯"}

	cHeader = color.NRGBA{R: 83, G: 189, B: 235, A: 255} // #53bdeb
	cQuote  = color.NRGBA{R: 48, G: 209, B: 88, A: 255}  // #30d158
	cBody   = color.NRGBA{R: 245, G: 245, B: 247, A: 255}
	cMeta   = color.NRGBA{R: 255, G: 255, B: 255, A: 133} // 52% white
	cMenu   = color.NRGBA{R: 245, G: 245, B: 247, A: 255}
	cDanger = color.NRGBA{R: 242, G: 85, B: 95, A: 255} // #f2555f

	fontOnce   sync.Once
	parsedFont *opentype.Font
	fontErr    error

	// The chat backdrop never changes, so it is drawn and blurred once per
	// process instead of per sticker.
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

// layout maps reference pre-fit pixels to device pixels. Reference sticker
// mode: translate(18*S, startY); scale(fitScale).
type layout struct {
	fit    float64
	ox, oy float64
}

func (l layout) X(px float64) int { return int(math.Round(l.ox + px*l.fit)) }
func (l layout) Y(px float64) int { return int(math.Round(l.oy + px*l.fit)) }
func (l layout) W(px float64) int { return int(math.Round(px * l.fit)) }

// metrics holds the measured geometry of one composition.
type metrics struct {
	bubbleW, bubbleH float64
	groupH, quoteH   float64
	hasHeader        bool
	hasQuote         bool
	sender, qName    string
	ts               string
	bodyLines        []richLine
	quoteLines       []richLine
}

// Render returns a 1024x1024 PNG.
func Render(in Input) ([]byte, error) {
	img, err := RenderImage(in)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("quote: encode: %w", err)
	}
	return buf.Bytes(), nil
}

// RenderImage returns the same 1024x1024 canvas as Render without the PNG
// round-trip, for callers that hand the pixels straight to the sticker encoder.
func RenderImage(in Input) (*image.NRGBA, error) {
	m, err := measure(in)
	if err != nil {
		return nil, err
	}
	l := frameLayout(m)

	canvas := image.NewNRGBA(image.Rect(0, 0, canvasSize, canvasSize))
	backgroundOnce.Do(func() {
		background = buildBackground()
	})
	draw.Draw(canvas, canvas.Bounds(), background, image.Point{}, draw.Src)

	// Drawing faces at the actual device size (reference rasterises glyphs
	// after ctx.scale, so this is equivalent). Faces of equal size render
	// identical glyphs, so the header shares the quote face and the menu
	// shares the body face instead of parsing the same size twice.
	dBod := faceAt(17 * S * l.fit)
	dQuote := faceAt(13 * S * l.fit)
	dQuoteName := faceAt(12.5 * S * l.fit)
	dMeta := faceAt(11 * S * l.fit)
	dHeader, dMenu := dQuote, dBod
	defer dBod.Close()
	defer dQuote.Close()
	defer dQuoteName.Close()
	defer dMeta.Close()

	drawPill(canvas, background, l)
	drawBubble(canvas, l, m, dHeader, dQuoteName, dQuote, dBod, dMeta)
	drawMenuAt(canvas, background, l, m, dMenu)
	return canvas, nil
}

// measure computes the composition geometry without drawing: wrapped body and
// quote lines, the group/quote blocks and the resulting bubble size. Its faces
// are measurement-only; the chosen layout reuses the same sizes for drawing so
// wrapping and the render agree.
func measure(in Input) (*metrics, error) {
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return nil, errors.New("quote: empty text")
	}

	// Measurement faces, pre-fit, matching the Canvas2D measure pass. The
	// header and quote share one 13pt face; the width is size-only.
	mBody := faceAt(17 * S)
	mQuote := faceAt(13 * S)
	mQuoteName := faceAt(12.5 * S)
	mMeta := faceAt(11 * S)
	mHeader := mQuote
	defer mBody.Close()
	defer mQuote.Close()
	defer mQuoteName.Close()
	defer mMeta.Close()

	ts := strings.TrimSpace(in.Timestamp)
	if ts == "" {
		ts = "19.42" // reference default
	}
	// Incoming direction only: no ticks, no edited or forwarded badge.
	metaW := textWidth(mMeta, ts)
	spacerW := metaW + 14*S

	m := &metrics{hasHeader: in.Group, hasQuote: in.Quote != nil, ts: ts}
	maxBubbleW := 300 * S // header or quote present
	if !m.hasHeader && !m.hasQuote {
		maxBubbleW = (400 * 0.82) * S
	}
	maxInnerW := maxBubbleW - padL - padR

	groupW := 0.0
	if m.hasHeader {
		name := sanitize(in.SenderName)
		if name == "" {
			// Never invent a display name: an unknown group sender keeps the
			// bubble headerless instead of showing a fabricated one.
			m.hasHeader = false
		} else {
			m.sender = name
			groupW = textWidth(mHeader, name)
			if m.hasQuote {
				m.groupH = 20 * S
			} else {
				m.groupH = 18 * S
			}
		}
	}

	qBoxW := 0.0
	if m.hasQuote {
		m.qName = sanitize(in.Quote.SenderName)
		qText := strings.TrimSpace(in.Quote.Text)
		if qText == "" {
			qText = " " // reference falls back to a single space
		}
		m.quoteLines = wrapRich(qText, maxInnerW-22*S, mQuote, 15*S, 2)
		qSenderW := textWidth(mQuoteName, m.qName)
		maxQLineW := 0.0
		for _, ln := range m.quoteLines {
			if w := measureRich(ln, mQuote, 15*S); w > maxQLineW {
				maxQLineW = w
			}
		}
		qBoxW = math.Max(164*S, math.Min(maxInnerW, math.Max(qSenderW, maxQLineW)+24*S))
		if m.qName == "" {
			m.quoteH = (10 + float64(len(m.quoteLines))*17 + 8) * S
		} else {
			m.quoteH = (10 + 15 + float64(len(m.quoteLines))*17 + 5) * S
		}
	}

	m.bodyLines = wrapRich(text, maxInnerW, mBody, 20.5*S, 999)
	if len(m.bodyLines) > 0 && measureRich(m.bodyLines[len(m.bodyLines)-1], mBody, 20.5*S)+spacerW > maxInnerW {
		m.bodyLines = append(m.bodyLines, richLine{})
	}
	maxBodyLineW := 0.0
	for i, ln := range m.bodyLines {
		w := measureRich(ln, mBody, 20.5*S)
		if i == len(m.bodyLines)-1 {
			w += spacerW
		}
		if w > maxBodyLineW {
			maxBodyLineW = w
		}
	}

	contentW := math.Max(groupW, math.Max(qBoxW, maxBodyLineW))
	m.bubbleW = math.Min(maxBubbleW, math.Max(66*S, padL+contentW+padR))
	m.bubbleH = padT + m.groupH + m.quoteH + float64(len(m.bodyLines))*22*S + padB
	return m, nil
}

// frameZoomCap bounds the crop/zoom to a restrained amount over the
// whole-composition fit, so long text never balloons.
const frameZoomCap = 1.2

// focusHeight is the part of the stack that must stay inside the frame: the
// reaction tray, the incoming bubble and the full "Balas" capsule. The lower
// menu rows are still drawn; a tall menu may run past the bottom edge, like a
// cropped phone screenshot.
func focusHeight(bubbleH float64) float64 {
	return pillH + 7*S + bubbleH + 7*S + menuPadV + menuRowH - 3*S
}

// frameLayout chooses the crop/zoom for a measured composition. It starts from
// the whole-composition fit (base), fits the focus region and clamps zoom to
// frameZoomCap*base and to the width that keeps the whole reaction tray inside
// the safe margins, so the tray never bleeds off-frame. Short text gains up to
// the safe width ceiling (~1.1x); long text stays close to base.
func frameLayout(m *metrics) layout {
	totalH := pillH + 7*S + m.bubbleH + 7*S + menuH
	maxClusterW := math.Max(pillW, math.Max(m.bubbleW, menuW))
	availH := 374 * S
	availW := 368 * S
	base := math.Min(stickerScale, math.Min(availH/totalH, availW/maxClusterW))
	focusFit := math.Min(availH/focusHeight(m.bubbleH), availW/maxClusterW)
	fit := math.Min(focusFit, frameZoomCap*base)
	ox := (float64(canvasSize) - maxClusterW*fit) / 2
	oy := math.Max(12*S, (float64(canvasSize)-totalH*fit)/2)
	return layout{fit: fit, ox: ox, oy: oy}
}

// drawPill ports the reaction tray: glass capsule, six primary emoji, a
// peeking seventh emoji and the overlapping circular "+" button.
func drawPill(dst, bg *image.NRGBA, l layout) {
	drawGlass(dst, bg, l, 0, 0, pillW, pillH, 27*S)
	clip := image.Rect(l.X(0), l.Y(0), l.X(pillW), l.Y(pillH))
	emY := (pillH - pillEmoji) / 2
	sz := l.W(pillEmoji)
	emX := pillPadL
	for _, e := range emojis[:6] {
		drawEmojiClipped(dst, clip, e, l.X(emX), l.Y(emY), sz)
		emX += pillEmoji + pillGap
	}
	// Seventh emoji peeks from behind the plus button.
	drawEmojiClipped(dst, clip, emojis[6], l.X(emX), l.Y(emY), sz)
	emX += pillEmoji - 10*S

	plusX := l.X(emX)
	plusY := l.Y((pillH - plusSize) / 2)
	plusD := l.W(plusSize)
	cx := float64(plusX) + float64(plusD)/2
	cy := float64(plusY) + float64(plusD)/2
	// Soft left drop shadow blends the peeking emoji.
	shadow := image.NewNRGBA(image.Rect(0, 0, plusD*2, plusD*2))
	fillDisc(shadow, float64(plusD)+float64(l.W(-3.5*S)), float64(plusD)+float64(l.W(1.5*S)), float64(plusD)/2, color.NRGBA{R: 14, G: 14, B: 16, A: 190})
	shadow = imaging.Blur(shadow, 9*S*l.fit)
	blitOver(dst, image.Rect(plusX-plusD, plusY-plusD, plusX+plusD, plusY+plusD), shadow, image.Point{})
	fillDisc(dst, cx, cy, float64(plusD)/2, color.NRGBA{R: 72, G: 72, B: 75, A: 255})
	arm := 5.8 * S * l.fit
	stroke := 2.1 * S * l.fit
	strokeLine(dst, cx-arm, cy, cx+arm, cy, stroke, color.NRGBA{R: 180, G: 180, B: 185, A: 255})
	strokeLine(dst, cx, cy-arm, cx, cy+arm, stroke, color.NRGBA{R: 180, G: 180, B: 185, A: 255})
}

// drawBubble ports the incoming dark bubble: sender header, reply quote block,
// rich body text and the flush-right bottom timestamp.
func drawBubble(dst *image.NRGBA, l layout, m *metrics, dHeader, dQuoteName, dQuote, dBod, dMeta font.Face) {
	bx, by := l.X(0), l.Y(pillH+7*S)
	bw, bh := l.W(m.bubbleW), l.W(m.bubbleH)
	fillRounded(dst, image.Rect(bx, by, bx+bw, by+bh), l.W(22*S), color.NRGBA{R: 38, G: 38, B: 40, A: 235}, draw.Over)

	innerX := l.X(padL)
	innerY := float64(l.Y(pillH + 7*S + padT))
	fullInnerW := float64(l.X(m.bubbleW-padR) - innerX)

	if m.hasHeader {
		drawTextPx(dst, dHeader, m.sender, float64(innerX), innerY+float64(l.W(12*S)), cHeader)
		innerY += float64(l.W(m.groupH))
	}

	if m.hasQuote {
		qh := float64(l.W(m.quoteH - 5*S))
		qx, qy := innerX, int(math.Round(innerY))
		qrect := image.Rect(qx, qy, qx+int(fullInnerW), qy+int(qh))
		fillRounded(dst, qrect, l.W(9*S), color.NRGBA{R: 0, G: 0, B: 0, A: 64}, draw.Over)
		barW := l.W(3.5 * S)
		inset := l.W(9*S) / 2
		fillOver(dst, image.Rect(qx, qy+inset, qx+barW, qy+int(qh)-inset), cQuote)
		qTextColor := color.NRGBA{R: 255, G: 255, B: 255, A: 199}
		textTop := 10.0
		if m.qName != "" {
			drawTextPx(dst, dQuoteName, m.qName, float64(qx)+float64(l.W(11*S)), innerY+float64(l.W(16*S)), cQuote)
			textTop = 32
		}
		for i, ln := range m.quoteLines {
			drawRichLine(dst, ln, float64(qx)+float64(l.W(11*S)),
				innerY+float64(l.W((textTop+float64(i)*17)*S)), dQuote, qTextColor, float64(l.W(15*S)))
		}
		innerY += float64(l.W(m.quoteH))
	}

	bodyEmoji := float64(l.W(20.5 * S))
	for i, ln := range m.bodyLines {
		drawRichLine(dst, ln, float64(innerX),
			innerY+float64(l.W(16.9*S))+float64(i)*float64(l.W(22*S)), dBod, cBody, bodyEmoji)
	}

	metaRight := float64(bx+bw) - float64(l.W(11*S))
	metaBase := float64(by+bh) - float64(l.W(6.5*S))
	drawTextPx(dst, dMeta, m.ts, metaRight-textWidth(dMeta, m.ts), metaBase, cMeta)
}

func drawMenuAt(dst, bg *image.NRGBA, l layout, m *metrics, face font.Face) {
	my := pillH + 7*S + m.bubbleH + 7*S
	drawGlass(dst, bg, l, 0, my, menuW, menuH, 22*S)
	rowY := my + menuPadV
	// The released menu shows the first (Reply) row in an inset, lighter focused
	// capsule. Approximate alpha/radius from the screenshot, not exact tokens.
	first := image.Rect(l.X(8*S), l.Y(rowY+3*S), l.X(menuW-8*S), l.Y(rowY+menuRowH-3*S))
	fillRounded(dst, first, l.W(13*S), color.NRGBA{R: 255, G: 255, B: 255, A: 24}, draw.Over)
	rows := []struct {
		label, icon string
		danger      bool
	}{
		{"Balas", "reply", false},
		{"Teruskan", "forward", false},
		{"Salin", "copy", false},
		{"Beri bintang", "star", false},
		{"Hapus", "delete", true},
		{"", "divider", false},
		{"Lainnya...", "more", false},
	}
	for _, row := range rows {
		if row.icon == "divider" {
			dy := l.Y(rowY + 9*S)
			fillOver(dst, image.Rect(l.X(24*S), dy, l.X(menuW-24*S), l.Y(rowY+9*S+1*S)),
				color.NRGBA{R: 255, G: 255, B: 255, A: 28})
			rowY += dividerH
			continue
		}
		col := cMenu
		if row.danger {
			col = cDanger
		}
		drawIcon(dst, row.icon, l.X(26*S), l.Y(rowY+(menuRowH-21*S)/2), l.W(21*S), col)
		drawTextPx(dst, face, row.label, float64(l.X(60*S)), float64(l.Y(rowY+menuRowH/2+6*S)), col)
		rowY += menuRowH
	}
}

func drawEmojiClipped(dst *image.NRGBA, clip image.Rectangle, g string, x, y, size int) {
	img, ok := emojiImage(g, size)
	if !ok {
		return // unknown emoji: leave a gap, never tofu
	}
	r := image.Rect(x, y, x+size, y+size).Intersect(clip)
	if r.Empty() {
		return
	}
	blitOver(dst, r, img, image.Point{X: r.Min.X - x, Y: r.Min.Y - y})
}

func drawTextPx(dst *image.NRGBA, f font.Face, s string, x, baseline float64, c color.NRGBA) {
	if s == "" {
		return
	}
	// Same rune walk as font.Drawer.DrawString (kern, glyph, advance), but the
	// glyph mask is blended by glyphOver instead of the generic NRGBA path.
	dot := fixed.P(int(math.Round(x)), int(math.Round(baseline)))
	prev := rune(-1)
	for _, r := range s {
		if prev >= 0 {
			dot.X += f.Kern(prev, r)
		}
		dr, mask, mp, advance, _ := f.Glyph(dot, r)
		if !dr.Empty() {
			glyphOver(dst, dr, c, mask, mp)
		}
		dot.X += advance
		prev = r
	}
}

// fillRounded paints a rounded rectangle exactly once per pixel. The previous
// band+corner version double-blended the center for translucent colors, which
// showed as a darker capsule inside the quote block.
func fillRounded(dst *image.NRGBA, r image.Rectangle, radius int, c color.NRGBA, op draw.Op) {
	if r.Empty() {
		return
	}
	if radius*2 > r.Dx() {
		radius = r.Dx() / 2
	}
	if radius*2 > r.Dy() {
		radius = r.Dy() / 2
	}
	u := &image.Uniform{C: c}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		inset := 0
		if radius > 0 {
			var dy float64
			if y < r.Min.Y+radius {
				dy = float64(r.Min.Y+radius) - (float64(y) + 0.5)
			} else if y >= r.Max.Y-radius {
				dy = (float64(y) + 0.5) - float64(r.Max.Y-radius)
			}
			if dy > 0 {
				dx := math.Sqrt(float64(radius*radius) - dy*dy)
				inset = radius - int(math.Round(dx))
			}
		}
		row := image.Rect(r.Min.X+inset, y, r.Max.X-inset, y+1)
		if op == draw.Over {
			fillOver(dst, row, c)
			continue
		}
		draw.Draw(dst, row, u, image.Point{}, op)
	}
}

// insideRoundRect is used for thin glass rims.
func insideRoundRect(px, py float64, r image.Rectangle, rad float64) bool {
	if px < float64(r.Min.X) || px >= float64(r.Max.X) || py < float64(r.Min.Y) || py >= float64(r.Max.Y) {
		return false
	}
	x0, y0 := float64(r.Min.X), float64(r.Min.Y)
	x1, y1 := float64(r.Max.X), float64(r.Max.Y)
	cx, cy := x0+rad, y0+rad
	if px < cx && py < cy {
		return math.Hypot(px-cx, py-cy) <= rad
	}
	cx = x1 - rad
	if px > cx && py < cy {
		return math.Hypot(px-cx, py-cy) <= rad
	}
	cy = y1 - rad
	if px > cx && py > cy {
		return math.Hypot(px-cx, py-cy) <= rad
	}
	cx = x0 + rad
	if px < cx && py > cy {
		return math.Hypot(px-cx, py-cy) <= rad
	}
	return true
}

func strokeRounded(dst *image.NRGBA, r image.Rectangle, radius, width int, c color.NRGBA) {
	if radius <= 0 {
		radius = 1
	}
	inner := image.Rect(r.Min.X+width, r.Min.Y+width, r.Max.X-width, r.Max.Y-width)
	if inner.Empty() {
		return
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if insideRoundRect(float64(x)+0.5, float64(y)+0.5, r, float64(radius)) &&
				!insideRoundRect(float64(x)+0.5, float64(y)+0.5, inner, float64(max(1, radius-width))) {
				dst.SetNRGBA(x, y, overNRGBA(dst.NRGBAAt(x, y), c))
			}
		}
	}
}

func fillDisc(dst *image.NRGBA, cx, cy, r float64, c color.NRGBA) {
	if r <= 0 {
		return
	}
	x0, y0 := int(math.Floor(cx-r)), int(math.Floor(cy-r))
	x1, y1 := int(math.Ceil(cx+r)), int(math.Ceil(cy+r))
	b := dst.Bounds()
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if y0 < b.Min.Y {
		y0 = b.Min.Y
	}
	if x1 > b.Max.X {
		x1 = b.Max.X
	}
	if y1 > b.Max.Y {
		y1 = b.Max.Y
	}
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy) <= r {
				dst.SetNRGBA(x, y, c)
			}
		}
	}
}

func strokeLine(dst *image.NRGBA, x1, y1, x2, y2, width float64, c color.NRGBA) {
	steps := int(math.Max(math.Abs(x2-x1), math.Abs(y2-y1))) + 1
	r := width / 2
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		fillDisc(dst, x1+(x2-x1)*t, y1+(y2-y1)*t, r, c)
	}
}

func clampByte(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(math.Round(v))
}

func faceAt(pt float64) font.Face {
	f, err := loadFont()
	if err != nil {
		// loadFont already falls back to GoBold; this is unreachable in practice.
		return nil
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: pt, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return nil
	}
	return face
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
