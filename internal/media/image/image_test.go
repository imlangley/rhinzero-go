package image

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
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
	// Stretch fills the whole square: every corner stays opaque, so no
	// transparent letterbox bars remain.
	for _, p := range [][2]int{{0, 0}, {511, 0}, {0, 511}, {511, 511}, {256, 0}} {
		if a := color.NRGBAModel.Convert(out.At(p[0], p[1])).(color.NRGBA); a.A != 255 {
			t.Fatalf("expected opaque pixel at %v, got alpha %d", p, a.A)
		}
	}
	srcTall := solidPNG(t, 500, 1000)
	outTall := ResizeFit512(pngDecode(t, srcTall))
	if a := color.NRGBAModel.Convert(outTall.At(0, 256)).(color.NRGBA); a.A != 255 {
		t.Fatalf("expected opaque left edge for tall input, got alpha %d", a.A)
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

// pngHeader builds a PNG with a real IHDR (valid CRC) that stops right after it,
// so the declared dimensions are readable but no pixels exist.
func pngHeader(w, h int) []byte {
	hdr := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0, 0, 0, 0, // width
		0, 0, 0, 0, // height
		0x08, 0x06, 0x00, 0x00, 0x00, // 8-bit RGBA
		0, 0, 0, 0, // CRC
	}
	binary.BigEndian.PutUint32(hdr[16:20], uint32(w))
	binary.BigEndian.PutUint32(hdr[20:24], uint32(h))
	binary.BigEndian.PutUint32(hdr[29:33], crc32.ChecksumIEEE(hdr[12:29]))
	return hdr
}

// TestDecodeBoundedRejectsPixelBombHeader proves the shared pixel budget trips
// on a header whose sides fit the per-side cap but whose AREA does not, before
// any pixel allocation.
func TestDecodeBoundedRejectsPixelBombHeader(t *testing.T) {
	hdr := pngHeader(8192, 8192) // 67 Mpx, over the 32 Mpx cap
	if _, _, err := DecodeBounded(bytes.NewReader(hdr), 1<<20, 8192); err == nil || !strings.Contains(err.Error(), "px cap") {
		t.Fatalf("decode err = %v, want the px cap rejection", err)
	}
	if _, _, err := ConfigBounded(bytes.NewReader(hdr), 1<<20, 0); err == nil || !strings.Contains(err.Error(), "px cap") {
		t.Fatalf("config err = %v, want the px cap rejection with an area-only check", err)
	}
}

// TestConfigBoundedReadsHeaderOnly proves the header helper returns the declared
// size without decoding pixels and still honors the byte cap.
func TestConfigBoundedReadsHeaderOnly(t *testing.T) {
	src := solidPNG(t, 64, 48)
	w, h, err := ConfigBounded(bytes.NewReader(src), int64(len(src)), 0)
	if err != nil || w != 64 || h != 48 {
		t.Fatalf("ConfigBounded = %dx%d, %v; want 64x48", w, h, err)
	}
	if _, _, err := ConfigBounded(bytes.NewReader(src), 10, 0); err == nil {
		t.Fatal("byte cap not enforced")
	}
	if _, _, err := ConfigBounded(bytes.NewReader(src), -1, 0); err == nil {
		t.Fatal("negative byte cap accepted")
	}
}
