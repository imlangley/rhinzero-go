package quote

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"sync"

	"github.com/disintegration/imaging"
)

type bokeh struct {
	x, y, r        float64
	cr, cg, cb, ca float64
}

// buildBackground ports buildCompositeUnblurredScene + renderBackgroundCanvasTo
// for the dark 1:1 blur preset (0: Mauve & Pink Bokeh), including the faint
// chat-bubble silhouettes, the 24pt blur, 22% dim and the vignette.
func buildBackground() *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, canvasSize, canvasSize))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.NRGBA{R: 0x12, G: 0x0f, B: 0x12, A: 255}}, image.Point{}, draw.Src)

	// Wallpaper source is 390x844; reference does cover-fit at W/390.
	scale := float64(canvasSize) / 390.0
	dh := 844.0 * scale
	offY := (float64(canvasSize) - dh) / 2
	blobs := []bokeh{
		{315, 220, 145, 176.0 / 255, 108.0 / 255, 142.0 / 255, 0.56},
		{330, 390, 150, 188.0 / 255, 120.0 / 255, 152.0 / 255, 0.50},
		{105, 310, 155, 72.0 / 255, 54.0 / 255, 62.0 / 255, 0.42},
		{295, 620, 145, 155.0 / 255, 96.0 / 255, 126.0 / 255, 0.44},
	}
	for y := 0; y < canvasSize; y++ {
		sy := (float64(y) + 0.5 - offY) / scale
		for x := 0; x < canvasSize; x++ {
			sx := (float64(x) + 0.5) / scale
			t := (sx + sy) / (390 + 844)
			if t < 0 {
				t = 0
			} else if t > 1 {
				t = 1
			}
			var r, g, b float64
			if t <= 0.5 {
				r, g, b = mix(0x16, 0x24, t/0.5), mix(0x11, 0x17, t/0.5), mix(0x14, 0x1e, t/0.5)
			} else {
				r, g, b = mix(0x24, 0x14, (t-0.5)/0.5), mix(0x17, 0x0f, (t-0.5)/0.5), mix(0x1e, 0x12, (t-0.5)/0.5)
			}
			for _, bl := range blobs {
				d := math.Hypot(sx-bl.x, sy-bl.y)
				if d >= bl.r {
					continue
				}
				a := bl.ca * math.Min(1, (bl.r-d)/(bl.r*0.92))
				r = r*(1-a) + bl.cr*255*a
				g = g*(1-a) + bl.cg*255*a
				b = b*(1-a) + bl.cb*255*a
			}
			dst.SetNRGBA(x, y, color.NRGBA{R: clampByte(r), G: clampByte(g), B: clampByte(b), A: 255})
		}
	}

	// Background chat silhouettes (dark palette) at s = W/390.
	inC := color.NRGBA{R: 42, G: 39, B: 43, A: 204}
	outC := color.NRGBA{R: 34, G: 68, B: 56, A: 189}
	fillRounded(dst, image.Rect(0, 0, canvasSize, int(92*scale)), int(16*scale), color.NRGBA{R: 24, G: 22, B: 25, A: 184}, draw.Over)
	fillDisc(dst, 68*scale, 62*scale, 18*scale, color.NRGBA{R: 92, G: 74, B: 86, A: 173})
	fillRounded(dst, rectAt(16, 112, 185, 38, scale), int(16*scale), inC, draw.Over)
	fillRounded(dst, rectAt(155, 162, 218, 42, scale), int(16*scale), outC, draw.Over)
	fillRounded(dst, rectAt(16, 214, 150, 36, scale), int(16*scale), inC, draw.Over)
	fillRounded(dst, rectAt(168, 310, 206, 42, scale), int(16*scale), outC, draw.Over)
	fillRounded(dst, rectAt(212, 430, 162, 118, scale), int(16*scale), color.NRGBA{R: 128, G: 96, B: 82, A: 143}, draw.Over)
	fillRounded(dst, rectAt(212, 558, 162, 118, scale), int(16*scale), color.NRGBA{R: 72, G: 108, B: 76, A: 133}, draw.Over)
	fillRounded(dst, rectAt(16, 560, 184, 46, scale), int(16*scale), inC, draw.Over)

	// Reference draws the scene at -bleed with size W+2*bleed, so the blur
	// pass also magnifies it by ~1.29x before cropping the center back.
	bleed := int(math.Round(24 * scale * 2.2))
	expanded := imaging.Resize(dst, canvasSize+2*bleed, canvasSize+2*bleed, imaging.Lanczos)
	blurred := imaging.Blur(expanded, 24*scale)
	dst = cropClamped(blurred, image.Rect(bleed, bleed, bleed+canvasSize, bleed+canvasSize))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.NRGBA{R: 10, G: 9, B: 11, A: 56}}, image.Point{}, draw.Over)

	cx, cy := float64(canvasSize)*0.5, float64(canvasSize)*0.45
	r0, r1 := float64(canvasSize)*0.25, float64(canvasSize)*0.72
	for y := 0; y < canvasSize; y++ {
		for x := 0; x < canvasSize; x++ {
			d := math.Hypot(float64(x)-cx, float64(y)-cy)
			if d <= r0 {
				continue
			}
			a := (d - r0) / (r1 - r0)
			if a > 1 {
				a = 1
			}
			a *= 0.22
			p := dst.NRGBAAt(x, y)
			p.R = clampByte(float64(p.R) * (1 - a))
			p.G = clampByte(float64(p.G) * (1 - a))
			p.B = clampByte(float64(p.B) * (1 - a))
			dst.SetNRGBA(x, y, p)
		}
	}
	return dst
}

func rectAt(x, y, w, h, s float64) image.Rectangle {
	return image.Rect(int(x*s), int(y*s), int((x+w)*s), int((y+h)*s))
}

func mix(a, b, t float64) float64 {
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return a + (b-a)*t
}

// Glass surfaces are immutable functions of the shared static background and
// the exact device geometry. A small bounded cache skips the lens blur and all
// per-pixel glass passes for repeated layouts. Keys are exact integers and the
// exact fit bits, so a hit is byte-identical to a fresh draw (no quantization).
const glassCacheMax = 4

type glassKey struct {
	dx, dy, dw, dh, dr int
	fitBits            uint64
}

type glassSurface struct {
	shadow *image.NRGBA
	surf   *image.NRGBA
}

var (
	glassMu    sync.Mutex
	glassCache = map[glassKey]*glassSurface{}
	glassOrder []glassKey
)

// resetGlassCache exists for tests that compare a cold draw with a cached one.
func resetGlassCache() {
	glassMu.Lock()
	glassCache = map[glassKey]*glassSurface{}
	glassOrder = nil
	glassMu.Unlock()
}

func glassCached(key glassKey) (*glassSurface, bool) {
	glassMu.Lock()
	v, ok := glassCache[key]
	glassMu.Unlock()
	return v, ok
}

func glassStore(key glassKey, v *glassSurface) {
	glassMu.Lock()
	defer glassMu.Unlock()
	if _, exists := glassCache[key]; !exists {
		if len(glassOrder) >= glassCacheMax {
			delete(glassCache, glassOrder[0])
			glassOrder = glassOrder[1:]
		}
		glassOrder = append(glassOrder, key)
	}
	glassCache[key] = v
}

// drawGlass ports drawLiquidGlass from html:3482-3588: soft outer shadow,
// blurred and saturated backdrop, lens edge, adaptive tint, top sheen, inner
// glow and a specular rim. Exact refraction is approximated by a blurred
// edge ring rather than a per-pixel displacement map. bg must be the shared
// static background; the cache is only valid for that one image.
func drawGlass(dst, bg *image.NRGBA, l layout, x, y, w, h, r float64) {
	dx, dy := l.X(x), l.Y(y)
	dw, dh := l.W(w), l.W(h)
	if dw < 4 || dh < 4 {
		return
	}
	dr := l.W(r)
	rect := image.Rect(dx, dy, dx+dw, dy+dh)
	pad := int(math.Round(26 * S * l.fit))
	shRect := image.Rect(dx-pad, dy-pad, dx+dw+pad, dy+dh+pad)
	key := glassKey{dx, dy, dw, dh, dr, math.Float64bits(l.fit)}
	if cached, ok := glassCached(key); ok {
		draw.Draw(dst, shRect, cached.shadow, image.Point{}, draw.Over)
		draw.Draw(dst, rect, cached.surf, image.Point{}, draw.Over)
		return
	}

	// 1. soft outer shadow: three stacked translucent rounded rects instead of
	// a large Gaussian blur (the menu-sized blur alone cost ~0.5s/render).
	sh := image.NewNRGBA(image.Rect(0, 0, dw+2*pad, dh+2*pad))
	oy := int(math.Round(10 * S * l.fit))
	for _, layer := range []struct {
		grow int
		a    uint8
	}{{0, 26}, {6, 16}, {12, 8}} {
		g := layer.grow
		fillRounded(sh,
			image.Rect(pad-g, pad+oy-g, pad+dw+g, pad+dh+oy+g),
			dr+g, color.NRGBA{R: 0, G: 0, B: 0, A: layer.a}, draw.Src)
	}
	draw.Draw(dst, shRect, sh, image.Point{}, draw.Over)

	// 2. backdrop sample: the wallpaper is already blurred at 63px, so a second
	// large blur is invisible; sample it directly and lift saturation.
	bleed := int(math.Round(6 * S * l.fit))
	expanded := cropClamped(bg, image.Rect(dx-bleed, dy-bleed, dx+dw+bleed, dy+dh+bleed))
	surf := cropClamped(expanded, image.Rect(bleed, bleed, bleed+dw, bleed+dh))
	saturate(surf, 1.6)

	// 3. lens ring: brightened backdrop, masked to the outer edge band
	const lens = 0.5
	lc := cropClamped(surf, surf.Bounds())
	saturate(lc, 1.8/1.6)
	brighten(lc, 1+0.16*lens)
	mask := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	fillRounded(mask, mask.Bounds(), dr, color.NRGBA{R: 255, G: 255, B: 255, A: 255}, draw.Src)
	edge := int(math.Round((6 + 8*lens) * S * l.fit))
	inner := image.Rect(edge, edge, dw-edge, dh-edge)
	if !inner.Empty() {
		fillRounded(mask, inner, max(2, dr-edge), color.NRGBA{}, draw.Src)
	}
	mask = imaging.Blur(mask, float64(edge)*0.25)
	fadeVertical(mask, 1.0, 0.55) // lit from above, still present at the base
	applyMask(lc, mask, 0.5+0.4*lens)
	draw.Draw(surf, surf.Bounds(), lc, image.Point{}, draw.Over)

	// 4. adaptive tint + top sheen
	const glass = 0.35
	ar, ag, ab := avgColor(surf)
	const k = 0.24 // dark theme borrow factor
	base := color.NRGBA{
		R: clampByte(41*(1-k) + ar*k),
		G: clampByte(41*(1-k) + ag*k),
		B: clampByte(44*(1-k) + ab*k),
		A: clampByte((0.94 - 0.40*glass) * 255),
	}
	draw.Draw(surf, surf.Bounds(), &image.Uniform{C: base}, image.Point{}, draw.Over)
	sheenEnd := 0.6 * float64(dh)
	for yy := 0; yy < dh && float64(yy) < sheenEnd; yy++ {
		a := 0.06 * (1 - float64(yy)/sheenEnd)
		draw.Draw(surf, image.Rect(0, yy, dw, yy+1),
			&image.Uniform{C: color.NRGBA{R: 255, G: 255, B: 255, A: clampByte(a * 255)}}, image.Point{}, draw.Over)
	}

	// 5. specular rim, brightest at the top edge and nearly gone at the bottom
	rim := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	strokeRounded(rim, image.Rect(1, 1, dw-1, dh-1), max(1, dr-1), max(1, l.W(0.8*S)),
		color.NRGBA{R: 255, G: 255, B: 255, A: clampByte((0.05 + 0.08*lens) * 255)})
	fadeVertical(rim, 1.0, 0.30)
	draw.Draw(surf, surf.Bounds(), rim, image.Point{}, draw.Over)

	// 7. clip to the rounded silhouette (the backdrop crop is rectangular)
	bounds := image.Rect(0, 0, dw, dh)
	for yy := 0; yy < dh; yy++ {
		for xx := 0; xx < dw; xx++ {
			if !insideRoundRect(float64(xx)+0.5, float64(yy)+0.5, bounds, float64(dr)) {
				surf.SetNRGBA(xx, yy, color.NRGBA{})
			}
		}
	}

	glassStore(key, &glassSurface{shadow: sh, surf: surf})
	draw.Draw(dst, rect, surf, image.Point{}, draw.Over)
}

// fadeVertical multiplies alpha by a linear top-to-bottom factor. Liquid glass
// is lit from above: the reference's rim/lens highlight fades toward the base.
func fadeVertical(img *image.NRGBA, top, bottom float64) {
	b := img.Bounds()
	h := b.Dy()
	if h == 0 {
		return
	}
	for y := 0; y < h; y++ {
		f := top + (bottom-top)*float64(y)/float64(h-1)
		for x := 0; x < b.Dx(); x++ {
			p := img.NRGBAAt(x, y)
			p.A = clampByte(float64(p.A) * f)
			img.SetNRGBA(x, y, p)
		}
	}
}

func cropClamped(src image.Image, r image.Rectangle) *image.NRGBA {
	out := image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	inter := r.Intersect(src.Bounds())
	if inter.Empty() {
		return out
	}
	to := image.Rect(inter.Min.X-r.Min.X, inter.Min.Y-r.Min.Y, inter.Max.X-r.Min.X, inter.Max.Y-r.Min.Y)
	draw.Draw(out, to, src, inter.Min, draw.Src)
	return out
}

func saturate(img *image.NRGBA, k float64) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			p := img.NRGBAAt(x, y)
			g := (float64(p.R) + float64(p.G) + float64(p.B)) / 3
			p.R = clampByte(g + (float64(p.R)-g)*k)
			p.G = clampByte(g + (float64(p.G)-g)*k)
			p.B = clampByte(g + (float64(p.B)-g)*k)
			img.SetNRGBA(x, y, p)
		}
	}
}

func brighten(img *image.NRGBA, k float64) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			p := img.NRGBAAt(x, y)
			p.R = clampByte(float64(p.R) * k)
			p.G = clampByte(float64(p.G) * k)
			p.B = clampByte(float64(p.B) * k)
			img.SetNRGBA(x, y, p)
		}
	}
}

func applyMask(img, mask *image.NRGBA, global float64) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			p := img.NRGBAAt(x, y)
			p.A = clampByte(float64(p.A) * (float64(mask.NRGBAAt(x, y).A) / 255) * global)
			img.SetNRGBA(x, y, p)
		}
	}
}

func avgColor(img *image.NRGBA) (float64, float64, float64) {
	b := img.Bounds()
	stepX, stepY := max(1, b.Dx()/8), max(1, b.Dy()/8)
	var sr, sg, sb float64
	n := 0
	for y := b.Min.Y; y < b.Max.Y; y += stepY {
		for x := b.Min.X; x < b.Max.X; x += stepX {
			p := img.NRGBAAt(x, y)
			sr += float64(p.R)
			sg += float64(p.G)
			sb += float64(p.B)
			n++
		}
	}
	if n == 0 {
		return 41, 41, 44
	}
	return sr / float64(n), sg / float64(n), sb / float64(n)
}

func overNRGBA(dst, src color.NRGBA) color.NRGBA {
	sa, da := float64(src.A)/255, float64(dst.A)/255
	oa := sa + da*(1-sa)
	if oa <= 0 {
		return color.NRGBA{}
	}
	return color.NRGBA{
		R: clampByte((float64(src.R)*sa + float64(dst.R)*da*(1-sa)) / oa),
		G: clampByte((float64(src.G)*sa + float64(dst.G)*da*(1-sa)) / oa),
		B: clampByte((float64(src.B)*sa + float64(dst.B)*da*(1-sa)) / oa),
		A: clampByte(oa * 255),
	}
}
