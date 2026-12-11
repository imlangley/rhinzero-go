package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestConvertValidatedVideoGuards pins the two entry guards on the shared
// transcode helper so normalization cannot bypass Convert's public limits.
func TestConvertValidatedVideoGuards(t *testing.T) {
	if _, err := convertValidatedVideo(context.Background(), make([]byte, MaxConvertInputBytes+1)); err == nil || !strings.Contains(err.Error(), "converter cap") {
		t.Fatalf("over-cap error = %v, want converter cap error", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := convertValidatedVideo(ctx, []byte("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled error = %v, want context.Canceled", err)
	}
}

// TestNormalizeVideoForWhatsAppProbeCount is a native, opt-in regression for
// the double ffprobe: normalization must probe the source once, then reuse the
// validated metadata instead of re-probing inside Convert.
func TestNormalizeVideoForWhatsAppProbeCount(t *testing.T) {
	if os.Getenv("NORMALIZE_PROBE_COUNT") == "" {
		t.Skip("set NORMALIZE_PROBE_COUNT=1 to count native ffprobe invocations")
	}
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake ffprobe")
	}
	r := requireFFmpeg(t)
	requireFFprobe(t)
	real := ffprobeBin()
	if _, err := exec.LookPath(real); err != nil {
		t.Skipf("SKIP: real ffprobe %q is unavailable: %v", real, err)
	}

	dir := t.TempDir()
	counter := filepath.Join(dir, "probes")
	wrapper := filepath.Join(dir, "ffprobe-count")
	script := "#!/bin/sh\nprintf 'x' >> \"$NORMALIZE_PROBE_COUNTER\"\nexec \"$NORMALIZE_PROBE_REAL\" \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NORMALIZE_PROBE_COUNTER", counter)
	t.Setenv("NORMALIZE_PROBE_REAL", real)
	t.Setenv("FFPROBE_BINARY", wrapper)

	src := optionalFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libvpx-vp9", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", "-f", "mp4")

	start := time.Now()
	out, err := NormalizeVideoForWhatsApp(context.Background(), src)
	elapsed := time.Since(start)
	count := 0
	if raw, readErr := os.ReadFile(counter); readErr == nil {
		count = len(raw)
	}
	// Verification helpers call ffprobe/ffmpeg again; restore the real binary
	// so they do not inflate the counter.
	t.Setenv("FFPROBE_BINARY", real)

	if err != nil {
		t.Fatalf("normalize vp9: %v", err)
	}
	if count != 1 {
		t.Fatalf("ffprobe ran %d times, want 1 (double-probe regression)", count)
	}
	if bytes.Equal(out, src) {
		t.Fatal("VP9 source was passed through unchanged")
	}
	if err := verifySignature(FormatMP4, out); err != nil {
		t.Fatal(err)
	}
	if streams := probeStreamSummary(t, out); !strings.Contains(streams, "h264") || !strings.Contains(streams, "yuv420p") || !strings.Contains(streams, "aac") {
		t.Fatalf("normalized streams = %q, want h264/yuv420p + aac", streams)
	}
	decodeFully(t, out)
	t.Logf("native normalize: elapsed=%s ffprobe_calls=%d output_bytes=%d", elapsed, count, len(out))
}

// BenchmarkNormalizeVideoForWhatsAppVP9 measures the real normalization path
// on the same VP9 fixture used for the before run. No encoder flag changes.
func BenchmarkNormalizeVideoForWhatsAppVP9(b *testing.B) {
	if os.Getenv("NORMALIZE_PERF") == "" {
		b.Skip("set NORMALIZE_PERF=1 to benchmark real video normalization")
	}
	path := os.Getenv("NORMALIZE_FIXTURE")
	if path == "" {
		if dir := os.Getenv("BENCH_FIXTURES"); dir != "" {
			path = filepath.Join(dir, "video-vp9.webm")
		}
	}
	if path == "" {
		b.Skip("set NORMALIZE_FIXTURE (or BENCH_FIXTURES with video-vp9.webm)")
	}
	src, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := NormalizeVideoForWhatsApp(context.Background(), src); err != nil {
			b.Fatal(err)
		}
	}
}
