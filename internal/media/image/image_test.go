package image

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

func solidPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestResizeFit512(t *testing.T) {
	src := solidPNG(t, 1000, 500)
	out := ResizeFit512(pngDecode(t, src))
	b := out.Bounds()
	if b.Dx() != 512 || b.Dy() != 512 {
		t.Fatalf("got %dx%d, want 512x512", b.Dx(), b.Dy())
	}
	// 1000x500 fits at 512x256; vertical padding must be transparent.
	if a := color.NRGBAModel.Convert(out.At(256, 0)).(color.NRGBA); a.A != 0 {
		t.Fatalf("expected transparent pad at top, got alpha %d", a.A)
	}
	if a := color.NRGBAModel.Convert(out.At(256, 255)).(color.NRGBA); a.A != 255 {
		t.Fatalf("expected opaque content in middle, got alpha %d", a.A)
	}
	// 500x1000 fits at 256x512; horizontal padding must be transparent.
	srcTall := solidPNG(t, 500, 1000)
	outTall := ResizeFit512(pngDecode(t, srcTall))
	if a := color.NRGBAModel.Convert(outTall.At(0, 256)).(color.NRGBA); a.A != 0 {
		t.Fatalf("expected transparent pad at left for tall input, got alpha %d", a.A)
	}
}

func TestApplyBurik(t *testing.T) {
	src := solidPNG(t, 200, 200)
	for _, level := range []int{0, 5, 10, 11} {
		out := ApplyBurik(pngDecode(t, src), level)
		if out.Bounds().Dx() != 200 || out.Bounds().Dy() != 200 {
			t.Fatalf("level %d: got %v, want 200x200", level, out.Bounds())
		}
	}
}

func TestFlipHorizontalGrayscaleInvert(t *testing.T) {
	src := solidPNG(t, 4, 2)
	img := pngDecode(t, src)

	flipped := FlipHorizontal(img)
	left := color.NRGBAModel.Convert(flipped.At(0, 0)).(color.NRGBA)
	right := color.NRGBAModel.Convert(flipped.At(3, 0)).(color.NRGBA)
	origLeft := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA)
	origRight := color.NRGBAModel.Convert(img.At(3, 0)).(color.NRGBA)
	if left.R != origRight.R || right.R != origLeft.R {
		t.Fatalf("FlipHorizontal did not mirror: left=%v right=%v orig left=%v right=%v", left, right, origLeft, origRight)
	}

	gray := Grayscale(img)
	g := color.NRGBAModel.Convert(gray.At(0, 0)).(color.NRGBA)
	if g.R != g.G || g.G != g.B {
		t.Fatalf("Grayscale left color channels: %v", g)
	}

	inverted := Invert(img)
	i := color.NRGBAModel.Convert(inverted.At(0, 0)).(color.NRGBA)
	orig := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA)
	if i.R != 255-orig.R || i.G != 255-orig.G || i.B != 255-orig.B {
		t.Fatalf("Invert wrong: got %v from %v", i, orig)
	}
}

// TestDecodeBoundedRejectsHugeHeader proves the bomb guard trips on a
// 50,000x50,000 header BEFORE any pixel allocation happens. The crafted PNG
// declares the huge dimensions but truncates immediately after the IHDR, so a
// naive image.Decode would either OOM or block forever.
func TestDecodeBoundedRejectsHugeHeader(t *testing.T) {
	// PNG signature + IHDR length/type + 13-byte IHDR data + CRC, then EOF.
	// Width/height 50000 = 0x0000C350 big-endian.
	hdr := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0xC3, 0x50, // width  50000 (big-endian)
		0x00, 0x00, 0xC3, 0x50, // height 50000 (big-endian)
		0x08, 0x06, 0x00, 0x00, 0x00, // 8-bit RGBA
		0x4b, 0xaf, 0x3d, 0xca, // CRC over IHDR (valid)
	}
	if _, _, err := DecodeBounded(bytes.NewReader(hdr), 1<<20, 8192); err == nil {
		t.Fatal("expected rejection of 50000x50000 header")
	} else if !strings.Contains(err.Error(), "dimensions exceed limit") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecodeBoundedOK(t *testing.T) {
	src := solidPNG(t, 64, 64)
	img, format, err := DecodeBounded(bytes.NewReader(src), 1<<20, 8192)
	if err != nil {
		t.Fatal(err)
	}
	if format != "png" {
		t.Fatalf("format = %s, want png", format)
	}
	if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
		t.Fatalf("bounds = %v, want 64x64", img.Bounds())
	}
}

func TestDecodeBoundedByteLimit(t *testing.T) {
	src := solidPNG(t, 64, 64)
	// The whole file is bigger than 10 bytes, so the byte cap must trip.
	if _, _, err := DecodeBounded(bytes.NewReader(src), 10, 8192); err == nil {
		t.Fatal("expected byte-limit rejection")
	}
}

func TestDecodeBoundedRejectsInvalidLimits(t *testing.T) {
	src := solidPNG(t, 8, 8)
	if _, _, err := DecodeBounded(bytes.NewReader(src), 0, 8192); err == nil {
		t.Fatal("expected error for maxBytes=0")
	}
	if _, _, err := DecodeBounded(bytes.NewReader(src), 1<<20, 0); err == nil {
		t.Fatal("expected error for maxDimension=0")
	}
}

func pngDecode(t *testing.T, b []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return img
}
