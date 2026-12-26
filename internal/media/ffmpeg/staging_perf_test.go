package ffmpeg

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

// perfStagingImage returns deterministic pixels with real alpha so the
// staging compression paths are exercised.
func perfStagingImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(x*7 + y),
				G: uint8(x + y*13),
				B: uint8(x*y + 3),
				A: uint8(128 + (x+y)%128),
			})
		}
	}
	return img
}

// TestEncodeStickerPNGLossless proves the NoCompression staging PNG decodes to
// exactly the default encoder's RGBA16 samples and alpha. That PNG is only
// cwebp's input: the final WebP bytes are identical for both variants.
func TestEncodeStickerPNGLossless(t *testing.T) {
	src := perfStagingImage(96, 96)
	fast, err := encodeStickerPNG(src)
	if err != nil {
		t.Fatal(err)
	}
	var slow bytes.Buffer
	if err := png.Encode(&slow, src); err != nil {
		t.Fatal(err)
	}
	fastImg, err := png.Decode(bytes.NewReader(fast))
	if err != nil {
		t.Fatal(err)
	}
	slowImg, err := png.Decode(bytes.NewReader(slow.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	b := src.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			fr, fg, fb, fa := fastImg.At(x, y).RGBA()
			wr, wg, wb, wa := slowImg.At(x, y).RGBA()
			if fr != wr || fg != wg || fb != wb || fa != wa {
				t.Fatalf("pixel (%d,%d): fast=(%d,%d,%d,%d) default=(%d,%d,%d,%d)",
					x, y, fr, fg, fb, fa, wr, wg, wb, wa)
			}
		}
	}
	if len(fast) >= cwebpMaxInputBytes {
		t.Fatalf("staged PNG is %d bytes, cap %d", len(fast), cwebpMaxInputBytes)
	}
}

// TestStickerPNGCompressionCap pins the conservative switch without encoding
// a multi-megapixel image: large bounds must keep DefaultCompression.
func TestStickerPNGCompressionCap(t *testing.T) {
	cases := []struct {
		name string
		w, h int
		want png.CompressionLevel
	}{
		{"small", 96, 96, png.NoCompression},
		{"large", 4096, 4096, png.DefaultCompression},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := StagingPNGCompression(image.Rect(0, 0, tc.w, tc.h))
			if got != tc.want {
				t.Fatalf("compression = %d, want %d", got, tc.want)
			}
		})
	}
}

func BenchmarkPerfStickerPNGStagingDefault(b *testing.B) {
	img := perfStagingImage(512, 512)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := &limitWriter{limit: cwebpMaxInputBytes}
		if err := png.Encode(w, img); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkPerfStickerPNGStagingNoCompression(b *testing.B) {
	img := perfStagingImage(512, 512)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := encodeStickerPNG(img); err != nil {
			b.Fatal(err)
		}
	}
}
