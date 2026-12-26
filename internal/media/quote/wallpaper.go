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
// with the near-black wallpaper of WhatsApp on iOS 27, including the faint
// chat-bubble silhouettes, the 24pt blur, 22% dim and the vignette.
func buildBackground() *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, canvasSize, canvasSize))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.NRGBA{R: 0x0c, G: 0x0c, B: 0x0d, A: 255}}, image.Point{}, draw.Src)

	// Wallpaper source is 390x844; reference does cover-fit at W/390.
	scale := float64(canvasSize) / 390.0
	dh := 844.0 * scale
	offY := (float64(canvasSize) - dh) / 2
	blobs := []bokeh{
		{345, 470, 150, 92.0 / 255, 92.0 / 255, 96.0 / 255, 0.55},
		{120, 175, 95, 38.0 / 255, 74.0 / 255, 128.0 / 255, 0.60},
		{255, 390, 80, 60.0 / 255, 84.0 / 255, 98.0 / 255, 0.60},
		{70, 520, 80, 34.0 / 255, 58.0 / 255, 104.0 / 255, 0.45},
		{190, 700, 120, 96.0 / 255, 76.0 / 255, 58.0 / 255, 0.45},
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
				r, g, b = mix(0x0c, 0x16, t/0.5), mix(0x0c, 0x16, t/0.5), mix(0x0d, 0x18, t/0.5)
			} else {
				r, g, b = mix(0x16, 0x0a, (t-0.5)/0.5), mix(0x16, 0x0a, (t-0.5)/0.5), mix(0x18, 0x0b, (t-0.5)/0.5)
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
	inC := color.NRGBA{R: 36, G: 37, B: 38, A: 204}
	outC := color.NRGBA{R: 44, G: 45, B: 47, A: 189}
	fillRounded(dst, image.Rect(0, 0, canvasSize, int(92*scale)), int(16*scale), color.NRGBA{R: 26, G: 27, B: 28, A: 184}, draw.Over)
	fillDisc(dst, 68*scale, 62*scale, 18*scale, color.NRGBA{R: 46, G: 92, B: 84, A: 173})
	fillRounded(dst, rectAt(16, 112, 185, 38, scale), int(16*scale), inC, draw.Over)
	fillRounded(dst, rectAt(155, 162, 218, 42, scale), int(16*scale), outC, draw.Over)
	fillRounded(dst, rectAt(16, 214, 150, 36, scale), int(16*scale), inC, draw.Over)
	fillRounded(dst, rectAt(168, 310, 206, 42, scale), int(16*scale), outC, draw.Over)
	fillRounded(dst, rectAt(212, 430, 162, 118, scale), int(16*scale), color.NRGBA{R: 70, G: 70, B: 74, A: 143}, draw.Over)
	fillRounded(dst, rectAt(212, 558, 162, 118, scale), int(16*scale), color.NRGBA{R: 52, G: 54, B: 58, A: 133}, draw.Over)
	fillRounded(dst, rectAt(16, 560, 184, 46, scale), int(16*scale), inC, draw.Over)

	// Reference draws the scene at -bleed with size W+2*bleed, so the blur
	// pass also magnifies it by ~1.29x before cropping the center back.
	bleed := int(math.Round(24 * scale * 2.2))
	expanded := imaging.Resize(dst, canvasSize+2*bleed, canvasSize+2*bleed, imaging.Lanczos)
	blurred := imaging.Blur(expanded, 24*scale)
	dst = cropClamped(blurred, image.Rect(bleed, bleed, bleed+canvasSize, bleed+canvasSize))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.NRGBA{R: 4, G: 4, B: 4, A: 110}}, image.Point{}, draw.Over)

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

// drawGlass draws one iOS 27 glass surface: a soft outer shadow, the blurred
// chat showing through a dark tint, a light falloff from the top and a hairline
// rim lit on the top and bottom edges. bg must be the shared static background,
// already blurred; the cache is only valid for that one image.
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
	g, ok := glassCached(key)
	if !ok {
		g = &glassSurface{shadow: glassShadow(dw, dh, dr, pad, int(math.Round(10*S*l.fit))), surf: glassPlate(cropClamped(bg, rect), float64(dr), S*l.fit)}
		glassStore(key, g)
	}
	blitOver(dst, shRect, g.shadow, image.Point{})
	blitOver(dst, rect, g.surf, image.Point{})
}

// glassShadow stacks three translucent rounded rects instead of a large blur,
// which alone cost about 0.5 s for the menu.
func glassShadow(dw, dh, dr, pad, oy int) *image.NRGBA {
	sh := image.NewNRGBA(image.Rect(0, 0, dw+2*pad, dh+2*pad))
	for _, layer := range []struct {
		grow int
		a    uint8
	}{{0, 26}, {6, 16}, {12, 8}} {
		g := layer.grow
		fillRounded(sh,
			image.Rect(pad-g, pad+oy-g, pad+dw+g, pad+dh+oy+g),
			dr+g, color.NRGBA{A: layer.a}, draw.Src)
	}
	return sh
}

// glassPlate turns a crop of the blurred chat into the glass itself, in place.
// pt is one point in pixels.
func glassPlate(surf *image.NRGBA, radius, pt float64) *image.NRGBA {
	dw, dh := surf.Rect.Dx(), surf.Rect.Dy()
	w, h := float64(dw), float64(dh)
	rimW := 0.8 * pt
	for y := range dh {
		fy := float64(y) + 0.5
		in := cornerInset(fy, w, h, radius)
		near := math.Min(fy, h-fy)
		// Inside this many pixels of the side the rim may show on this row.
		side := w
		if near > rimW {
			side = cornerInset(near-rimW, w-2*rimW, h-2*rimW, radius-rimW) + rimW
		}
		sheen := 7 * math.Max(0, 1-fy/(14*pt))
		// The rim catches light where it faces up or down, hardly at the sides.
		up := math.Max(0, 1-near/math.Min(radius, h/2))
		rim := 8 + 56*up*up
		row := surf.Pix[y*surf.Stride:]
		for x := range dw {
			p := row[x*4 : x*4+4 : x*4+4]
			fx := math.Min(float64(x)+0.5, w-float64(x)-0.5)
			cover := math.Min(1, math.Max(0, fx-in+0.5))
			if cover == 0 {
				p[0], p[1], p[2], p[3] = 0, 0, 0, 0
				continue
			}
			grey := (float64(p[0]) + float64(p[1]) + float64(p[2])) / 3
			add := 28 + sheen
			if fx < side {
				add += rim
			}
			for c := range 3 {
				p[c] = clampByte(add + 0.95*(grey+(float64(p[c])-grey)*1.3))
			}
			p[3] = clampByte(255 * cover)
		}
	}
	return surf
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
