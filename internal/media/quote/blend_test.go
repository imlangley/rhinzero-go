package quote

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
)

// fillOver must be byte-identical to image/draw's generic Over path for the
// NRGBA canvas, including semi-transparent colors and a clipped rectangle.
func TestFillOverMatchesDraw(t *testing.T) {
	colors := []color.NRGBA{
		{R: 38, G: 38, B: 40, A: 235},
		{R: 0, G: 0, B: 0, A: 64},
		{R: 255, G: 255, B: 255, A: 24},
		{R: 255, G: 255, B: 255, A: 28},
		{R: 10, G: 9, B: 11, A: 56},
		{R: 1, G: 2, B: 3, A: 1},
		{R: 200, G: 100, B: 50, A: 254},
		{R: 255, G: 255, B: 255, A: 255},
		{R: 7, G: 8, B: 9, A: 0},
	}
	rects := []image.Rectangle{
		image.Rect(0, 0, 37, 23),
		image.Rect(4, 3, 31, 19),
		image.Rect(-5, -4, 20, 30),
		image.Rect(20, 10, 60, 40),
		image.Rect(5, 5, 5, 9),
	}
	for _, c := range colors {
		for _, r := range rects {
			got := patternNRGBA(37, 23)
			want := patternNRGBA(37, 23)
			fillOver(got, r, c)
			draw.Draw(want, r, &image.Uniform{C: c}, image.Point{}, draw.Over)
			if !bytes.Equal(got.Pix, want.Pix) {
				t.Fatalf("color %+v rect %v: fillOver differs from draw.Draw", c, r)
			}
		}
	}
}

// glyphOver must match draw.DrawMask for an alpha mask, a uniform color and an
// NRGBA destination, with both zero and nonzero mask offsets.
func TestGlyphOverMatchesDrawMask(t *testing.T) {
	mask := image.NewAlpha(image.Rect(0, 0, 19, 13))
	alphas := []uint8{0, 1, 63, 127, 128, 200, 254, 255}
	for y := 0; y < 13; y++ {
		for x := 0; x < 19; x++ {
			mask.Pix[mask.PixOffset(x, y)] = alphas[(x*3+y*5)%len(alphas)]
		}
	}
	colors := []color.NRGBA{{R: 245, G: 245, B: 247, A: 255}, {R: 83, G: 189, B: 235, A: 255}, {R: 255, G: 255, B: 255, A: 133}}
	cases := []struct {
		r  image.Rectangle
		mp image.Point
	}{
		{image.Rect(3, 2, 22, 15), image.Point{}},
		{image.Rect(-4, -3, 12, 9), image.Point{}},
		{image.Rect(10, 6, 40, 30), image.Point{}},
		{image.Rect(2, 1, 21, 14), image.Point{X: 1, Y: 2}},
	}
	for _, c := range colors {
		for _, tc := range cases {
			got := patternNRGBA(37, 23)
			want := patternNRGBA(37, 23)
			glyphOver(got, tc.r, c, mask, tc.mp)
			draw.DrawMask(want, tc.r, &image.Uniform{C: c}, image.Point{}, mask, tc.mp, draw.Over)
			if !bytes.Equal(got.Pix, want.Pix) {
				t.Fatalf("color %+v rect %v mp %v: glyphOver differs from draw.DrawMask", c, tc.r, tc.mp)
			}
		}
	}
}

// blitOver must match draw.Draw for an NRGBA source, including transparent and
// opaque source pixels, a nonzero-origin sub-image, a padded stride and the
// non-NRGBA fallback, over clipped and offset destination rectangles.
func TestBlitOverMatchesDraw(t *testing.T) {
	fill := func(img *image.NRGBA) {
		alphas := []uint8{0, 255, 128, 1, 254, 64, 0, 255}
		for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
			for x := img.Rect.Min.X; x < img.Rect.Max.X; x++ {
				dx, dy := x-img.Rect.Min.X, y-img.Rect.Min.Y
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8(dx * 9),
					G: uint8(dy * 7),
					B: uint8(x + y),
					A: alphas[(dx*5+dy*3)%len(alphas)],
				})
			}
		}
	}
	plain := image.NewNRGBA(image.Rect(0, 0, 24, 18))
	fill(plain)
	sub := plain.SubImage(image.Rect(2, 1, 21, 15)).(*image.NRGBA)

	const pw, ph, pad = 11, 9, 6
	padded := &image.NRGBA{
		Pix:    make([]uint8, (pw*4+pad)*ph),
		Stride: pw*4 + pad,
		Rect:   image.Rect(3, 4, 3+pw, 4+ph),
	}
	fill(padded)

	rgba := image.NewRGBA(image.Rect(0, 0, 13, 7))
	for y := 0; y < 7; y++ {
		for x := 0; x < 13; x++ {
			rgba.Set(x, y, color.NRGBA{R: uint8(x * 11), G: uint8(y * 9), B: uint8(x + y), A: uint8((x*7 + y*5) % 256)})
		}
	}

	sources := []struct {
		name string
		src  image.Image
	}{
		{"nrgba", plain},
		{"subimage", sub},
		{"padded-stride", padded},
		{"rgba-fallback", rgba},
	}
	rects := []image.Rectangle{
		image.Rect(0, 0, 24, 18),
		image.Rect(3, 2, 15, 11),
		image.Rect(-4, -3, 9, 7),
		image.Rect(6, 4, 40, 30),
		image.Rect(2, 1, 2, 5),
	}
	offsets := []image.Point{{}, {1, 2}, {-2, 0}, {5, 4}}
	for _, s := range sources {
		for _, opaque := range []bool{false, true} {
			for _, r := range rects {
				for _, sp := range offsets {
					got := patternNRGBA(37, 23)
					want := patternNRGBA(37, 23)
					if opaque {
						for i := 3; i < len(got.Pix); i += 4 {
							got.Pix[i], want.Pix[i] = 0xff, 0xff
						}
					}
					blitOver(got, r, s.src, sp)
					draw.Draw(want, r, s.src, sp, draw.Over)
					if !bytes.Equal(got.Pix, want.Pix) {
						t.Fatalf("%s opaque %v rect %v sp %v: blitOver differs from draw.Draw", s.name, opaque, r, sp)
					}
				}
			}
		}
	}
}

// drawTextPx must reproduce font.Drawer.DrawString glyph for glyph.
func TestDrawTextPxMatchesDrawer(t *testing.T) {
	face := faceAt(13 * S)
	if face == nil {
		t.Fatal("no font face")
	}
	defer face.Close()
	bg := color.NRGBA{R: 20, G: 30, B: 40, A: 200}
	got := image.NewNRGBA(image.Rect(0, 0, 220, 60))
	want := image.NewNRGBA(image.Rect(0, 0, 220, 60))
	draw.Draw(got, got.Bounds(), &image.Uniform{C: bg}, image.Point{}, draw.Over)
	draw.Draw(want, want.Bounds(), &image.Uniform{C: bg}, image.Point{}, draw.Over)
	text := "Halo 🔥 dunia 123"
	c := color.NRGBA{R: 245, G: 245, B: 247, A: 255}
	drawTextPx(got, face, text, 5, 40, c)
	d := &font.Drawer{Dst: want, Src: &image.Uniform{C: c}, Face: face, Dot: fixed.P(5, 40)}
	d.DrawString(text)
	if !bytes.Equal(got.Pix, want.Pix) {
		t.Fatal("drawTextPx differs from font.Drawer.DrawString")
	}
}

// textWidth must equal the old MeasureString(supported(...)) measurement.
func TestTextWidthMatchesMeasureString(t *testing.T) {
	face := faceAt(17 * S)
	if face == nil {
		t.Fatal("no font face")
	}
	defer face.Close()
	for _, s := range []string{"", "kata ", "macet parah", "🔥🎉", "Halo 🔥 dunia", "a\u200db", "👍🏽"} {
		want := float64(font.MeasureString(face, supported(face, s))) / 64
		if got := textWidth(face, s); got != want {
			t.Fatalf("%q: textWidth %v, want %v", s, got, want)
		}
	}
}

// patternNRGBA builds a deterministic image with varying alpha, including
// fully transparent and semi-transparent pixels.
func patternNRGBA(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(x * 7),
				G: uint8(y * 11),
				B: uint8(x*y + 3),
				A: uint8((x*13 + y*17) % 256),
			})
		}
	}
	return img
}
