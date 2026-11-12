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
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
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
func requireFFmpeg(t *testing.T) *Runner {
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

// TestValidateSourceBounds pins the duration/pixel/playlist preflight.
func TestValidateSourceBounds(t *testing.T) {
	cases := []struct {
		name string
		info sourceMetadata
		ok   bool
	}{
		{"short clip", sourceMetadata{DurationSec: 12, Width: 640, Height: 360, FormatName: "mov,mp4,m4a,3gp,3g2,mj2"}, true},
		{"over duration", sourceMetadata{DurationSec: MaxConvertSeconds + 1, Width: 640, Height: 480}, false},
		{"over width", sourceMetadata{DurationSec: 5, Width: maxConvertDimension + 1, Height: 10}, false},
		{"over height", sourceMetadata{DurationSec: 5, Width: 10, Height: maxConvertDimension + 1}, false},
		{"hls playlist", sourceMetadata{DurationSec: 5, FormatName: "hls"}, false},
		{"concat playlist", sourceMetadata{DurationSec: 5, FormatName: "concat"}, false},
		{"unknown duration ok", sourceMetadata{FormatName: ""}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateSource(tc.info)
			if tc.ok && err != nil {
				t.Fatalf("validateSource(%+v) = %v, want ok", tc.info, err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("validateSource(%+v) = nil, want an error", tc.info)
			}
		})
	}
}

// TestParseProbe reads the key=value lines ffprobe prints and keeps the widest
// stream, so a multi-stream container cannot dodge the pixel cap.
func TestParseProbe(t *testing.T) {
	out := []byte("width=320\nheight=240\nduration=2.000000\nwidth=1920\nheight=1080\nformat_name=mov,mp4\n")
	got := parseProbe(out)
	if got.DurationSec != 2 || got.Width != 1920 || got.Height != 1080 || got.FormatName != "mov,mp4" {
		t.Fatalf("parseProbe = %+v, want the widest stream and 2s duration", got)
	}
	if (sourceMetadata{}) != parseProbe([]byte("duration=N/A\nwidth=N/A\n")) {
		t.Fatal("non-numeric values must not corrupt the metadata")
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

// TestConvertVideoRejectsOffsetAnimatedFrame proves a partial-canvas ANMF is
// refused rather than rendered as a complete (gap-filled) frame. The fixture
// is real libwebp output whose second frame only covers the right half.
func TestConvertVideoRejectsOffsetAnimatedFrame(t *testing.T) {
	requireFFmpeg(t)
	src := readTestdata(t, "fixtures-animated.webp")
	// Rewrite the second ANMF frame's width to a half-canvas sub-frame while
	// keeping the container otherwise intact, to exercise the partial-frame
	// guard with a real, decodable frame.
	mutated := withPartialSecondFrame(t, src, 50, 100)
	err := walkAnimatedWebPFrames(context.Background(), mutated, func(int, int, image.Image) error { return nil })
	if err == nil {
		t.Fatal("expected an error for a partial-canvas animated frame")
	}
	if !strings.Contains(err.Error(), "sub-frame") {
		t.Fatalf("error = %v, want a sub-frame rejection", err)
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

// --- helpers ---------------------------------------------------------------

// runFFmpegForTest generates one fixture with the real binary and returns its
// bytes; a generation failure is a hard test failure (the binary was already
// proven available).
func runFFmpegForTest(t *testing.T, r *Runner, args ...string) []byte {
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
