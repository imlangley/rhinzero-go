// thumbnail.go — bounded JPEG preview generation for inline media.
//
// A WhatsApp image/video leaf without jpegThumbnail renders as a grey
// placeholder until the media download completes. The preview is derived from
// the real payload: stills decode in-process, video takes one bounded ffmpeg
// frame. Nothing here changes the uploaded bytes, container or codec policy.
package wa

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/disintegration/imaging"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/proctree"
)

const (
	// thumbnailEdge matches v1's 100 px preview (media.js auto-generation).
	thumbnailEdge = 100
	// thumbnailFFmpegTimeout matches v1's 15 s frame budget, still capped by
	// the runner's configured timeout.
	thumbnailFFmpegTimeout = 15 * time.Second
	// thumbnailFormatWhitelist is limited to the container families mediaMime
	// accepts for video plus the mjpeg output muxer; ffmpeg only ever sees one
	// staged file, so no network or playlist demuxer is reachable.
	thumbnailFormatWhitelist = "mov,matroska,webm,avi,mjpeg"
)

var thumbnailJPEGQualities = [...]int{70, 60, 40}

// ensureThumbnail leaves a supplied preview untouched and derives one for an
// image/video that has none. Document previews stay caller-supplied.
func ensureThumbnail(ctx context.Context, spec MediaSpec) (MediaSpec, error) {
	if len(spec.JPEGThumbnail) > 0 || (spec.Kind != MediaKindImage && spec.Kind != MediaKindVideo) {
		return spec, nil
	}
	if err := ctx.Err(); err != nil {
		return spec, fmt.Errorf("wa: %s thumbnail: %w", spec.Kind, err)
	}
	var (
		thumb []byte
		err   error
	)
	switch spec.Kind {
	case MediaKindImage:
		// Opening a huge image takes too much memory: it goes without a preview.
		if int64(spec.width)*int64(spec.height) > maxImagePixels {
			return spec, nil
		}
		thumb, err = imageThumbnailJPEG(spec.Data)
	case MediaKindVideo:
		thumb, err = videoThumbnailJPEG(ctx, spec.Data)
	}
	if err != nil {
		return spec, fmt.Errorf("wa: %s thumbnail: %w", spec.Kind, err)
	}
	if err := ctx.Err(); err != nil {
		return spec, fmt.Errorf("wa: %s thumbnail: %w", spec.Kind, err)
	}
	if err := validateJPEGThumbnail(spec.Kind, thumb); err != nil {
		return spec, err
	}
	spec.JPEGThumbnail = thumb
	return spec, nil
}

// imageThumbnailJPEG re-encodes a bounded still into a small JPEG. The source
// bytes stay untouched; only the preview is produced here.
func imageThumbnailJPEG(data []byte) ([]byte, error) {
	img, _, err := mediaimage.DecodeBounded(bytes.NewReader(data), int64(len(data)), math.MaxInt)
	if err != nil {
		return nil, fmt.Errorf("decode image: %w", err)
	}
	return encodeThumbnailJPEG(img)
}

func encodeThumbnailJPEG(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("empty image")
	}
	bounds := img.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		return nil, fmt.Errorf("empty image")
	}
	if bounds.Dx() > thumbnailEdge || bounds.Dy() > thumbnailEdge {
		img = imaging.Fit(img, thumbnailEdge, thumbnailEdge, imaging.Lanczos)
	}
	// shortcut: flattenOnWhite borrows the JPEG encoder's RGBA fast path for
	// opaque 8-bit inputs instead of copying them onto a white canvas.
	img = flattenOnWhite(img)
	var buf bytes.Buffer
	for _, quality := range thumbnailJPEGQualities {
		buf.Reset()
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, fmt.Errorf("encode jpeg: %w", err)
		}
		if buf.Len() <= maxThumbnailBytes {
			return buf.Bytes(), nil
		}
	}
	return nil, fmt.Errorf("jpeg preview: %w", media.TooLarge(uint64(buf.Len()), maxThumbnailBytes))
}

// flattenOnWhite drops alpha onto an opaque backdrop so a transparent PNG does
// not turn into a black preview when encoded as JPEG.
func flattenOnWhite(img image.Image) image.Image {
	// shortcut: opaque 8-bit RGBA/NRGBA already match the encoder's fast path;
	// NRGBA with alpha=255 has byte-identical Pix to RGBA, so borrow it read-only.
	switch m := img.(type) {
	case *image.RGBA:
		if m.Opaque() {
			return m
		}
	case *image.NRGBA:
		if m.Opaque() {
			return &image.RGBA{Pix: m.Pix, Stride: m.Stride, Rect: m.Rect}
		}
	}
	bounds := img.Bounds()
	canvas := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	draw.Draw(canvas, canvas.Bounds(), img, bounds.Min, draw.Over)
	return canvas
}

// videoThumbnailJPEG extracts one real decoded frame through a bounded ffmpeg
// run. Failure is explicit and happens before upload; the video payload itself
// is never transcoded or rewritten.
func videoThumbnailJPEG(ctx context.Context, data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("empty video payload")
	}
	if int64(len(data)) > maxInlineVideoBytes {
		return nil, fmt.Errorf("video payload: %w", media.TooLarge(uint64(len(data)), maxInlineVideoBytes))
	}
	runner := ffmpeg.NewRunner()
	timeout := thumbnailFFmpegTimeout
	if runner.Timeout > 0 && runner.Timeout < timeout {
		timeout = runner.Timeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	dir, err := os.MkdirTemp(runner.TempRoot, "rhinzero-thumb-")
	if err != nil {
		return nil, fmt.Errorf("temp dir: %w", err)
	}
	defer os.RemoveAll(dir)
	inPath := filepath.Join(dir, "input.bin")
	if err := os.WriteFile(inPath, data, 0o600); err != nil {
		return nil, fmt.Errorf("stage input: %w", err)
	}
	scale := fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease,setsar=1", thumbnailEdge, thumbnailEdge)
	argv := []string{
		"-hide_banner", "-nostdin", "-y", "-loglevel", "error",
		"-protocol_whitelist", "file,pipe",
		"-format_whitelist", thumbnailFormatWhitelist,
		"-filter_threads", "1", "-threads", "2",
		"-i", inPath,
		"-map", "0:v:0", "-frames:v", "1", "-an", "-sn",
		"-vf", scale,
		"-c:v", "mjpeg", "-q:v", "4", "-threads", "1",
		"-f", "mjpeg", "-fs", strconv.Itoa(maxThumbnailBytes + 1),
		"pipe:1",
	}
	cmd := exec.CommandContext(runCtx, runner.Bin, argv...)
	proctree.Configure(cmd, proctree.DefaultGrace)
	stderr := &cappedBuffer{max: 4 << 10}
	stdout := &cappedBuffer{max: maxThumbnailBytes + 1}
	cmd.Stderr = stderr
	cmd.Stdout = stdout
	if err := cmd.Run(); err != nil {
		if ctxErr := runCtx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("ffmpeg: %w", ctxErr)
		}
		return nil, fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(stderr.buf.String()))
	}
	if stdout.overflow {
		return nil, fmt.Errorf("ffmpeg output: %w", media.AtLeast(uint64(stdout.buf.Len()+1), maxThumbnailBytes))
	}
	out := stdout.buf.Bytes()
	if len(out) == 0 {
		return nil, fmt.Errorf("ffmpeg produced no JPEG")
	}
	if len(out) > maxThumbnailBytes {
		return nil, fmt.Errorf("ffmpeg output: %w", media.TooLarge(uint64(len(out)), maxThumbnailBytes))
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		return nil, fmt.Errorf("ffmpeg output is not a JPEG: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > thumbnailEdge || cfg.Height > thumbnailEdge {
		return nil, fmt.Errorf("ffmpeg output dimensions %dx%d exceed %d", cfg.Width, cfg.Height, thumbnailEdge)
	}
	return out, nil
}
