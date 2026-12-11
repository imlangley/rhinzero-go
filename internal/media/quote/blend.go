package quote

import (
	"image"
	"image/color"
	"image/draw"
)

// The canvas is *image.NRGBA, for which image/draw has no fast path when the
// source is a uniform color or an alpha mask: both fall back to per-pixel
// interface conversions. These helpers run the same integer arithmetic (the
// RGBA64Image Over path plus color.NRGBA's premultiplied conversions) in a
// tight loop, so the written bytes are identical.

// premul8 is one channel of color.NRGBA.RGBA.
func premul8(v, a uint8) uint32 {
	x := uint32(v)
	x |= x << 8
	x *= uint32(a)
	return x / 0xff
}

// alpha16 is color.NRGBA.RGBA's alpha channel.
func alpha16(a uint8) uint32 {
	x := uint32(a)
	return x | x<<8
}

func premul(c color.NRGBA) (r, g, b, a uint32) {
	return premul8(c.R, c.A), premul8(c.G, c.A), premul8(c.B, c.A), alpha16(c.A)
}

// unpremul is (*image.NRGBA).SetRGBA64's premultiplied-to-8-bit conversion.
func unpremul(r, g, b, a uint32) color.NRGBA {
	if a != 0 && a != 0xffff {
		r = (r * 0xffff) / a
		g = (g * 0xffff) / a
		b = (b * 0xffff) / a
	}
	return color.NRGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: uint8(a >> 8)}
}

// fillOver equals draw.Draw(dst, r, &image.Uniform{C: c}, image.Point{}, draw.Over).
func fillOver(dst *image.NRGBA, r image.Rectangle, c color.NRGBA) {
	r = r.Intersect(dst.Bounds())
	if r.Empty() {
		return
	}
	sr, sg, sb, sa := premul(c)
	inv := 0xffff - sa
	for y := r.Min.Y; y < r.Max.Y; y++ {
		i := dst.PixOffset(r.Min.X, y)
		for x := r.Min.X; x < r.Max.X; x++ {
			p := dst.Pix[i : i+4 : i+4]
			out := unpremul(
				uint32(uint16(premul8(p[0], p[3])*inv/0xffff)+uint16(sr)),
				uint32(uint16(premul8(p[1], p[3])*inv/0xffff)+uint16(sg)),
				uint32(uint16(premul8(p[2], p[3])*inv/0xffff)+uint16(sb)),
				uint32(uint16(alpha16(p[3])*inv/0xffff)+uint16(sa)),
			)
			p[0], p[1], p[2], p[3] = out.R, out.G, out.B, out.A
			i += 4
		}
	}
}

// blitOver equals draw.Draw(dst, r, src, sp, draw.Over) for an *image.NRGBA
// source. image/draw has no NRGBA Over fast path, so it falls back to the
// RGBA64Image loop; this runs the same arithmetic without interface dispatch.
// Precondition of this helper, not of image/draw.Draw: src and dst must not
// share pixels. Every call site passes a separately built source image.
func blitOver(dst *image.NRGBA, r image.Rectangle, src image.Image, sp image.Point) {
	m, ok := src.(*image.NRGBA)
	if !ok {
		draw.Draw(dst, r, src, sp, draw.Over)
		return
	}
	orig := r.Min
	r = r.Intersect(dst.Bounds())
	r = r.Intersect(m.Bounds().Add(orig.Sub(sp)))
	if r.Empty() {
		return
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		di := dst.PixOffset(r.Min.X, y)
		si := m.PixOffset(sp.X+r.Min.X-orig.X, sp.Y+y-orig.Y)
		for x := r.Min.X; x < r.Max.X; x++ {
			s := m.Pix[si : si+4 : si+4]
			d := dst.Pix[di : di+4 : di+4]
			switch {
			case s[3] == 0 && d[3] == 0xff:
				// Over with a transparent source is a no-op once dst is opaque;
				// the generic path would still round-trip the premultiplied dst.
			case s[3] == 0xff:
				// Fully opaque source: the generic path recovers src exactly.
				copy(d, s)
			default:
				inv := 0xffff - alpha16(s[3])
				out := unpremul(
					uint32(uint16(premul8(d[0], d[3])*inv/0xffff)+uint16(premul8(s[0], s[3]))),
					uint32(uint16(premul8(d[1], d[3])*inv/0xffff)+uint16(premul8(s[1], s[3]))),
					uint32(uint16(premul8(d[2], d[3])*inv/0xffff)+uint16(premul8(s[2], s[3]))),
					uint32(uint16(alpha16(d[3])*inv/0xffff)+uint16(alpha16(s[3]))),
				)
				d[0], d[1], d[2], d[3] = out.R, out.G, out.B, out.A
			}
			di += 4
			si += 4
		}
	}
}

// glyphOver equals draw.DrawMask(dst, r, &image.Uniform{C: c}, image.Point{},
// mask, mp, draw.Over). A zero mask alpha is a no-op, as in image/draw.
func glyphOver(dst *image.NRGBA, r image.Rectangle, c color.NRGBA, mask image.Image, mp image.Point) {
	if mask == nil {
		fillOver(dst, r, c)
		return
	}
	m, ok := mask.(*image.Alpha)
	if !ok {
		draw.DrawMask(dst, r, &image.Uniform{C: c}, image.Point{}, mask, mp, draw.Over)
		return
	}
	orig := r.Min
	r = r.Intersect(dst.Bounds())
	if r.Empty() {
		return
	}
	sr, sg, sb, sa := premul(c)
	mb := m.Bounds()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		i := dst.PixOffset(r.Min.X, y)
		my := mp.Y + y - orig.Y
		for x := r.Min.X; x < r.Max.X; x++ {
			mx := mp.X + x - orig.X
			var ma uint32
			if mx >= mb.Min.X && mx < mb.Max.X && my >= mb.Min.Y && my < mb.Max.Y {
				ma = alpha16(m.Pix[m.PixOffset(mx, my)])
			}
			if ma == 0 {
				i += 4
				continue
			}
			p := dst.Pix[i : i+4 : i+4]
			a := 0xffff - sa*ma/0xffff
			out := unpremul(
				(premul8(p[0], p[3])*a+sr*ma)/0xffff,
				(premul8(p[1], p[3])*a+sg*ma)/0xffff,
				(premul8(p[2], p[3])*a+sb*ma)/0xffff,
				(alpha16(p[3])*a+sa*ma)/0xffff,
			)
			p[0], p[1], p[2], p[3] = out.R, out.G, out.B, out.A
			i += 4
		}
	}
}
