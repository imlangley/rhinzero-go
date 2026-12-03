// local_bench_test.go — local pack benchmarks over synthetic WebP bytes and a
// temp per-chat store. The ZIP is a real archive on disk and temporary output
// is removed each iteration. No operator media, live scope, or network is used.
package pack

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"image"
	"image/color"
	"os"
	"testing"

	"github.com/HugoSmits86/nativewebp"
)

func BenchmarkLocalPackValidateWebP(b *testing.B) {
	// Validation-only 64px shape; cache/bundle fixtures below use 512x512.
	webp := localBenchWebP(b, 64, 7)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := validateSticker(webp); err != nil {
			b.Fatalf("validateSticker: %v", err)
		}
	}
}

func BenchmarkLocalPackCaptureListPerChat(b *testing.B) {
	ctx := context.Background()
	s, err := Open(b.TempDir())
	if err != nil {
		b.Fatalf("pack.Open: %v", err)
	}
	defer s.Close()
	const chatA, chatB = "bench-a@s.whatsapp.net", "bench-b@s.whatsapp.net"
	stickers := make([][]byte, 6)
	for i := range stickers {
		stickers[i] = localBenchWebP(b, 512, i+1)
	}
	for _, webp := range stickers {
		if err := s.Capture(ctx, chatA, webp); err != nil {
			b.Fatalf("prefill chatA: %v", err)
		}
	}
	if err := s.Capture(ctx, chatB, stickers[0]); err != nil {
		b.Fatalf("prefill chatB: %v", err)
	}
	// Capture stores content-addressed blobs and does not read EXIF pack/group
	// metadata; six stickers in one chat therefore form one pack of six.
	if packsB, err := s.List(ctx, chatB); err != nil || len(packsB) != 1 || packsB[0].Total != 1 {
		b.Fatalf("List(chatB) = %+v, %v", packsB, err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Content-addressed re-capture is a bounded no-op, never an unbounded
		// insert; List stays scoped to chatA.
		for _, webp := range stickers {
			if err := s.Capture(ctx, chatA, webp); err != nil {
				b.Fatalf("capture: %v", err)
			}
		}
		packs, err := s.List(ctx, chatA)
		if err != nil || len(packs) != 1 || packs[0].Total != 6 {
			b.Fatalf("List(chatA) = %+v, %v", packs, err)
		}
	}
}

func BenchmarkLocalPackBuildBundleZIP(b *testing.B) {
	ctx := context.Background()
	s, err := Open(b.TempDir())
	if err != nil {
		b.Fatalf("pack.Open: %v", err)
	}
	defer s.Close()
	const chat = "bench-bundle@s.whatsapp.net"
	const count = 6
	for i := 0; i < count; i++ {
		if err := s.Capture(ctx, chat, localBenchWebP(b, 512, i+10)); err != nil {
			b.Fatalf("prefill: %v", err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bundle, err := s.BuildBundle(ctx, chat, 1)
		if err != nil {
			b.Fatalf("BuildBundle: %v", err)
		}
		if bundle.ZipPath == "" || bundle.FileLength == 0 || len(bundle.FileSHA256) != sha256.Size ||
			len(bundle.Stickers) != count {
			bundle.Remove()
			b.Fatalf("bundle = %+v", bundle)
		}
		info, statErr := os.Stat(bundle.ZipPath)
		if statErr != nil || info.Size() == 0 {
			bundle.Remove()
			b.Fatalf("bundle zip stat: %v", statErr)
		}
		zr, zipErr := zip.OpenReader(bundle.ZipPath)
		if zipErr != nil {
			bundle.Remove()
			b.Fatalf("zip.OpenReader: %v", zipErr)
		}
		entries := len(zr.File)
		if closeErr := zr.Close(); closeErr != nil {
			bundle.Remove()
			b.Fatalf("zip close: %v", closeErr)
		}
		bundle.Remove()
		if entries != count+1 {
			b.Fatalf("zip entries = %d, want %d", entries, count+1)
		}
	}
}

// TestLocalBenchWebPFixture is the small self-check for the synthetic WebP
// harness used by the pack benchmarks.
func TestLocalBenchWebPFixture(t *testing.T) {
	for _, tc := range []struct{ side, seed int }{{32, 3}, {512, 3}} {
		webp := localBenchWebP(t, tc.side, tc.seed)
		if len(webp) == 0 || string(webp[:4]) != "RIFF" || string(webp[8:12]) != "WEBP" {
			t.Fatalf("synthetic WebP header invalid: %d bytes", len(webp))
		}
		if err := validateSticker(webp); err != nil {
			t.Fatalf("synthetic WebP rejected: %v", err)
		}
		if tc.side == 512 && len(webp) > 100<<10 {
			t.Fatalf("512x512 synthetic sticker = %d bytes, want <= 100 KiB", len(webp))
		}
	}
}

// TestLocalBenchPackGroupingNoEXIF pins the actual grouping behavior: Capture
// stores content-addressed blobs without reading EXIF pack/group metadata, so
// six stickers in one chat list as one pack of six.
func TestLocalBenchPackGroupingNoEXIF(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("pack.Open: %v", err)
	}
	defer s.Close()
	const chat = "grouping-bench@s.whatsapp.net"
	for i := 0; i < 6; i++ {
		if err := s.Capture(ctx, chat, localBenchWebP(t, 512, i+1)); err != nil {
			t.Fatalf("Capture %d: %v", i, err)
		}
	}
	packs, err := s.List(ctx, chat)
	if err != nil || len(packs) != 1 || packs[0].Total != 6 || packs[0].Animated != 0 {
		t.Fatalf("List = %+v, %v", packs, err)
	}
}

// localBenchWebP builds a distinct, valid synthetic still WebP. The 512 shape is
// a flat, compressible sticker within the static byte budget; the smaller shape
// is validation-only.
func localBenchWebP(tb testing.TB, side, seed int) []byte {
	tb.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	background := color.NRGBA{R: uint8(seed * 17), G: uint8(seed * 29), B: uint8(seed * 41), A: 255}
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			img.SetNRGBA(x, y, background)
		}
	}
	// A small distinct block keeps each seed's bytes unique without turning the
	// 512x512 fixture into an uncompressible texture.
	block := 32
	if side < block {
		block = side
	}
	for y := 0; y < block; y++ {
		for x := 0; x < block; x++ {
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(seed * 7), G: uint8(seed * 13), B: uint8(seed * 23), A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, img, nil); err != nil {
		tb.Fatalf("encode synthetic WebP: %v", err)
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte("RIFF")) {
		tb.Fatal("nativewebp produced a non-RIFF container")
	}
	if len(buf.Bytes()) > 100<<10 {
		tb.Fatalf("synthetic WebP %dx%d = %d bytes, want <= 100 KiB", side, side, len(buf.Bytes()))
	}
	return buf.Bytes()
}
