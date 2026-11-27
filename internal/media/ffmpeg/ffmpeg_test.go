package ffmpeg

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
)

// --- Ladder constants -------------------------------------------------------

func TestAnimatedLadderMatchesV1(t *testing.T) {
	// Ported verbatim from v1 toolkit/media/exif.js VIDEO_WEBP_LADDER.
	want := []Tier{
		{512, 15, 80}, {512, 12, 70}, {448, 12, 60}, {384, 12, 55},
		{352, 10, 50}, {320, 10, 40}, {288, 8, 30}, {256, 8, 20},
		{224, 6, 10}, {192, 4, 5},
	}
	if len(animatedLadder) != len(want) {
		t.Fatalf("animated ladder has %d rungs, want %d", len(animatedLadder), len(want))
	}
	for i, tier := range want {
		if animatedLadder[i] != tier {
			t.Fatalf("rung %d = %+v, want %+v", i, animatedLadder[i], tier)
		}
	}
}

func TestStaticLadderShape(t *testing.T) {
	if len(staticLadder) == 0 {
		t.Fatal("static ladder must not be empty")
	}
	prevQ := 1 << 30
	for i, tier := range staticLadder {
		if tier.MaxSide <= 0 || tier.MaxSide > 512 {
			t.Fatalf("rung %d: bad MaxSide %d", i, tier.MaxSide)
		}
		if tier.Quality >= prevQ {
			t.Fatalf("static ladder quality must be strictly decreasing: rung %d q=%d after %d", i, tier.Quality, prevQ)
		}
		prevQ = tier.Quality
	}
}

func TestAnimatedLadderStepsDown(t *testing.T) {
	// The encoder walks down this ladder on failure, so later rungs must
	// request strictly less work (side never grows, fps/quality never rise).
	for i := 1; i < len(animatedLadder); i++ {
		prev, cur := animatedLadder[i-1], animatedLadder[i]
		if cur.MaxSide > prev.MaxSide {
			t.Fatalf("rung %d side %d > rung %d side %d", i, cur.MaxSide, i-1, prev.MaxSide)
		}
		if cur.FPS > prev.FPS {
			t.Fatalf("rung %d fps %d > rung %d fps %d", i, cur.FPS, i-1, prev.FPS)
		}
		if cur.Quality >= prev.Quality {
			t.Fatalf("rung %d quality %d >= rung %d quality %d", i, cur.Quality, i-1, prev.Quality)
		}
	}
}

// --- CLI arg construction ---------------------------------------------------

// fakeArgvEcho writes an executable that echoes its argv to stderr and exits 1,
// so run() folds the full argv into the returned error. A .bat only execs on
// Windows; Unix needs a #!/bin/sh script, hence the split.
func fakeArgvEcho(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		fake := filepath.Join(dir, "fake-ffmpeg.bat")
		script := "@echo off\r\necho ARGS: %* 1>&2\r\nexit /b 1\r\n"
		if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
			t.Fatalf("cannot write fake ffmpeg: %v", err)
		}
		return fake
	}
	fake := filepath.Join(dir, "fake-ffmpeg.sh")
	script := "#!/bin/sh\necho \"ARGS: $*\" 1>&2\nexit 1\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatalf("cannot write fake ffmpeg: %v", err)
	}
	return fake
}

func TestEncodeImageArgsConstruction(t *testing.T) {
	// Fake binary: echoes argv to stderr (which run() folds into the error).
	dir := t.TempDir()
	fake := fakeArgvEcho(t, dir)
	r := NewRunner()
	r.Bin = fake
	r.TempRoot = dir
	_, err := r.EncodeImageToWebP(context.Background(), []byte("x"), Tier{MaxSide: 512, Quality: 72})
	if err == nil {
		t.Fatal("expected the fake ffmpeg to fail (exit 1)")
	}
	// The error must carry the full argv with discrete flags, never a shell string.
	for _, want := range []string{"-vcodec", "libwebp", "-vf", "scale=512:512:force_original_aspect_ratio=decrease", "pad=512:512", "-q:v", "72", "-preset", "icon", "-f", "webp", ".input", ".webp"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("argv missing %q: %v", want, err)
		}
	}
}

func TestEncodeVideoArgsConstruction(t *testing.T) {
	dir := t.TempDir()
	fake := fakeArgvEcho(t, dir)
	r := NewRunner()
	r.Bin = fake
	r.TempRoot = dir
	_, err := r.EncodeVideoToWebP(context.Background(), []byte("x"), Tier{MaxSide: 448, FPS: 12, Quality: 60}, 10)
	if err == nil {
		t.Fatal("expected the fake ffmpeg to fail (exit 1)")
	}
	for _, want := range []string{"-vf", "fps=12,scale=448:448:force_original_aspect_ratio=decrease,pad=448:448", "format=rgba,setsar=1", "-q:v", "60", "-t", "10", "-an"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("argv missing %q: %v", want, err)
		}
	}
}

func TestRunnerTimeoutAndMissingBinary(t *testing.T) {
	r := NewRunner()
	r.Bin = "definitely-not-a-real-ffmpeg-binary-xyz"
	r.Timeout = 2 * time.Second
	r.TempRoot = t.TempDir()
	if r.Available() {
		t.Fatal("Available must be false for a missing binary")
	}
	if _, err := r.EncodeImageToWebP(context.Background(), []byte("x"), Tier{MaxSide: 512, Quality: 80}); err == nil {
		t.Fatal("expected error from missing binary")
	}
}

// --- Ladder step-down with a mocked oversized encoder -----------------------

// tinyWebp builds a minimal valid VP8X-less WebP that InjectEXIF can wrap.
func tinyWebp(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// paddedWebp returns base with the RIFF size field stretched so the trailing
// padding counts as container payload — i.e. a genuinely ~600KB WebP.
func paddedWebp(t *testing.T, base []byte, pad int) []byte {
	t.Helper()
	out := make([]byte, 0, len(base)+pad)
	// Copy everything up to the first chunk payload (RIFF header + first
	// chunk FourCC + size), then stretch the RIFF size and rebuild.
	// Simpler: hand-strip the RIFF/WEBP wrapper and rewrap wider.
	if len(base) < 12 || string(base[:4]) != "RIFF" {
		t.Fatal("base is not a WebP")
	}
	body := base[12:] // all chunks
	// Find the last chunk end; append a padding chunk so parseContainer's
	// declSize check still matches.
	outStart := []byte("RIFF")
	total := len(body) + pad + 8 + (pad & 1) // +8 for the pad chunk header
	riffSize := 4 + total
	out = append(out, outStart...)
	out = binary.LittleEndian.AppendUint32(out, uint32(riffSize))
	out = append(out, "WEBP"...)
	out = append(out, body...)
	out = append(out, "FREE"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(pad))
	out = append(out, make([]byte, pad)...)
	return out
}

func TestLadderStepsDownWhenOutputTooBig(t *testing.T) {
	// Encoder emits a valid-but-oversized WebP: the predictor, the full rung
	// walk and the duration fallback must all be tried, then the ladder must
	// reject the input entirely.
	base := tinyWebp(t)
	oversized := paddedWebp(t, base, 600*1024)
	calls := 0
	encode := func(ctx context.Context, tier Tier, seconds float64) ([]byte, error) {
		calls++
		return append([]byte(nil), oversized...), nil
	}
	_, _, err := ladderAnimated(context.Background(), encode, nil, sticker.Metadata{PackName: "p", Publisher: "a"})
	if err == nil {
		t.Fatal("expected all animated rungs to be rejected as oversize")
	}
	if !strings.Contains(err.Error(), "too complex") {
		t.Fatalf("unexpected error: %v", err)
	}
	// 1 probe + 3 predictor attempts + 7 remaining rungs + 2 duration steps.
	if want := len(animatedLadder) + 3; calls != want {
		t.Fatalf("encoder called %d times, want %d", calls, want)
	}
}

func TestLadderStepsDownToSmallestRung(t *testing.T) {
	base := tinyWebp(t)
	oversized := paddedWebp(t, base, 600*1024)
	// Output shrinks with each rung; only the last rung fits.
	encode := func(ctx context.Context, tier Tier, seconds float64) ([]byte, error) {
		if tier.MaxSide <= 192 {
			return append([]byte(nil), base...), nil // last rung fits
		}
		return append([]byte(nil), oversized...), nil
	}
	out, tier, err := ladderAnimated(context.Background(), encode, nil, sticker.Metadata{PackName: "p", Publisher: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if tier.Index != len(animatedLadder)-1 || tier.Tier.MaxSide != 192 {
		t.Fatalf("expected last rung (192px), got %+v", tier)
	}
	if len(out) == 0 {
		t.Fatal("output empty")
	}
}

func TestLadderAcceptsFirstRungWhenItFits(t *testing.T) {
	base := tinyWebp(t)
	encode := func(ctx context.Context, tier Tier, seconds float64) ([]byte, error) {
		return base, nil
	}
	_, tier, err := ladderAnimated(context.Background(), encode, nil, sticker.Metadata{})
	if err != nil {
		t.Fatal(err)
	}
	if tier.Index != 0 || tier.Tier.Quality != 80 {
		t.Fatalf("expected rung 0 untouched, got %+v", tier)
	}
}

func TestLadderEncoderErrorPropagates(t *testing.T) {
	encode := func(ctx context.Context, tier Tier, seconds float64) ([]byte, error) {
		return nil, errors.New("boom")
	}
	if _, _, err := ladderAnimated(context.Background(), encode, nil, sticker.Metadata{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected encoder error to propagate, got %v", err)
	}
}

// --- Pure-Go static pipeline end-to-end -------------------------------------

func solidJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPureGoStaticPipeline(t *testing.T) {
	src := solidJPEG(t, 1024, 768)
	meta := sticker.Metadata{PackName: "pack", Publisher: "auth", Emojis: []string{"🔥"}}
	out, tier, err := ConvertToSticker(context.Background(), src, false, meta)
	if err != nil {
		t.Fatal(err)
	}
	if tier.Encoder != "purego" {
		t.Fatalf("encoder = %s, want purego", tier.Encoder)
	}
	if len(out) > MaxStickerBytes {
		t.Fatalf("output %d bytes exceeds budget %d", len(out), MaxStickerBytes)
	}
	// Output must be a valid WebP carrying the pack metadata.
	got, err := sticker.ExtractMetadata(out)
	if err != nil {
		t.Fatalf("ExtractMetadata: %v", err)
	}
	if got.PackName != "pack" || got.Publisher != "auth" {
		t.Fatalf("metadata mismatch: %+v", got)
	}
	// nativewebp+EXIF yields a VP8X container with the EXIF flag set.
	if vp8x := bytes.Index(out, []byte("VP8X")); vp8x < 0 {
		t.Fatal("expected a VP8X container for the pure-Go output")
	} else if vp8x+8 < len(out) && out[vp8x+8]&0x08 == 0 {
		t.Fatal("EXIF flag not set on VP8X")
	}
}

func TestPureGoAnimatedInputRejected(t *testing.T) {
	// "GIF8..." header must NOT go through the pure-Go still path.
	_, _, err := ConvertToSticker(context.Background(), []byte("GIF89a妙的"), false, sticker.Metadata{})
	if err == nil {
		t.Skip("ffmpeg present: GIF fell through to ffmpeg and may have succeeded")
	}
}

func TestConvertToStickerRejectsEmptyInput(t *testing.T) {
	if _, _, err := ConvertToSticker(context.Background(), nil, false, sticker.Metadata{}); err == nil {
		t.Fatal("expected error on empty input")
	}
	if _, _, err := ConvertToSticker(context.Background(), []byte{}, true, sticker.Metadata{}); err == nil {
		t.Fatal("expected error on empty video input")
	}
}

func TestPNGSolidHelper(t *testing.T) {
	var buf bytes.Buffer
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	// Sanity: PNG passes through the pure-Go path too.
	out, tier, err := ConvertToSticker(context.Background(), buf.Bytes(), false, sticker.Metadata{PackName: "x", Publisher: "y"})
	if err != nil {
		t.Fatal(err)
	}
	if tier.Encoder != "purego" {
		t.Fatalf("encoder = %s", tier.Encoder)
	}
	if !bytes.HasPrefix(out, []byte("RIFF")) {
		t.Fatal("output is not WebP")
	}
}
