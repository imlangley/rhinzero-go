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
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	nativewebp "github.com/HugoSmits86/nativewebp"
)

// testdataDir holds the shared WebP fixtures used by the sticker package.
const testdataDir = "../sticker/testdata"

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(testdataDir, name))
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return b
}

// requireFFmpeg skips the test when the binary is genuinely unavailable and
// says so loudly, so a green run never hides an unexercised path.
func requireFFmpeg(t testing.TB) *Runner {
	t.Helper()
	r := NewRunner()
	if !r.Available() {
		t.Skipf("SKIP (ffmpeg binary %q not available): real conversion path NOT exercised", r.Bin)
	}
	return r
}

// requireFFprobe skips when ffprobe is genuinely unavailable, so a video/audio
// test never fails on a host that only ships ffmpeg.
func requireFFprobe(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath(ffprobeBin()); err != nil {
		t.Skipf("SKIP (ffprobe binary %q not available): source-bounds probe NOT exercised", ffprobeBin())
	}
}

// solidPNG builds a deterministic w×h PNG.
func solidPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(x % 256), G: uint8(y % 256), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// --- container detection ----------------------------------------------------

func TestIsAnimatedWebP(t *testing.T) {
	if !isAnimatedWebP(readTestdata(t, "fixtures-animated.webp")) {
		t.Fatal("animated fixture not detected as animated")
	}
	for _, name := range []string{"fixtures-vp8.webp", "fixtures-vp8l.webp", "fixtures-v1-output.webp"} {
		if isAnimatedWebP(readTestdata(t, name)) {
			t.Fatalf("%s reported animated, want still", name)
		}
	}
	for _, src := range [][]byte{nil, []byte("RIFF"), solidPNG(t, 2, 2), []byte("RIFF\x00\x00\x00\x00WEBP")} {
		if isAnimatedWebP(src) {
			t.Fatalf("non-animated input %q detected as animated", src)
		}
	}
	// A truncated ANMF must not be treated as animated.
	trunc := append([]byte("RIFF\xff\xff\xff\xffWEBP"), []byte("ANMF\xff\xff\xff\xff")...)
	if isAnimatedWebP(trunc) {
		t.Fatal("chunk size beyond the buffer must not count as animated")
	}
}

// TestFrameChunksNormalisesPadding proves odd-sized sub-chunks regain their
// RIFF pad byte, otherwise the rebuilt container misparses.
func TestFrameChunksNormalisesPadding(t *testing.T) {
	payload := []byte("VP8 ")
	payload = binary.LittleEndian.AppendUint32(payload, 3)
	payload = append(payload, 1, 2, 3) // odd payload, no pad byte present
	got, alpha, err := frameChunks(payload)
	if err != nil {
		t.Fatal(err)
	}
	if alpha {
		t.Fatal("unexpected alpha flag")
	}
	if len(got) != 12 {
		t.Fatalf("padded chunk = %d bytes, want 12 (8 header + 3 data + 1 pad)", len(got))
	}
	if got[len(got)-1] != 0 {
		t.Fatalf("pad byte = %#x, want 0", got[len(got)-1])
	}
	if _, _, err := frameChunks([]byte("VP8 \xff\xff\xff\xff")); err == nil {
		t.Fatal("expected an error for a chunk size beyond the payload")
	}
	if _, _, err := frameChunks(nil); err == nil {
		t.Fatal("expected an error for an empty frame payload")
	}
}

// TestWalkAnimatedWebPFrames proves the pure-Go demux yields every frame with
// its delay, and that a caller can stop after the first frame.
func TestWalkAnimatedWebPFrames(t *testing.T) {
	src := readTestdata(t, "fixtures-animated.webp")
	var (
		count   int
		delays  []int
		lastBox image.Rectangle
	)
	if err := walkAnimatedWebPFrames(context.Background(), src, func(index, delayMS int, frame image.Image) error {
		if index != count {
			t.Fatalf("frame index %d out of order (want %d)", index, count)
		}
		if frame == nil || frame.Bounds().Empty() {
			t.Fatalf("frame %d has no pixels", index)
		}
		lastBox = frame.Bounds()
		delays = append(delays, delayMS)
		count++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != 10 {
		t.Fatalf("decoded %d frames, want 10 (the fixture is a 10-frame clip)", count)
	}
	if lastBox.Dx() != 100 || lastBox.Dy() != 100 {
		t.Fatalf("frame bounds = %v, want 100x100", lastBox)
	}
	for i, d := range delays {
		if d <= 0 {
			t.Fatalf("frame %d delay = %dms, want a positive duration", i, d)
		}
	}

	// Early stop: the first-frame path must not decode the whole clip.
	seen := 0
	err := walkAnimatedWebPFrames(context.Background(), src, func(int, int, image.Image) error {
		seen++
		return errStopWalk
	})
	if !errors.Is(err, errStopWalk) {
		t.Fatalf("early stop returned %v, want errStopWalk", err)
	}
	if seen != 1 {
		t.Fatalf("early stop decoded %d frames, want 1", seen)
	}
}

func TestWalkAnimatedWebPFramesRejectsTruncatedChunk(t *testing.T) {
	src := readTestdata(t, "fixtures-animated.webp")
	// Cut inside the first ANMF payload: the declared size no longer fits.
	err := walkAnimatedWebPFrames(context.Background(), src[:80], func(int, int, image.Image) error { return nil })
	if err == nil {
		t.Fatal("expected an error for a truncated animated webp")
	}
}

// TestFrameRateClamp pins the v1 5..30 fps window.
func TestFrameRateClamp(t *testing.T) {
	cases := map[int]int{0: 30, 10: 30, 20: 30, 40: 25, 100: 10, 1000: 5, 5000: 5}
	for delay, want := range cases {
		if got := frameRate(delay); got != want {
			t.Errorf("frameRate(%dms) = %d fps, want %d", delay, got, want)
		}
	}
}

// --- pure-Go still conversion ----------------------------------------------

// TestConvertStillPNGAndJPEG proves the animated WebP first frame converts, and
// that JPEG input round-trips through the still path.
func TestConvertStillPNGAndJPEG(t *testing.T) {
	src := readTestdata(t, "fixtures-animated.webp") // animated: first frame
	pngOut, err := Convert(context.Background(), src, FormatPNG)
	if err != nil {
		t.Fatalf("animated webp → png: %v", err)
	}
	if err := verifySignature(FormatPNG, pngOut); err != nil {
		t.Fatalf("png output signature: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(pngOut))
	if err != nil {
		t.Fatalf("decode png output: %v", err)
	}
	if format != "png" || cfg.Width != 100 || cfg.Height != 100 {
		t.Fatalf("png output = %s %dx%d, want png 100x100", format, cfg.Width, cfg.Height)
	}

	jpgOut, err := Convert(context.Background(), src, FormatJPEG)
	if err != nil {
		t.Fatalf("animated webp → jpeg: %v", err)
	}
	if err := verifySignature(FormatJPEG, jpgOut); err != nil {
		t.Fatalf("jpeg output signature: %v", err)
	}
	if _, format, err := image.DecodeConfig(bytes.NewReader(jpgOut)); err != nil || format != "jpeg" {
		t.Fatalf("jpeg output = %q (%v), want jpeg", format, err)
	}
}

// TestConvertStillFlattensAlphaOnWhite proves transparent pixels do not land
// on an arbitrary decoder backdrop when the target has no alpha channel.
func TestConvertStillFlattensAlphaOnWhite(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8)) // fully transparent
	var src bytes.Buffer
	if err := png.Encode(&src, img); err != nil {
		t.Fatal(err)
	}
	out, err := Convert(context.Background(), src.Bytes(), FormatJPEG)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := decoded.At(4, 4).RGBA()
	// JPEG is lossy, so allow a generous band around pure white.
	if r>>8 < 240 || g>>8 < 240 || b>>8 < 240 {
		t.Fatalf("transparent pixel became (%d,%d,%d), want near-white", r>>8, g>>8, b>>8)
	}
}

func TestConvertStillRejectsUndecodableInput(t *testing.T) {
	if _, err := Convert(context.Background(), []byte("not an image at all"), FormatPNG); err == nil {
		t.Fatal("expected an error for non-image input")
	}
}

// TestConvertRejectsOversizeAndOversizedDimensions pins the trust boundary.
func TestConvertRejectsOversizeAndOversizedDimensions(t *testing.T) {
	if _, err := Convert(context.Background(), nil, FormatPNG); err == nil {
		t.Fatal("expected an error for empty input")
	}
	huge := make([]byte, MaxConvertInputBytes+1)
	if _, err := Convert(context.Background(), huge, FormatPNG); err == nil {
		t.Fatal("expected an error for input over the byte cap")
	}
	// A header claiming an absurd canvas must be refused before decoding.
	wide := image.NewNRGBA(image.Rect(0, 0, maxConvertDimension+1, 1))
	var buf bytes.Buffer
	if err := png.Encode(&buf, wide); err != nil {
		t.Fatal(err)
	}
	if _, err := Convert(context.Background(), buf.Bytes(), FormatPNG); err == nil {
		t.Fatal("expected an error for dimensions over the pixel cap")
	}
}

func TestConvertRejectsUnknownFormat(t *testing.T) {
	if _, err := Convert(context.Background(), solidPNG(t, 2, 2), Format("avif")); err == nil {
		t.Fatal("expected an error for an unknown target format")
	}
}

// TestConvertAlphaAnimatedWebP exercises the ALPH/VP8X rebuild path: an
// animated WebP whose first frame carries an ALPH chunk must still decode, so
// the synthesized VP8X canvas matches the frame dimensions.
func TestConvertAlphaAnimatedWebP(t *testing.T) {
	r := requireFFmpeg(t)
	src := runFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "testsrc=size=64x64:rate=10:duration=1",
		"-vf", "format=rgba,geq=r='r(X,Y)':a='if(gt(X,32),255,0)'",
		"-c:v", "libwebp", "-loop", "0", "-f", "webp")
	if !isAnimatedWebP(src) {
		t.Fatal("generated fixture is not animated")
	}
	for _, target := range []Format{FormatPNG, FormatJPEG, FormatMP4} {
		out, err := Convert(context.Background(), src, target)
		if err != nil {
			t.Fatalf("alpha animated webp → %s: %v", target, err)
		}
		if err := verifySignature(target, out); err != nil {
			t.Fatal(err)
		}
	}
}

// --- real ffmpeg conversions ------------------------------------------------

func TestConvertAnimatedWebPToMP4(t *testing.T) {
	requireFFmpeg(t)
	requireFFprobe(t)
	out, err := Convert(context.Background(), readTestdata(t, "fixtures-animated.webp"), FormatMP4)
	if err != nil {
		t.Fatalf("animated webp → mp4: %v", err)
	}
	if err := verifySignature(FormatMP4, out); err != nil {
		t.Fatal(err)
	}
	// A frame-sequence encode must keep the source frame count, i.e. the demux
	// really produced a clip rather than a single still.
	if frames := probeFrameCount(t, out); frames < 2 {
		t.Fatalf("mp4 carries %d frames, want the full animated clip", frames)
	}
}

func TestConvertStillToMP4(t *testing.T) {
	requireFFmpeg(t)
	requireFFprobe(t)
	src := solidPNG(t, 64, 48)
	out, err := Convert(context.Background(), src, FormatMP4)
	if err != nil {
		t.Fatalf("png → mp4: %v", err)
	}
	if err := verifySignature(FormatMP4, out); err != nil {
		t.Fatalf("png → mp4: %v", err)
	}
}

func TestConvertVideoToMP3AndOpus(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	video := makeTestVideo(t, r)

	mp3, err := Convert(context.Background(), video, FormatMP3)
	if err != nil {
		t.Fatalf("video → mp3: %v", err)
	}
	if err := verifySignature(FormatMP3, mp3); err != nil {
		t.Fatalf("mp3 output: %v", err)
	}

	ogg, err := Convert(context.Background(), video, FormatOpus)
	if err != nil {
		t.Fatalf("video → opus: %v", err)
	}
	if err := verifySignature(FormatOpus, ogg); err != nil {
		t.Fatalf("opus output: %v", err)
	}
	// The VN path must really be Opus, not MP3 renamed: OGG containers label
	// the codec in their first page.
	if !bytes.Contains(ogg, []byte("OpusHead")) {
		t.Fatal("ogg output carries no OpusHead header (not a real Opus stream)")
	}
	if bytes.Contains(ogg, []byte("ID3")) {
		t.Fatal("opus output carries an MP3 ID3 tag")
	}
}

// TestConvertVideoToMP4KeepsAudio proves the video path does not silently
// drop the audio track (v1 sent the source through unchanged).
func TestConvertVideoToMP4KeepsAudio(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	video := makeTestVideo(t, r)
	out, err := Convert(context.Background(), video, FormatMP4)
	if err != nil {
		t.Fatalf("video → mp4: %v", err)
	}
	if err := verifySignature(FormatMP4, out); err != nil {
		t.Fatal(err)
	}
	if !probeHasAudio(t, out) {
		t.Fatal("mp4 output lost the source audio track")
	}
}

// TestConvertVideoWithoutAudioSucceeds proves the optional-audio mapping does
// not fail on a silent source.
func TestConvertVideoWithoutAudioSucceeds(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	silent := runFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-an", "-f", "mp4")
	out, err := Convert(context.Background(), silent, FormatMP4)
	if err != nil {
		t.Fatalf("silent video → mp4: %v", err)
	}
	if err := verifySignature(FormatMP4, out); err != nil {
		t.Fatal(err)
	}
	if probeHasAudio(t, out) {
		t.Fatal("silent input produced an audio track")
	}
}

// TestConvertAudioWithoutAudioStreamFailsLoudly proves a video-only source
// cannot be passed off as converted audio.
func TestConvertAudioWithoutAudioStreamFailsLoudly(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	silent := runFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-an", "-f", "mp4")
	if _, err := Convert(context.Background(), silent, FormatMP3); err == nil {
		t.Fatal("expected an error converting a video with no audio stream")
	}
}

// TestConvertRejectsCanceledContext proves cancellation is reported via
// context.Canceled before any work happens, and that a canceled context does
// not silently succeed.
func TestConvertRejectsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Convert(ctx, solidPNG(t, 2, 2), FormatPNG); err == nil {
		t.Fatal("expected an error for a canceled context")
	} else if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled still conversion error = %v, want context.Canceled", err)
	}
}

// TestConvertStillBoundsEncoderOutput proves the encoder stops at the output
// cap while writing, instead of buffering an unbounded result first.
func TestConvertStillBoundsEncoderOutput(t *testing.T) {
	// A large-ish noise image whose PNG would exceed a tiny cap.
	img := image.NewNRGBA(image.Rect(0, 0, 256, 256))
	seed := uint32(12345)
	for y := 0; y < 256; y++ {
		for x := 0; x < 256; x++ {
			seed = seed*1664525 + 1013904223
			img.Set(x, y, color.NRGBA{R: byte(seed >> 16), G: byte(seed >> 8), B: byte(seed), A: 255})
		}
	}
	var src bytes.Buffer
	if err := png.Encode(&src, img); err != nil {
		t.Fatal(err)
	}
	w := &limitWriter{limit: 64}
	if err := png.Encode(w, img); err == nil {
		t.Fatal("expected errOutputCap when the encode exceeds the limit")
	} else if !errors.Is(err, errOutputCap) {
		t.Fatalf("limitWriter encode error = %v, want errOutputCap", err)
	}
	if w.buf.Len() > 64 {
		t.Fatalf("limitWriter buffered %d bytes, want <= 64", w.buf.Len())
	}
}

// TestValidateSourceBounds pins the fail-closed duration/pixel/type/playlist
// preflight: anything the probe could not prove is refused.
func TestValidateSourceBounds(t *testing.T) {
	cases := []struct {
		name string
		info sourceMetadata
		kind sourceKind
		ok   bool
	}{
		{"short video", sourceMetadata{DurationSec: 12, HasDuration: true, HasVideo: true, Width: 640, Height: 360, FormatName: "mov,mp4,m4a,3gp,3g2,mj2"}, sourceVideo, true},
		{"still video no duration", sourceMetadata{HasVideo: true, Width: 640, Height: 360, FormatName: "png_pipe"}, sourceVideo, true},
		{"over duration", sourceMetadata{DurationSec: MaxConvertSeconds + 1, HasDuration: true, HasVideo: true, Width: 640, Height: 480}, sourceVideo, false},
		{"over width", sourceMetadata{DurationSec: 5, HasDuration: true, HasVideo: true, Width: maxConvertVideoDimension + 1, Height: 10}, sourceVideo, false},
		{"over height", sourceMetadata{DurationSec: 5, HasDuration: true, HasVideo: true, Width: 10, Height: maxConvertVideoDimension + 1}, sourceVideo, false},
		{"video with no video stream", sourceMetadata{DurationSec: 5, HasDuration: true, HasAudio: true}, sourceVideo, false},
		{"video with no dimensions", sourceMetadata{DurationSec: 5, HasDuration: true, HasVideo: true}, sourceVideo, false},
		{"audio ok", sourceMetadata{DurationSec: 5, HasDuration: true, HasVideo: true, HasAudio: true, Width: 64, Height: 48}, sourceAudio, true},
		{"audio with no audio stream", sourceMetadata{DurationSec: 5, HasDuration: true, HasVideo: true, Width: 64, Height: 48}, sourceAudio, false},
		{"no duration proven", sourceMetadata{HasVideo: true, Width: 64, Height: 48, FormatName: "matroska,webm"}, sourceVideo, false},
		{"hls playlist", sourceMetadata{DurationSec: 5, HasDuration: true, HasVideo: true, Width: 64, Height: 48, FormatName: "hls"}, sourceVideo, false},
		{"concat playlist", sourceMetadata{DurationSec: 5, HasDuration: true, HasVideo: true, Width: 64, Height: 48, FormatName: "concat"}, sourceVideo, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateSource(tc.info, tc.kind)
			if tc.ok && err != nil {
				t.Fatalf("validateSource(%+v) = %v, want ok", tc.info, err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("validateSource(%+v) = nil, want an error", tc.info)
			}
		})
	}
}

// TestParseProbeJSON parses the ffprobe JSON, keeping the widest stream and the
// longest duration, and treating "N/A" as absent (not zero-success).
func TestParseProbeJSON(t *testing.T) {
	out := []byte(`{"streams":[
		{"codec_type":"video","width":320,"height":240,"duration":"2.000000"},
		{"codec_type":"video","width":1920,"height":1080},
		{"codec_type":"audio","duration":"3.000000"}],
		"format":{"duration":"2.500000","format_name":"mov,mp4,m4a"}}`)
	got, err := parseProbe(out)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasDuration || got.DurationSec != 3 || got.Width != 1920 || got.Height != 1080 ||
		!got.HasVideo || !got.HasAudio || got.FormatName != "mov,mp4,m4a" {
		t.Fatalf("parseProbe = %+v, want widest stream and longest duration", got)
	}

	na, err := parseProbe([]byte(`{"streams":[{"codec_type":"video","width":32,"height":24,"duration":"N/A"}],"format":{"duration":"N/A","format_name":"png_pipe"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if na.HasDuration {
		t.Fatal("N/A duration must not be treated as a proven duration")
	}
	if !na.HasVideo || na.Width != 32 || na.FormatName != "png_pipe" {
		t.Fatalf("parseProbe = %+v, want the still-image view", na)
	}

	if _, err := parseProbe([]byte("not json")); err == nil {
		t.Fatal("expected an error for malformed probe output")
	}
}

// TestParseProbeSecondsKinds pins the duration parser's reject cases.
func TestParseProbeSecondsKinds(t *testing.T) {
	for _, ok := range []string{"1", "2.5", "0.001"} {
		if _, got := parseProbeSeconds(ok); !got {
			t.Errorf("parseProbeSeconds(%q) = not ok, want ok", ok)
		}
	}
	for _, bad := range []string{"", "N/A", "0", "-1", "abc"} {
		if _, got := parseProbeSeconds(bad); got {
			t.Errorf("parseProbeSeconds(%q) = ok, want rejected", bad)
		}
	}
}

// TestReadBoundedFile proves the read is size-checked and refuses a file that
// grows past the cap between stat and read.
func TestReadBoundedFile(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "small.bin")
	if err := os.WriteFile(small, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readBoundedFile(small, 16)
	if err != nil || string(got) != "hello" {
		t.Fatalf("readBoundedFile = %q, %v, want %q", got, err, "hello")
	}
	if _, err := readBoundedFile(small, 4); err == nil {
		t.Fatal("expected an error for a file over the cap")
	}
	if _, err := readBoundedFile(filepath.Join(dir, "missing.bin"), 16); err == nil {
		t.Fatal("expected an error for a missing file")
	}
	empty := filepath.Join(dir, "empty.bin")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readBoundedFile(empty, 16); err == nil {
		t.Fatal("expected an error for a zero-byte output")
	}
}

// TestProbeUnavailableFailsTruthfully proves a video conversion fails loudly
// (rather than claiming success on an unmeasured source) when ffprobe cannot
// be found.
func TestProbeUnavailableFailsTruthfully(t *testing.T) {
	r := requireFFmpeg(t)
	video := makeTestVideo(t, r)
	t.Setenv("FFPROBE_BINARY", "definitely-not-a-real-ffprobe-binary")
	_, err := Convert(context.Background(), video, FormatMP4)
	if err == nil {
		t.Fatal("expected an error (not misleading success) when ffprobe is unavailable")
	}
	if !errors.Is(err, errProbeUnavailable) {
		t.Fatalf("err = %v, want errProbeUnavailable", err)
	}
}

// TestConvertVideoOverDurationRejected proves a real over-long clip is refused
// before the transcode (so -t never silently truncates it).
func TestConvertVideoOverDurationRejected(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	long := runFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "color=c=black:s=64x48:r=1:d=601",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-an", "-f", "mp4")
	if _, err := Convert(context.Background(), long, FormatMP4); err == nil {
		t.Fatal("expected an error for a clip over the duration cap")
	}
}

// TestWalkAnimatedWebPRejectsMismatchedFrame proves a frame whose pixels do not
// match the size in its header is refused.
func TestWalkAnimatedWebPRejectsMismatchedFrame(t *testing.T) {
	requireFFmpeg(t)
	src := readTestdata(t, "fixtures-animated.webp")
	mutated := withPartialSecondFrame(t, src, 50, 100)
	err := walkAnimatedWebPFrames(context.Background(), mutated, func(int, int, image.Image) error { return nil })
	if err == nil {
		t.Fatal("expected an error for a mismatched animated frame")
	}
	if !strings.Contains(err.Error(), "header says") {
		t.Fatalf("error = %v, want a size mismatch", err)
	}
}

// withPartialSecondFrame rewrites the 2nd ANMF width-1 field to (w-1) and pads
// the frame payload, so the frame stays parseable but no longer matches the
// VP8X canvas.
func withPartialSecondFrame(t *testing.T, src []byte, frameW, canvasW int) []byte {
	t.Helper()
	out := append([]byte(nil), src...)
	off := 12
	seen := 0
	for off+8 <= len(out) {
		fourcc := string(out[off : off+4])
		size := int(binary.LittleEndian.Uint32(out[off+4 : off+8]))
		start := off + 8
		if start+size > len(out) {
			break
		}
		if fourcc == "ANMF" {
			seen++
			if seen == 2 {
				writeUint24(out[start+6:start+9], frameW-1)
				return out
			}
		}
		off = start + size + (size & 1)
	}
	t.Fatal("fixture has no second ANMF frame to rewrite")
	return nil
}

// TestParseProbeVideoCodecs pins the codec fields the normalization fast path
// depends on: the first video stream wins, and every audio codec is kept.
func TestParseProbeVideoCodecs(t *testing.T) {
	out := []byte(`{"streams":[
		{"codec_type":"video","codec_name":"vp9","pix_fmt":"yuv420p","width":720,"height":900,"duration":"2.4"},
		{"codec_type":"video","codec_name":"h264","pix_fmt":"yuv444p","width":320,"height":240},
		{"codec_type":"audio","codec_name":"opus","duration":"2.4"},
		{"codec_type":"audio","codec_name":"aac"}],
		"format":{"duration":"2.4","format_name":"mov,mp4,m4a"}}`)
	got, err := parseProbe(out)
	if err != nil {
		t.Fatal(err)
	}
	if got.VideoCodec != "vp9" || got.PixelFormat != "yuv420p" || got.Width != 720 || got.Height != 900 {
		t.Fatalf("parseProbe video = %q/%q %dx%d, want first stream vp9/yuv420p 720x900",
			got.VideoCodec, got.PixelFormat, got.Width, got.Height)
	}
	if len(got.AudioCodecs) != 2 || got.AudioCodecs[0] != "opus" || got.AudioCodecs[1] != "aac" {
		t.Fatalf("parseProbe audio codecs = %v, want [opus aac]", got.AudioCodecs)
	}
	// A probe without codec fields must leave them empty rather than guess.
	bare, err := parseProbe([]byte(`{"streams":[{"codec_type":"video","width":32,"height":24}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if bare.VideoCodec != "" || bare.PixelFormat != "" || len(bare.AudioCodecs) != 0 {
		t.Fatalf("parseProbe without codec fields = %+v, want empty codec info", bare)
	}
}

// TestWhatsAppVideoCompatible pins the pass-through predicate, including the
// fail-closed cases (missing codec, non-AAC audio, wrong pix_fmt).
func TestWhatsAppVideoCompatible(t *testing.T) {
	cases := []struct {
		name string
		info sourceMetadata
		want bool
	}{
		{"h264 yuv420p no audio", sourceMetadata{HasVideo: true, VideoCodec: "h264", PixelFormat: "yuv420p"}, true},
		{"h264 yuv420p aac", sourceMetadata{HasVideo: true, VideoCodec: "h264", PixelFormat: "yuv420p", HasAudio: true, AudioCodecs: []string{"aac"}}, true},
		{"h264 yuv420p mixed aac", sourceMetadata{HasVideo: true, VideoCodec: "h264", PixelFormat: "yuv420p", HasAudio: true, AudioCodecs: []string{"aac", "opus"}}, false},
		{"h264 with audio missing codec", sourceMetadata{HasVideo: true, VideoCodec: "h264", PixelFormat: "yuv420p", HasAudio: true, AudioCodecs: []string{""}}, false},
		{"vp9", sourceMetadata{HasVideo: true, VideoCodec: "vp9", PixelFormat: "yuv420p"}, false},
		{"hevc", sourceMetadata{HasVideo: true, VideoCodec: "hevc", PixelFormat: "yuv420p"}, false},
		{"av1", sourceMetadata{HasVideo: true, VideoCodec: "av1", PixelFormat: "yuv420p"}, false},
		{"h264 yuv444p", sourceMetadata{HasVideo: true, VideoCodec: "h264", PixelFormat: "yuv444p"}, false},
		{"h264 missing pix_fmt", sourceMetadata{HasVideo: true, VideoCodec: "h264"}, false},
		{"missing codec", sourceMetadata{HasVideo: true, PixelFormat: "yuv420p"}, false},
		{"no video", sourceMetadata{HasAudio: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := whatsAppVideoCompatible(tc.info); got != tc.want {
				t.Fatalf("whatsAppVideoCompatible(%+v) = %v, want %v", tc.info, got, tc.want)
			}
		})
	}
}

// TestNormalizeVideoForWhatsAppConvertsNonMP4 proves H.264/AAC in another
// container is still transcoded: callers label the result video/mp4, and
// ffprobe reports QuickTime MOV under the same format_name as MP4.
func TestNormalizeVideoForWhatsAppConvertsNonMP4(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	args := []string{
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest",
	}
	for _, container := range []string{"matroska", "mov"} {
		t.Run(container, func(t *testing.T) {
			src := runFFmpegForTest(t, r, append(args, "-f", container)...)
			out, err := NormalizeVideoForWhatsApp(context.Background(), src)
			if err != nil {
				t.Fatalf("normalize %s: %v", container, err)
			}
			if bytes.Equal(out, src) {
				t.Fatalf("%s source was passed through unchanged", container)
			}
			if err := verifySignature(FormatMP4, out); err != nil {
				t.Fatal(err)
			}
			streams := probeStreamSummary(t, out)
			if !strings.Contains(streams, "h264") || !strings.Contains(streams, "aac") {
				t.Fatalf("%s normalized streams = %q, want h264 video + aac audio", container, streams)
			}
			decodeFully(t, out)
		})
	}
}

// TestNormalizeVideoForWhatsAppKeepsCompatible proves a compatible source is
// returned byte-for-byte instead of being needlessly re-encoded.
func TestNormalizeVideoForWhatsAppKeepsCompatible(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	for _, tc := range []struct {
		name  string
		video []byte
	}{
		{"h264 with aac", makeTestVideo(t, r)},
		{"silent h264", runFFmpegForTest(t, r,
			"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
			"-c:v", "libx264", "-pix_fmt", "yuv420p", "-an", "-f", "mp4")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := NormalizeVideoForWhatsApp(context.Background(), tc.video)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out, tc.video) {
				t.Fatal("compatible video was re-encoded instead of preserved")
			}
		})
	}
}

// TestNormalizeVideoForWhatsAppConvertsIncompatible proves a VP9 source is
// normalized to H.264/yuv420p+AAC and the result fully decodes.
func TestNormalizeVideoForWhatsAppConvertsIncompatible(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	vp9 := optionalFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libvpx-vp9", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", "-f", "mp4")
	out, err := NormalizeVideoForWhatsApp(context.Background(), vp9)
	if err != nil {
		t.Fatalf("normalize vp9: %v", err)
	}
	if err := verifySignature(FormatMP4, out); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(out, vp9) {
		t.Fatal("VP9 source was passed through unchanged")
	}
	streams := probeStreamSummary(t, out)
	if !strings.Contains(streams, "h264") || !strings.Contains(streams, "yuv420p") {
		t.Fatalf("normalized streams = %q, want video h264 yuv420p", streams)
	}
	if !strings.Contains(streams, "aac") {
		t.Fatalf("normalized streams = %q, want audio aac", streams)
	}
	decodeFully(t, out)
}

func TestNormalizeVideoForWhatsAppRejectsBadInput(t *testing.T) {
	if _, err := NormalizeVideoForWhatsApp(context.Background(), nil); err == nil {
		t.Fatal("expected an error for empty input")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NormalizeVideoForWhatsApp(ctx, []byte("x")); err == nil {
		t.Fatal("expected an error for a canceled context")
	} else if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled normalization error = %v, want context.Canceled", err)
	}
	oversize := make([]byte, MaxNormalizeInputBytes+1)
	if _, err := NormalizeVideoForWhatsApp(context.Background(), oversize); err == nil {
		t.Fatal("expected an error for input over the normalization probe cap")
	}
}

// --- helpers ---------------------------------------------------------------

// runFFmpegForTest generates one fixture with the real binary and returns its
// bytes; a generation failure is a hard test failure (the binary was already
// proven available).
func runFFmpegForTest(t testing.TB, r *Runner, args ...string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "fixture.bin")
	argv := append([]string{"-hide_banner", "-nostdin", "-y", "-loglevel", "error"}, args...)
	argv = append(argv, out)
	cmd := exec.Command(r.Bin, argv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("generate fixture: %v: %s", err, stderr.String())
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return b
}

// optionalFFmpegForTest generates a fixture and skips only when the host's
// ffmpeg genuinely lacks the requested encoder. Any other generation failure
// is a real bug and fails the test instead of hiding behind a skip.
func optionalFFmpegForTest(t *testing.T, r *Runner, args ...string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "fixture.bin")
	argv := append([]string{"-hide_banner", "-nostdin", "-y", "-loglevel", "error"}, args...)
	argv = append(argv, out)
	cmd := exec.Command(r.Bin, argv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := stderr.String()
		missingEncoder := strings.Contains(msg, "Unknown encoder") ||
			(strings.Contains(msg, "Encoder (codec ") && strings.Contains(msg, "not found"))
		if missingEncoder {
			t.Skipf("SKIP (host ffmpeg lacks the fixture encoder): %v: %s", err, msg)
		}
		t.Fatalf("generate fixture: %v: %s", err, msg)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return b
}

// probeStreamSummary returns ffprobe's per-stream "type,codec,pix_fmt" lines.
func probeStreamSummary(t *testing.T, media []byte) string {
	t.Helper()
	out := writeTempMedia(t, media)
	argv := []string{"-hide_banner", "-loglevel", "error",
		"-show_entries", "stream=codec_type,codec_name,pix_fmt", "-of", "csv=p=0", out}
	cmd := exec.Command(ffprobeBin(), argv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffprobe streams: %v: %s", err, stderr.String())
	}
	return stdout.String()
}

// decodeFully decodes every packet and fails on a corrupt container/stream.
func decodeFully(t *testing.T, media []byte) {
	t.Helper()
	out := writeTempMedia(t, media)
	cmd := exec.Command(NewRunner().Bin, "-hide_banner", "-v", "error", "-i", out, "-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("full decode failed: %v: %s", err, stderr.String())
	}
	if strings.TrimSpace(stderr.String()) != "" {
		t.Fatalf("full decode reported errors: %s", stderr.String())
	}
}

// makeTestVideo renders a 1s clip carrying both a video and an audio stream.
func makeTestVideo(t *testing.T, r *Runner) []byte {
	t.Helper()
	return runFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", "-f", "mp4")
}

// probeFrameCount counts decoded video frames with ffprobe.
func probeFrameCount(t *testing.T, media []byte) int {
	t.Helper()
	out := writeTempMedia(t, media)
	argv := []string{"-hide_banner", "-loglevel", "error", "-count_frames",
		"-select_streams", "v:0", "-show_entries", "stream=nb_read_frames", "-of", "csv=p=0", out}
	cmd := exec.Command(ffprobeBin(), argv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("ffprobe frames: %v: %s", err, stderr.String())
	}
	n := 0
	for _, f := range strings.Fields(string(raw)) {
		if v, err := strconv.Atoi(strings.TrimSpace(f)); err == nil {
			n = v
			break
		}
	}
	return n
}

// probeHasAudio reports whether the media carries at least one audio stream.
func probeHasAudio(t *testing.T, media []byte) bool {
	t.Helper()
	out := writeTempMedia(t, media)
	argv := []string{"-hide_banner", "-loglevel", "error",
		"-select_streams", "a", "-show_entries", "stream=codec_type", "-of", "csv=p=0", out}
	cmd := exec.Command(ffprobeBin(), argv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffprobe streams: %v: %s", err, stderr.String())
	}
	return strings.Contains(stdout.String(), "audio")
}

func writeTempMedia(t *testing.T, media []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "media.bin")
	if err := os.WriteFile(path, media, 0o600); err != nil {
		t.Fatalf("write temp media: %v", err)
	}
	return path
}

// ffprobeBin resolves the ffprobe binary shipped beside ffmpeg.
func ffprobeBin() string {
	if v := os.Getenv("FFPROBE_BINARY"); v != "" {
		return v
	}
	return "ffprobe"
}

// An oversized still must come back as a valid JPEG under the requested cap.
func TestCompressImageToFit(t *testing.T) {
	r := requireFFmpeg(t)
	path := filepath.Join(t.TempDir(), "big.jpg")
	argv := []string{
		"-hide_banner", "-nostdin", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=1600x1600:rate=1",
		"-frames:v", "1", "-q:v", "2", path,
	}
	if out, err := exec.Command(r.Bin, argv...).CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v: %s", err, out)
	}
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(len(src) / 4)
	if limit <= 0 {
		t.Fatal("fixture too small")
	}
	got, err := CompressImageToFit(context.Background(), src, limit)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(got)) > limit {
		t.Fatalf("compressed image is %d bytes, over the %d cap", len(got), limit)
	}
	if err := verifySignature(FormatJPEG, got); err != nil {
		t.Fatalf("compressed image is not JPEG: %v", err)
	}
}

// TestConvertWatchdogTracksProgress pins the stall detector: a fake encoder
// that never reports progress is canceled, while one that keeps reporting
// out_time runs past the no-progress window and finishes.
func TestConvertWatchdogTracksProgress(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake ffmpeg")
	}
	old := convertNoProgressTimeout
	convertNoProgressTimeout = 300 * time.Millisecond
	t.Cleanup(func() { convertNoProgressTimeout = old })

	writeScript := func(t *testing.T, body string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "fake-ffmpeg")
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("stall", func(t *testing.T) {
		t.Setenv("FFMPEG_BINARY", writeScript(t, "printf 'out_time_us=0\\n'\nsleep 5\n"))
		start := time.Now()
		_, err := transcode(context.Background(), []byte("x"), nil, []string{"-f", "mp4"})
		if err == nil || !strings.Contains(err.Error(), "stalled") {
			t.Fatalf("err = %v, want stalled", err)
		}
		if time.Since(start) > 5*time.Second {
			t.Fatal("watchdog did not cancel promptly")
		}
	})

	t.Run("progress", func(t *testing.T) {
		t.Setenv("FFMPEG_BINARY", writeScript(t,
			"i=0\nwhile [ $i -lt 10 ]; do printf 'out_time_us=%s\\n' \"$i\"; i=$((i+1)); sleep 0.05; done\nfor a in \"$@\"; do last=\"$a\"; done\nprintf payload > \"$last\"\n"))
		out, err := transcode(context.Background(), []byte("x"), nil, []string{"-f", "mp4"})
		if err != nil {
			t.Fatalf("progress-emitting fake ffmpeg: %v", err)
		}
		if string(out) != "payload" {
			t.Fatalf("out = %q", out)
		}
	})
}

// transcode stages src into a private temp dir and runs one ffmpeg pass.
// inArgs are pre-input flags; outArgs already carry the explicit -f muxer.
func transcode(ctx context.Context, src []byte, inArgs, outArgs []string) ([]byte, error) {
	dir, inPath, err := stageSource(ctx, "rhinzero-conv-", src)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	return runConvert(ctx, dir, inPath, inArgs, outArgs)
}

// animatedFrame is one ANMF chunk of a hand-built clip.
type animatedFrame struct {
	at    image.Point
	img   image.Image
	flags byte
}

// buildAnimatedWebP writes a lossless clip whose frames may cover only part of
// the canvas, the way libwebp stores stickers.
func buildAnimatedWebP(t testing.TB, w, h int, frames []animatedFrame) []byte {
	t.Helper()
	chunk := func(fourcc string, payload []byte) []byte {
		out := binary.LittleEndian.AppendUint32([]byte(fourcc), uint32(len(payload)))
		out = append(out, payload...)
		if len(payload)&1 == 1 {
			out = append(out, 0)
		}
		return out
	}
	vp8x := make([]byte, 10)
	vp8x[0] = 0x12 // alpha + animation
	writeUint24(vp8x[4:7], w-1)
	writeUint24(vp8x[7:10], h-1)
	body := append(chunk("VP8X", vp8x), chunk("ANIM", make([]byte, 6))...)
	for _, f := range frames {
		var still bytes.Buffer
		if err := nativewebp.Encode(&still, f.img, nil); err != nil {
			t.Fatal(err)
		}
		head := make([]byte, 16)
		writeUint24(head[0:3], f.at.X/2)
		writeUint24(head[3:6], f.at.Y/2)
		writeUint24(head[6:9], f.img.Bounds().Dx()-1)
		writeUint24(head[9:12], f.img.Bounds().Dy()-1)
		writeUint24(head[12:15], 100)
		head[15] = f.flags
		body = append(body, chunk("ANMF", append(head, still.Bytes()[12:]...))...)
	}
	out := binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(4+len(body)))
	return append(append(out, "WEBP"...), body...)
}

func solidFrame(w, h int, c color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	return img
}

// TestWalkAnimatedWebPComposesPartialFrames covers stickers whose later frames
// store only the changed area: blend, no-blend and dispose-to-background.
func TestWalkAnimatedWebPComposesPartialFrames(t *testing.T) {
	red, blue, clearPx := color.NRGBA{R: 255, A: 255}, color.NRGBA{B: 255, A: 255}, color.NRGBA{}
	src := buildAnimatedWebP(t, 8, 8, []animatedFrame{
		{img: solidFrame(8, 8, red)},
		{at: image.Pt(4, 4), img: solidFrame(4, 4, blue)},              // drawn over red
		{at: image.Pt(0, 0), img: solidFrame(4, 4, clearPx)},           // blended: changes nothing
		{at: image.Pt(0, 0), img: solidFrame(4, 4, clearPx), flags: 2}, // no blend: punches a hole
		{at: image.Pt(4, 4), img: solidFrame(4, 4, red), flags: 1},     // shown, then cleared
		{at: image.Pt(0, 0), img: solidFrame(2, 2, blue)},
	})
	want := []struct{ topLeft, bottomRight color.NRGBA }{
		{red, red}, {red, blue}, {red, blue}, {clearPx, blue}, {clearPx, red}, {blue, clearPx},
	}
	n := 0
	if err := walkAnimatedWebPFrames(context.Background(), src, func(i, _ int, frame image.Image) error {
		if frame.Bounds() != image.Rect(0, 0, 8, 8) {
			t.Fatalf("frame %d bounds = %v, want the whole canvas", i, frame.Bounds())
		}
		tl := color.NRGBAModel.Convert(frame.At(0, 0))
		br := color.NRGBAModel.Convert(frame.At(7, 7))
		if tl != want[i].topLeft || br != want[i].bottomRight {
			t.Errorf("frame %d = %v / %v, want %v / %v", i, tl, br, want[i].topLeft, want[i].bottomRight)
		}
		n++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n != len(want) {
		t.Fatalf("frames = %d, want %d", n, len(want))
	}

	outside := buildAnimatedWebP(t, 8, 8, []animatedFrame{{at: image.Pt(6, 6), img: solidFrame(4, 4, red)}})
	if err := walkAnimatedWebPFrames(context.Background(), outside, func(int, int, image.Image) error { return nil }); err == nil {
		t.Fatal("a frame outside the canvas was accepted")
	}
	huge := buildAnimatedWebP(t, maxConvertDimension+2, 8, []animatedFrame{{img: solidFrame(8, 8, red)}})
	if err := walkAnimatedWebPFrames(context.Background(), huge, func(int, int, image.Image) error { return nil }); err == nil {
		t.Fatal("a canvas over the pixel cap was accepted")
	}
}

// TestConvertStillPNGKeepsEightBits proves a lossy sticker becomes an 8-bit PNG
// whose pixels match the decoder's to within rounding.
func TestConvertStillPNGKeepsEightBits(t *testing.T) {
	r := requireFFmpeg(t)
	for _, pix := range []string{"yuv420p", "yuva420p"} {
		src := runFFmpegForTest(t, r, "-f", "lavfi", "-i", "mandelbrot=size=64x64", "-frames:v", "1",
			"-pix_fmt", pix, "-c:v", "libwebp", "-q:v", "75", "-f", "webp")
		want, err := decodeStill(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		out, err := convertStill(context.Background(), src, FormatPNG)
		if err != nil {
			t.Fatal(err)
		}
		if depth := out[24]; depth != 8 {
			t.Errorf("%s: PNG bit depth = %d, want 8", pix, depth)
		}
		got, err := png.Decode(bytes.NewReader(out))
		if err != nil {
			t.Fatal(err)
		}
		for i := range 64 * 64 {
			r1, g1, b1, a1 := want.At(i%64, i/64).RGBA()
			r2, g2, b2, a2 := got.At(i%64, i/64).RGBA()
			for _, d := range []int{int(r1) - int(r2), int(g1) - int(g2), int(b1) - int(b2), int(a1) - int(a2)} {
				if d > 257 || d < -257 {
					t.Fatalf("%s: pixel %d differs by %d/65535", pix, i, d)
				}
			}
		}
	}
}

// BenchmarkConvertStillPNG is .toimg on an ordinary lossy sticker.
func BenchmarkConvertStillPNG(b *testing.B) {
	src := runFFmpegForTest(b, requireFFmpeg(b),
		"-f", "lavfi", "-i", "mandelbrot=size=512x512", "-frames:v", "1", "-c:v", "libwebp", "-q:v", "75", "-f", "webp")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := convertStill(context.Background(), src, FormatPNG); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAnimatedWebPFrames(b *testing.B) {
	r := requireFFmpeg(b)
	src := runFFmpegForTest(b, r,
		"-f", "lavfi", "-i", "mandelbrot=size=512x512:rate=10", "-frames:v", "10",
		"-c:v", "libwebp", "-q:v", "75", "-loop", "0", "-f", "webp")
	dir := b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if n, _, err := writeAnimatedWebPFrames(context.Background(), src, dir); err != nil || n != 10 {
			b.Fatal(n, err)
		}
	}
}
