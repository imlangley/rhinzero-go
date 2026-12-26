// Package quote renders a square, iOS-style WhatsApp chat sticker entirely in
// Go. It follows the wa_ios_studio Canvas2D export path (renderCompositeToCanvas,
// 1:1 mode) rather than its preview DOM: blurred wallpaper, liquid-glass
// reaction pill, incoming chat bubble with quote, and a liquid-glass context
// menu. No browser, provider call or external process is involved.
package quote

import (
	"errors"
	"image"
	"image/color"
	"image/draw"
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
	// Sizes are measured on an iOS 27 screenshot, in points.
	pillH     = 55 * S
	pillW     = 335 * S
	pillEmoji = 32 * S
	pillPitch = 43 * S
	pillPadL  = 9.6 * S
	plusSize  = 36 * S
	plusX     = 289.5 * S
	stackGap  = 12 * S // tray to bubble, bubble to menu

	padL    = 12.6 * S
	padR    = 12 * S
	padT    = 7 * S
	padB    = 7.5 * S
	bubbleR = 22 * S

	menuRowH = 37 * S
	menuPadV = 9.5 * S
	dividerH = 19 * S
	menuW    = 249 * S
	menuR    = 32 * S

	// A group bubble leaves room on its left for the sender's round photo.
	avatarSize = 28 * S
	gutterW    = 37 * S

	// iOS 27 reaction tray: six fixed defaults, then one that peeks behind the plus.
	emojis = []string{"👍", "❤️", "😂", "😮", "😢", "🙏", "🤍"}

	cHeader = color.NRGBA{R: 104, G: 189, B: 232, A: 255}
	cQuote  = color.NRGBA{R: 48, G: 209, B: 88, A: 255} // #30d158
	cBody   = color.NRGBA{R: 245, G: 245, B: 247, A: 255}
	cMeta   = color.NRGBA{R: 255, G: 255, B: 255, A: 165}
	cMenu   = color.NRGBA{R: 245, G: 245, B: 247, A: 255}
	cDanger = color.NRGBA{R: 238, G: 108, B: 118, A: 255}
	// The bubble is opaque so its tail joins without a seam.
	cBubble = color.NRGBA{R: 37, G: 37, B: 37, A: 255}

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
	// Avatar is the sender's photo; nil draws the default person.
	Avatar image.Image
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
	gutter           float64 // photo column, 0 in a private chat
	rows             []menuRow
	groupH, quoteH   float64
	hasHeader        bool
	hasQuote         bool
	sender, qName    string
	ts               string
	bodyLines        []richLine
	quoteLines       []richLine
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
	// after ctx.scale, so this is equivalent).
	dBod := faceAt(bodyPt * S * l.fit)
	dMenu := faceAt(menuPt * S * l.fit)
	dHeader := faceAt(namePt * S * l.fit)
	dQuote := faceAt(quotePt * S * l.fit)
	dMeta := faceAt(metaPt * S * l.fit)
	defer dBod.Close()
	defer dMenu.Close()
	defer dHeader.Close()
	defer dQuote.Close()
	defer dMeta.Close()

	photo := l
	l.ox += m.gutter * l.fit
	drawPill(canvas, background, l)
	if m.gutter > 0 {
		drawAvatar(canvas, photo, m, in.Avatar)
	}
	drawBubble(canvas, l, m, dHeader, dQuote, dBod, dMeta)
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

	// Measurement faces, pre-fit, matching the Canvas2D measure pass.
	mBody := faceAt(bodyPt * S)
	mHeader := faceAt(namePt * S)
	mQuote := faceAt(quotePt * S)
	mMeta := faceAt(metaPt * S)
	defer mBody.Close()
	defer mHeader.Close()
	defer mQuote.Close()
	defer mMeta.Close()

	ts := strings.TrimSpace(in.Timestamp)
	if ts == "" {
		ts = "19.42" // reference default
	}
	// Incoming direction only: no ticks, no edited or forwarded badge.
	metaW := textWidth(mMeta, ts)
	spacerW := metaW + 14*S

	m := &metrics{hasHeader: in.Group, hasQuote: in.Quote != nil, ts: ts, rows: menuRows(in.Group)}
	if in.Group {
		m.gutter = gutterW
	}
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
		qSenderW := textWidth(mQuote, m.qName)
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
// reaction tray, the incoming bubble and the "Balas" row. The lower menu rows
// are still drawn; a tall menu may run past the bottom edge, like a cropped
// phone screenshot.
func focusHeight(bubbleH float64) float64 {
	return pillH + stackGap + bubbleH + stackGap + menuPadV + menuRowH
}

// frameLayout chooses the crop/zoom for a measured composition. It starts from
// the whole-composition fit (base), fits the focus region and clamps zoom to
// frameZoomCap*base and to the width that keeps the whole reaction tray inside
// the safe margins, so the tray never bleeds off-frame. Short text gains up to
// the safe width ceiling (~1.1x); long text stays close to base.
func frameLayout(m *metrics) layout {
	totalH := pillH + stackGap + m.bubbleH + stackGap + menuHeight(m.rows)
	maxClusterW := m.gutter + math.Max(pillW, math.Max(m.bubbleW, menuW))
	availH := 374 * S
	availW := 368 * S
	base := math.Min(stickerScale, math.Min(availH/totalH, availW/maxClusterW))
	focusFit := math.Min(availH/focusHeight(m.bubbleH), availW/maxClusterW)
	fit := math.Min(focusFit, frameZoomCap*base)
	ox := (float64(canvasSize) - maxClusterW*fit) / 2
	oy := math.Max(12*S, (float64(canvasSize)-totalH*fit)/2)
	return layout{fit: fit, ox: ox, oy: oy}
}

// drawPill draws the reaction tray: glass capsule, six emoji, a seventh that
// peeks out from under the round glass "+" button.
func drawPill(dst, bg *image.NRGBA, l layout) {
	drawGlass(dst, bg, l, 0, 0, pillW, pillH, 32*S)
	clip := image.Rect(l.X(0), l.Y(0), l.X(pillW), l.Y(pillH))
	sz := l.W(pillEmoji)
	for i, e := range emojis {
		drawEmojiClipped(dst, clip, e, l.X(pillPadL+float64(i)*pillPitch), l.Y((pillH-pillEmoji)/2), sz)
	}
	drawPlus(dst, l.X(plusX), l.Y((pillH-plusSize)/2), l.W(plusSize), S*l.fit)
}

// drawPlus draws the glass disc: what lies under it shows through blurred and
// dimmed, inside a thin bright rim. pt is one point in pixels.
func drawPlus(dst *image.NRGBA, x, y, d int, pt float64) {
	under := imaging.Blur(cropClamped(dst, image.Rect(x, y, x+d, y+d)), 2.2*pt)
	r := float64(d) / 2
	for py := range d {
		for px := range d {
			edge := r - math.Hypot(float64(px)+0.5-r, float64(py)+0.5-r)
			i := under.PixOffset(px, py)
			p := under.Pix[i : i+4 : i+4]
			rim := 26 * math.Max(0, 1-math.Abs(edge-0.6*pt)/(0.6*pt))
			for c, tint := range [3]float64{66, 66, 63} {
				p[c] = clampByte(tint + 0.17*float64(p[c]) + rim)
			}
			p[3] = clampByte(255 * math.Min(1, math.Max(0, edge+0.5)))
		}
	}
	blitOver(dst, image.Rect(x, y, x+d, y+d), under, image.Point{})
	cx, cy, arm := float64(x)+r, float64(y)+r, 7*pt
	mark := color.NRGBA{R: 158, G: 158, B: 156, A: 255}
	strokeLine(dst, cx-arm, cy, cx+arm, cy, 2.9*pt, mark)
	strokeLine(dst, cx, cy-arm, cx, cy+arm, 2.9*pt, mark)
}

// drawBubble ports the incoming dark bubble: sender header, reply quote block,
// rich body text and the flush-right bottom timestamp.
func drawBubble(dst *image.NRGBA, l layout, m *metrics, dHeader, dQuote, dBod, dMeta font.Face) {
	bx, by := l.X(0), l.Y(pillH+stackGap)
	bw, bh := l.W(m.bubbleW), l.W(m.bubbleH)
	fillRounded(dst, image.Rect(bx, by, bx+bw, by+bh), l.W(bubbleR), cBubble, draw.Over)
	if m.gutter > 0 {
		drawTail(dst, float64(bx), by+bh, S*l.fit)
	}

	innerX := l.X(padL)
	innerY := float64(l.Y(pillH + stackGap + padT))
	fullInnerW := float64(l.X(m.bubbleW-padR) - innerX)

	if m.hasHeader {
		drawTextBold(dst, dHeader, m.sender, float64(innerX), innerY+float64(l.W(12*S)), 3, cHeader)
		innerY += float64(l.W(m.groupH))
	}

	if m.hasQuote {
		qh := float64(l.W(m.quoteH - 5*S))
		qx, qy := innerX, int(math.Round(innerY))
		qrect := image.Rect(qx, qy, qx+int(fullInnerW), qy+int(qh))
		fillRounded(dst, qrect, l.W(11*S), color.NRGBA{R: 0, G: 0, B: 0, A: 64}, draw.Over)
		barW := l.W(3.5 * S)
		inset := l.W(9*S) / 2
		fillOver(dst, image.Rect(qx, qy+inset, qx+barW, qy+int(qh)-inset), cQuote)
		qTextColor := color.NRGBA{R: 255, G: 255, B: 255, A: 199}
		textTop := 10.0
		if m.qName != "" {
			drawTextBold(dst, dQuote, m.qName, float64(qx)+float64(l.W(11*S)), innerY+float64(l.W(16*S)), 2, cQuote)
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

	metaRight := float64(bx+bw) - float64(l.W(12.5*S))
	metaBase := float64(by+bh) - float64(l.W(6*S))
	drawTextPx(dst, dMeta, m.ts, metaRight-textWidth(dMeta, m.ts), metaBase, cMeta)
}

type menuRow struct {
	label, icon string
	danger      bool
}

// menuRows is the long-press menu of an incoming message; a private reply only
// exists in a group.
func menuRows(group bool) []menuRow {
	rows := []menuRow{{"Balas", "reply", false}}
	if group {
		rows = append(rows, menuRow{"Balas secara pribadi", "private", false})
	}
	return append(rows,
		menuRow{"Teruskan", "forward", false},
		menuRow{"Salin", "copy", false},
		menuRow{"Tanya Meta AI", "ai", false},
		menuRow{"Hapus", "delete", true},
		menuRow{"", "divider", false},
		menuRow{"Lainnya...", "more", false})
}

func menuHeight(rows []menuRow) float64 {
	return menuPadV*2 + float64(len(rows)-1)*menuRowH + dividerH
}

// drawTail pulls the bubble's bottom-left corner out to a tip beside the photo
// and leaves the small notch where the tail meets the rounded bottom edge.
func drawTail(dst *image.NRGBA, left float64, bottom int, pt float64) {
	const height, reach, notchH, notchX = 22.0, 6.0, 3.7, 9.0
	for i := range int(math.Round(height * pt)) {
		up := (float64(i) + 0.5) / pt // points above the bottom edge
		from, to := -reach*math.Pow(1-up/height, 4), notchX+6
		if up < notchH {
			to = -reach + (reach+notchX)*math.Pow(up/notchH, 0.75)
		} else {
			to = math.Max(notchX, to-up)
		}
		fillSpan(dst, bottom-1-i, left+from*pt, left+to*pt, cBubble)
	}
}

// drawAvatar puts the round sender photo beside the bubble's last line.
func drawAvatar(dst *image.NRGBA, l layout, m *metrics, photo image.Image) {
	size := l.W(avatarSize)
	var face *image.NRGBA
	if photo != nil {
		face = imaging.Fill(photo, size, size, imaging.Center, imaging.Linear)
	} else {
		face = imaging.New(size, size, color.NRGBA{R: 74, G: 80, B: 86, A: 255})
		person := color.NRGBA{R: 176, G: 184, B: 190, A: 255}
		s := float64(size)
		fillDisc(face, s*0.5, s*0.39, s*0.18, person)
		fillDisc(face, s*0.5, s*1.0, s*0.36, person)
	}
	r := float64(size) / 2
	for y := range size {
		for x := range size {
			edge := r - math.Hypot(float64(x)+0.5-r, float64(y)+0.5-r) + 0.5
			i := face.PixOffset(x, y) + 3
			face.Pix[i] = clampByte(float64(face.Pix[i]) * math.Min(1, math.Max(0, edge)))
		}
	}
	x, y := l.X(1*S), l.Y(pillH+stackGap+m.bubbleH)-size
	blitOver(dst, image.Rect(x, y, x+size, y+size), face, image.Point{})
}

func drawMenuAt(dst, bg *image.NRGBA, l layout, m *metrics, face font.Face) {
	my := pillH + stackGap + m.bubbleH + stackGap
	drawGlass(dst, bg, l, 0, my, menuW, menuHeight(m.rows), menuR)
	rowY := my + menuPadV
	for _, row := range m.rows {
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
		if !drawSymbol(dst, face, row.icon, l.X(33.5*S), l.Y(rowY+menuRowH/2), col) {
			drawIcon(dst, row.icon, l.X(23*S), l.Y(rowY+(menuRowH-21*S)/2), l.W(21*S), col)
		}
		drawTextBold(dst, face, row.label, float64(l.X(54.5*S)), float64(l.Y(rowY+menuRowH/2+5*S)), 1, col)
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

// drawTextBold thickens the regular face by px pixels to the right: iOS sets
// names semibold and labels medium, and the font file only opens as regular.
func drawTextBold(dst *image.NRGBA, f font.Face, s string, x, baseline float64, px int, c color.NRGBA) {
	for i := range px + 1 {
		drawTextPx(dst, f, s, x+float64(i), baseline, c)
	}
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

// cornerInset is how far row y of a box of height h starts inside its left and
// right edges. Corners are the continuous ones of iOS: a superellipse that
// reaches `radius` along both edges, fitted to a screenshot, not a circle arc.
func cornerInset(y, w, h, radius float64) float64 {
	const n = 2.15
	lx, ly := math.Min(radius, w/2), math.Min(radius, h/2)
	d := ly - math.Min(y, h-y)
	if d <= 0 {
		return 0
	}
	return lx * (1 - math.Pow(1-math.Pow(math.Min(1, d/ly), n), 1/n))
}

// fillSpan blends one row from x0 to x1, with soft ends.
func fillSpan(dst *image.NRGBA, y int, x0, x1 float64, c color.NRGBA) {
	in0, in1 := int(math.Ceil(x0)), int(math.Floor(x1))
	if in1 <= in0 {
		return
	}
	fillOver(dst, image.Rect(in0, y, in1, y+1), c)
	ends := c
	ends.A = clampByte(float64(c.A) * (float64(in0) - x0))
	fillOver(dst, image.Rect(in0-1, y, in0, y+1), ends)
	ends.A = clampByte(float64(c.A) * (x1 - float64(in1)))
	fillOver(dst, image.Rect(in1, y, in1+1, y+1), ends)
}

// fillRounded paints a rounded rectangle, each pixel once.
func fillRounded(dst *image.NRGBA, r image.Rectangle, radius int, c color.NRGBA, op draw.Op) {
	w, h := float64(r.Dx()), float64(r.Dy())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		in := cornerInset(float64(y-r.Min.Y)+0.5, w, h, float64(radius))
		if op == draw.Over {
			fillSpan(dst, y, float64(r.Min.X)+in, float64(r.Max.X)-in, c)
			continue
		}
		draw.Draw(dst, image.Rect(r.Min.X+int(math.Round(in)), y, r.Max.X-int(math.Round(in)), y+1), &image.Uniform{C: c}, image.Point{}, op)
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

// Type sizes in points.
const (
	bodyPt  = 16.0
	menuPt  = 15.0
	namePt  = 14.8
	quotePt = 13.0
	metaPt  = 10.5
)

// trackedFace adds letter spacing: the font file opens with the tight spacing
// Apple uses for headlines, and iOS sets text this small wider.
type trackedFace struct {
	font.Face
	track fixed.Int26_6
}

func (t trackedFace) GlyphAdvance(r rune) (fixed.Int26_6, bool) {
	a, ok := t.Face.GlyphAdvance(r)
	return a + t.track, ok
}

func (t trackedFace) Glyph(dot fixed.Point26_6, r rune) (image.Rectangle, image.Image, image.Point, fixed.Int26_6, bool) {
	dr, mask, mp, a, ok := t.Face.Glyph(dot, r)
	return dr, mask, mp, a + t.track, ok
}

func faceAt(px float64) font.Face {
	f, err := loadFont()
	if err != nil {
		// loadFont already falls back to GoBold; this is unreachable in practice.
		return nil
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: px, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return nil
	}
	return trackedFace{face, fixed.Int26_6(math.Round(0.028 * px * 64))}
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
