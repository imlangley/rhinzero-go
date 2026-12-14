package ffmpeg

// cwebp.go — production still-image WebP encoding through the cwebp CLI.
//
// cwebp is preferred for still formats it can decode (PNG/JPEG/TIFF/static
// WebP per the official docs); GIF, animated PNG/WebP and HEIC/AVIF keep the
// existing ffmpeg route. cwebp runs on a staged temp file with discrete argv
// (no shell), a bounded wall time (Runner.Timeout) and temp root
// (Runner.TempRoot), capped stderr and a bounded output read; the caller
// injects the shared sticker EXIF.

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/proctree"
	_ "golang.org/x/image/tiff" // register TIFF for header-only dimension validation
	"golang.org/x/image/webp"
)

const (
	// cwebpMaxInputBytes and cwebpMaxOutputBytes bound the still staging buffer
	// and the encoded WebP at the shared 16 MiB decode guard: a 512px canvas
	// needs under 1 MiB, so this is already generous. An input above it takes
	// the ffmpeg route instead of failing inside cwebp.
	cwebpMaxInputBytes  = media.MaxDecodeBytes
	cwebpMaxOutputBytes = media.MaxDecodeBytes
	// cwebpTimeout is the default per-run cap; Runner.Timeout overrides it.
	cwebpTimeout = 60 * time.Second
	// cwebpStderrBytes bounds the retained cwebp diagnostics.
	cwebpStderrBytes = 8 << 10
	// cwebpLosslessPreset uses the documented default lossless effort (-z 6).
	cwebpLosslessPreset = 6
)

// cwebpBinary resolves the cwebp executable: an explicit CWEBP_BINARY wins,
// otherwise PATH is searched. It is deliberately uncached so an override or a
// freshly installed binary is honoured per call (matching ffprobeBinary).
func cwebpBinary() string {
	if v := os.Getenv("CWEBP_BINARY"); v != "" {
		return v
	}
	if p, err := exec.LookPath("cwebp"); err == nil {
		return p
	}
	return "cwebp"
}

// cwebpAvailable reports whether the resolved cwebp binary can be found.
func cwebpAvailable() bool {
	_, err := exec.LookPath(cwebpBinary())
	return err == nil
}

// cwebpSupportsInput reports whether src is a still format the real cwebp can
// decode (PNG/JPEG/TIFF/static WebP). GIF, animated PNG/WebP and HEIC/AVIF
// return false so they keep the existing ffmpeg route instead of failing
// inside cwebp.
func cwebpSupportsInput(src []byte) bool {
	switch {
	case len(src) >= 8 && bytes.HasPrefix(src, []byte("\x89PNG\r\n\x1a\n")):
		return !isAnimatedPNG(src)
	case len(src) >= 3 && src[0] == 0xFF && src[1] == 0xD8 && src[2] == 0xFF:
		return true
	case len(src) >= 12 && string(src[0:4]) == "RIFF" && string(src[8:12]) == "WEBP":
		return !isAnimatedWebP(src)
	case len(src) >= 4 && isTIFFMagic(src):
		return true
	}
	return false
}

// isAnimatedPNG reports an APNG acTL chunk before the first IDAT. cwebp refuses
// animated PNG, so such inputs must keep the existing pure-Go/ffmpeg route.
func isAnimatedPNG(src []byte) bool {
	if len(src) < 8 || !bytes.HasPrefix(src, []byte("\x89PNG\r\n\x1a\n")) {
		return false
	}
	off := 8
	for off+12 <= len(src) {
		size := int(binary.BigEndian.Uint32(src[off : off+4]))
		typ := string(src[off+4 : off+8])
		if size < 0 || off+12+size > len(src) {
			return false
		}
		if typ == "acTL" {
			return true
		}
		if typ == "IDAT" || typ == "IEND" {
			return false
		}
		off += 12 + size
	}
	return false
}

// isTIFFMagic reports the little- or big-endian TIFF header.
func isTIFFMagic(src []byte) bool {
	return (src[0] == 'I' && src[1] == 'I' && src[2] == 0x2A && src[3] == 0x00) ||
		(src[0] == 'M' && src[1] == 'M' && src[2] == 0x00 && src[3] == 0x2A)
}

// cwebpValidateBounds rejects a declared image size over the shared Burik
// source bounds (8192 px side, 32 Mi px) before any pixel buffer is allocated.
// These caps are deliberately not the converter's 2048/4096 still caps.
func cwebpValidateBounds(width, height int) error {
	if width <= 0 || height <= 0 {
		return errors.New("ffmpeg: cwebp image dimensions are not measurable")
	}
	if width > burikMaxDimension || height > burikMaxDimension {
		return fmt.Errorf("ffmpeg: cwebp image is %dx%d, over the %dpx side cap", width, height, burikMaxDimension)
	}
	if area := int64(width) * int64(height); area > burikMaxPixels {
		return fmt.Errorf("ffmpeg: cwebp image is %dx%d (%d px), over the %dpx area cap", width, height, area, burikMaxPixels)
	}
	return nil
}

// cwebpValidateInput reads only the image header (image.DecodeConfig) and
// applies cwebpValidateBounds, so a compressed header cannot declare a huge
// pixel buffer before the cwebp subprocess launches. PNG/JPEG/WebP decoders are
// registered by the package's existing imports; TIFF by the blank import above.
func cwebpValidateInput(src []byte) error {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(src))
	if err != nil {
		return fmt.Errorf("ffmpeg: cwebp cannot read image dimensions: %w", err)
	}
	return cwebpValidateBounds(cfg.Width, cfg.Height)
}

// cwebpLimits resolves the per-run timeout and temp root from an optional
// Runner, keeping the existing API (Runner.Timeout / Runner.TempRoot) authoritative.
func cwebpLimits(r *Runner) (time.Duration, string) {
	timeout := cwebpTimeout
	tempRoot := ""
	if r != nil {
		if r.Timeout > 0 {
			timeout = r.Timeout
		}
		tempRoot = r.TempRoot
	}
	return timeout, tempRoot
}

// encodeImageToWebP runs one lossy cwebp pass on src at tier.
func encodeImageToWebP(ctx context.Context, r *Runner, src []byte, tier Tier) ([]byte, error) {
	return runCWebP(ctx, r, src, func(inPath, outPath string) []string {
		return cwebpStillArgs(tier, inPath, outPath)
	})
}

// encodeImageToWebPLossless runs one lossless cwebp pass. side>0 stretches to
// side×side; side==0 encodes the source pixels unchanged (exact lossless).
func encodeImageToWebPLossless(ctx context.Context, r *Runner, src []byte, side int) ([]byte, error) {
	return runCWebP(ctx, r, src, func(inPath, outPath string) []string {
		return cwebpLosslessArgs(side, inPath, outPath)
	})
}

// runCWebP stages src to a temp file, runs cwebp once, and validates the
// output. Bounds, timeout, cancellation, stderr and output size are enforced
// here so both the lossy and lossless callers share one contract.
func runCWebP(ctx context.Context, r *Runner, src []byte, build func(inPath, outPath string) []string) ([]byte, error) {
	if len(src) == 0 {
		return nil, errors.New("ffmpeg: empty image input")
	}
	if len(src) > cwebpMaxInputBytes {
		return nil, tooLarge(fmt.Sprintf("ffmpeg: cwebp input is %d bytes, over the %d byte cap", len(src), cwebpMaxInputBytes), uint64(len(src)), cwebpMaxInputBytes)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ffmpeg: cwebp canceled before staging: %w", err)
	}
	if err := cwebpValidateInput(src); err != nil {
		return nil, err
	}
	timeout, tempRoot := cwebpLimits(r)
	dir, err := os.MkdirTemp(tempRoot, "rhinzero-cwebp-")
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: cwebp temp dir: %w", err)
	}
	defer os.RemoveAll(dir)
	inPath := filepath.Join(dir, "input.img")
	outPath := filepath.Join(dir, "output.webp")
	if err := os.WriteFile(inPath, src, 0o600); err != nil {
		return nil, fmt.Errorf("ffmpeg: cwebp stage input: %w", err)
	}
	jctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(jctx, cwebpBinary(), build(inPath, outPath)...)
	proctree.Configure(cmd, proctree.DefaultGrace)
	stderr := &cappedBuffer{limit: cwebpStderrBytes}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := jctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("ffmpeg: cwebp aborted after %v: %w", timeout, ctxErr)
		}
		return nil, fmt.Errorf("ffmpeg: cwebp: %w%s", err, stderr.suffix())
	}
	out, err := readBoundedFile(outPath, cwebpMaxOutputBytes)
	if err != nil {
		return nil, err
	}
	if !isWebPStill(out) {
		return nil, fmt.Errorf("ffmpeg: cwebp output is not a decodable static WebP (%d bytes)", len(out))
	}
	return out, nil
}

// cwebpStillArgs builds the lossy still-image cwebp argv. -metadata none drops
// source EXIF/XMP/ICC (the shared InjectEXIF step adds only the sticker EXIF);
// -m 4 is libwebp's default method; -resize stretches both axes to MaxSide
// exactly, the same fill rule as the ffmpeg squareFilter path.
func cwebpStillArgs(tier Tier, inPath, outPath string) []string {
	return []string{
		"-quiet",
		"-metadata", "none",
		"-q", strconv.Itoa(tier.Quality),
		"-m", "4",
		"-resize", strconv.Itoa(tier.MaxSide), strconv.Itoa(tier.MaxSide),
		inPath,
		"-o", outPath,
	}
}

// cwebpLosslessArgs uses -z 6; effort levels are not comparable across encoders.
// side==0 omits -resize so a 512 input keeps its visible pixels lossless.
// -q/-m are deliberately absent: they would invalidate -z.
func cwebpLosslessArgs(side int, inPath, outPath string) []string {
	args := []string{
		"-quiet",
		"-metadata", "none",
		"-lossless",
		"-z", strconv.Itoa(cwebpLosslessPreset),
	}
	if side > 0 {
		args = append(args, "-resize", strconv.Itoa(side), strconv.Itoa(side))
	}
	return append(args, inPath, "-o", outPath)
}

// isWebPStill reports whether b is a well-formed, decodable static WebP. It
// rejects empty/truncated/animated containers and reads only the header
// (DecodeConfig) so validation never allocates a full pixel buffer.
func isWebPStill(b []byte) bool {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return false
	}
	if isAnimatedWebP(b) {
		return false
	}
	if _, ok := riffEnd(b); !ok {
		return false
	}
	cfg, err := webp.DecodeConfig(bytes.NewReader(b))
	return err == nil && cfg.Width > 0 && cfg.Height > 0
}
