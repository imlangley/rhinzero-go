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
//
// Supported animated-WebP subset: whole-canvas frames only (offset 0,0 and the
// frame size equal to the VP8X canvas) with blend=0/dispose=0. Any partial
// frame, or the alpha-blend/dispose flags that need the previous canvas, is
// rejected with an error rather than rendered standalone (which would show a
// transparent gap). That matches WhatsApp stickers and ffmpeg's libwebp output;
// a container outside the subset fails honestly instead of half-converting.
package ffmpeg

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/proctree"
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
	MaxConvertInputBytes = 64 << 20
	// MaxConvertOutputBytes caps what a conversion may produce. A 64 MB source
	// can legitimately transcode to more than 16 MB; the caller's send cap
	// remains the final bound.
	MaxConvertOutputBytes = 64 << 20
	// MaxConvertFileBytes is the file-output cap for large videos. The payload
	// stays on disk; the bitrate target is MaxWhatsAppVideoBytes.
	MaxConvertFileBytes = 512 << 20
	// MaxWhatsAppVideoBytes is the observed safe inline-video ceiling: 93.7 MiB
	// was accepted, while 255 MB returned HTTP 413. 95 MiB keeps a margin below
	// the FAQ's 100 MB and is the one cap used from download to send.
	MaxWhatsAppVideoBytes = 95 << 20
	// MaxNormalizeInputBytes caps what NormalizeVideoForWhatsApp will stage to
	// probe. It is larger than MaxConvertInputBytes on purpose: an already
	// compatible video above the conversion cap is still passed through, while
	// an incompatible one fails inside Convert's own 16 MiB guard.
	MaxNormalizeInputBytes = 64 << 20
	// MaxConvertSeconds caps output duration. checkSourceBounds rejects a
	// source longer than this before any transcode, so -t never silently
	// truncates a legitimate clip (see convertVideo/convertAudio).
	MaxConvertSeconds = 600
	// maxConvertDimension rejects a crafted header before any pixel buffer is
	// allocated (v1 had no such guard). 2048 keeps a decoded still plus the
	// JPEG white canvas near 32 MB (2048*2048*4 twice), so a single conversion
	// stays well inside the 150 MB process budget instead of the ~128 MB a
	// 4096 px still would need for decode+flatten.
	maxConvertDimension = 2048
	// maxConvertVideoDimension is the per-side cap for a native video frame.
	// ffmpeg decodes it in its own process (one frame at a time), so it may be
	// larger than the in-process still budget while still bounded.
	maxConvertVideoDimension = 4096
	// maxConvertStderrBytes bounds the retained ffmpeg diagnostics.
	maxConvertStderrBytes = 8 << 10
	// maxAnimatedWebPFrames bounds the frame demux loop (600 frames at the
	// slowest 5 fps clamp is a 2-minute clip).
	maxAnimatedWebPFrames = 600
	// maxAnimatedTempBytes bounds the cumulative PNG bytes spilled for one
	// animated-WebP clip before ffmpeg runs.
	maxAnimatedTempBytes = 64 << 20
	// maxProbeOutputBytes bounds one ffprobe stdout read.
	maxProbeOutputBytes = 64 << 10
	// maxProbeSeconds bounds the ffprobe wall time.
	maxProbeSeconds = 15
	// convertThreads caps encoder/decoder threads so one conversion cannot
	// saturate a 150 MB host.
	convertThreads = 4
	// convertHardCap only stops a pathological runaway; 600s is the longest
	// accepted source, so a real encode has ample headroom.
	convertHardCap = 30 * time.Minute
)

// convertNoProgressTimeout is a stall detector, not a work limit: a legitimate
// long encode keeps emitting out_time and is never cut off. A var so the
// watchdog test does not wait a real minute.
var convertNoProgressTimeout = 60 * time.Second

// Convert transcodes src into target, enforcing the byte and pixel budgets in
// this file. The returned bytes are signature-checked against target.
func Convert(ctx context.Context, src []byte, target Format) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ffmpeg: conversion canceled: %w", err)
	}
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
		out, err = convertStill(ctx, src, target)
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

// NormalizeVideoForWhatsApp returns src unchanged when ffprobe proves it is
// already H.264/yuv420p with AAC (or no) audio; otherwise it transcodes through
// Convert(ctx, src, FormatMP4). An unmeasurable or unbounded source fails
// closed: only a proven compatible stream earns the zero-copy fast path.
func NormalizeVideoForWhatsApp(ctx context.Context, src []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ffmpeg: normalization canceled: %w", err)
	}
	if len(src) == 0 {
		return nil, errors.New("ffmpeg: empty video input")
	}
	if len(src) > MaxNormalizeInputBytes {
		return nil, fmt.Errorf("ffmpeg: video is %d bytes, over the %d byte normalization probe cap", len(src), MaxNormalizeInputBytes)
	}
	info, err := probeSource(ctx, src)
	if err != nil {
		return nil, err
	}
	if err := validateSource(info, sourceVideo); err != nil {
		return nil, err
	}
	// Codec compatibility alone is not enough: callers label the result
	// video/mp4. ffprobe reports MOV and MP4 under one format_name, so the
	// bytes carry the only reliable container proof.
	if whatsAppVideoCompatible(info) && isMP4VideoContainer(src) {
		return src, nil
	}
	return Convert(ctx, src, FormatMP4)
}

// RepairMalformedVideoAudio re-encodes only the audio track when the video
// decodes but its audio does not. Some TikTok AAC streams carry a PCE layout
// swresample rejects ("2 channels (LFE+LFE2)"); WhatsApp then reports the whole
// file as broken. The video is copied, so the repair stays cheap. A clean,
// absent or unmeasurable audio track returns src unchanged.
func RepairMalformedVideoAudio(ctx context.Context, src []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ffmpeg: audio repair canceled: %w", err)
	}
	if len(src) == 0 {
		return nil, errors.New("ffmpeg: empty video input")
	}
	if len(src) > MaxNormalizeInputBytes {
		return src, nil // too large to stage for a cheap repair; keep old behavior
	}
	info, err := probeSource(ctx, src)
	if err != nil {
		return src, nil
	}
	return RepairMalformedVideoAudioProbed(ctx, src, info)
}

// RepairMalformedVideoAudioProbed is the same repair with an existing probe,
// so the send path measures the source once instead of twice.
func RepairMalformedVideoAudioProbed(ctx context.Context, src []byte, info sourceMetadata) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ffmpeg: audio repair canceled: %w", err)
	}
	if len(src) == 0 {
		return nil, errors.New("ffmpeg: empty video input")
	}
	if len(src) > MaxNormalizeInputBytes {
		return src, nil
	}
	if !info.HasVideo || !info.HasAudio {
		return src, nil
	}
	if !NewRunner().Available() {
		return src, nil // cannot repair without ffmpeg; keep old behavior
	}
	if err := decodeAudio(ctx, src); err == nil {
		return src, nil
	}
	out, err := transcode(ctx, src, nil, repairAudioArgs())
	if err != nil {
		return nil, err
	}
	if !isMP4VideoContainer(out) {
		return nil, errors.New("ffmpeg: repaired video is not an MP4 container")
	}
	if err := decodeAudio(ctx, out); err != nil {
		return nil, fmt.Errorf("ffmpeg: repaired audio still does not decode: %w", err)
	}
	return out, nil
}

// ConvertVideoForWhatsApp transcodes a bounded, already-audio-repaired source
// to H.264 while preserving the source resolution and frame rate. Only the
// codec changes (the phone rejects the original HEVC); the even-dimension
// filter is the only geometry adjustment libx264/yuv420p requires. Ultrafast
// keeps the pass fast. The caller already validated the source bounds and the
// send path still enforces its own byte cap.
func ConvertVideoForWhatsApp(ctx context.Context, src []byte, info sourceMetadata) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ffmpeg: conversion canceled: %w", err)
	}
	if len(src) == 0 {
		return nil, errors.New("ffmpeg: empty video input")
	}
	out, err := transcode(ctx, src, nil, videoConvertArgs(info, MaxConvertOutputBytes))
	if err != nil {
		return nil, err
	}
	if !isMP4VideoContainer(out) {
		return nil, errors.New("ffmpeg: converted video is not an MP4 container")
	}
	return out, nil
}

// ConvertVideoFileForWhatsApp is the file-to-file form for videos too large to
// hold in RAM. Same codec/resolution/fps policy; the output stays on disk and
// the bitrate is capped so the result fits the WhatsApp server ceiling.
func ConvertVideoFileForWhatsApp(ctx context.Context, inputPath, outputPath string, info sourceMetadata) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ffmpeg: conversion canceled: %w", err)
	}
	if err := runConvertTo(ctx, inputPath, outputPath, nil, videoConvertFileArgs(info), int64(MaxConvertFileBytes)); err != nil {
		return err
	}
	if !isMP4VideoContainerFile(outputPath) {
		return errors.New("ffmpeg: converted video is not an MP4 container")
	}
	return nil
}

// videoConvertFileArgs caps the video bitrate to MaxWhatsAppVideoBytes so a
// 4K source does not transcode into a file the server rejects with 413.
func videoConvertFileArgs(info sourceMetadata) []string {
	outArgs := []string{
		"-map", "0:v:0", "-map", "0:a?",
		"-c:v", "libx264", "-preset", "ultrafast",
		"-pix_fmt", "yuv420p",
		"-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2",
		"-movflags", "+faststart",
		"-t", strconv.Itoa(MaxConvertSeconds),
		"-f", "mp4",
		"-fs", strconv.Itoa(MaxConvertFileBytes),
	}
	if info.DurationSec > 0 {
		// Reserve 5% for mux/container overhead and the audio track.
		vbps := int(float64(MaxWhatsAppVideoBytes)*8*0.95/info.DurationSec) - 128000
		if vbps > 0 {
			outArgs = append(outArgs,
				"-b:v", fmt.Sprintf("%dk", vbps/1000),
				"-maxrate", fmt.Sprintf("%dk", vbps/1000),
				"-bufsize", fmt.Sprintf("%dk", vbps/500),
			)
		}
	}
	if allAudioAAC(info.AudioCodecs) {
		outArgs = append(outArgs, "-c:a", "copy")
	} else {
		outArgs = append(outArgs, "-c:a", "aac", "-b:a", "128k")
	}
	return outArgs
}

func videoConvertArgs(info sourceMetadata, outputCap int) []string {
	outArgs := []string{
		"-map", "0:v:0", "-map", "0:a?",
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "23",
		"-pix_fmt", "yuv420p",
		"-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2",
		"-movflags", "+faststart",
		"-t", strconv.Itoa(MaxConvertSeconds),
		"-f", "mp4",
		"-fs", strconv.Itoa(outputCap),
	}
	if allAudioAAC(info.AudioCodecs) {
		outArgs = append(outArgs, "-c:a", "copy")
	} else {
		outArgs = append(outArgs, "-c:a", "aac", "-b:a", "128k")
	}
	return outArgs
}

// RepairMalformedVideoAudioFile re-encodes only the audio track of a large
// video, copying the video stream. The output is a new file on disk.
func RepairMalformedVideoAudioFile(ctx context.Context, inputPath, outputPath string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ffmpeg: audio repair canceled: %w", err)
	}
	outArgs := []string{
		"-map", "0:v:0", "-map", "0:a:0?",
		"-c:v", "copy",
		"-af", "channelmap=map=0|1:channel_layout=stereo",
		"-c:a", "aac", "-b:a", "128k",
		"-movflags", "+faststart",
		"-t", strconv.Itoa(MaxConvertSeconds),
		"-f", "mp4",
		"-fs", strconv.Itoa(MaxConvertFileBytes),
	}
	if err := runConvertTo(ctx, inputPath, outputPath, nil, outArgs, int64(MaxConvertFileBytes)); err != nil {
		return err
	}
	if !isMP4VideoContainerFile(outputPath) {
		return errors.New("ffmpeg: repaired video is not an MP4 container")
	}
	return nil
}

// allAudioAAC reports whether every audio stream can be copied into MP4
// without re-encoding. No audio also counts: there is nothing to convert.
func allAudioAAC(codecs []string) bool {
	for _, codec := range codecs {
		if !strings.EqualFold(codec, "aac") {
			return false
		}
	}
	return true
}

// ProbeVideo measures a bounded video source for a send-path compatibility
// decision. It applies the same duration/dimension guards as normalization.
func ProbeVideo(ctx context.Context, src []byte) (sourceMetadata, error) {
	info, err := probeSource(ctx, src)
	if err != nil {
		return sourceMetadata{}, err
	}
	if err := validateSource(info, sourceVideo); err != nil {
		return sourceMetadata{}, err
	}
	return info, nil
}

// H264Playable reports the existing zero-copy path: H.264/yuv420p with AAC or
// no audio, in an actual MP4 container.
func H264Playable(info sourceMetadata, src []byte) bool {
	return whatsAppVideoCompatible(info) && isMP4VideoContainer(src)
}

// ProbeVideoFile measures a video file without staging its bytes into RAM.
func ProbeVideoFile(ctx context.Context, path string) (sourceMetadata, error) {
	info, err := probeMedia(ctx, path)
	if err != nil {
		return sourceMetadata{}, err
	}
	if err := validateSource(info, sourceVideo); err != nil {
		return sourceMetadata{}, err
	}
	return info, nil
}

// H264PlayableFile is the file form of H264Playable: same codec rules plus a
// real MP4 header read from the first bytes.
func H264PlayableFile(info sourceMetadata, path string) bool {
	if !whatsAppVideoCompatible(info) {
		return false
	}
	return isMP4VideoContainerFile(path)
}

// AudioDecodesFile decodes only the audio track to null, so a malformed AAC
// layout is detected without touching the video frames.
func AudioDecodesFile(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ffmpeg: audio decode canceled: %w", err)
	}
	if !NewRunner().Available() {
		return nil // cannot check without ffmpeg; keep the source bytes
	}
	decodeCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	argv := []string{"-hide_banner", "-nostdin", "-v", "error",
		"-protocol_whitelist", "file,pipe", "-i", path,
		"-map", "0:a:0?", "-f", "null", "-"}
	cmd := exec.CommandContext(decodeCtx, NewRunner().Bin, argv...)
	proctree.Configure(cmd, 0)
	stderr := &cappedBuffer{limit: maxConvertStderrBytes}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if decodeCtx.Err() != nil {
			return fmt.Errorf("ffmpeg: audio decode: %w", decodeCtx.Err())
		}
		return fmt.Errorf("ffmpeg: audio decode failed: %w%s", err, stderr.suffix())
	}
	return nil
}

// CompressImageToFit re-encodes a still as JPEG and scales it down until it
// fits maxBytes. Gallery images may be larger than WhatsApp's image cap; a
// failed compression is explicit, never a silent oversized send.
func CompressImageToFit(ctx context.Context, src []byte, maxBytes int64) ([]byte, error) {
	if int64(len(src)) <= maxBytes {
		return src, nil
	}
	if maxBytes <= 0 {
		return nil, errors.New("ffmpeg: image compression needs a positive cap")
	}
	if len(src) > MaxNormalizeInputBytes {
		return nil, fmt.Errorf("ffmpeg: image is %d bytes, over the %d byte compression cap", len(src), MaxNormalizeInputBytes)
	}
	dir, err := os.MkdirTemp(os.TempDir(), "rhinzero-image-")
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: image temp dir: %w", err)
	}
	defer os.RemoveAll(dir)
	inPath := filepath.Join(dir, "input.bin")
	if err := os.WriteFile(inPath, src, 0o600); err != nil {
		return nil, fmt.Errorf("ffmpeg: image stage input: %w", err)
	}
	compressCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var lastErr error
	for _, attempt := range []struct{ side, quality int }{
		{2048, 3}, {1600, 5}, {1280, 7}, {1024, 9},
	} {
		outPath := filepath.Join(dir, "output.jpg")
		filter := fmt.Sprintf("scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease", attempt.side, attempt.side)
		argv := []string{
			"-hide_banner", "-nostdin", "-y", "-v", "error",
			"-protocol_whitelist", "file,pipe",
			"-i", inPath, "-vf", filter, "-frames:v", "1",
			"-c:v", "mjpeg", "-q:v", strconv.Itoa(attempt.quality),
			"-f", "image2", outPath,
		}
		cmd := exec.CommandContext(compressCtx, NewRunner().Bin, argv...)
		stderr := &cappedBuffer{limit: maxConvertStderrBytes}
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			if compressCtx.Err() != nil {
				return nil, fmt.Errorf("ffmpeg: image compression aborted: %w", compressCtx.Err())
			}
			lastErr = fmt.Errorf("ffmpeg: image compression failed: %w%s", err, stderr.suffix())
			continue
		}
		out, err := os.ReadFile(outPath)
		if err != nil {
			lastErr = err
			continue
		}
		if int64(len(out)) <= maxBytes && verifySignature(FormatJPEG, out) == nil {
			return out, nil
		}
	}
	if lastErr == nil {
		lastErr = errors.New("output stayed over the cap")
	}
	return nil, fmt.Errorf("ffmpeg: image cannot fit %d bytes: %w", maxBytes, lastErr)
}

// repairAudioArgs copies the video and re-encodes audio through channelmap,
// which maps channels by index without swresample's layout negotiation.
func repairAudioArgs() []string {
	return []string{
		"-map", "0:v:0", "-map", "0:a:0",
		"-c:v", "copy",
		"-af", "channelmap=map=0|1:channel_layout=stereo",
		"-c:a", "aac", "-b:a", "128k",
		"-movflags", "+faststart",
		"-t", strconv.Itoa(MaxConvertSeconds),
		"-fs", strconv.Itoa(MaxNormalizeInputBytes),
		"-f", "mp4",
	}
}

// decodeAudio runs a null decode of the first audio stream. A non-nil error
// means the audio cannot be decoded (malformed layout/codec); binary absence
// is reported separately so callers can keep the original bytes.
func decodeAudio(ctx context.Context, src []byte) error {
	dir, err := os.MkdirTemp(os.TempDir(), "rhinzero-audio-")
	if err != nil {
		return fmt.Errorf("ffmpeg: audio probe temp dir: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "probe.bin")
	if err := os.WriteFile(path, src, 0o600); err != nil {
		return fmt.Errorf("ffmpeg: audio probe stage input: %w", err)
	}
	decodeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	argv := []string{"-hide_banner", "-nostdin", "-v", "error",
		"-protocol_whitelist", "file,pipe",
		"-i", path, "-map", "0:a:0", "-f", "null", "-"}
	cmd := exec.CommandContext(decodeCtx, NewRunner().Bin, argv...)
	stderr := &cappedBuffer{limit: maxConvertStderrBytes}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if decodeCtx.Err() != nil {
			return fmt.Errorf("ffmpeg: audio probe aborted: %w", decodeCtx.Err())
		}
		return fmt.Errorf("ffmpeg: audio decode failed: %w%s", err, stderr.suffix())
	}
	return nil
}

// isMP4VideoContainer reports whether src opens with an ISO-BMFF ftyp box and
// not the QuickTime brand that ffprobe groups with MP4. Matroska, AVI and raw
// H.264 have no ftyp box, so they never earn the pass-through.
func isMP4VideoContainer(src []byte) bool {
	if len(src) < 12 || string(src[4:8]) != "ftyp" {
		return false
	}
	return string(src[8:12]) != "qt  "
}

func isMP4VideoContainerFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 12)
	if _, err := io.ReadFull(f, head); err != nil {
		return false
	}
	return isMP4VideoContainer(head)
}

// whatsAppVideoCompatible reports whether a probed source needs no transcode.
// Unknown codecs are never assumed compatible, so a probe gap converts instead
// of shipping bytes WhatsApp may refuse to render.
func whatsAppVideoCompatible(info sourceMetadata) bool {
	if !info.HasVideo || info.VideoCodec == "" {
		return false
	}
	if !strings.EqualFold(info.VideoCodec, "h264") || !strings.EqualFold(info.PixelFormat, "yuv420p") {
		return false
	}
	for _, codec := range info.AudioCodecs {
		if !strings.EqualFold(codec, "aac") {
			return false
		}
	}
	return true
}

// ── still images (no external binary) ──────────────────────────────────────

// convertStill re-encodes a still image. Animated WebP input uses its first
// frame (v1 imageToRaster did the same for static targets). Encoding writes
// through limitWriter, so a crafted/large image is stopped at the output cap
// instead of buffering an unbounded result first.
func convertStill(ctx context.Context, src []byte, target Format) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ffmpeg: still conversion canceled before decode: %w", err)
	}
	img, err := decodeStill(ctx, src)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ffmpeg: still conversion canceled before encode: %w", err)
	}
	w := &limitWriter{limit: MaxConvertOutputBytes}
	var encErr error
	if target == FormatJPEG {
		// JPEG has no alpha channel: composite onto white so transparent
		// pixels do not turn into the decoder's arbitrary backdrop.
		encErr = jpeg.Encode(w, flattenOnWhite(img), &jpeg.Options{Quality: 90})
	} else {
		encErr = png.Encode(w, img)
	}
	if encErr != nil {
		if errors.Is(encErr, errOutputCap) {
			return nil, fmt.Errorf("ffmpeg: encoded image exceeds the %d byte cap", MaxConvertOutputBytes)
		}
		return nil, fmt.Errorf("ffmpeg: %s encode: %w", target, encErr)
	}
	return w.buf.Bytes(), nil
}

// decodeStill decodes one still frame, falling back to the first frame of an
// animated WebP (which the stdlib decoder refuses).
func decodeStill(ctx context.Context, src []byte) (image.Image, error) {
	img, _, err := mediaimage.DecodeBounded(bytes.NewReader(src), int64(len(src)), maxConvertDimension)
	if err == nil {
		return img, nil
	}
	if !isAnimatedWebP(src) {
		return nil, fmt.Errorf("ffmpeg: decode image: %w", err)
	}
	var first image.Image
	walkErr := walkAnimatedWebPFrames(ctx, src, func(index, _ int, frame image.Image) error {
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
		if err := checkSourceBounds(ctx, src, sourceVideo); err != nil {
			return nil, err
		}
		return transcode(ctx, src, nil, videoOutputArgs())
	}
	dir, err := os.MkdirTemp(os.TempDir(), "rhinzero-conv-")
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: temp dir: %w", err)
	}
	defer os.RemoveAll(dir)

	frames, avgDelayMS, err := writeAnimatedWebPFrames(ctx, src, dir)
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
	if err := checkSourceBounds(ctx, src, sourceAudio); err != nil {
		return nil, err
	}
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
		"-threads", strconv.Itoa(convertThreads),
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
		"-threads", strconv.Itoa(convertThreads),
		"-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2",
		"-c:a", "aac", "-movflags", "+faststart",
		"-t", strconv.Itoa(MaxConvertSeconds),
		"-f", "mp4",
		"-fs", strconv.Itoa(MaxConvertOutputBytes),
	}
}

// ── source preflight (ffprobe) ─────────────────────────────────────────────

// errProbeUnavailable is returned when ffprobe cannot be found; a conversion
// must not claim success for a source it could not measure.
var errProbeUnavailable = errors.New("ffmpeg: ffprobe is unavailable; cannot verify source bounds")

// sourceKind selects which stream the preflight must be able to measure.
type sourceKind int

const (
	sourceVideo sourceKind = iota // MP4: needs a video stream with known pixels
	sourceAudio                   // MP3/Opus: needs an audio stream with a duration
)

// sourceMetadata is the bounded preflight view of one staged source.
type sourceMetadata struct {
	DurationSec float64
	HasDuration bool
	HasVideo    bool
	HasAudio    bool
	Width       int
	Height      int
	FormatName  string
	VideoCodec  string   // first video stream's codec_name
	PixelFormat string   // first video stream's pix_fmt
	AudioCodecs []string // one codec_name per audio stream
}

// checkSourceBounds stages src and rejects a source the converter cannot prove
// is bounded, before any transcode. Playlist containers are refused so a
// crafted source cannot steer ffmpeg at another local file or URL.
func checkSourceBounds(ctx context.Context, src []byte, kind sourceKind) error {
	info, err := probeSource(ctx, src)
	if err != nil {
		return err
	}
	return validateSource(info, kind)
}

// probeSource stages src into a private temp dir and measures it with ffprobe.
func probeSource(ctx context.Context, src []byte) (sourceMetadata, error) {
	dir, err := os.MkdirTemp(os.TempDir(), "rhinzero-probe-")
	if err != nil {
		return sourceMetadata{}, fmt.Errorf("ffmpeg: probe temp dir: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "probe.bin")
	if err := os.WriteFile(path, src, 0o600); err != nil {
		return sourceMetadata{}, fmt.Errorf("ffmpeg: probe stage input: %w", err)
	}
	return probeMedia(ctx, path)
}

// validateSource fails closed: it refuses a source whose required stream type,
// pixel size or duration ffprobe could not prove, rather than handing an
// unmeasured source to ffmpeg (where -t would silently truncate it). A
// single-frame still is exempt from the duration proof because the image2
// demuxer reports no duration by design and it cannot exceed the time cap.
func validateSource(info sourceMetadata, kind sourceKind) error {
	lower := strings.ToLower(info.FormatName)
	for _, banned := range []string{"concat", "hls", "dash"} {
		if strings.Contains(lower, banned) {
			return fmt.Errorf("ffmpeg: source container %q (playlist) is not supported", info.FormatName)
		}
	}
	if kind == sourceVideo && (!info.HasVideo || info.Width <= 0 || info.Height <= 0) {
		return errors.New("ffmpeg: cannot prove the source video dimensions; refusing to transcode")
	}
	if kind == sourceAudio && !info.HasAudio {
		return errors.New("ffmpeg: source has no audio stream to convert")
	}
	if !info.HasDuration && !isStillImageFormat(info.FormatName) {
		return errors.New("ffmpeg: cannot prove the source duration; refusing to transcode")
	}
	if info.DurationSec > float64(MaxConvertSeconds) {
		return fmt.Errorf("ffmpeg: source is %.0fs, over the %ds converter cap", info.DurationSec, MaxConvertSeconds)
	}
	// Only a video transcode decodes frames; audio extraction (-vn) ignores
	// the video track, so its dimensions are irrelevant there.
	if kind == sourceVideo && (info.Width > maxConvertVideoDimension || info.Height > maxConvertVideoDimension) {
		return fmt.Errorf("ffmpeg: source is %dx%d, over the %dpx converter cap", info.Width, info.Height, maxConvertVideoDimension)
	}
	return nil
}

// probeMedia reads stream type, duration and frame size with ffprobe, bounded
// by the context and an output cap, with network protocols disabled.
func probeMedia(ctx context.Context, path string) (sourceMetadata, error) {
	probeCtx, cancel := context.WithTimeout(ctx, maxProbeSeconds*time.Second)
	defer cancel()
	argv := []string{
		"-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "file,pipe",
		"-show_entries", "stream=codec_type,codec_name,pix_fmt,width,height,duration:format=duration,format_name",
		"-of", "json", path,
	}
	cmd := exec.CommandContext(probeCtx, ffprobeBinary(), argv...)
	stdout := &cappedBuffer{limit: maxProbeOutputBytes}
	stderr := &cappedBuffer{limit: maxConvertStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if probeCtx.Err() != nil {
			return sourceMetadata{}, fmt.Errorf("ffmpeg: probe aborted: %w", probeCtx.Err())
		}
		if errors.Is(err, exec.ErrNotFound) {
			return sourceMetadata{}, errProbeUnavailable
		}
		return sourceMetadata{}, fmt.Errorf("ffmpeg: probe failed: %w%s", err, stderr.suffix())
	}
	return parseProbe(stdout.buf.Bytes())
}

// probeJSON mirrors the ffprobe JSON fields this package reads.
type probeJSON struct {
	Streams []struct {
		CodecType string `json:"codec_type"`
		CodecName string `json:"codec_name"`
		PixelFmt  string `json:"pix_fmt"`
		Width     int    `json:"width"`
		Height    int    `json:"height"`
		Duration  string `json:"duration"`
	} `json:"streams"`
	Format struct {
		Duration   string `json:"duration"`
		FormatName string `json:"format_name"`
	} `json:"format"`
}

// parseProbe aggregates the widest stream and the longest duration, so a
// multi-stream container cannot dodge the pixel or time cap. Codec fields are
// kept for the normalization fast path; the first video stream matches what
// videoOutputArgs maps (-map 0:v:0).
func parseProbe(out []byte) (sourceMetadata, error) {
	var raw probeJSON
	if err := json.Unmarshal(out, &raw); err != nil {
		return sourceMetadata{}, fmt.Errorf("ffmpeg: parse probe output: %w", err)
	}
	info := sourceMetadata{FormatName: raw.Format.FormatName}
	track := func(v string) {
		if f, ok := parseProbeSeconds(v); ok {
			info.HasDuration = true
			if f > info.DurationSec {
				info.DurationSec = f
			}
		}
	}
	track(raw.Format.Duration)
	for _, s := range raw.Streams {
		switch s.CodecType {
		case "video":
			if !info.HasVideo {
				info.VideoCodec = s.CodecName
				info.PixelFormat = s.PixelFmt
			}
			info.HasVideo = true
			if s.Width > info.Width {
				info.Width = s.Width
			}
			if s.Height > info.Height {
				info.Height = s.Height
			}
		case "audio":
			info.HasAudio = true
			info.AudioCodecs = append(info.AudioCodecs, s.CodecName)
		}
		track(s.Duration)
	}
	return info, nil
}

// parseProbeSeconds parses an ffprobe duration, treating "N/A" as absent.
func parseProbeSeconds(v string) (float64, bool) {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return 0, false
	}
	return f, true
}

// isStillImageFormat reports whether ffprobe identified a single-frame image
// (ffmpeg's image2 demuxer reports "<codec>_pipe", e.g. png_pipe/webp_pipe),
// which carries no duration by design.
func isStillImageFormat(name string) bool {
	for _, part := range strings.Split(name, ",") {
		if strings.HasSuffix(part, "_pipe") {
			return true
		}
	}
	return false
}

// ffprobeBinary resolves ffprobe from the environment or beside an explicit
// FFMPEG_BINARY; it mirrors the test helper's FFPROBE_BINARY override.
func ffprobeBinary() string {
	if v := os.Getenv("FFPROBE_BINARY"); v != "" {
		return v
	}
	if bin := os.Getenv("FFMPEG_BINARY"); bin != "" && filepath.Base(bin) != bin {
		name := "ffprobe"
		if strings.HasSuffix(strings.ToLower(bin), ".exe") {
			name += ".exe"
		}
		candidate := filepath.Join(filepath.Dir(bin), name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "ffprobe"
}

// transcode stages src into a private temp dir and runs one ffmpeg pass.
// inArgs are pre-input flags; outArgs already carry the explicit -f muxer.
func transcode(ctx context.Context, src []byte, inArgs, outArgs []string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ffmpeg: conversion canceled before staging: %w", err)
	}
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
// A stalled encoder is detected by progress, not by a fixed wall-clock limit:
// ffmpeg reports -progress on stdout and the watchdog cancels only when no
// output time advances for convertNoProgressTimeout. A generous hard cap still
// stops a pathological runaway without limiting a legitimate long encode.
func runConvert(ctx context.Context, dir, inputArg string, inArgs, outArgs []string) ([]byte, error) {
	outPath := filepath.Join(dir, "output.bin")
	if err := runConvertTo(ctx, inputArg, outPath, inArgs, outArgs, int64(MaxConvertOutputBytes)); err != nil {
		return nil, err
	}
	return readBoundedFile(outPath, MaxConvertOutputBytes)
}

// runConvertTo is the file-output form: ffmpeg writes outPath and the caller
// decides whether to read it (bytes) or stream it (large video).
func runConvertTo(ctx context.Context, inputArg, outPath string, inArgs, outArgs []string, outputCap int64) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ffmpeg: conversion canceled before ffmpeg: %w", err)
	}
	r := NewRunner()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var hardCapHit atomic.Bool
	hardTimer := time.AfterFunc(convertHardCap, func() {
		hardCapHit.Store(true)
		cancel()
	})
	defer hardTimer.Stop()

	argv := []string{"-hide_banner", "-nostdin", "-y", "-loglevel", "error",
		"-progress", "pipe:1", "-nostats",
		"-protocol_whitelist", "file,pipe", "-threads", strconv.Itoa(convertThreads)}
	argv = append(argv, inArgs...)
	argv = append(argv, "-i", inputArg)
	argv = append(argv, outArgs...)
	argv = append(argv, outPath)

	cmd := exec.CommandContext(runCtx, r.Bin, argv...)
	proctree.Configure(cmd, 0)
	stderr := &cappedBuffer{limit: maxConvertStderrBytes}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("ffmpeg: progress pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("ffmpeg: start conversion: %w", err)
	}

	progress := make(chan struct{}, 1)
	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 4096), 64*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "out_time") || line == "progress=end" {
				select {
				case progress <- struct{}{}:
				default:
				}
			}
		}
	}()

	var stalled atomic.Bool
	watchdogDone := make(chan struct{})
	go func() {
		defer close(watchdogDone)
		timer := time.NewTimer(convertNoProgressTimeout)
		defer timer.Stop()
		for {
			select {
			case <-progress:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(convertNoProgressTimeout)
			case <-timer.C:
				stalled.Store(true)
				cancel()
				return
			case <-runCtx.Done():
				return
			}
		}
	}()

	waitErr := cmd.Wait()
	cancel()
	// A killed process can leave a grandchild holding the write end of the
	// progress pipe; closing the read end unblocks the scanner instead of
	// waiting for that grandchild to exit.
	_ = stdout.Close()
	<-scanDone
	<-watchdogDone

	if waitErr != nil {
		switch {
		case stalled.Load():
			return fmt.Errorf("ffmpeg: conversion stalled (no progress for %s)", convertNoProgressTimeout)
		case hardCapHit.Load():
			return fmt.Errorf("ffmpeg: conversion exceeded the %s hard cap", convertHardCap)
		case ctx.Err() != nil:
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("ffmpeg: conversion timed out: %w", ctx.Err())
			}
			return fmt.Errorf("ffmpeg: conversion canceled: %w", ctx.Err())
		}
		return fmt.Errorf("ffmpeg: conversion failed: %w%s", waitErr, stderr.suffix())
	}
	info, err := os.Stat(outPath)
	if err != nil {
		return fmt.Errorf("ffmpeg: stat output: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return fmt.Errorf("ffmpeg: output is not a regular non-empty file")
	}
	if info.Size() > outputCap {
		return fmt.Errorf("ffmpeg: output %d bytes exceeds the %d byte cap", info.Size(), outputCap)
	}
	return nil
}

// readBoundedFile opens path, confirms its current size is within cap, then
// reads at most cap+1 bytes; a file that grew between fstat and the read (or
// already exceeds cap) is rejected instead of buffered.
func readBoundedFile(path string, cap int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: open output: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: stat output: %w", err)
	}
	if info.Size() > cap {
		return nil, fmt.Errorf("ffmpeg: output is %d bytes, over the %d byte cap", info.Size(), cap)
	}
	out, err := io.ReadAll(io.LimitReader(f, cap+1))
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: read output: %w", err)
	}
	if int64(len(out)) > cap {
		return nil, fmt.Errorf("ffmpeg: output exceeds the %d byte cap after read", cap)
	}
	// A zero-byte output is a failed conversion, not a result: callers would
	// otherwise send empty bytes as a successful media message.
	if len(out) == 0 {
		return nil, errors.New("ffmpeg: output is empty")
	}
	return out, nil
}

// ── animated WebP demux (pure Go) ──────────────────────────────────────────

// errStopWalk ends walkAnimatedWebPFrames early (callers that only need the
// first frame).
var errStopWalk = errors.New("ffmpeg: stop frame walk")

// riffEnd returns the RIFF-declared end offset when the container declares a
// valid size that fits the buffer, else ok=false (truncated or malformed).
func riffEnd(src []byte) (int, bool) {
	if len(src) < 12 || string(src[0:4]) != "RIFF" || string(src[8:12]) != "WEBP" {
		return 0, false
	}
	declared := 8 + int(binary.LittleEndian.Uint32(src[4:8]))
	if declared < 12 || declared > len(src) {
		return 0, false
	}
	return declared, true
}

// isAnimatedWebP reports whether src is a RIFF/WEBP container with animation
// chunks. It reads container structure only — no pixel decoding.
func isAnimatedWebP(src []byte) bool {
	end, ok := riffEnd(src)
	if !ok {
		return false
	}
	off := 12
	for off+8 <= end {
		fourcc := string(src[off : off+4])
		size := int(binary.LittleEndian.Uint32(src[off+4 : off+8]))
		if size < 0 || off+8+size > end {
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
// Frames that sit on a partial canvas (offset or a size below the VP8X canvas)
// are rejected: this demux only reconstructs whole-canvas frames, and rendering
// an offset/blended frame standalone would silently drop content. It also
// refuses the blend/dispose flags, which need the previous canvas to composite.
// WhatsApp stickers (and ffmpeg's libwebp output) write whole-canvas frames, so
// the supported fixture passes; anything else is an honest error, not a gap.
func walkAnimatedWebPFrames(ctx context.Context, src []byte, fn func(index, delayMS int, frame image.Image) error) error {
	end, ok := riffEnd(src)
	if !ok {
		return errors.New("ffmpeg: animated webp container is truncated")
	}
	canvasW, canvasH := webPCanvasSize(src)
	off := 12
	index := 0
	for off+8 <= end {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("ffmpeg: animation canceled at frame %d: %w", index, err)
		}
		fourcc := string(src[off : off+4])
		size := int(binary.LittleEndian.Uint32(src[off+4 : off+8]))
		start := off + 8
		if size < 0 || start+size > end {
			return errors.New("ffmpeg: animated webp chunk exceeds the container")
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
			if flags := payload[15]; flags != 0 {
				return fmt.Errorf("ffmpeg: animated webp frame %d uses blend/dispose flags this demux does not compose", index)
			}
			x := int(readUint24(payload[0:3])) * 2
			y := int(readUint24(payload[3:6])) * 2
			frameW := int(readUint24(payload[6:9])) + 1
			frameH := int(readUint24(payload[9:12])) + 1
			if x != 0 || y != 0 || frameW != canvasW || frameH != canvasH {
				return fmt.Errorf("ffmpeg: animated webp frame %d is a %dx%d sub-frame at (%d,%d) of a %dx%d canvas; partial frames are not composed",
					index, frameW, frameH, x, y, canvasW, canvasH)
			}
			delayMS := int(readUint24(payload[12:15]))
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

// webPCanvasSize reads the VP8X canvas dimensions (24-bit width-1/height-1 +1).
// It returns (0,0) when no VP8X is present.
func webPCanvasSize(src []byte) (int, int) {
	off := 12
	for off+8 <= len(src) {
		fourcc := string(src[off : off+4])
		size := int(binary.LittleEndian.Uint32(src[off+4 : off+8]))
		start := off + 8
		if size < 0 || start+size > len(src) {
			return 0, 0
		}
		if fourcc == "VP8X" && size >= 10 {
			return int(readUint24(src[start+4:start+7])) + 1, int(readUint24(src[start+7:start+10])) + 1
		}
		off = start + size + (size & 1)
	}
	return 0, 0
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
// The cumulative PNG bytes are bounded so a long clip cannot fill the temp dir.
func writeAnimatedWebPFrames(ctx context.Context, src []byte, dir string) (int, int, error) {
	count := 0
	totalDelay := 0
	written := 0
	err := walkAnimatedWebPFrames(ctx, src, func(index, delayMS int, frame image.Image) error {
		w := &limitWriter{limit: maxAnimatedTempBytes - written}
		if err := png.Encode(w, frame); err != nil {
			if errors.Is(err, errOutputCap) {
				return fmt.Errorf("ffmpeg: animated webp frames exceed the %d byte temp budget", maxAnimatedTempBytes)
			}
			return fmt.Errorf("ffmpeg: encode frame %d: %w", index, err)
		}
		name := filepath.Join(dir, fmt.Sprintf("f_%04d.png", index))
		if err := os.WriteFile(name, w.buf.Bytes(), 0o600); err != nil {
			return fmt.Errorf("ffmpeg: write frame %d: %w", index, err)
		}
		written += w.buf.Len()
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

// errOutputCap marks that an encoder wrote past its allowed size.
var errOutputCap = errors.New("ffmpeg: encoded output exceeds cap")

// limitWriter buffers at most limit bytes and fails the encode once it would
// grow past it, so a crafted image cannot allocate a whole output before the
// cap is checked.
type limitWriter struct {
	buf   bytes.Buffer
	limit int
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > w.limit {
		return 0, errOutputCap
	}
	return w.buf.Write(p)
}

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
