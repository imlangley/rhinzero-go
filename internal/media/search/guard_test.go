package search

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/HugoSmits86/nativewebp"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png: %v", err)
	}
	return buf.Bytes()
}

func TestSniffImageMIME(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"png", pngBytes(t, 2, 2), "image/png"},
		{"jpeg", jpegBytes(t, 2, 2), "image/jpeg"},
		{"gif", gifBytes(t), "image/gif"},
		{"none", []byte("not an image"), ""},
		{"html", []byte("<html></html>"), ""},
	}
	for _, tc := range cases {
		if got := sniffImageMIME(tc.data); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestSniffVideoMIME(t *testing.T) {
	mp4 := append([]byte{0, 0, 0, 0x18}, []byte("ftypisom")...)
	mp4 = append(mp4, make([]byte, 16)...)
	if got := sniffVideoMIME(mp4); got != "video/mp4" {
		t.Errorf("mp4 = %q", got)
	}
	webm := append([]byte{0x1a, 0x45, 0xdf, 0xa3}, make([]byte, 16)...)
	if got := sniffVideoMIME(webm); got != "video/webm" {
		t.Errorf("webm = %q", got)
	}
	if got := sniffVideoMIME([]byte("plain text")); got != "" {
		t.Errorf("text = %q", got)
	}
}

func TestGuardBytesRejectsOversizeAndEmpty(t *testing.T) {
	if err := GuardBytes(nil, MaxImageBytes); err == nil {
		t.Error("empty accepted")
	}
	if err := GuardBytes(make([]byte, MaxImageBytes+1), MaxImageBytes); err == nil {
		t.Error("oversize accepted")
	}
	if err := GuardBytes(make([]byte, 16), MaxImageBytes); err != nil {
		t.Errorf("valid rejected: %v", err)
	}
}

func TestValidateImageStickerInput(t *testing.T) {
	good := pngBytes(t, 8, 8)
	if _, mime, err := ValidateImageStickerInput(good, MaxImageBytes); err != nil || mime != "image/png" {
		t.Fatalf("valid image rejected: mime=%q err=%v", mime, err)
	}
	// Non-image body: magic-byte sniff rejects before any decode.
	if _, _, err := ValidateImageStickerInput([]byte("\x89PNGnot-really"), MaxImageBytes); err == nil {
		t.Error("malformed png accepted")
	}
	if _, _, err := ValidateImageStickerInput([]byte("GIF89a...."), MaxImageBytes); err == nil {
		t.Error("fake gif accepted")
	}
	if _, _, err := ValidateImageStickerInput([]byte("plain"), MaxImageBytes); err == nil {
		t.Error("non-image accepted")
	}
}

func TestValidateImageRejectsDecompressionBomb(t *testing.T) {
	// A tiny PNG header claiming enormous dimensions must be rejected by the
	// dimension check before any pixel allocation (media/image.DecodeBounded).
	bomb := craftPNGHeader(t, 20000, 20000)
	if _, _, err := ValidateImageStickerInput(bomb, MaxImageBytes); err == nil {
		t.Fatal("decompression bomb accepted")
	}
}

func TestValidateVideoInput(t *testing.T) {
	mp4 := append([]byte{0, 0, 0, 0x18}, []byte("ftypisom")...)
	mp4 = append(mp4, make([]byte, 16)...)
	if _, err := ValidateVideoInput(mp4, MaxVideoBytes); err != nil {
		t.Fatalf("valid mp4 rejected: %v", err)
	}
	if _, err := ValidateVideoInput([]byte("nope"), MaxVideoBytes); err == nil {
		t.Error("non-video accepted")
	}
	if _, err := ValidateVideoInput(mp4, 4); err == nil {
		t.Error("oversize video accepted")
	}
}

// Animated GIF and a real (nativewebp-encoded) WebP must pass the guard with
// their true MIME: the caller routes both to SendImage, which uploads the
// original bytes as MediaImage. A fake header with no real codec must be
// rejected, so no garbage is forwarded as an image.
func TestValidateImageAcceptsGifAndWebp(t *testing.T) {
	gif := gifBytes(t)
	if _, mime, err := ValidateImageStickerInput(gif, MaxImageBytes); err != nil || mime != "image/gif" {
		t.Fatalf("gif: mime=%q err=%v", mime, err)
	}

	var wb bytes.Buffer
	if err := nativewebp.Encode(&wb, image.NewNRGBA(image.Rect(0, 0, 8, 8)), &nativewebp.Options{}); err != nil {
		t.Fatalf("nativewebp: %v", err)
	}
	if _, mime, err := ValidateImageStickerInput(wb.Bytes(), MaxImageBytes); err != nil || mime != "image/webp" {
		t.Fatalf("webp: mime=%q err=%v", mime, err)
	}

	// Header says WEBP but the body is not a real WebP stream: rejected.
	fake := append([]byte("RIFF\x10\x00\x00\x00WEBP"), []byte("not-a-real-vp8-")...)
	if _, _, err := ValidateImageStickerInput(fake, MaxImageBytes); err == nil {
		t.Error("fake webp accepted (no real codec)")
	}
}

// craftPNGHeader builds a PNG whose IHDR advertises w×h but carries no pixel
// data: enough to exercise the dimension guard without allocating.
func craftPNGHeader(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png: %v", err)
	}
	raw := buf.Bytes()
	// IHDR width/height live at offset 16 (8 signature + 4 len + 4 type).
	if len(raw) < 24 {
		t.Fatal("png too short")
	}
	putUint32(raw[16:20], uint32(w))
	putUint32(raw[20:24], uint32(h))
	return raw
}

// TestNormalizeStillImageProducesJPEG proves a validated still (including one
// decoded from a GIF) is re-encoded to a WhatsApp-renderable JPEG, never
// forwarded as a raw moving container.
func TestNormalizeStillImageProducesJPEG(t *testing.T) {
	img, _, err := ValidateImageStickerInput(gifBytes(t), MaxImageBytes)
	if err != nil {
		t.Fatalf("validate gif: %v", err)
	}
	out, err := NormalizeStillImage(img)
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if len(out) < 3 || !bytes.Equal(out[:3], []byte("\xff\xd8\xff")) {
		t.Fatalf("normalized bytes are not a JPEG")
	}
	if len(out) > MaxImageBytes {
		t.Fatalf("normalized output exceeds cap: %d", len(out))
	}
}

// TestNormalizeStillImageFailsClosed proves the normalizer returns an ERROR
// (never raw bytes) when the decoded image cannot be encoded to a supported
// still. image/jpeg refuses a dimension over 65535, so a synthetic 70000x1
// image is the smallest honest encode failure.
func TestNormalizeStillImageFailsClosed(t *testing.T) {
	img := image.NewGray(image.Rect(0, 0, 70000, 1))
	out, err := NormalizeStillImage(img)
	if err == nil {
		t.Fatalf("normalization of an unencodable image returned success: %d bytes", len(out))
	}
	if len(out) != 0 {
		t.Fatalf("normalization returned raw bytes on failure: %d", len(out))
	}
}

// TestMaxImageDimensionFitsPipeline proves the bomb bound matches the rest of
// the media pipeline (4096) and is inside the process's memory budget.
func TestMaxImageDimensionFitsPipeline(t *testing.T) {
	if maxImageDimension != 4096 {
		t.Fatalf("maxImageDimension = %d, want 4096 (pipeline-compatible)", maxImageDimension)
	}
	// A 4096x4096 RGBA frame is ~64 MiB, inside the 150 MB budget.
	pixels := int64(maxImageDimension) * int64(maxImageDimension) * 4
	if pixels > 96<<20 {
		t.Fatalf("max frame %d bytes too large for the memory budget", pixels)
	}
}

func putUint32(b []byte, v uint32) {
	b[0] = byte(v >> 24)
	b[1] = byte(v >> 16)
	b[2] = byte(v >> 8)
	b[3] = byte(v)
}

func jpegBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("jpeg: %v", err)
	}
	return buf.Bytes()
}

func gifBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White})
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("gif: %v", err)
	}
	return buf.Bytes()
}
