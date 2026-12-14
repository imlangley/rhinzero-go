package ffmpeg

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/proctree"
)

// Runner executes ffmpeg commands with bounded time, temp-file isolation, and
// no shell interpolation (args are a discrete string slice).
type Runner struct {
	// Bin is the ffmpeg binary path (default: "ffmpeg" or $FFMPEG_BINARY).
	Bin string
	// Timeout caps the total ffmpeg run (default: 60s).
	Timeout time.Duration
	// TempRoot overrides os.TempDir (tests / small-/tmp platforms).
	TempRoot string
}

// NewRunner returns a configured Runner using the system PATH for ffmpeg.
func NewRunner() *Runner {
	bin := os.Getenv("FFMPEG_BINARY")
	if bin == "" {
		bin = "ffmpeg"
	}
	return &Runner{Bin: bin, Timeout: 60 * time.Second}
}

// run stages input to a temp file, executes ffmpeg with the given output args,
// then reads back the output file. Staging to a file is required because
// ffmpeg cannot seek a pipe (non-faststart mp4s would fail to demux).
func (r *Runner) run(ctx context.Context, input io.Reader, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()

	tmpDir := r.TempRoot
	if tmpDir == "" {
		tmpDir = os.TempDir()
	}
	inPath := filepath.Join(tmpDir, "rhinzero-"+randName()+".input")
	outPath := filepath.Join(tmpDir, "rhinzero-"+randName()+".webp")
	defer os.Remove(inPath)
	defer os.Remove(outPath)

	if input == nil {
		return nil, errors.New("ffmpeg: nil input")
	}
	inFile, err := os.OpenFile(inPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(inFile, input); err != nil {
		inFile.Close()
		return nil, err
	}
	if err := inFile.Close(); err != nil {
		return nil, err
	}

	argv := []string{"-hide_banner", "-y", "-loglevel", "error", "-i", inPath}
	argv = append(argv, args...)
	argv = append(argv, outPath)

	cmd := exec.CommandContext(ctx, r.Bin, argv...)
	proctree.Configure(cmd, proctree.DefaultGrace)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("ffmpeg: aborted after %v: %w", r.Timeout, ctxErr)
		}
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 500 {
			detail = detail[len(detail)-500:]
		}
		return nil, fmt.Errorf("ffmpeg: %w: %s", err, detail)
	}
	// Bound the output read: an encoder can expand a crafted source beyond the
	// intended tier, and this path must not buffer it without a cap.
	out, err := readBoundedFile(outPath, MaxConvertOutputBytes)
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: output after run: %w", err)
	}
	return out, nil
}

// squareFilter forces the frame onto a side×side square, stretching the source
// to fill it. The operator asked for a distorted fill, not letterboxing.
func squareFilter(side, fps int) string {
	filter := ""
	if fps > 0 {
		filter = fmt.Sprintf("fps=%d,", fps)
	}
	return filter + fmt.Sprintf("scale=%d:%d,format=rgba,setsar=1", side, side)
}

// EncodeImageToWebP encodes src (PNG/JPEG/etc.) as a still WebP at tier.
// Supported stills use cwebp when installed; operational errors are not retried.
// Other formats and hosts without cwebp keep the existing ffmpeg route.
func (r *Runner) EncodeImageToWebP(ctx context.Context, src []byte, tier Tier) ([]byte, error) {
	if len(src) == 0 {
		return nil, errors.New("ffmpeg: empty image input")
	}
	// A still above cwebp's stage cap must not be handed to cwebp only to fail
	// there; it takes the ffmpeg route, which reads a file instead of a buffer.
	if cwebpAvailable() && cwebpSupportsInput(src) && len(src) <= cwebpMaxInputBytes {
		return encodeImageToWebP(ctx, r, src, tier)
	}
	args := []string{
		"-vcodec", "libwebp",
		"-vf", squareFilter(tier.MaxSide, 0),
		"-q:v", fmt.Sprintf("%d", tier.Quality),
		"-compression_level", "2",
		"-preset", "icon",
		// One thread beats auto on a 512px still: the thread pool costs more
		// than it saves at this size (benchmark: 141ms vs 159ms detail).
		"-threads", "1",
		"-loop", "0",
		"-f", "webp",
	}
	return r.run(ctx, bytes.NewReader(src), args...)
}

// EncodeVideoToWebP encodes video bytes as an animated WebP at tier
// (maxSide/fps/quality), trimmed to durationSeconds.
func (r *Runner) EncodeVideoToWebP(ctx context.Context, src []byte, t Tier, durationSeconds float64) ([]byte, error) {
	if len(src) == 0 {
		return nil, errors.New("ffmpeg: empty video input")
	}
	filter := squareFilter(t.MaxSide, t.FPS)
	args := []string{
		"-ss", "0",
		"-t", fmt.Sprintf("%d", int(durationSeconds)),
		"-vcodec", "libwebp",
		"-vf", filter,
		"-loop", "0",
		"-preset", "icon",
		"-q:v", fmt.Sprintf("%d", t.Quality),
		// One thread beats auto on 512px animation too (benchmark: 1.68s vs
		// 1.76s for 10s smooth at 512/15/q80); it also leaves a VPS core free.
		"-threads", "1",
		"-an",
		"-fps_mode", "passthrough",
		"-f", "webp",
	}
	return r.run(ctx, bytes.NewReader(src), args...)
}

// Available reports whether the ffmpeg binary is resolvable on PATH. A
// `ffmpeg -version` probe used to spawn a second process and fail under load,
// which made a live sticker look like "binary unavailable"; an actual encode
// reports real ffmpeg errors, so only resolution belongs here.
func (r *Runner) Available() bool {
	_, err := exec.LookPath(r.Bin)
	return err == nil
}

// randName returns a short random hex string for temp file names.
func randName() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
