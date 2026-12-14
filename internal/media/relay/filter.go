package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/proctree"
)

// PinkGreenVF is the exact v1 `.pinkgreen` filter chain
// (helpers/Events/maker.js:917). It is one discrete argv element — never a
// shell string — so the quoting survives to ffmpeg verbatim.
const PinkGreenVF = "format=gray,lutrgb=r='255*pow(val/255,0.6)':g='100+(5*pow(val/255,0.6))':b='180*pow(val/255,0.6)'"

// FilterArgs builds the output-side argv for one filtered still JPEG
// (`-vf <chain> -frames:v 1 -f mjpeg`), appended before the output path by the
// runner. Pure function so the `-vf` argument is asserted without ffmpeg.
func FilterArgs(vf string) []string {
	return []string{"-vf", vf, "-frames:v", "1", "-f", "mjpeg"}
}

// FilterRunner runs one bounded ffmpeg filter on a media buffer, writing a JPEG.
// Unlike the sticker runner it emits mjpeg directly, because v1's `.pinkgreen`
// path renders a still image, not a WebP.
//
// It is a real process boundary fed untrusted media, so ApplyFilter validates
// the input image BEFORE spawning ffmpeg, caps threads/stderr/output/time,
// confines ffmpeg's protocols to file+pipe, and returns ctx's own cause on
// cancellation instead of a message that drops it.
type FilterRunner struct {
	Bin      string
	Timeout  time.Duration
	TempRoot string
}

// NewFilterRunner configures a runner using the system PATH (or $FFMPEG_BINARY).
func NewFilterRunner() FilterRunner {
	bin := os.Getenv("FFMPEG_BINARY")
	if bin == "" {
		bin = "ffmpeg"
	}
	return FilterRunner{Bin: bin, Timeout: 60 * time.Second}
}

// ApplyFilter stages src to a private temp dir, runs ffmpeg with FilterArgs,
// and returns the produced JPEG. Args are a discrete slice, never a shell
// command; errors carry the underlying cause (including ctx.Err) but never raw
// stderr or private paths.
func (r FilterRunner) ApplyFilter(ctx context.Context, src []byte, vf string) ([]byte, error) {
	if len(src) == 0 {
		return nil, errors.New("relay: empty filter input")
	}
	if len(src) > MaxFilterInputBytes {
		return nil, fmt.Errorf("relay: filter input %d exceeds %d bytes: %w", len(src), MaxFilterInputBytes, media.TooLarge(uint64(len(src)), int64(MaxFilterInputBytes)))
	}
	if strings.TrimSpace(vf) == "" {
		return nil, errors.New("relay: empty filter chain")
	}
	// Full bounded decode BEFORE ffmpeg: a truncated/crafted image never
	// reaches the process boundary.
	if _, _, err := mediaimage.DecodeBounded(bytes.NewReader(src), MaxFilterInputBytes, maxFilterInputDimension); err != nil {
		return nil, fmt.Errorf("relay: filter input is not a decodable image: %w", err)
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	root := r.TempRoot
	if root == "" {
		root = os.TempDir()
	}
	bin := r.Bin
	if bin == "" {
		bin = "ffmpeg"
	}
	// MkdirTemp performs the rand+mkdir atomically and reports failure; the old
	// ignored-randRead names silently collided. Nobody else can read the dir.
	dir, err := os.MkdirTemp(root, "rhinzero-filter-")
	if err != nil {
		return nil, fmt.Errorf("relay: filter temp dir: %w", err)
	}
	defer os.RemoveAll(dir)

	inPath := filepath.Join(dir, "input.bin")
	outPath := filepath.Join(dir, "output.jpg")
	if err := os.WriteFile(inPath, src, 0o600); err != nil {
		return nil, fmt.Errorf("relay: filter stage input: %w", err)
	}

	argv := []string{
		"-hide_banner", "-nostdin", "-y", "-loglevel", "error",
		"-protocol_whitelist", "file,pipe",
		"-threads", strconv.Itoa(filterThreads),
		"-i", inPath,
	}
	argv = append(argv, FilterArgs(vf)...)
	argv = append(argv, "-fs", strconv.Itoa(MaxFilterOutputBytes), outPath)

	cmd := exec.CommandContext(ctx, bin, argv...)
	proctree.Configure(cmd, proctree.DefaultGrace)
	// Bounded stderr so a chatty binary cannot balloon memory; its content is
	// never placed in the returned error (it can echo private bytes).
	cmd.Stderr = &cappedBuffer{limit: maxFilterStderrBytes}
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("relay: ffmpeg filter: %w", ctxErr)
		}
		return nil, fmt.Errorf("relay: ffmpeg filter failed: %w", err)
	}

	info, err := os.Stat(outPath)
	if err != nil {
		return nil, fmt.Errorf("relay: filter output missing: %w", err)
	}
	if info.Size() > MaxFilterOutputBytes {
		return nil, fmt.Errorf("relay: filter output %d bytes exceeded the %d byte cap: %w", info.Size(), MaxFilterOutputBytes, media.TooLarge(uint64(info.Size()), int64(MaxFilterOutputBytes)))
	}
	f, err := os.Open(outPath)
	if err != nil {
		return nil, fmt.Errorf("relay: filter output missing: %w", err)
	}
	defer f.Close()
	out, err := io.ReadAll(io.LimitReader(f, MaxFilterOutputBytes+1))
	if err != nil {
		return nil, fmt.Errorf("relay: filter output read: %w", err)
	}
	if int64(len(out)) > MaxFilterOutputBytes {
		return nil, fmt.Errorf("relay: filter output %d bytes exceeded the %d byte cap: %w", len(out), MaxFilterOutputBytes, media.TooLarge(uint64(len(out)), int64(MaxFilterOutputBytes)))
	}
	// FULL decode, not a 3-byte magic check: a truncated JPEG must not reach
	// the send path.
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		return nil, fmt.Errorf("relay: filter output is not a valid JPEG: %w", err)
	}
	if b := img.Bounds(); b.Dx() > maxFilterOutputDimension || b.Dy() > maxFilterOutputDimension {
		return nil, fmt.Errorf("relay: filter output %dx%d exceeds %dpx", b.Dx(), b.Dy(), maxFilterOutputDimension)
	}
	return out, nil
}

// Available reports whether the ffmpeg binary is runnable.
func (r FilterRunner) Available() bool {
	bin := r.Bin
	if bin == "" {
		bin = "ffmpeg"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return false
	}
	return true
}

const (
	// MaxFilterInputBytes keeps the shared 16 MiB decode guard even though the
	// send path can carry a larger still: this path fully decodes the source
	// in-process AND lets ffmpeg decode it again, so it is a decode bound, not a
	// transport cap.
	MaxFilterInputBytes = media.MaxDecodeBytes
	// MaxFilterOutputBytes caps the produced JPEG, which is decoded in full
	// before the dimension check, so it stays at the decode guard.
	MaxFilterOutputBytes = media.MaxDecodeBytes
	// filterThreads caps encoder/decoder threads like the ffmpeg package.
	filterThreads = 4
	// maxFilterStderrBytes bounds the captured stderr; it is never surfaced.
	maxFilterStderrBytes = 4 << 10
	// maxFilterInputDimension / maxFilterOutputDimension stop a pixel bomb
	// before full decode allocates.
	maxFilterInputDimension  = 4096
	maxFilterOutputDimension = 8192
)

// cappedBuffer keeps at most limit bytes and drops the rest.
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.limit - c.buf.Len(); room > 0 {
		if len(p) <= room {
			c.buf.Write(p)
		} else {
			c.buf.Write(p[:room])
		}
	}
	return len(p), nil
}
