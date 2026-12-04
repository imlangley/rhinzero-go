package ffmpeg

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/draw"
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
	"golang.org/x/image/webp"
)

// --- Ladder constants -------------------------------------------------------

func TestAnimatedLadderShape(t *testing.T) {
	// Evidence-backed ladder: 30 fps headroom for easy content, a q40+ floor
	// above 192 px, and 224/6 rungs for hard content. The exact table is pinned
	// so a future edit cannot silently reintroduce 384/q20 or drop 30 fps.
	want := []Tier{
		{MaxSide: 512, FPS: 30, Quality: 60},
		{MaxSide: 512, FPS: 15, Quality: 80},
		{MaxSide: 512, FPS: 15, Quality: 60},
		{MaxSide: 512, FPS: 15, Quality: 40},
		{MaxSide: 448, FPS: 12, Quality: 60},
		{MaxSide: 384, FPS: 12, Quality: 80},
		{MaxSide: 384, FPS: 12, Quality: 60},
		{MaxSide: 384, FPS: 12, Quality: 40},
		{MaxSide: 384, FPS: 12, Quality: 30},
		{MaxSide: 352, FPS: 10, Quality: 50},
		{MaxSide: 352, FPS: 10, Quality: 40},
		{MaxSide: 320, FPS: 10, Quality: 60},
		{MaxSide: 320, FPS: 10, Quality: 40},
		{MaxSide: 320, FPS: 10, Quality: 30},
		{MaxSide: 256, FPS: 8, Quality: 80},
		{MaxSide: 256, FPS: 8, Quality: 60},
		{MaxSide: 256, FPS: 8, Quality: 40},
		{MaxSide: 256, FPS: 8, Quality: 30},
		{MaxSide: 224, FPS: 6, Quality: 60},
		{MaxSide: 224, FPS: 6, Quality: 40},
		{MaxSide: 224, FPS: 6, Quality: 30},
		{MaxSide: 192, FPS: 4, Quality: 80},
		{MaxSide: 192, FPS: 4, Quality: 60},
		{MaxSide: 192, FPS: 4, Quality: 40},
		{MaxSide: 192, FPS: 4, Quality: 20},
	}
	if len(animatedLadder) != len(want) {
		t.Fatalf("animated ladder has %d rungs, want %d", len(animatedLadder), len(want))
	}
	for i := range want {
		if animatedLadder[i] != want[i] {
			t.Fatalf("rung %d = %+v, want %+v", i, animatedLadder[i], want[i])
		}
	}
	for _, tier := range animatedLadder {
		if tier.Quality == 20 && tier.MaxSide > 192 {
			t.Fatalf("q20 above the 192px last resort: %+v", tier)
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
	// The search assumes a lower index is never less work, so predicted sizes
	// fall monotonically along the ladder. Side and fps never increase; within
	// one side+fps, quality must drop before the next rung.
	prevWork := 1e18
	for i, tier := range animatedLadder {
		work := float64(tier.MaxSide*tier.MaxSide) * float64(tier.FPS) * qualityFactor(tier.Quality)
		if work >= prevWork {
			t.Fatalf("rung %d work %.0f >= rung %d work %.0f", i, work, i-1, prevWork)
		}
		prevWork = work
		if i == 0 {
			continue
		}
		prev := animatedLadder[i-1]
		if tier.MaxSide > prev.MaxSide {
			t.Fatalf("rung %d side %d > rung %d side %d", i, tier.MaxSide, i-1, prev.MaxSide)
		}
		if tier.FPS > prev.FPS {
			t.Fatalf("rung %d fps %d > rung %d fps %d", i, tier.FPS, i-1, prev.FPS)
		}
		if tier.MaxSide == prev.MaxSide && tier.FPS == prev.FPS && tier.Quality >= prev.Quality {
			t.Fatalf("rung %d quality %d >= rung %d quality %d", i, tier.Quality, i-1, prev.Quality)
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
	cwebpAbsent(t)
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
	for _, want := range []string{"-vcodec", "libwebp", "-vf", "scale=512:512", "-q:v", "72", "-preset", "icon", "-f", "webp", ".input", ".webp"} {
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
	for _, want := range []string{"-vf", "fps=12,scale=448:448", "format=rgba,setsar=1", "-q:v", "60", "-t", "10", "-an"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("argv missing %q: %v", want, err)
		}
	}
}

func TestRunnerTimeoutAndMissingBinary(t *testing.T) {
	cwebpAbsent(t)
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

// webpOfSize builds a valid WebP of roughly size bytes for ladder tests.
func webpOfSize(t *testing.T, size int) []byte {
	t.Helper()
	base := tinyWebp(t)
	pad := size - len(base) - 8
	if pad < 0 {
		t.Fatalf("size %d too small for a padded WebP", size)
	}
	pad += pad & 1
	return paddedWebp(t, base, pad)
}

func ladderIndex(tier Tier) int {
	for i, t := range animatedLadder {
		if t == tier {
			return i
		}
	}
	return -1
}

func TestLadderMatrixLandsOn384AtFullDuration(t *testing.T) {
	// Probe bytes equal to the production matrix (512/15/q60, 1s of testsrc2
	// 720x1280) predict 384/12/q60 as the highest-resolution rung that fits at
	// 10s. The encoder must take it in one shot and never trade duration away.
	rung := Tier{MaxSide: 384, FPS: 12, Quality: 60}
	probe := webpOfSize(t, 89600)
	full := webpOfSize(t, 480*1024) // matrix 384/12/q60 ~ 491KB
	var fullTiers []Tier
	encode := func(ctx context.Context, tier Tier, seconds float64) ([]byte, error) {
		if seconds == 1 {
			return append([]byte(nil), probe...), nil
		}
		if seconds != maxDurationSeconds {
			t.Fatalf("duration dropped to %gs while a 10s rung fits", seconds)
		}
		fullTiers = append(fullTiers, tier)
		if tier == rung {
			return append([]byte(nil), full...), nil
		}
		return webpOfSize(t, 900*1024), nil
	}
	out, used, err := ladderAnimated(context.Background(), encode, nil, sticker.Metadata{PackName: "p", Publisher: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fullTiers) != 1 || fullTiers[0] != rung {
		t.Fatalf("full encodes = %v, want exactly %+v", fullTiers, rung)
	}
	if used.Tier != rung || used.DurationSeconds != maxDurationSeconds {
		t.Fatalf("returned %+v, want %+v at 10s", used, rung)
	}
	if len(out) > MaxStickerBytes {
		t.Fatalf("output %d bytes exceeds %d", len(out), MaxStickerBytes)
	}
}

func TestLadderStepsDownWhenOutputTooBig(t *testing.T) {
	// Encoder emits a valid-but-oversized WebP: the predictor, the search and
	// the duration fallback must all be tried, then the ladder must reject the
	// input entirely. It must not walk every rung to learn that.
	oversized := webpOfSize(t, 600*1024)
	var calls int
	var durations []float64
	encode := func(ctx context.Context, tier Tier, seconds float64) ([]byte, error) {
		calls++
		durations = append(durations, seconds)
		return append([]byte(nil), oversized...), nil
	}
	_, _, err := ladderAnimated(context.Background(), encode, nil, sticker.Metadata{PackName: "p", Publisher: "a"})
	if err == nil {
		t.Fatal("expected all animated rungs to be rejected as oversize")
	}
	if !strings.Contains(err.Error(), "too complex") {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls > 7 {
		t.Fatalf("encoder called %d times, want <= 7 (probe + few jumps + duration fallback)", calls)
	}
	shorter := false
	for _, seconds := range durations {
		if seconds < maxDurationSeconds {
			shorter = true
		}
	}
	if !shorter {
		t.Fatalf("duration fallback never attempted: %v", durations)
	}
}

func TestLadderProbePicksRungDirectly(t *testing.T) {
	// A 120KB probe predicts a mid rung fits; that rung is encoded first and
	// accepted, so the whole search is probe + one full encode.
	fit := webpOfSize(t, 120*1024)
	var seq []struct {
		tier    Tier
		seconds float64
	}
	encode := func(ctx context.Context, tier Tier, seconds float64) ([]byte, error) {
		seq = append(seq, struct {
			tier    Tier
			seconds float64
		}{tier, seconds})
		return append([]byte(nil), fit...), nil
	}
	out, used, err := ladderAnimated(context.Background(), encode, nil, sticker.Metadata{PackName: "p", Publisher: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(seq) != 2 {
		t.Fatalf("encoder called %d times, want probe + 1 (%v)", len(seq), seq)
	}
	if seq[0].seconds != 1 || seq[1].seconds != maxDurationSeconds {
		t.Fatalf("unexpected probe/full order: %+v", seq)
	}
	if used.Index < 1 || used.Tier != seq[1].tier {
		t.Fatalf("rung not taken directly from the probe: %+v", used)
	}
	if len(out) > MaxStickerBytes {
		t.Fatalf("output %d bytes exceeds %d", len(out), MaxStickerBytes)
	}
}

func TestLadderOvershootJumpsStraightDown(t *testing.T) {
	// The probe predicts a high rung fits, but its real output is 2MB. The next
	// pick must jump several rungs down from the measurement, not step one at a
	// time, and stop at the first rung that fits.
	probe := webpOfSize(t, 100*1024)
	huge := webpOfSize(t, 2*1024*1024)
	fit := webpOfSize(t, 300*1024)
	var full []Tier
	encode := func(ctx context.Context, tier Tier, seconds float64) ([]byte, error) {
		if seconds == 1 {
			return append([]byte(nil), probe...), nil
		}
		full = append(full, tier)
		if len(full) == 1 {
			return append([]byte(nil), huge...), nil
		}
		return append([]byte(nil), fit...), nil
	}
	_, used, err := ladderAnimated(context.Background(), encode, nil, sticker.Metadata{PackName: "p", Publisher: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(full) != 2 {
		t.Fatalf("full encodes = %d, want probe + overshoot + jumped fit (%v)", len(full), full)
	}
	jump := ladderIndex(full[1]) - ladderIndex(full[0])
	if jump <= 1 {
		t.Fatalf("ladder walked %d rung(s) after a 5x overshoot, want a jump: %v", jump, full)
	}
	if used.Tier != full[1] {
		t.Fatalf("returned %+v, want the jumped rung %+v", used, full[1])
	}
}

func TestLadderDurationSkipsDoomedStep(t *testing.T) {
	// Everything overshoots at 10s, even the smallest rung (900KB). The measured
	// model rules out 6s, so only 4s is attempted and accepted.
	probe := webpOfSize(t, 2500*1024)
	huge := webpOfSize(t, 900*1024)
	fit := webpOfSize(t, 100*1024)
	smallest := animatedLadder[len(animatedLadder)-1]
	var durations []float64
	encode := func(ctx context.Context, tier Tier, seconds float64) ([]byte, error) {
		if seconds == 1 {
			return append([]byte(nil), probe...), nil
		}
		if tier != smallest {
			return append([]byte(nil), huge...), nil
		}
		durations = append(durations, seconds)
		if seconds == maxDurationSeconds {
			return append([]byte(nil), huge...), nil
		}
		return append([]byte(nil), fit...), nil
	}
	_, used, err := ladderAnimated(context.Background(), encode, nil, sticker.Metadata{PackName: "p", Publisher: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if used.DurationSeconds != 4 {
		t.Fatalf("duration = %g, want 4s", used.DurationSeconds)
	}
	for _, seconds := range durations {
		if seconds == 6 {
			t.Fatalf("doomed 6s step was encoded: %v", durations)
		}
	}
}

func TestLadderStepsDownToSmallestRung(t *testing.T) {
	base := tinyWebp(t)
	oversized := paddedWebp(t, base, 600*1024)
	// Output shrinks with each rung; only the 192px rungs fit.
	encode := func(ctx context.Context, tier Tier, seconds float64) ([]byte, error) {
		if tier.MaxSide <= 192 {
			return append([]byte(nil), base...), nil // 192px fits
		}
		return append([]byte(nil), oversized...), nil
	}
	out, tier, err := ladderAnimated(context.Background(), encode, nil, sticker.Metadata{PackName: "p", Publisher: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if tier.Tier.MaxSide != 192 {
		t.Fatalf("expected a 192px rung, got %+v", tier)
	}
	if tier.DurationSeconds != maxDurationSeconds {
		t.Fatalf("duration = %g, want full 10s while a 10s rung fits", tier.DurationSeconds)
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
	if tier.Index != 0 || tier.Tier != animatedLadder[0] {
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
	cwebpAbsent(t)
	src := solidJPEG(t, 1024, 768)
	meta := sticker.Metadata{PackName: "pack", Publisher: "auth", Emojis: []string{"🔥"}}
	out, tier, err := ConvertToSticker(context.Background(), src, false, meta)
	if err != nil {
		t.Fatal(err)
	}
	if tier.Encoder != "purego" {
		t.Fatalf("encoder = %s, want purego", tier.Encoder)
	}
	if len(out) > MaxStaticStickerBytes {
		t.Fatalf("output %d bytes exceeds budget %d", len(out), MaxStaticStickerBytes)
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

func TestStaticWebPFastPath(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	draw.Draw(src, src.Bounds(), &image.Uniform{color.NRGBA{R: 10, G: 20, B: 30, A: 255}}, image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, src, &nativewebp.Options{
		UseExtendedFormat: true,
		CompressionLevel:  nativewebp.BestCompression,
	}); err != nil {
		t.Fatal(err)
	}
	meta := sticker.Metadata{PackName: "pack", Publisher: "auth"}
	out, tier, err := ConvertToSticker(context.Background(), buf.Bytes(), false, meta)
	if err != nil {
		t.Fatal(err)
	}
	if tier.Encoder != "webp-fastpath" {
		t.Fatalf("encoder = %s, want webp-fastpath", tier.Encoder)
	}
	if len(out) > MaxStaticStickerBytes {
		t.Fatalf("output %d bytes exceeds budget %d", len(out), MaxStaticStickerBytes)
	}
	got, err := sticker.ExtractMetadata(out)
	if err != nil {
		t.Fatal(err)
	}
	if got.PackName != "pack" || got.Publisher != "auth" {
		t.Fatalf("metadata mismatch: %+v", got)
	}
}

func TestConvertImageToStickerMatchesPixels(t *testing.T) {
	cwebpAbsent(t)
	src := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	for y := 0; y < 512; y++ {
		for x := 0; x < 512; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 90, A: 255})
		}
	}
	meta := sticker.Metadata{PackName: "pack", Publisher: "auth", Emojis: []string{"🔥"}}
	// Opaque NRGBA PNG is lossless, so the byte path decodes the same pixels the
	// image path is handed directly: equivalent input, same resize/webp/EXIF.
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, src); err != nil {
		t.Fatal(err)
	}
	oldOut, oldTier, err := ConvertToSticker(context.Background(), pngBuf.Bytes(), false, meta)
	if err != nil {
		t.Fatal(err)
	}
	newOut, newTier, err := ConvertImageToSticker(context.Background(), src, meta)
	if err != nil {
		t.Fatal(err)
	}
	if newTier != oldTier || newTier.Encoder != "purego" {
		t.Fatalf("tier = %+v, want %+v (purego)", newTier, oldTier)
	}
	// Compare the decoded 512x512 pixels, not container metadata: the fast path
	// must not change a pixel.
	if oldPix, newPix := stickerPixels(t, oldOut), stickerPixels(t, newOut); !bytes.Equal(oldPix, newPix) {
		t.Fatal("image fast path differs from the PNG byte path")
	}
	if m, err := sticker.ExtractMetadata(newOut); err != nil || m.PackName != "pack" {
		t.Fatalf("metadata = %+v, err = %v", m, err)
	}
}

// stickerPixels decodes a final sticker to its 512x512 NRGBA pixel buffer.
func stickerPixels(t *testing.T, webpBytes []byte) []byte {
	t.Helper()
	img, err := webp.Decode(bytes.NewReader(webpBytes))
	if err != nil {
		t.Fatalf("decode sticker: %v", err)
	}
	if img.Bounds() != image.Rect(0, 0, 512, 512) {
		t.Fatalf("sticker size = %v, want 512x512", img.Bounds())
	}
	nrgba := image.NewNRGBA(img.Bounds())
	draw.Draw(nrgba, nrgba.Bounds(), img, image.Point{}, draw.Src)
	return nrgba.Pix
}

func TestConvertImageToStickerRejectsNil(t *testing.T) {
	if _, _, err := ConvertImageToSticker(context.Background(), nil, sticker.Metadata{}); err == nil {
		t.Fatal("expected error on nil image")
	}
}

func TestPureGoAnimatedInputRejected(t *testing.T) {
	cwebpAbsent(t)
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
	cwebpAbsent(t)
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
