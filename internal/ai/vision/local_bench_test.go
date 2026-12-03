package vision

// Local-only benchmarks for bounded image input validation and the static
// preset/edit catalog. These decode a real synthetic PNG; no provider or
// outbound request is made.

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

func localBenchPNG(b *testing.B, w, h int) []byte {
	b.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		b.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func BenchmarkLocalVisionValidateImage(b *testing.B) {
	pngData := localBenchPNG(b, 32, 32)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		mime, err := ValidateImage(pngData, "application/octet-stream")
		if err != nil || mime != "image/png" {
			b.Fatalf("validate: mime=%q err=%v", mime, err)
		}
	}
}

func BenchmarkLocalVisionValidateImageRejects(b *testing.B) {
	pngData := localBenchPNG(b, 8, 8)
	cases := [][]byte{
		nil,
		[]byte("this is not an image"),
		pngData[:20],
		append([]byte("GIF89a"), make([]byte, 64)...),
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, data := range cases {
			if _, err := ValidateImage(data, ""); err == nil {
				b.Fatal("invalid image accepted")
			}
		}
	}
}

func BenchmarkLocalVisionFindPreset(b *testing.B) {
	names := []string{"naruto", "disney3d", "cyberpunk", "missing"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, name := range names {
			_, _ = FindPreset(name)
		}
	}
}

func BenchmarkLocalVisionFindEdit(b *testing.B) {
	names := []string{"hitamkan", "ghibli", "chibi", "missing"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, name := range names {
			_, _ = FindEdit(name)
		}
	}
}

func BenchmarkLocalVisionPresetList(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !strings.Contains(PresetList(), "naruto") {
			b.Fatal("preset list missing naruto")
		}
	}
}

func BenchmarkLocalVisionEditList(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !strings.Contains(EditList(), "ghibli") {
			b.Fatal("edit list missing ghibli")
		}
	}
}
