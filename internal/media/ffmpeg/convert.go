// convert.go — bounded source→target transcoding for the converter command
// family (.toimg, .tomp4/.togif, .webp2jpg/.webp2png, .tomp3/.tovn).
//
// Images are re-encoded in-process (dimension-checked decode + stdlib encode),
// so sticker→JPEG/PNG needs no external binary. Video and audio need ffmpeg:
// every call stages input into a private temp dir, passes discrete argv (never
// a shell string), caps wall time, stderr and output size, and verifies the
// produced container signature before any bytes leave this package.
//
// Animated WebP is demuxed frame-by-frame in pure Go because the stdlib WebP
// decoder rejects animated containers and the ffmpeg builds this project
// targets are not guaranteed to carry an animated-WebP decoder. Frames are
// decoded one at a time and spilled to PNG files, so peak memory stays at a
// single frame regardless of clip length.
package ffmpeg

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
)

// Format selects one converter output container/codec.
type Format string

const (
	FormatJPEG Format = "jpeg"
	FormatPNG  Format = "png"
	FormatMP4  Format = "mp4"
	FormatMP3  Format = "mp3"
	FormatOpus Format = "opus" // OGG/Opus — the voice-note codec WhatsApp expects
)

const (
	// MaxConvertInputBytes caps one converter source payload. WhatsApp media
	// can be far larger; conversion is refused above this rather than risking
	// a multi-hundred-MB decode on the 150 MB process budget.
	MaxConvertInputBytes = 16 << 20
	// MaxConvertOutputBytes caps what a conversion may produce.
	MaxConvertOutputBytes = 16 << 20
	// MaxConvertSeconds caps output duration. The command layer rejects longer
	// input up front so a legitimate max-length clip is never clipped here.
	MaxConvertSeconds = 600
	// maxConvertDimension rejects a crafted header before any pixel buffer is
	// allocated (v1 had no such guard).
	maxConvertDimension = 4096
	// maxAnimatedWebPFrames bounds the frame demux loop.
	maxAnimatedWebPFrames = 600
	// maxConvertStderrBytes bounds the retained ffmpeg diagnostics.
	maxConvertStderrBytes = 8 << 10
)

// Convert transcodes src into target, enforcing the byte and pixel budgets in
// this file. The returned bytes are signature-checked against target.
func Convert(ctx context.Context, src []byte, target Format) ([]byte, error) {
	if len(src) == 0 {
		return nil, errors.New("ffmpeg: empty conversion input")
	}
	if len(src) > MaxConvertInputBytes {
		return nil, fmt.Errorf("ffmpeg: input is %d bytes, over the %d byte converter cap", len(src), MaxConvertInputBytes)
	}
	var (
		out []byte
		err error
	)
	switch target {
	case FormatJPEG, FormatPNG:
		out, err = convertStill(src, target)
	case FormatMP4:
		out, err = convertVideo(ctx, src)
	case FormatMP3, FormatOpus:
		out, err = convertAudio(ctx, src, target)
	default:
		return nil, fmt.Errorf("ffmpeg: unsupported converter target %q", target)
	}
	if err != nil {
		return nil, err
	}
	if err := verifySignature(target, out); err != nil {
		return nil, err
	}
	return out, nil
}

// ── still images (no external binary) ──────────────────────────────────────

// convertStill re-encodes a still image. Animated WebP input uses its first
// frame (v1 imageToRaster did the same for static targets).
func convertStill(src []byte, target Format) ([]byte, error) {
	img, err := decodeStill(src)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if target == FormatJPEG {
		// JPEG has no alpha channel: composite onto white so transparent
		// pixels do not turn into the decoder's arbitrary backdrop.
		if err := jpeg.Encode(&buf, flattenOnWhite(img), &jpeg.Options{Quality: 90}); err != nil {
			return nil, fmt.Errorf("ffmpeg: jpeg encode: %w", err)
		}
	} else if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("ffmpeg: png encode: %w", err)
	}
	if buf.Len() > MaxConvertOutputBytes {
		return nil, fmt.Errorf("ffmpeg: encoded image is %d bytes, over the %d byte cap", buf.Len(), MaxConvertOutputBytes)
	}
	return buf.Bytes(), nil
}

// decodeStill decodes one still frame, falling back to the first frame of an
// animated WebP (which the stdlib decoder refuses).
func decodeStill(src []byte) (image.Image, error) {
	img, _, err := mediaimage.DecodeBounded(bytes.NewReader(src), int64(len(src)), maxConvertDimension)
	if err == nil {
		return img, nil
	}
	if !isAnimatedWebP(src) {
		return nil, fmt.Errorf("ffmpeg: decode image: %w", err)
	}
	var first image.Image
	walkErr := walkAnimatedWebPFrames(src, func(index, _ int, frame image.Image) error {
		if index == 0 {
			first = frame
		}
		return errStopWalk
	})
	if walkErr != nil && !errors.Is(walkErr, errStopWalk) {
		return nil, fmt.Errorf("ffmpeg: decode animated webp frame: %w", walkErr)
	}
	if first == nil {
		return nil, fmt.Errorf("ffmpeg: decode image: %w", err)
	}
	return first, nil
}

// flattenOnWhite draws img over an opaque white canvas, dropping alpha.
func flattenOnWhite(img image.Image) image.Image {
	b := img.Bounds()
	canvas := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	draw.Draw(canvas, canvas.Bounds(), img, b.Min, draw.Over)
	return canvas
}

// ── video / audio (ffmpeg) ─────────────────────────────────────────────────

// convertVideo produces an MP4. Animated WebP is demuxed to a PNG sequence
// first; anything else goes straight to ffmpeg.
func convertVideo(ctx context.Context, src []byte) ([]byte, error) {
	if !isAnimatedWebP(src) {
		return transcode(ctx, src, nil, videoOutputArgs())
	}
	dir, err := os.MkdirTemp(os.TempDir(), "rhinzero-conv-")
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: temp dir: %w", err)
	}
	defer os.RemoveAll(dir)

	frames, avgDelayMS, err := writeAnimatedWebPFrames(src, dir)
	if err != nil {
		return nil, err
	}
	if frames == 0 {
		return nil, errors.New("ffmpeg: animated webp carries no frames")
	}
	fps := frameRate(avgDelayMS)
	inArgs := []string{"-framerate", strconv.Itoa(fps)}
	pattern := filepath.Join(dir, "f_%04d.png")
	return runConvert(ctx, dir, pattern, inArgs, videoOutputArgs())
}

// convertAudio extracts the first audio stream as MP3 or OGG/Opus.
func convertAudio(ctx context.Context, src []byte, target Format) ([]byte, error) {
	var outArgs []string
	switch target {
	case FormatOpus:
		// v1 .tovn mislabeled a ptt as mp3; encode real Opus instead so the
		// voice note matches what WhatsApp expects for ptt:true.
		outArgs = []string{
			"-vn", "-map", "0:a:0",
			"-c:a", "libopus", "-f", "ogg",
			"-b:a", "48k", "-ac", "1", "-ar", "48000",
			"-map_metadata", "-1", "-application", "voip",
			"-compression_level", "5", "-page_duration", "20000",
		}
	default:
		outArgs = []string{"-vn", "-map", "0:a:0", "-c:a", "libmp3lame", "-f", "mp3", "-b:a", "128k", "-ar", "44100"}
	}
	outArgs = append(outArgs,
		"-t", strconv.Itoa(MaxConvertSeconds),
		"-fs", strconv.Itoa(MaxConvertOutputBytes),
	)
	return transcode(ctx, src, nil, outArgs)
}

// videoOutputArgs builds the MP4 encoder flags. The filter keeps both
// dimensions even (libx264/yuv420p requirement) and preserves the source audio
// track when one exists (-map 0:a?).
func videoOutputArgs() []string {
	return []string{
		"-map", "0:v:0", "-map", "0:a?",
		"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p",
		"-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2",
		"-c:a", "aac", "-movflags", "+faststart",
		"-t", strconv.Itoa(MaxConvertSeconds),
		"-f", "mp4",
		"-fs", strconv.Itoa(MaxConvertOutputBytes),
	}
}

// transcode stages src into a private temp dir and runs one ffmpeg pass.
// inArgs are pre-input flags; outArgs already carry the explicit -f muxer.
func transcode(ctx context.Context, src []byte, inArgs, outArgs []string) ([]byte, error) {
	dir, err := os.MkdirTemp(os.TempDir(), "rhinzero-conv-")
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: temp dir: %w", err)
	}
	defer os.RemoveAll(dir)

	inPath := filepath.Join(dir, "input.bin")
	if err := os.WriteFile(inPath, src, 0o600); err != nil {
		return nil, fmt.Errorf("ffmpeg: stage input: %w", err)
	}
	return runConvert(ctx, dir, inPath, inArgs, outArgs)
}

// runConvert executes ffmpeg with discrete argv and returns the output bytes.
// The context deadline, stderr cap and output cap are all enforced here.
func runConvert(ctx context.Context, dir, inputArg string, inArgs, outArgs []string) ([]byte, error) {
	r := NewRunner()
	if r.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.Timeout)
		defer cancel()
	}
	outPath := filepath.Join(dir, "output.bin")
	argv := []string{"-hide_banner", "-nostdin", "-y", "-loglevel", "error"}
	argv = append(argv, inArgs...)
	argv = append(argv, "-i", inputArg)
	argv = append(argv, outArgs...)
	argv = append(argv, outPath)

	cmd := exec.CommandContext(ctx, r.Bin, argv...)
	stderr := &cappedBuffer{limit: maxConvertStderrBytes}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("ffmpeg: conversion timed out after %s", r.Timeout)
		}
		return nil, fmt.Errorf("ffmpeg: conversion failed: %w%s", err, stderr.suffix())
	}
	info, err := os.Stat(outPath)
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: conversion produced no output: %w", err)
	}
	if info.Size() > MaxConvertOutputBytes {
		return nil, fmt.Errorf("ffmpeg: output is %d bytes, over the %d byte cap", info.Size(), MaxConvertOutputBytes)
	}
	out, err := os.ReadFile(outPath)
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: read output: %w", err)
	}
	return out, nil
}

// ── animated WebP demux (pure Go) ──────────────────────────────────────────

// errStopWalk ends walkAnimatedWebPFrames early (callers that only need the
// first frame).
var errStopWalk = errors.New("ffmpeg: stop frame walk")

// isAnimatedWebP reports whether src is a RIFF/WEBP container with animation
// chunks. It reads container structure only — no pixel decoding.
func isAnimatedWebP(src []byte) bool {
	if len(src) < 12 || string(src[0:4]) != "RIFF" || string(src[8:12]) != "WEBP" {
		return false
	}
	off := 12
	for off+8 <= len(src) {
		fourcc := string(src[off : off+4])
		size := int(binary.LittleEndian.Uint32(src[off+4 : off+8]))
		if size < 0 || off+8+size > len(src) {
			return false
		}
		if fourcc == "ANIM" || fourcc == "ANMF" {
			return true
		}
		off += 8 + size + (size & 1)
	}
	return false
}

// walkAnimatedWebPFrames decodes each ANMF frame one at a time and hands it to
// fn with its index and display delay in milliseconds.
//
// shortcut: each frame is decoded standalone, so a frame that relies on the
// animated-WebP blend/dispose flags to composite over the previous canvas may
// render with transparent gaps. Frames written by WhatsApp stickers carry
// their own full image, so this matches v1's node-webpmux demux in practice.
func walkAnimatedWebPFrames(src []byte, fn func(index, delayMS int, frame image.Image) error) error {
	off := 12
	index := 0
	for off+8 <= len(src) {
		fourcc := string(src[off : off+4])
		size := int(binary.LittleEndian.Uint32(src[off+4 : off+8]))
		start := off + 8
		if size < 0 || start+size > len(src) {
			return errors.New("ffmpeg: animated webp chunk exceeds the buffer")
		}
		if fourcc == "ANMF" {
			if index >= maxAnimatedWebPFrames {
				return fmt.Errorf("ffmpeg: animated webp exceeds the %d frame cap", maxAnimatedWebPFrames)
			}
			// ANMF payload: 3B x, 3B y, 3B width-1, 3B height-1, 3B duration
			// (ms), 1B flags, then the frame's own image sub-chunks.
			if size < 16 {
				return errors.New("ffmpeg: animated webp frame header is truncated")
			}
			payload := src[start : start+size]
			delayMS := int(readUint24(payload[12:15]))
			// ANMF payload[6:9] = width-1, payload[9:12] = height-1 (24-bit).
			frameW := int(readUint24(payload[6:9])) + 1
			frameH := int(readUint24(payload[9:12])) + 1
			frame, err := decodeWebPFrame(payload[16:], frameW, frameH)
			if err != nil {
				return fmt.Errorf("ffmpeg: animated webp frame %d: %w", index, err)
			}
			if err := fn(index, delayMS, frame); err != nil {
				return err
			}
			index++
		}
		off = start + size + (size & 1)
	}
	return nil
}

// decodeWebPFrame rebuilds a standalone still WebP from one ANMF payload and
// decodes it through the dimension-checked decoder. frameW/frameH are the
// ANMF canvas dimensions (24-bit width-1/height-1 + 1).
func decodeWebPFrame(payload []byte, frameW, frameH int) (image.Image, error) {
	chunks, hasAlpha, err := frameChunks(payload)
	if err != nil {
		return nil, err
	}
	body := make([]byte, 0, len(chunks)+18)
	if hasAlpha {
		// The alpha flag lives on the container's VP8X; the frame's ALPH chunk
		// alone is not enough for the decoder to apply it. The canvas size must
		// match the frame, or an alpha frame decodes into a zero-sized image.
		vp8x := make([]byte, 18)
		copy(vp8x, "VP8X")
		binary.LittleEndian.PutUint32(vp8x[4:], 10)
		vp8x[8] = 0x10 // ALPHA_FLAG
		writeUint24(vp8x[12:15], frameW-1)
		writeUint24(vp8x[15:18], frameH-1)
		body = append(body, vp8x...)
	}
	body = append(body, chunks...)
	container := make([]byte, 0, 12+len(body))
	container = append(container, "RIFF"...)
	container = binary.LittleEndian.AppendUint32(container, uint32(4+len(body)))
	container = append(container, "WEBP"...)
	container = append(container, body...)

	img, _, err := mediaimage.DecodeBounded(bytes.NewReader(container), int64(len(container)), maxConvertDimension)
	if err != nil {
		return nil, err
	}
	return img, nil
}

// frameChunks copies the sub-chunks of one ANMF payload, normalising RIFF pad
// bytes so the rebuilt container stays well-formed.
func frameChunks(payload []byte) ([]byte, bool, error) {
	var (
		out      []byte
		hasAlpha bool
	)
	off := 0
	for off+8 <= len(payload) {
		fourcc := string(payload[off : off+4])
		size := int(binary.LittleEndian.Uint32(payload[off+4 : off+8]))
		start := off + 8
		if size < 0 || start+size > len(payload) {
			return nil, false, errors.New("ffmpeg: animated webp frame chunk exceeds the buffer")
		}
		if fourcc == "ALPH" {
			hasAlpha = true
		}
		out = append(out, payload[off:start+size]...)
		if size&1 == 1 {
			out = append(out, 0)
		}
		off = start + size + (size & 1)
	}
	if len(out) == 0 {
		return nil, false, errors.New("ffmpeg: animated webp frame carries no image chunk")
	}
	return out, hasAlpha, nil
}

// writeAnimatedWebPFrames spills every frame to dir as PNG and reports the
// frame count plus the average display delay (0 when the container omits it).
func writeAnimatedWebPFrames(src []byte, dir string) (int, int, error) {
	count := 0
	totalDelay := 0
	err := walkAnimatedWebPFrames(src, func(index, delayMS int, frame image.Image) error {
		var buf bytes.Buffer
		if err := png.Encode(&buf, frame); err != nil {
			return fmt.Errorf("ffmpeg: encode frame %d: %w", index, err)
		}
		name := filepath.Join(dir, fmt.Sprintf("f_%04d.png", index))
		if err := os.WriteFile(name, buf.Bytes(), 0o600); err != nil {
			return fmt.Errorf("ffmpeg: write frame %d: %w", index, err)
		}
		count++
		totalDelay += delayMS
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	if count == 0 {
		return 0, 0, nil
	}
	return count, totalDelay / count, nil
}

// frameRate converts an average frame delay into an fps clamp that matches
// v1's localConvert range (5..30).
func frameRate(avgDelayMS int) int {
	if avgDelayMS < 20 {
		avgDelayMS = 20
	}
	fps := (1000 + avgDelayMS/2) / avgDelayMS
	if fps < 5 {
		return 5
	}
	if fps > 30 {
		return 30
	}
	return fps
}

// readUint24 reads a little-endian 24-bit unsigned value.
func readUint24(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
}

// writeUint24 writes a little-endian 24-bit unsigned value into b[:3].
func writeUint24(b []byte, v int) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
}

// ── output verification ────────────────────────────────────────────────────

// verifySignature rejects output whose bytes do not match target, so a
// container mix-up can never be sent to WhatsApp labelled as something else.
func verifySignature(target Format, out []byte) error {
	ok := false
	switch target {
	case FormatJPEG:
		ok = len(out) >= 3 && out[0] == 0xFF && out[1] == 0xD8 && out[2] == 0xFF
	case FormatPNG:
		ok = bytes.HasPrefix(out, []byte("\x89PNG\r\n\x1a\n"))
	case FormatMP4:
		ok = len(out) >= 8 && string(out[4:8]) == "ftyp"
	case FormatMP3:
		ok = bytes.HasPrefix(out, []byte("ID3")) || (len(out) >= 2 && out[0] == 0xFF && out[1]&0xE0 == 0xE0)
	case FormatOpus:
		ok = bytes.HasPrefix(out, []byte("OggS"))
	}
	if !ok {
		return fmt.Errorf("ffmpeg: output does not look like %s (%d bytes)", target, len(out))
	}
	return nil
}

// ── small helpers ──────────────────────────────────────────────────────────

// cappedBuffer keeps at most limit bytes and silently drops the rest, so a
// chatty ffmpeg cannot balloon memory.
type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.limit - c.buf.Len(); room > 0 {
		if len(p) <= room {
			c.buf.Write(p)
		} else {
			c.buf.Write(p[:room])
			c.truncated = true
		}
	} else if len(p) > 0 {
		c.truncated = true
	}
	return len(p), nil
}

// suffix returns the retained diagnostics as a " — detail" fragment, trimmed
// to the tail where ffmpeg puts the real cause.
func (c *cappedBuffer) suffix() string {
	detail := strings.TrimSpace(c.buf.String())
	if detail == "" {
		return ""
	}
	if len(detail) > 500 {
		detail = detail[len(detail)-500:]
	}
	return ": " + detail
}
