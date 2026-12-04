package ffmpeg

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media/sticker"
)

// cwebpAbsent forces the ffmpeg/pure-Go path for tests whose assertions are
// about those encoders, so an installed cwebp cannot change their meaning.
func cwebpAbsent(t *testing.T) {
	t.Helper()
	t.Setenv("CWEBP_BINARY", filepath.Join(t.TempDir(), "cwebp-absent"))
}

func TestCWebPArgs(t *testing.T) {
	got := cwebpStillArgs(Tier{MaxSide: 512, Quality: 80}, "in.png", "out.webp")
	want := []string{
		"-quiet",
		"-metadata", "none",
		"-q", "80",
		"-m", "4",
		"-resize", "512", "512",
		"in.png",
		"-o", "out.webp",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cwebpStillArgs = %v, want %v", got, want)
	}
}

func TestCWebPLosslessArgs(t *testing.T) {
	got := cwebpLosslessArgs(512, "in.png", "out.webp")
	want := []string{
		"-quiet",
		"-metadata", "none",
		"-lossless",
		"-z", "6",
		"-resize", "512", "512",
		"in.png",
		"-o", "out.webp",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cwebpLosslessArgs = %v, want %v", got, want)
	}
	// side==0 must omit -resize so a 512 input stays pixel-exact.
	noResize := cwebpLosslessArgs(0, "in.png", "out.webp")
	wantNoResize := []string{"-quiet", "-metadata", "none", "-lossless", "-z", "6", "in.png", "-o", "out.webp"}
	if !reflect.DeepEqual(noResize, wantNoResize) {
		t.Fatalf("cwebpLosslessArgs(0) = %v, want %v", noResize, wantNoResize)
	}
}

func TestCWebPAvailabilityEnvOverride(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	t.Setenv("CWEBP_BINARY", missing)
	if got := cwebpBinary(); got != missing {
		t.Fatalf("cwebpBinary = %q, want %q", got, missing)
	}
	if cwebpAvailable() {
		t.Fatal("cwebpAvailable true for a nonexistent CWEBP_BINARY")
	}

	exe, err := os.Executable()
	if err != nil {
		t.Skipf("os.Executable: %v", err)
	}
	t.Setenv("CWEBP_BINARY", exe)
	if got := cwebpBinary(); got != exe {
		t.Fatalf("cwebpBinary = %q, want %q", got, exe)
	}
	if !cwebpAvailable() {
		t.Fatalf("cwebpAvailable false for an existing executable %q", exe)
	}
}

func TestCWebPLimits(t *testing.T) {
	timeout, root := cwebpLimits(nil)
	if timeout != cwebpTimeout || root != "" {
		t.Fatalf("cwebpLimits(nil) = (%v, %q), want (%v, \"\")", timeout, root, cwebpTimeout)
	}
	timeout, root = cwebpLimits(&Runner{Timeout: 5 * time.Second, TempRoot: "/tmp/cwebp-root"})
	if timeout != 5*time.Second || root != "/tmp/cwebp-root" {
		t.Fatalf("cwebpLimits(override) = (%v, %q)", timeout, root)
	}
	timeout, root = cwebpLimits(&Runner{})
	if timeout != cwebpTimeout || root != "" {
		t.Fatalf("cwebpLimits(zero) = (%v, %q)", timeout, root)
	}
}

func TestCWebPSupportsInput(t *testing.T) {
	if !cwebpSupportsInput([]byte("\x89PNG\r\n\x1a\n")) {
		t.Fatal("PNG magic must be supported")
	}
	if !cwebpSupportsInput([]byte{0xFF, 0xD8, 0xFF, 0xE0}) {
		t.Fatal("JPEG magic must be supported")
	}
	if !cwebpSupportsInput([]byte{'I', 'I', 0x2A, 0x00}) {
		t.Fatal("little-endian TIFF must be supported")
	}
	if !cwebpSupportsInput([]byte{'M', 'M', 0x00, 0x2A}) {
		t.Fatal("big-endian TIFF must be supported")
	}
	if !cwebpSupportsInput(tinyWebp(t)) {
		t.Fatal("static WebP must be supported")
	}
	if cwebpSupportsInput([]byte("GIF89a....")) {
		t.Fatal("GIF must not be supported")
	}
	if cwebpSupportsInput(fakeAnimatedWebP()) {
		t.Fatal("animated WebP must not be supported")
	}
	if cwebpSupportsInput(fakeAPNG()) {
		t.Fatal("animated PNG must not be supported")
	}
	if cwebpSupportsInput([]byte("\x00\x00\x00\x18ftypheic")) {
		t.Fatal("HEIC must not be supported")
	}
}

func TestIsWebPStill(t *testing.T) {
	if !isWebPStill(tinyWebp(t)) {
		t.Fatal("valid still rejected")
	}
	if isWebPStill(nil) || isWebPStill([]byte("not a webp")) {
		t.Fatal("garbage accepted")
	}
	if isWebPStill(fakeAnimatedWebP()) {
		t.Fatal("animated container accepted")
	}
	// Empty container: RIFF/WEBP with no image chunk.
	empty := make([]byte, 12)
	copy(empty, "RIFF")
	binary.LittleEndian.PutUint32(empty[4:], 4)
	copy(empty[8:], "WEBP")
	if isWebPStill(empty) {
		t.Fatal("empty container accepted")
	}
	// Truncated: declared RIFF size runs past the buffer.
	trunc := tinyWebp(t)
	if isWebPStill(trunc[:len(trunc)-4]) {
		t.Fatal("truncated container accepted")
	}
}

func TestCWebPEncodeGuards(t *testing.T) {
	r := NewRunner()
	tier := Tier{MaxSide: 512, Quality: 80}
	if _, err := encodeImageToWebP(context.Background(), r, nil, tier); err == nil {
		t.Fatal("empty input must error")
	}
	if _, err := encodeImageToWebP(context.Background(), r, make([]byte, cwebpMaxInputBytes+1), tier); err == nil {
		t.Fatal("oversized input must error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := encodeImageToWebP(ctx, r, []byte{0xFF, 0xD8, 0xFF}, tier); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context error = %v, want context.Canceled", err)
	}
}

func TestConvertImageToStickerPreCancel(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := ConvertImageToSticker(ctx, img, sticker.Metadata{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancel error = %v, want context.Canceled", err)
	}
}

// TestCWebPIntegration exercises the real cwebp binary; gated so the normal
// suite does not depend on it.
func TestCWebPIntegration(t *testing.T) {
	if os.Getenv("CWEBP_INTEGRATION") == "" {
		t.Skip("set CWEBP_INTEGRATION=1 to run the real cwebp encode")
	}
	if !cwebpAvailable() {
		t.Skip("cwebp not installed")
	}
	src := cwebpNoisePNG(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := encodeImageToWebP(ctx, NewRunner(), src, Tier{MaxSide: 512, Quality: 80})
	if err != nil {
		t.Fatal(err)
	}
	if !isWebPStill(out) {
		t.Fatal("output is not a decodable static WebP")
	}
	if len(out) >= len(src) {
		t.Fatalf("webp %d bytes not smaller than png %d bytes", len(out), len(src))
	}
	img, err := decodeStaticImage(out)
	if err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 512 || b.Dy() != 512 {
		t.Fatalf("decoded %dx%d, want 512x512", b.Dx(), b.Dy())
	}
	meta := sticker.Metadata{PackName: "pack", Publisher: "auth"}
	final, err := sticker.InjectEXIF(out, meta)
	if err != nil {
		t.Fatalf("InjectEXIF: %v", err)
	}
	got, err := sticker.ExtractMetadata(final)
	if err != nil {
		t.Fatalf("ExtractMetadata: %v", err)
	}
	if got.PackName != "pack" || got.Publisher != "auth" {
		t.Fatalf("metadata = %+v", got)
	}
}

// TestCWebPIntegrationConvertImageToSticker proves the in-memory path is
// cwebp-lossless first (pixel-exact for a 512 input) and still 512/budget/EXIF.
func TestCWebPIntegrationConvertImageToSticker(t *testing.T) {
	if os.Getenv("CWEBP_INTEGRATION") == "" {
		t.Skip("set CWEBP_INTEGRATION=1 to run the real cwebp encode")
	}
	if !cwebpAvailable() {
		t.Skip("cwebp not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	t.Run("lossless-pixels", func(t *testing.T) {
		img := cwebpTextImage()
		out, tier, err := ConvertImageToSticker(ctx, img, sticker.Metadata{PackName: "pack", Publisher: "auth"})
		if err != nil {
			t.Fatal(err)
		}
		if tier.Encoder != "cwebp-lossless" {
			t.Fatalf("encoder = %q, want cwebp-lossless", tier.Encoder)
		}
		if len(out) > MaxStaticStickerBytes {
			t.Fatalf("output %d bytes exceeds budget %d", len(out), MaxStaticStickerBytes)
		}
		decoded, err := decodeStaticImage(out)
		if err != nil {
			t.Fatalf("decode output: %v", err)
		}
		got := to512(decoded)
		for y := 0; y < 512; y++ {
			for x := 0; x < 512; x++ {
				if got.NRGBAAt(x, y) != img.NRGBAAt(x, y) {
					t.Fatalf("pixel (%d,%d) = %v, want %v", x, y, got.NRGBAAt(x, y), img.NRGBAAt(x, y))
				}
			}
		}
		meta, err := sticker.ExtractMetadata(out)
		if err != nil {
			t.Fatalf("ExtractMetadata: %v", err)
		}
		if meta.PackName != "pack" || meta.Publisher != "auth" {
			t.Fatalf("metadata = %+v", meta)
		}
	})

	t.Run("resize", func(t *testing.T) {
		img := cwebpSmoothImage(640, 480)
		out, tier, err := ConvertImageToSticker(ctx, img, sticker.Metadata{PackName: "pack", Publisher: "auth"})
		if err != nil {
			t.Fatal(err)
		}
		// A smooth gradient may or may not fit the 100 KiB lossless budget; the
		// contract here is the 512 resize and budget, not which rung was taken.
		if tier.Encoder != "cwebp-lossless" && tier.Encoder != "cwebp" {
			t.Fatalf("encoder = %q, want cwebp-lossless or cwebp", tier.Encoder)
		}
		if len(out) > MaxStaticStickerBytes {
			t.Fatalf("output %d bytes exceeds budget %d", len(out), MaxStaticStickerBytes)
		}
		decoded, err := decodeStaticImage(out)
		if err != nil {
			t.Fatalf("decode output: %v", err)
		}
		if b := decoded.Bounds(); b.Dx() != 512 || b.Dy() != 512 {
			t.Fatalf("decoded %dx%d, want 512x512", b.Dx(), b.Dy())
		}
	})
}

// TestEncodeImageToWebPFallsBackToFFmpeg forces cwebp unavailable and checks
// the unchanged ffmpeg path still produces a 512x512 WebP.
func TestEncodeImageToWebPFallsBackToFFmpeg(t *testing.T) {
	cwebpAbsent(t)
	r := NewRunner()
	if !r.Available() {
		t.Skip("ffmpeg not installed")
	}
	src := cwebpNoisePNG(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := r.EncodeImageToWebP(ctx, src, Tier{MaxSide: 512, Quality: 80})
	if err != nil {
		t.Fatal(err)
	}
	img, err := decodeStaticImage(out)
	if err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 512 || b.Dy() != 512 {
		t.Fatalf("decoded %dx%d, want 512x512", b.Dx(), b.Dy())
	}
}

// fakeAnimatedWebP is a minimal RIFF/WEBP container carrying an ANIM chunk.
func fakeAnimatedWebP() []byte {
	b := make([]byte, 20)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], 12)
	copy(b[8:], "WEBP")
	copy(b[12:], "ANIM")
	return b
}

// fakeAPNG is a minimal PNG stream whose acTL chunk precedes IDAT.
func fakeAPNG() []byte {
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	chunk := func(typ string, data []byte) {
		var size [4]byte
		binary.BigEndian.PutUint32(size[:], uint32(len(data)))
		b.Write(size[:])
		b.WriteString(typ)
		b.Write(data)
		b.Write([]byte{0, 0, 0, 0}) // CRC is not validated by the scanner
	}
	chunk("IHDR", make([]byte, 13))
	chunk("acTL", make([]byte, 8))
	chunk("IDAT", make([]byte, 4))
	chunk("IEND", nil)
	return b.Bytes()
}

// cwebpSmoothImage builds a smooth 2D gradient (compresses losslessly well).
func cwebpSmoothImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(x * 255 / max(1, w-1)),
				G: uint8(y * 255 / max(1, h-1)),
				B: uint8((x + y) * 255 / max(1, w+h-2)),
				A: 255,
			})
		}
	}
	return img
}

// cwebpTextImage builds a small (byte-size) 512x512 checkerboard with alpha
// bands: compressible enough to fit the lossless sticker budget.
func cwebpTextImage() *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	for y := 0; y < 512; y++ {
		for x := 0; x < 512; x++ {
			a := uint8(255 - (x/64)*16) // compressible alpha bands, all visible
			if (x/8+y/8)%2 == 0 {
				img.SetNRGBA(x, y, color.NRGBA{R: 10, G: 20, B: 30, A: a})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{R: 240, G: 240, B: 240, A: a})
			}
		}
	}
	return img
}

func cwebpTextPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, cwebpTextImage()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// cwebpNoiseImage builds deterministic noise: PNG cannot compress it, so a
// lossy q80 WebP is reliably smaller while still valid.
func cwebpNoiseImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := uint32(x)*374761393 + uint32(y)*668265263
			v = (v ^ (v >> 13)) * 1274126177
			v ^= v >> 16
			img.SetRGBA(x, y, color.RGBA{R: uint8(v), G: uint8(v >> 8), B: uint8(v >> 16), A: 255})
		}
	}
	return img
}

func cwebpNoisePNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, cwebpNoiseImage(1024, 768)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func cwebpNoisePNG512(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, cwebpNoiseImage(512, 512)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCWebPValidateBounds(t *testing.T) {
	if err := cwebpValidateBounds(512, 512); err != nil {
		t.Fatal(err)
	}
	if err := cwebpValidateBounds(burikMaxDimension, burikMaxPixels/burikMaxDimension); err != nil {
		t.Fatalf("32 Mi px boundary rejected: %v", err)
	}
	if err := cwebpValidateBounds(burikMaxDimension+1, 1); err == nil {
		t.Fatal("side cap not enforced")
	}
	if err := cwebpValidateBounds(burikMaxDimension, burikMaxPixels/burikMaxDimension+1); err == nil {
		t.Fatal("area cap not enforced")
	}
	if err := cwebpValidateBounds(0, 10); err == nil {
		t.Fatal("zero dimension accepted")
	}
}

func TestConvertImageToStickerRejectsOverDimension(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, burikMaxDimension+1, 1))
	if _, _, err := ConvertImageToSticker(context.Background(), img, sticker.Metadata{}); err == nil {
		t.Fatal("over-dimension image accepted before PNG staging")
	}
}

// TestEncodeImageToWebPUnsupportedSelectsFFmpeg proves the shared dispatch
// (Runner.EncodeImageToWebP), not just the helper: with cwebp present, GIF and
// animated WebP must reach the fake ffmpeg and never the fake cwebp.
func TestEncodeImageToWebPUnsupportedSelectsFFmpeg(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CWEBP_BINARY", fakeEchoBinary(t, dir, "fake-cwebp", "CWEBP-ARGS:"))
	r := NewRunner()
	r.Bin = fakeEchoBinary(t, dir, "fake-ffmpeg", "FFMPEG-ARGS:")
	r.TempRoot = dir
	for _, tc := range []struct {
		name string
		src  []byte
	}{
		{"gif", []byte("GIF89a....")},
		{"animated-webp", fakeAnimatedWebP()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.EncodeImageToWebP(context.Background(), tc.src, Tier{MaxSide: 512, Quality: 80})
			if err == nil {
				t.Fatal("expected the fake ffmpeg to fail")
			}
			if !strings.Contains(err.Error(), "FFMPEG-ARGS:") {
				t.Fatalf("unsupported input did not reach ffmpeg: %v", err)
			}
			if strings.Contains(err.Error(), "CWEBP-ARGS:") {
				t.Fatalf("unsupported input reached cwebp: %v", err)
			}
		})
	}
}

// TestEncodeImageToWebPCWebPFailureNoReplay proves a cwebp operational failure
// for a supported input is surfaced and never replayed through ffmpeg.
func TestEncodeImageToWebPCWebPFailureNoReplay(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CWEBP_BINARY", fakeEchoBinary(t, dir, "fake-cwebp", "CWEBP-ARGS:"))
	r := NewRunner()
	r.Bin = fakeEchoBinary(t, dir, "fake-ffmpeg", "FFMPEG-ARGS:")
	r.TempRoot = dir
	_, err := r.EncodeImageToWebP(context.Background(), cwebpTextPNG(t), Tier{MaxSide: 512, Quality: 80})
	if err == nil {
		t.Fatal("expected the fake cwebp to fail")
	}
	if !strings.Contains(err.Error(), "CWEBP-ARGS:") {
		t.Fatalf("cwebp operational cause lost: %v", err)
	}
	if strings.Contains(err.Error(), "FFMPEG-ARGS:") {
		t.Fatalf("cwebp failure replayed through ffmpeg: %v", err)
	}
}

// TestEncodeImageToWebPRejectsOverDimensionHeader proves a crafted compressed
// header is rejected before the cwebp subprocess launches.
func TestEncodeImageToWebPRejectsOverDimensionHeader(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CWEBP_BINARY", fakeEchoBinary(t, dir, "fake-cwebp", "CWEBP-ARGS:"))
	r := NewRunner()
	r.TempRoot = dir
	for _, tc := range []struct {
		name string
		src  []byte
		want string
	}{
		{"side", pngHeader(burikMaxDimension+1, 10), "side cap"},
		{"area", pngHeader(burikMaxDimension, burikMaxPixels/burikMaxDimension+1), "area cap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.EncodeImageToWebP(context.Background(), tc.src, Tier{MaxSide: 512, Quality: 80})
			if err == nil {
				t.Fatal("over-dimension header accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "CWEBP-ARGS:") {
				t.Fatal("cwebp launched for an over-dimension header")
			}
		})
	}
}

// TestCWebPIntegrationConvertToStickerLossless proves the byte path keeps the
// old small-image lossless quality through cwebp and still meets budget/EXIF.
func TestCWebPIntegrationConvertToStickerLossless(t *testing.T) {
	if os.Getenv("CWEBP_INTEGRATION") == "" {
		t.Skip("set CWEBP_INTEGRATION=1 to run the real cwebp encode")
	}
	if !cwebpAvailable() {
		t.Skip("cwebp not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, tier, err := ConvertToSticker(ctx, cwebpTextPNG(t), false, sticker.Metadata{PackName: "pack", Publisher: "auth"})
	if err != nil {
		t.Fatal(err)
	}
	if tier.Encoder != "cwebp-lossless" {
		t.Fatalf("encoder = %q, want cwebp-lossless", tier.Encoder)
	}
	if len(out) > MaxStaticStickerBytes {
		t.Fatalf("output %d bytes exceeds budget %d", len(out), MaxStaticStickerBytes)
	}
	img, err := decodeStaticImage(out)
	if err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 512 || b.Dy() != 512 {
		t.Fatalf("decoded %dx%d, want 512x512", b.Dx(), b.Dy())
	}
	got, err := sticker.ExtractMetadata(out)
	if err != nil || got.PackName != "pack" || got.Publisher != "auth" {
		t.Fatalf("metadata = %+v, err = %v", got, err)
	}
}

// TestCWebPIntegrationConvertToStickerHighEntropy proves high-entropy input
// cannot fit losslessly and falls to the cwebp lossy ladder.
func TestCWebPIntegrationConvertToStickerHighEntropy(t *testing.T) {
	if os.Getenv("CWEBP_INTEGRATION") == "" {
		t.Skip("set CWEBP_INTEGRATION=1 to run the real cwebp encode")
	}
	if !cwebpAvailable() {
		t.Skip("cwebp not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	noise := cwebpNoisePNG512(t)
	out, _, ok, err := cwebpLosslessStatic(ctx, NewRunner(), noise, sticker.MaxSide, sticker.Metadata{})
	if err != nil {
		t.Fatal(err)
	}
	if ok || out != nil {
		t.Fatal("high-entropy lossless unexpectedly fit the sticker budget")
	}
	_, tier, err := ConvertToSticker(ctx, noise, false, sticker.Metadata{PackName: "pack", Publisher: "auth"})
	if err != nil {
		t.Fatal(err)
	}
	if tier.Encoder != "cwebp" {
		t.Fatalf("encoder = %q, want cwebp (lossy)", tier.Encoder)
	}
}

// fakeEchoBinary writes an executable that prints tag + argv to stderr and
// exits 1, so a test can prove which binary the shared dispatch invoked.
func fakeEchoBinary(t *testing.T, dir, name, tag string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		path := filepath.Join(dir, name+".bat")
		script := "@echo off\r\necho " + tag + " %* 1>&2\r\nexit /b 1\r\n"
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	path := filepath.Join(dir, name+".sh")
	script := "#!/bin/sh\necho \"" + tag + " $*\" 1>&2\nexit 1\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// pngHeader builds a signature+IHDR-only PNG with a valid IHDR CRC; enough for
// image.DecodeConfig to report declared dimensions without any pixel data.
func pngHeader(w, h uint32) []byte {
	var data [13]byte
	binary.BigEndian.PutUint32(data[0:], w)
	binary.BigEndian.PutUint32(data[4:], h)
	data[8] = 8 // bit depth
	data[9] = 6 // color type RGBA
	var crcInput bytes.Buffer
	crcInput.WriteString("IHDR")
	crcInput.Write(data[:])
	var out bytes.Buffer
	out.WriteString("\x89PNG\r\n\x1a\n")
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(data)))
	out.Write(size[:])
	out.WriteString("IHDR")
	out.Write(data[:])
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.ChecksumIEEE(crcInput.Bytes()))
	out.Write(crc[:])
	return out.Bytes()
}
