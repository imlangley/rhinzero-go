package quote

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strings"
	"testing"

	"github.com/disintegration/imaging"
)

func TestRenderSquarePNG(t *testing.T) {
	out, err := Render(Input{Text: "halo dunia", SenderName: "Budi", Timestamp: "19:42"})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if img.Bounds().Dx() != 1024 || img.Bounds().Dy() != 1024 {
		t.Fatalf("size = %v, want 1024x1024", img.Bounds())
	}
	if img.At(512, 512) == img.At(2, 2) {
		t.Fatal("canvas is blank: bubble and backdrop are identical")
	}
}

func TestRenderGroupQuoteAndLongText(t *testing.T) {
	long := ""
	for i := 0; i < 40; i++ {
		long += "kata "
	}
	out, err := Render(Input{
		Text:       long,
		SenderName: "Dimas",
		Group:      true,
		Timestamp:  "19.42",
		Quote:      &Quote{SenderName: "Rizky", Text: "katanya otw dari jam 7"},
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if img.Bounds() != image.Rect(0, 0, 1024, 1024) {
		t.Fatalf("size = %v", img.Bounds())
	}
}

func TestRenderEmptyText(t *testing.T) {
	if _, err := Render(Input{Text: "   "}); err == nil {
		t.Fatal("empty text must fail")
	}
}

// Unknown names must not be fabricated and must not panic: no group header,
// no quote-name row.
func TestRenderUnknownNames(t *testing.T) {
	out, err := Render(Input{
		Text:      "halo",
		Group:     true,
		Timestamp: "1:00",
		Quote:     &Quote{Text: "pesan lama"},
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if img.Bounds() != image.Rect(0, 0, 1024, 1024) {
		t.Fatalf("size = %v", img.Bounds())
	}
}

// The tray's peeking seventh slot is the white heart, drawn from the red one.
func TestReactionSeventhIsWhiteHeart(t *testing.T) {
	img, ok := emojiImage(emojis[6], 64)
	if emojis[6] != "🤍" || !ok {
		t.Fatalf("seventh reaction = %q, drawable %v", emojis[6], ok)
	}
	if c := color.NRGBAModel.Convert(img.At(32, 32)).(color.NRGBA); c.R != c.G || c.G != c.B || c.R < 200 || c.A != 255 {
		t.Fatalf("heart center = %v, want near white", c)
	}
}

// A sender photo fills the round slot beside the bubble in a group and never
// appears in a private chat.
func TestAvatarOnlyInGroup(t *testing.T) {
	photo := image.NewNRGBA(image.Rect(0, 0, 40, 20))
	draw.Draw(photo, photo.Bounds(), image.NewUniform(color.NRGBA{G: 255, A: 255}), image.Point{}, draw.Src)
	count := func(in Input) (n int) {
		in.Avatar = photo
		img, err := RenderImage(in)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < len(img.Pix); i += 4 {
			if img.Pix[i] == 0 && img.Pix[i+1] == 255 && img.Pix[i+2] == 0 {
				n++
			}
		}
		return n
	}
	if n := count(Input{Text: "halo", SenderName: "Budi", Group: true}); n < 2000 {
		t.Fatalf("group photo covers %d pixels", n)
	}
	if n := count(Input{Text: "halo"}); n != 0 {
		t.Fatalf("private chat shows %d photo pixels", n)
	}
}

// The glass cache must be byte-identical to a fresh draw: a hit skips work but
// never changes a pixel. Covers both surface sizes used by Render.
func TestDrawGlassCacheExact(t *testing.T) {
	backgroundOnce.Do(func() { background = buildBackground() })
	l := layout{fit: stickerScale, ox: 18 * S, oy: 12 * S}
	cases := []struct {
		name       string
		x, y, w, h float64
		r          float64
	}{
		{"pill", 0, 0, pillW, pillH, 27 * S},
		{"menu", 0, pillH + 7*S + 40*S + 7*S, menuW, menuHeight(menuRows(true)), menuR},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fresh := func() *image.NRGBA {
				c := image.NewNRGBA(image.Rect(0, 0, canvasSize, canvasSize))
				draw.Draw(c, c.Bounds(), background, image.Point{}, draw.Src)
				return c
			}
			resetGlassCache()
			cold := fresh()
			drawGlass(cold, background, l, tc.x, tc.y, tc.w, tc.h, tc.r)
			key := glassKey{l.X(tc.x), l.Y(tc.y), l.W(tc.w), l.W(tc.h), l.W(tc.r), math.Float64bits(l.fit)}
			if _, ok := glassCached(key); !ok {
				t.Fatal("glass surface was not cached")
			}
			hot := fresh()
			drawGlass(hot, background, l, tc.x, tc.y, tc.w, tc.h, tc.r)
			if !bytes.Equal(cold.Pix, hot.Pix) {
				t.Fatal("cached glass draw differs from fresh draw")
			}
		})
	}
}

// The cache must not grow with the number of distinct layouts.
func TestGlassCacheBounded(t *testing.T) {
	resetGlassCache()
	for i := 0; i < glassCacheMax+6; i++ {
		glassStore(glassKey{dx: i}, &glassSurface{})
	}
	glassMu.Lock()
	n := len(glassCache)
	glassMu.Unlock()
	if n != glassCacheMax {
		t.Fatalf("cache entries = %d, want %d", n, glassCacheMax)
	}
}

// Repeated and interleaved renders stay deterministic; a cached surface from
// one composition must never leak into another with different geometry.
func TestRenderRepeatedIdentical(t *testing.T) {
	a := Input{Text: "halo dunia", SenderName: "Budi", Group: true, Timestamp: "19:42",
		Quote: &Quote{SenderName: "Rizky", Text: "katanya otw"}}
	b := Input{Text: "macet parah coy sumpah", SenderName: "Dimas", Timestamp: "19.42"}
	resetGlassCache()
	render := func(in Input) []byte {
		t.Helper()
		out, err := Render(in)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		return out
	}
	a1, b1 := render(a), render(b)
	a2, b2 := render(a), render(b)
	if !bytes.Equal(a1, a2) || !bytes.Equal(b1, b2) {
		t.Fatal("repeated render differs after glass cache reuse")
	}
	if bytes.Equal(a1, b1) {
		t.Fatal("different inputs rendered identically")
	}
}

// Render's PNG must be exactly the pixels RenderImage returns: the image fast
// path is the same canvas, only without the encode/decode round-trip.
func TestRenderImageMatchesRender(t *testing.T) {
	in := Input{Text: "halo dunia", SenderName: "Budi", Group: true, Timestamp: "19:42",
		Quote: &Quote{SenderName: "Rizky", Text: "katanya otw"}}
	img, err := RenderImage(in)
	if err != nil {
		t.Fatalf("RenderImage: %v", err)
	}
	if img.Bounds() != image.Rect(0, 0, canvasSize, canvasSize) {
		t.Fatalf("size = %v", img.Bounds())
	}
	out, err := Render(in)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	decoded, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	roundTrip := image.NewNRGBA(decoded.Bounds())
	draw.Draw(roundTrip, roundTrip.Bounds(), decoded, image.Point{}, draw.Src)
	if !bytes.Equal(img.Pix, roundTrip.Pix) {
		t.Fatal("RenderImage pixels differ from Render's PNG")
	}
}

func BenchmarkRender(b *testing.B) {
	in := Input{Text: "macet parah coy sumpah", SenderName: "Dimas", Group: true, Timestamp: "19.42",
		Quote: &Quote{SenderName: "Rizky", Text: "katanya otw dari jam 7"}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := Render(in); err != nil {
			b.Fatal(err)
		}
	}
}

// TestFrameLayoutBounds guards the crop/zoom framing: it never zooms below the
// whole-composition fit or past frameZoomCap*base, keeps the whole reaction tray
// plus the bubble and Balas capsule inside the frame, stays deterministic, and
// gives short text a real zoom over the previous whole-composition fit.
func TestFrameLayoutBounds(t *testing.T) {
	long := strings.Repeat("kata ", 40)
	unbroken := strings.Repeat("a", 512)
	cases := []struct {
		name       string
		in         Input
		wantZoomUp bool
	}{
		{"short group", Input{Text: "halo", SenderName: "Budi", Group: true, Timestamp: "19.42"}, true},
		{"short dm", Input{Text: "halo", Timestamp: "19.42"}, true},
		{"two lines", Input{Text: "halo semua ya", SenderName: "Budi", Group: true, Timestamp: "19.42"}, true},
		{"inner quote", Input{Text: "macet parah coy", SenderName: "Dimas", Group: true, Timestamp: "19.42",
			Quote: &Quote{SenderName: "Rizky", Text: "katanya otw dari jam 7"}}, true},
		{"medium", Input{Text: "sumpah macet parah banget coy dari tadi pagi", SenderName: "Dimas", Group: true,
			Timestamp: "19.42", Quote: &Quote{Text: "katanya otw"}}, true},
		{"newlines", Input{Text: "baris satu\nbaris dua\nbaris tiga", SenderName: "Budi", Group: true, Timestamp: "19.42"}, true},
		{"emoji", Input{Text: "🔥🎉😭🙏💯🔥🎉😭🙏💯 lanjut", SenderName: "Budi", Group: true, Timestamp: "19.42"}, true},
		{"unbroken", Input{Text: unbroken, SenderName: "Dimas", Group: true, Timestamp: "19.42"}, true},
		{"long quote", Input{Text: long, SenderName: "Dimas", Group: true, Timestamp: "19.42",
			Quote: &Quote{SenderName: "Rizky", Text: "katanya otw dari jam 7"}}, true},
	}
	const (
		availH = 374 * S
		availW = 368 * S
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := measure(tc.in)
			if err != nil {
				t.Fatalf("measure: %v", err)
			}
			l := frameLayout(m)
			totalH := pillH + 7*S + m.bubbleH + 7*S + menuHeight(m.rows)
			maxClusterW := m.gutter + math.Max(pillW, math.Max(m.bubbleW, menuW))
			base := math.Min(stickerScale, math.Min(availH/totalH, availW/maxClusterW))

			if l.fit < base-1e-9 || l.fit > frameZoomCap*base+1e-9 {
				t.Fatalf("fit %.5f outside [%.5f, %.5f]", l.fit, base, frameZoomCap*base)
			}
			if tc.wantZoomUp && l.fit <= base+1e-9 {
				t.Fatalf("short case did not zoom up: fit %.5f base %.5f", l.fit, base)
			}
			// Whole reaction tray (widest element) inside the frame with margin.
			if l.ox < (float64(canvasSize)-availW)/2-0.5 || l.ox+(m.gutter+pillW)*l.fit > float64(canvasSize) {
				t.Fatalf("tray not framed: ox=%.3f right=%.3f", l.ox, l.ox+(m.gutter+pillW)*l.fit)
			}
			// Tray, bubble and the full Balas capsule stay on canvas.
			if l.oy < 0 || l.oy+focusHeight(m.bubbleH)*l.fit > float64(canvasSize) {
				t.Fatalf("focus region clipped: oy=%.3f bottom=%.3f", l.oy, l.oy+focusHeight(m.bubbleH)*l.fit)
			}
			if l2 := frameLayout(m); l2 != l {
				t.Fatalf("frameLayout not deterministic: %+v vs %+v", l, l2)
			}
		})
	}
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

// resetGlassCache exists for tests that compare a cold draw with a cached one.
func resetGlassCache() {
	glassMu.Lock()
	glassCache = map[glassKey]*glassSurface{}
	glassOrder = nil
	glassMu.Unlock()
}

// The plus button is glass: the seventh emoji shows dimly through its left side
// and nothing darkens the part of the emoji beside it.
func TestPlusIsGlassOverSeventhEmoji(t *testing.T) {
	l := layout{fit: 1, ox: 60, oy: 60}
	img := image.NewNRGBA(image.Rect(0, 0, l.X(pillW)+60, l.Y(pillH)+60))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.NRGBA{R: 20, G: 20, B: 20, A: 255}), image.Point{}, draw.Src)
	drawPill(img, imaging.Clone(img), l)
	at := func(x float64) int { return int(img.NRGBAAt(l.X(x), l.Y(pillH/2)).G) }
	left, right := at(plusX+4*S), at(plusX+plusSize-4*S)
	if left <= right+8 || left > 150 {
		t.Fatalf("under the plus: left %d, right %d, want the heart to shine through dimly", left, right)
	}
	if heart := at(plusX - 4*S); heart < 220 {
		t.Fatalf("heart beside the plus = %d, want near white", heart)
	}
}
