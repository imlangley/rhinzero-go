package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"image"
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// burikArgValue returns the value immediately after key, if present.
func burikArgValue(args []string, key string) (string, bool) {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == key {
			return args[i+1], true
		}
	}
	return "", false
}

// burikArgsContainPair reports whether key/value appear adjacently.
func burikArgsContainPair(args []string, key, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == key && args[i+1] == value {
			return true
		}
	}
	return false
}

// burikProbeCSV runs ffprobe with csv output for the requested entries.
func burikProbeCSV(t *testing.T, media []byte, entries string) string {
	t.Helper()
	requireFFprobe(t)
	path := writeTempMedia(t, media)
	argv := []string{"-hide_banner", "-loglevel", "error",
		"-show_entries", entries, "-of", "csv=p=0", path}
	cmd := exec.Command(ffprobeBin(), argv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffprobe %s: %v: %s", entries, err, stderr.String())
	}
	return strings.TrimSpace(stdout.String())
}

func burikProbeDuration(t *testing.T, media []byte) float64 {
	t.Helper()
	raw := burikProbeCSV(t, media, "format=duration")
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		t.Fatalf("parse duration %q: %v", raw, err)
	}
	return value
}

func burikProbeAudio(t *testing.T, media []byte) string {
	t.Helper()
	return burikProbeCSV(t, media, "stream=codec_type,codec_name,sample_rate,channels")
}

func burikJPEGConfig(t *testing.T, media []byte) image.Config {
	t.Helper()
	cfg, format, err := image.DecodeConfig(bytes.NewReader(media))
	if err != nil {
		t.Fatalf("decode jpeg config: %v", err)
	}
	if format != "jpeg" {
		t.Fatalf("output format = %q, want jpeg", format)
	}
	return cfg
}

// requireBurikIntegration keeps the default unit suite free of real FFmpeg
// processes. Parent's native gate sets BURIK_INTEGRATION=1.
func requireBurikIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("BURIK_INTEGRATION") != "1" {
		t.Skip("SKIP: set BURIK_INTEGRATION=1 to run real FFmpeg burik tests")
	}
}

// TestBurikFilterRoutes pins the exact v1 filtergraph fragments: fixed
// low-res scale/noise for burik, a distinct box blur, and the 8k->44.1k audio
// crush. The scale expression is the source of the .burik width contract.
func TestBurikFilterRoutes(t *testing.T) {
	const wantScale = "scale='if(gte(iw,1280),300,if(gte(iw,720),240,if(gte(iw,480),192,144)))':-2:flags=bicubic"
	if burikLowResScale != wantScale {
		t.Fatalf("burikLowResScale = %q, want %q", burikLowResScale, wantScale)
	}
	if got, want := burikStillFilter(false), wantScale+",noise=alls=16:allf=t+u,format=yuv420p"; got != want {
		t.Fatalf("burikStillFilter(false) = %q, want %q", got, want)
	}
	if got, want := burikVideoFilter(false), "fps=10,"+wantScale+",noise=alls=14:allf=t+u,format=yuv420p"; got != want {
		t.Fatalf("burikVideoFilter(false) = %q, want %q", got, want)
	}
	const wantBlur = `boxblur=lr=min(12\,max(0\,min(w\,h)/2-1)):lp=2:` +
		`cr=min(12\,max(0\,min(cw\,ch)/2-1)):ar=min(12\,max(0\,min(w\,h)/2-1)),format=yuv420p`
	if got := burikStillFilter(true); got != wantBlur {
		t.Fatalf("burikStillFilter(true) = %q, want %q", got, wantBlur)
	}
	if got := burikVideoFilter(true); got != wantBlur {
		t.Fatalf("burikVideoFilter(true) = %q, want %q", got, wantBlur)
	}
	if got, want := burikAudioFilter, "aresample=8000,aresample=44100"; got != want {
		t.Fatalf("burikAudioFilter = %q, want %q", got, want)
	}
}

// TestBurikArgRoutes pins the v1 codec/audio/boundary routes without running
// ffmpeg. It catches a silent bitrate, sample-rate, mapping or -fs regression
// before the native fixture tests pay for an encode.
func TestBurikArgRoutes(t *testing.T) {
	in := burikInArgs()
	if !burikArgsContainPair(in, "-format_whitelist", burikFormatWhitelist) {
		t.Fatalf("burikInArgs = %v, want the safe demuxer whitelist", in)
	}
	if !burikArgsContainPair(in, "-filter_threads", "1") || !burikArgsContainPair(in, "-threads", "2") {
		t.Fatalf("burikInArgs = %v, want the VPS filter/thread bounds", in)
	}
	capArg := strconv.Itoa(MaxConvertOutputBytes + 1)

	t.Run("jpeg", func(t *testing.T) {
		args := burikJPEGArgs(false)
		if got, _ := burikArgValue(args, "-vf"); got != burikStillFilter(false) {
			t.Fatalf("-vf = %q, want still burik filter", got)
		}
		if got, _ := burikArgValue(args, "-q:v"); got != "22" {
			t.Fatalf("-q:v = %q, want 22", got)
		}
		if !burikArgsContainPair(args, "-c:v", "mjpeg") || !burikArgsContainPair(args, "-f", "mjpeg") {
			t.Fatalf("jpeg args missing mjpeg codec/muxer: %v", args)
		}
		if !burikArgsContainPair(args, "-frames:v", "1") || !burikArgsContainPair(args, "-fs", capArg) {
			t.Fatalf("jpeg args missing single-frame or cap guard: %v", args)
		}
	})

	t.Run("jpeg-blur", func(t *testing.T) {
		args := burikJPEGArgs(true)
		if got, _ := burikArgValue(args, "-vf"); got != burikBlurFilter {
			t.Fatalf("-vf = %q, want %q", got, burikBlurFilter)
		}
		if got, _ := burikArgValue(args, "-q:v"); got != "8" {
			t.Fatalf("-q:v = %q, want 8", got)
		}
	})

	t.Run("video-burik", func(t *testing.T) {
		args := burikMP4Args(false)
		if got, _ := burikArgValue(args, "-vf"); got != burikVideoFilter(false) {
			t.Fatalf("-vf = %q, want video burik filter", got)
		}
		for key, want := range map[string]string{
			"-c:v": "libx264", "-pix_fmt": "yuv420p", "-c:a": "aac",
			"-b:v": "140k", "-maxrate": "180k", "-bufsize": "280k", "-crf": "38",
			"-ac": "1", "-ar": "24000", "-b:a": "24k",
			"-t": strconv.Itoa(MaxConvertSeconds), "-movflags": "+faststart", "-map_metadata": "-1",
			"-fs": capArg, "-threads": "2",
		} {
			if got, ok := burikArgValue(args, key); !ok || got != want {
				t.Fatalf("%s = %q (present %v), want %q", key, got, ok, want)
			}
		}
		if !burikArgsContainPair(args, "-map", "0:a?") {
			t.Fatalf("video args drop the optional source audio map: %v", args)
		}
		if _, ok := burikArgValue(args, "-ss"); ok {
			t.Fatalf("video args must not seek/trim: %v", args)
		}
	})

	t.Run("video-blur", func(t *testing.T) {
		args := burikMP4Args(true)
		if got, _ := burikArgValue(args, "-vf"); got != burikBlurFilter {
			t.Fatalf("-vf = %q, want %q", got, burikBlurFilter)
		}
		if got, _ := burikArgValue(args, "-q:v"); got != "8" {
			t.Fatalf("-q:v = %q, want 8", got)
		}
		if got, _ := burikArgValue(args, "-t"); got != strconv.Itoa(MaxConvertSeconds) {
			t.Fatalf("-t = %q, want the 600s safety bound", got)
		}
		if _, ok := burikArgValue(args, "-ss"); ok {
			t.Fatalf("blur video args must not seek/trim: %v", args)
		}
		if !burikArgsContainPair(args, "-c:a", "aac") || !burikArgsContainPair(args, "-map", "0:a?") {
			t.Fatalf("blur video must keep source audio: %v", args)
		}
		for _, key := range []string{"-ac", "-ar", "-b:a", "-b:v", "-crf"} {
			if _, ok := burikArgValue(args, key); ok {
				t.Fatalf("blur video must not apply burik audio/bitrate %s: %v", key, args)
			}
		}
	})

	t.Run("mp3", func(t *testing.T) {
		args := burikAudioArgs()
		for key, want := range map[string]string{
			"-c:a": "libmp3lame", "-b:a": "24k", "-ar": "44100",
			"-af": burikAudioFilter, "-t": strconv.Itoa(MaxConvertSeconds),
			"-f": "mp3", "-map_metadata": "-1", "-fs": capArg, "-threads": "2",
		} {
			if got, ok := burikArgValue(args, key); !ok || got != want {
				t.Fatalf("%s = %q (present %v), want %q", key, got, ok, want)
			}
		}
		if !burikArgsContainPair(args, "-map", "0:a:0") {
			t.Fatalf("mp3 args miss the source audio map: %v", args)
		}
		if _, ok := burikArgValue(args, "-ac"); ok {
			t.Fatalf("mp3 args must preserve source channels, got -ac: %v", args)
		}
	})
}

// TestBurikRejectsOpusTarget pins the corrected contract: Opus/PTT is not a
// .burik output target.
func TestBurikRejectsOpusTarget(t *testing.T) {
	if _, err := Burik(context.Background(), []byte("x"), FormatOpus, false); !errors.Is(err, ErrBurikInput) {
		t.Fatalf("opus target error = %v, want ErrBurikInput", err)
	}
}

// TestBurikScaleThresholds runs the real filter for every scale branch so the
// v1 1280/720/480 width cutoffs stay exact, including a portrait source whose
// height crosses 1280 while its width does not.
func TestBurikScaleThresholds(t *testing.T) {
	requireBurikIntegration(t)
	requireFFmpeg(t)
	requireFFprobe(t)
	cases := []struct {
		name         string
		width        int
		height       int
		wantWidth    int
		wantPortrait bool
	}{
		{name: "1280", width: 1280, height: 20, wantWidth: 300},
		{name: "1279", width: 1279, height: 20, wantWidth: 240},
		{name: "720", width: 720, height: 20, wantWidth: 240},
		{name: "719", width: 719, height: 20, wantWidth: 192},
		{name: "480", width: 480, height: 20, wantWidth: 192},
		{name: "479", width: 479, height: 20, wantWidth: 144},
		{name: "portrait-uses-width", width: 720, height: 1280, wantWidth: 240, wantPortrait: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := Burik(context.Background(), solidPNG(t, tc.width, tc.height), FormatJPEG, false)
			if err != nil {
				t.Fatalf("Burik(%dx%d): %v", tc.width, tc.height, err)
			}
			if err := verifySignature(FormatJPEG, out); err != nil {
				t.Fatal(err)
			}
			cfg := burikJPEGConfig(t, out)
			if cfg.Width != tc.wantWidth {
				t.Fatalf("output width = %d, want %d", cfg.Width, tc.wantWidth)
			}
			if tc.wantPortrait && cfg.Height <= cfg.Width {
				t.Fatalf("portrait output = %dx%d, want height > width", cfg.Width, cfg.Height)
			}
		})
	}
}

// TestBurikAcceptsLargeStillAbove4096 is the live regression: a 6000px still
// must not be refused by the old 4096 input cap, and it must take the 300px
// burik scale rung. The fixture is generated in-process to keep the repository
// free of a large binary.
func TestBurikAcceptsLargeStillAbove4096(t *testing.T) {
	requireBurikIntegration(t)
	requireFFmpeg(t)
	requireFFprobe(t)
	out, err := Burik(context.Background(), solidPNG(t, 6000, 1000), FormatJPEG, false)
	if err != nil {
		t.Fatalf("6000x1000 still: %v", err)
	}
	if err := verifySignature(FormatJPEG, out); err != nil {
		t.Fatal(err)
	}
	cfg := burikJPEGConfig(t, out)
	if cfg.Width != 300 || cfg.Height != 50 {
		t.Fatalf("output = %dx%d, want 300x50 (300 width, -2 aspect)", cfg.Width, cfg.Height)
	}
}

// TestBurikAcceptsLargeJPEGAbove4096 covers the live failure input: a real
// 6000px JPEG must be accepted and take the 300px scale rung.
func TestBurikAcceptsLargeJPEGAbove4096(t *testing.T) {
	requireBurikIntegration(t)
	requireFFmpeg(t)
	requireFFprobe(t)
	out, err := Burik(context.Background(), solidJPEG(t, 6000, 1000), FormatJPEG, false)
	if err != nil {
		t.Fatalf("6000x1000 JPEG: %v", err)
	}
	if err := verifySignature(FormatJPEG, out); err != nil {
		t.Fatal(err)
	}
	cfg := burikJPEGConfig(t, out)
	if cfg.Width != 300 || cfg.Height != 50 {
		t.Fatalf("output = %dx%d, want 300x50 (300 width, -2 aspect)", cfg.Width, cfg.Height)
	}
}

// TestBurikRejectsInputPolicy pins the fail-closed source policy and the
// friendly ErrBurikInput sentinel for byte, dimension, duration, playlist and
// missing-stream cases.
func TestBurikRejectsInputPolicy(t *testing.T) {
	cases := []struct {
		name   string
		info   sourceMetadata
		target Format
		ok     bool
	}{
		{"still 6k", sourceMetadata{HasVideo: true, Width: 6000, Height: 1000}, FormatJPEG, true},
		{"video", sourceMetadata{HasVideo: true, HasDuration: true, DurationSec: 10, Width: 640, Height: 360}, FormatMP4, true},
		{"video 600s", sourceMetadata{HasVideo: true, HasDuration: true, DurationSec: MaxConvertSeconds, Width: 640, Height: 360}, FormatMP4, true},
		{"video missing duration", sourceMetadata{HasVideo: true, Width: 640, Height: 360}, FormatMP4, false},
		{"video NaN duration", sourceMetadata{HasVideo: true, HasDuration: true, DurationSec: math.NaN(), Width: 640, Height: 360}, FormatMP4, false},
		{"video infinite duration", sourceMetadata{HasVideo: true, HasDuration: true, DurationSec: math.Inf(1), Width: 640, Height: 360}, FormatMP4, false},
		{"video over duration", sourceMetadata{HasVideo: true, HasDuration: true, DurationSec: MaxConvertSeconds + 1, Width: 640, Height: 360}, FormatMP4, false},
		{"audio 600s", sourceMetadata{HasAudio: true, HasDuration: true, DurationSec: MaxConvertSeconds}, FormatMP3, true},
		{"no video", sourceMetadata{HasAudio: true}, FormatJPEG, false},
		{"no dimensions", sourceMetadata{HasVideo: true}, FormatJPEG, false},
		{"width over side cap", sourceMetadata{HasVideo: true, Width: burikMaxDimension + 1, Height: 1}, FormatJPEG, false},
		{"height over side cap", sourceMetadata{HasVideo: true, Width: 1, Height: burikMaxDimension + 1}, FormatJPEG, false},
		{"area over cap", sourceMetadata{HasVideo: true, Width: 8000, Height: 5000}, FormatJPEG, false},
		{"header at 100000", sourceMetadata{HasVideo: true, Width: 100000, Height: 1}, FormatJPEG, false},
		{"no audio", sourceMetadata{HasVideo: true, Width: 64, Height: 48}, FormatMP3, false},
		{"audio missing duration", sourceMetadata{HasAudio: true}, FormatMP3, false},
		{"audio over duration", sourceMetadata{HasAudio: true, HasDuration: true, DurationSec: MaxConvertSeconds + 1}, FormatMP3, false},
		{"concat playlist", sourceMetadata{HasVideo: true, Width: 64, Height: 48, FormatName: "concat"}, FormatJPEG, false},
		{"hls playlist", sourceMetadata{HasVideo: true, HasDuration: true, DurationSec: 10, Width: 64, Height: 48, FormatName: "hls"}, FormatMP4, false},
		{"dash playlist", sourceMetadata{HasAudio: true, HasDuration: true, DurationSec: 5, FormatName: "dash"}, FormatMP3, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateBurikSource(tc.info, tc.target)
			if tc.ok && err != nil {
				t.Fatalf("validateBurikSource(%+v) = %v, want ok", tc.info, err)
			}
			if !tc.ok && !errors.Is(err, ErrBurikInput) {
				t.Fatalf("validateBurikSource(%+v) = %v, want ErrBurikInput", tc.info, err)
			}
		})
	}

	if _, err := Burik(context.Background(), nil, FormatJPEG, false); !errors.Is(err, ErrBurikInput) {
		t.Fatalf("empty input error = %v, want ErrBurikInput", err)
	}
	huge := make([]byte, MaxConvertInputBytes+1)
	if _, err := Burik(context.Background(), huge, FormatJPEG, false); !errors.Is(err, ErrBurikInput) {
		t.Fatalf("oversize input error = %v, want ErrBurikInput", err)
	}
	if _, err := Burik(context.Background(), []byte("x"), FormatPNG, false); !errors.Is(err, ErrBurikInput) {
		t.Fatalf("unsupported target error = %v, want ErrBurikInput", err)
	}
}

// TestBurikFormatWhitelistArgs pins the safe demuxer whitelist in both the
// Burik probe and the transcode, and proves manifest demuxers are excluded.
func TestBurikFormatWhitelistArgs(t *testing.T) {
	for name, args := range map[string][]string{
		"probe":     burikProbeArgs("/tmp/probe.bin"),
		"transcode": burikInArgs(),
	} {
		if !burikArgsContainPair(args, "-format_whitelist", burikFormatWhitelist) {
			t.Fatalf("%s args = %v, want the safe demuxer whitelist", name, args)
		}
	}
	if !burikArgsContainPair(burikProbeArgs("/tmp/probe.bin"), "-protocol_whitelist", "file,pipe") {
		t.Fatalf("probe args must keep the file,pipe protocol whitelist")
	}
	for _, banned := range []string{"concat", "hls", "dash", "m3u", "pls", "xspf"} {
		if strings.Contains(burikFormatWhitelist, banned) {
			t.Fatalf("burikFormatWhitelist must not allow %q: %s", banned, burikFormatWhitelist)
		}
	}
	for _, demuxer := range []string{"image2", "jpeg_pipe", "png_pipe", "webp_pipe", "gif", "mov", "mp3", "ogg", "wav"} {
		if !slices.Contains(strings.Split(burikFormatWhitelist, ","), demuxer) {
			t.Fatalf("burikFormatWhitelist must allow %q: %s", demuxer, burikFormatWhitelist)
		}
	}
}

// TestBurikOutputDurationTolerance pins the post-encode duration guard: codec
// rounding up to 0.25s is accepted, but a visible shortfall is rejected.
func TestBurikOutputDurationTolerance(t *testing.T) {
	cases := []struct {
		name           string
		source, output float64
		short          bool
	}{
		{"equal", 16, 16, false},
		{"within tolerance", 16, 15.76, false},
		{"at tolerance boundary", 16, 15.75, false},
		{"short beyond tolerance", 16, 15.74, true},
		{"one second loss", 16, 15, true},
		{"longer output", 16, 16.2, false},
		{"short clip within tolerance", 1, 0.8, false},
		{"short clip beyond tolerance", 1, 0.7, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := burikOutputTooShort(tc.source, tc.output); got != tc.short {
				t.Fatalf("burikOutputTooShort(%g, %g) = %v, want %v", tc.source, tc.output, got, tc.short)
			}
		})
	}
}

// TestBurikRejectsManifestPadded proves padded manifest data cannot reach the
// generic probe/transcode path; the demuxer whitelist refuses it as input.
func TestBurikRejectsManifestPadded(t *testing.T) {
	requireBurikIntegration(t)
	requireFFprobe(t)
	pad := strings.Repeat(" ", 8192)
	for name, src := range map[string][]byte{
		"concat": []byte(pad + "ffconcat version 1.0\nfile '/tmp/other-media'\n"),
		"hls":    []byte(pad + "#EXTM3U\n#EXT-X-TARGETDURATION:10\n"),
		"dash":   []byte(pad + "<?xml version=\"1.0\"?><MPD></MPD>"),
		"pls":    []byte(pad + "[playlist]\nFile1=/tmp/other-media\n"),
		"xspf":   []byte(pad + "<?xml version=\"1.0\"?><playlist></playlist>"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Burik(context.Background(), src, FormatMP4, false); !errors.Is(err, ErrBurikInput) {
				t.Fatalf("%s manifest error = %v, want ErrBurikInput", name, err)
			}
		})
	}
}

// TestBurikRejectsNoAudioStream proves a real still is classified as an input
// policy failure when an audio target is requested.
func TestBurikRejectsNoAudioStream(t *testing.T) {
	requireBurikIntegration(t)
	requireFFprobe(t)
	if _, err := Burik(context.Background(), solidPNG(t, 2, 2), FormatMP3, false); !errors.Is(err, ErrBurikInput) {
		t.Fatalf("still-as-audio error = %v, want ErrBurikInput", err)
	}
}

// TestBurikRejectsOversizedHeader proves a 100000px header is refused from the
// probe dimensions, before any pixel decode or transcode.
func TestBurikRejectsOversizedHeader(t *testing.T) {
	requireBurikIntegration(t)
	requireFFprobe(t)
	if _, err := Burik(context.Background(), solidPNG(t, 100000, 1), FormatJPEG, false); !errors.Is(err, ErrBurikInput) {
		t.Fatalf("100000px header error = %v, want ErrBurikInput", err)
	}
}

// TestBurikRejectsCanceledContext proves the caller's cancellation cause is
// preserved before probing or transcoding.
func TestBurikRejectsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Burik(ctx, solidPNG(t, 2, 2), FormatJPEG, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled error = %v, want context.Canceled", err)
	}
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	if _, err := Burik(expired, solidPNG(t, 2, 2), FormatJPEG, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired error = %v, want context.DeadlineExceeded", err)
	}
}

// TestBurikVideoKeepsFullDuration proves the corrected route: v1 never trimmed
// a 16s source to 15s. H.264/yuv420p and mono 24kHz AAC still apply.
func TestBurikVideoKeepsFullDuration(t *testing.T) {
	requireBurikIntegration(t)
	r := requireFFmpeg(t)
	requireFFprobe(t)
	src := runFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=5:duration=16",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=16",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", "-f", "mp4")
	out, err := Burik(context.Background(), src, FormatMP4, false)
	if err != nil {
		t.Fatalf("16s video: %v", err)
	}
	if err := verifySignature(FormatMP4, out); err != nil {
		t.Fatal(err)
	}
	if duration := burikProbeDuration(t, out); duration < 15.75 || duration > 16.5 {
		t.Fatalf("output duration = %.2fs, want the full 16s source within 0.25s", duration)
	}
	streams := probeStreamSummary(t, out)
	if !strings.Contains(streams, "h264,video,yuv420p") || !strings.Contains(streams, "aac,audio") {
		t.Fatalf("output streams = %q, want h264/yuv420p + aac", streams)
	}
	if audio := burikProbeAudio(t, out); !strings.Contains(audio, "aac,audio,24000,1") {
		t.Fatalf("output audio = %q, want mono 24kHz aac", audio)
	}
	decodeFully(t, out)
}

// TestBurikAudioMP3PreservesChannels proves the only audio route is ordinary
// MP3 at v1's 44.1kHz/24k crush, and that v1's lack of -ac is preserved.
func TestBurikAudioMP3PreservesChannels(t *testing.T) {
	requireBurikIntegration(t)
	r := requireFFmpeg(t)
	requireFFprobe(t)
	src := runFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-ac", "2", "-c:a", "aac", "-f", "mp4")

	mp3, err := Burik(context.Background(), src, FormatMP3, false)
	if err != nil {
		t.Fatalf("mp3: %v", err)
	}
	if err := verifySignature(FormatMP3, mp3); err != nil {
		t.Fatal(err)
	}
	if audio := burikProbeAudio(t, mp3); !strings.Contains(audio, "mp3,audio,44100,2") {
		t.Fatalf("mp3 audio = %q, want stereo 44.1kHz mp3 (source channels kept)", audio)
	}
}

// TestBurikBlurKeepsVideoAudio proves the blur route uses boxblur and keeps the
// source AAC track instead of applying burik's mono 24kHz audio crush.
func TestBurikBlurKeepsVideoAudio(t *testing.T) {
	requireBurikIntegration(t)
	r := requireFFmpeg(t)
	requireFFprobe(t)
	out, err := Burik(context.Background(), makeTestVideo(t, r), FormatMP4, true)
	if err != nil {
		t.Fatalf("blur video: %v", err)
	}
	if err := verifySignature(FormatMP4, out); err != nil {
		t.Fatal(err)
	}
	streams := probeStreamSummary(t, out)
	if !strings.Contains(streams, "aac,audio") {
		t.Fatalf("blur output streams = %q, want source aac audio kept", streams)
	}
	if audio := burikProbeAudio(t, out); strings.Contains(audio, ",24000,") {
		t.Fatalf("blur audio = %q, should not use burik's 24kHz crush", audio)
	}
}

// TestBurikAnimatedWebPFirstFrame proves an animated WebP becomes its first
// frame's still JPEG, matching v1 image detection.
func TestBurikAnimatedWebPFirstFrame(t *testing.T) {
	requireBurikIntegration(t)
	requireFFmpeg(t)
	requireFFprobe(t)
	src := readTestdata(t, "fixtures-animated.webp")
	if !isAnimatedWebP(src) {
		t.Fatal("fixture is not animated")
	}
	out, err := Burik(context.Background(), src, FormatJPEG, false)
	if err != nil {
		t.Fatalf("animated webp: %v", err)
	}
	if err := verifySignature(FormatJPEG, out); err != nil {
		t.Fatal(err)
	}
	cfg := burikJPEGConfig(t, out)
	if cfg.Width != 144 || cfg.Height != 144 {
		t.Fatalf("output = %dx%d, want the 100px first frame scaled to 144x144", cfg.Width, cfg.Height)
	}
}

// TestBurikAcceptsStaticWebP proves the whitelist admits the existing static
// WebP fixture through the real probe/transcode path.
func TestBurikAcceptsStaticWebP(t *testing.T) {
	requireBurikIntegration(t)
	requireFFmpeg(t)
	requireFFprobe(t)
	out, err := Burik(context.Background(), readTestdata(t, "fixtures-vp8.webp"), FormatJPEG, false)
	if err != nil {
		t.Fatalf("static webp: %v", err)
	}
	if err := verifySignature(FormatJPEG, out); err != nil {
		t.Fatal(err)
	}
	if cfg := burikJPEGConfig(t, out); cfg.Width <= 0 || cfg.Height <= 0 {
		t.Fatalf("output = %dx%d, want a non-empty JPEG", cfg.Width, cfg.Height)
	}
}
