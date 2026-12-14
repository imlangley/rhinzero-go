// burik.go — v1 `.burik`/`.blur` media effect.
//
// v1 did not run a full-resolution deep-fry: stills and video were crushed to a
// fixed low-res width ladder (300/240/192/144 by source width) with temporal
// noise, video was capped at 10 fps, and audio was forced through an
// 8kHz->44.1kHz sample-rate crush. `.blur` was a distinct box blur, not a burik
// preset. v1's trimVideo:true only bypassed its >15s rejection; it never
// shortened the video. The old in-process full-res ApplyBurik helper was the
// wrong port; this file re-encodes through ffmpeg with the real v1 routes.
package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/proctree"
)

// ErrBurikInput marks a source the .burik/.blur policy refuses before any
// transcode: too many bytes, unsafe dimensions, a duration over the shared
// cap, a playlist container, or a missing required stream.
var ErrBurikInput = errors.New("ffmpeg: burik input rejected")

// burikFormatWhitelist is the safe demuxer set for both the Burik probe and
// transcode. It contains ordinary WhatsApp image/video/audio containers and
// deliberately excludes concat, HLS, DASH, M3U, PLS and XSPF, so those
// manifests are rejected by FFmpeg before any referenced path is opened.
const burikFormatWhitelist = "image2,image2pipe,jpeg_pipe,mjpeg,png_pipe,webp,webp_pipe,apng,gif,bmp_pipe,tiff_pipe,mov,matroska,webm,avi,mpeg,mpegts,flv,mp3,ogg,wav,flac,aac,amr"

const (
	// burikMaxDimension and burikMaxPixels are the explicit Burik source
	// bounds. They are deliberately larger than the converter's 2048/4096
	// still caps so an ordinary 6K camera JPEG is accepted, while a crafted
	// header is still refused before the full pixel decode.
	burikMaxDimension = 8192
	burikMaxPixels    = media.MaxInlineImagePixels

	// burikLowResScale is the exact v1 low-res ladder. It keys on input width,
	// so a portrait source whose height crosses 1280 still uses its width rung.
	burikLowResScale = "scale='if(gte(iw,1280),300,if(gte(iw,720),240,if(gte(iw,480),192,144)))':-2:flags=bicubic"
	// burikNoiseImage and burikNoiseVideo are v1's distinct noise strengths.
	burikNoiseImage = "noise=alls=16:allf=t+u"
	burikNoiseVideo = "noise=alls=14:allf=t+u"
	// FFmpeg 9.1 requires radius < half each plane's size; keep v1's 12 otherwise.
	burikBlurFilter = `boxblur=lr=min(12\,max(0\,min(w\,h)/2-1)):lp=2:` +
		`cr=min(12\,max(0\,min(cw\,ch)/2-1)):ar=min(12\,max(0\,min(w\,h)/2-1)),format=yuv420p`
	// burikAudioFilter is v1's audio crush before MP3 encoding.
	burikAudioFilter = "aresample=8000,aresample=44100"
)

// Burik applies the v1 `.burik` effect (blur=false) or `.blur` effect
// (blur=true) to src and returns target bytes. Stills/animated-WebP first
// frames become JPEG; video becomes H.264/yuv420p MP4 with optional AAC; audio
// becomes ordinary MP3 at 24k. v1 has no Opus/PTT .burik target.
//
// Input-policy failures wrap ErrBurikInput; real probe/ffmpeg/output failures
// keep their own cause. Caller cancellation is preserved throughout.
func Burik(ctx context.Context, src []byte, target Format, blur bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ffmpeg: burik canceled: %w", err)
	}
	if len(src) == 0 {
		return nil, fmt.Errorf("%w: empty media", ErrBurikInput)
	}
	if len(src) > MaxConvertInputBytes {
		return nil, fmt.Errorf("%w: input is %d bytes, over the %d byte input cap: %w", ErrBurikInput, len(src), MaxConvertInputBytes, media.TooLarge(uint64(len(src)), int64(MaxConvertInputBytes)))
	}
	switch target {
	case FormatJPEG, FormatMP4, FormatMP3:
	default:
		return nil, fmt.Errorf("%w: unsupported target %q", ErrBurikInput, target)
	}
	input := src
	if target == FormatJPEG && isAnimatedWebP(src) {
		prepared, prepErr := burikStillInput(ctx, src)
		if prepErr != nil {
			return nil, prepErr
		}
		input = prepared
	}
	// Stage once: the probe and the transcode read the same private copy, so a
	// 64 MB source is written to disk once per request, not twice. A staging IO
	// failure keeps the old input-policy class (ErrBurikInput), not a media one.
	dir, path, err := stageSource(ctx, "rhinzero-burik-probe-", input)
	if err != nil {
		return nil, burikProbeError(err)
	}
	defer os.RemoveAll(dir)
	info, err := burikProbeMedia(ctx, path)
	if err != nil {
		return nil, burikProbeError(err)
	}
	if err := validateBurikSource(info, target); err != nil {
		return nil, err
	}

	var out []byte
	switch target {
	case FormatJPEG:
		out, err = runConvert(ctx, dir, path, burikInArgs(), burikJPEGArgs(blur))
	case FormatMP4:
		out, err = runConvert(ctx, dir, path, burikInArgs(), burikMP4Args(blur))
	case FormatMP3:
		out, err = runConvert(ctx, dir, path, burikInArgs(), burikAudioArgs())
	}
	if err != nil {
		return nil, err
	}
	if err := verifySignature(target, out); err != nil {
		return nil, fmt.Errorf("ffmpeg: burik output: %w", err)
	}
	if err := burikVerifyOutputDuration(ctx, out, info, target); err != nil {
		return nil, err
	}
	return out, nil
}

// burikProbeError classifies one failed probe: missing ffprobe and cancellation
// keep their own cause, unreadable media is input policy.
func burikProbeError(err error) error {
	if errors.Is(err, errProbeUnavailable) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("ffmpeg: burik probe: %w", err)
	}
	return fmt.Errorf("%w: unreadable media: %w", ErrBurikInput, err)
}

// burikProbeFile stages src privately and probes it with the Burik demuxer
// whitelist. It mirrors the shared probe's bounded temp/output/timeout behavior
// without broadening the shared converter probe.
func burikProbeFile(ctx context.Context, src []byte) (sourceMetadata, error) {
	dir, err := os.MkdirTemp(os.TempDir(), "rhinzero-burik-probe-")
	if err != nil {
		return sourceMetadata{}, fmt.Errorf("ffmpeg: burik probe temp dir: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "probe.bin")
	if err := os.WriteFile(path, src, 0o600); err != nil {
		return sourceMetadata{}, fmt.Errorf("ffmpeg: burik probe stage input: %w", err)
	}
	return burikProbeMedia(ctx, path)
}

// burikProbeArgs is split out so the demuxer whitelist is unit-assertable
// without executing ffprobe.
func burikProbeArgs(path string) []string {
	return []string{
		"-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "file,pipe",
		"-format_whitelist", burikFormatWhitelist,
		"-show_entries", "stream=codec_type,codec_name,pix_fmt,width,height,duration,avg_frame_rate,r_frame_rate:format=duration,format_name",
		"-of", "json", path,
	}
}

// burikProbeMedia runs ffprobe with the same bounded context, output caps and
// missing-binary handling as the shared probe.
func burikProbeMedia(ctx context.Context, path string) (sourceMetadata, error) {
	probeCtx, cancel := context.WithTimeout(ctx, maxProbeSeconds*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, ffprobeBinary(), burikProbeArgs(path)...)
	proctree.Configure(cmd, 0)
	stdout := &cappedBuffer{limit: maxProbeOutputBytes}
	stderr := &cappedBuffer{limit: maxConvertStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if probeCtx.Err() != nil {
			return sourceMetadata{}, fmt.Errorf("ffmpeg: burik probe aborted: %w", probeCtx.Err())
		}
		if errors.Is(err, exec.ErrNotFound) {
			return sourceMetadata{}, errProbeUnavailable
		}
		return sourceMetadata{}, fmt.Errorf("ffmpeg: burik probe failed: %w%s", err, stderr.suffix())
	}
	return parseProbe(stdout.buf.Bytes())
}

// burikOutputDurationTolerance allows codec/frame rounding but not a visible
// one-second loss. A shortened MP4/MP3 must not be returned as success.
const burikOutputDurationTolerance = 0.25

// burikProbeOutput probes an encoded result through the same bounded, safe
// demuxer whitelist as the input. Output-probe failures are operational, never
// ErrBurikInput: a broken encoder result is not bad source input.
func burikProbeOutput(ctx context.Context, out []byte) (sourceMetadata, error) {
	info, err := burikProbeFile(ctx, out)
	if err != nil {
		return sourceMetadata{}, fmt.Errorf("ffmpeg: burik output probe: %w", err)
	}
	return info, nil
}

// burikOutputTooShort reports a measurable output shorter than its source
// beyond codec/frame tolerance. Longer output (e.g. MP3 encoder padding) is OK.
func burikOutputTooShort(sourceSec, outputSec float64) bool {
	return outputSec+burikOutputDurationTolerance < sourceSec
}

// burikVerifyOutputDuration rejects a size-capped but shortened MP4/MP3. The
// source duration was already measured and validated before the transcode.
func burikVerifyOutputDuration(ctx context.Context, out []byte, source sourceMetadata, target Format) error {
	if target != FormatMP4 && target != FormatMP3 {
		return nil
	}
	info, err := burikProbeOutput(ctx, out)
	if err != nil {
		return err
	}
	if !info.HasDuration || info.DurationSec <= 0 ||
		math.IsNaN(info.DurationSec) || math.IsInf(info.DurationSec, 0) {
		return fmt.Errorf("ffmpeg: burik output duration is not measurable")
	}
	if burikOutputTooShort(source.DurationSec, info.DurationSec) {
		return fmt.Errorf(
			"ffmpeg: burik output is %.3fs, shorter than the %.3fs source beyond %.2fs tolerance",
			info.DurationSec, source.DurationSec, burikOutputDurationTolerance,
		)
	}
	return nil
}

// validateBurikSource is the fail-closed input policy. It deliberately does not
// reuse validateSource: that converter path caps stills at 2048px and videos at
// 4096px, which would keep rejecting the camera photos .burik is supposed to
// fry. The Burik probe and transcode also enforce burikFormatWhitelist, so
// manifest demuxers are refused before any referenced local/remote path opens.
func validateBurikSource(info sourceMetadata, target Format) error {
	lower := strings.ToLower(info.FormatName)
	for _, banned := range []string{"concat", "hls", "dash", "m3u", "pls", "xspf"} {
		if strings.Contains(lower, banned) {
			return fmt.Errorf("%w: source container %q (playlist) is not supported", ErrBurikInput, info.FormatName)
		}
	}
	switch target {
	case FormatJPEG, FormatMP4:
		if !info.HasVideo {
			return fmt.Errorf("%w: source has no video stream", ErrBurikInput)
		}
		if info.Width <= 0 || info.Height <= 0 {
			return fmt.Errorf("%w: source dimensions are not measurable", ErrBurikInput)
		}
		if info.Width > burikMaxDimension || info.Height > burikMaxDimension {
			return fmt.Errorf("%w: source is %dx%d, over the %dpx side cap", ErrBurikInput, info.Width, info.Height, burikMaxDimension)
		}
		if area := int64(info.Width) * int64(info.Height); area > burikMaxPixels {
			return fmt.Errorf("%w: source is %dx%d (%d px), over the %dpx area cap", ErrBurikInput, info.Width, info.Height, area, burikMaxPixels)
		}
		if target == FormatMP4 {
			if err := burikDurationBounded(info, "video"); err != nil {
				return err
			}
		}
	case FormatMP3:
		if !info.HasAudio {
			return fmt.Errorf("%w: source has no audio stream", ErrBurikInput)
		}
		if err := burikDurationBounded(info, "audio"); err != nil {
			return err
		}
	}
	return nil
}

// burikDurationBounded enforces the shared 600s source cap for full-length
// video/audio. It never trims: an unmeasurable, non-positive, non-finite or
// over-cap duration is refused before ffmpeg runs.
func burikDurationBounded(info sourceMetadata, kind string) error {
	if !info.HasDuration || info.DurationSec <= 0 ||
		math.IsNaN(info.DurationSec) || math.IsInf(info.DurationSec, 0) {
		return fmt.Errorf("%w: source %s duration is not measurable", ErrBurikInput, kind)
	}
	if info.DurationSec > float64(MaxConvertSeconds) {
		return fmt.Errorf("%w: source %s is %.3fs, over the %ds input cap", ErrBurikInput, kind, info.DurationSec, MaxConvertSeconds)
	}
	return nil
}

// burikInArgs applies the safe demuxer whitelist to every Burik transcode and
// keeps decoder/filter work small on a VPS.
func burikInArgs() []string {
	return []string{
		"-format_whitelist", burikFormatWhitelist,
		"-filter_threads", "1", "-threads", "2",
	}
}

func burikStillFilter(blur bool) string {
	if blur {
		return burikBlurFilter
	}
	return burikLowResScale + "," + burikNoiseImage + ",format=yuv420p"
}

func burikVideoFilter(blur bool) string {
	if blur {
		return burikBlurFilter
	}
	return "fps=10," + burikLowResScale + "," + burikNoiseVideo + ",format=yuv420p"
}

// burikJPEGArgs keeps the v1 still route: q22 for burik, q8 for blur.
func burikJPEGArgs(blur bool) []string {
	quality := "22"
	if blur {
		quality = "8"
	}
	return []string{
		"-map", "0:v:0", "-an",
		"-vf", burikStillFilter(blur),
		"-c:v", "mjpeg", "-q:v", quality,
		"-frames:v", "1",
		"-threads", "2",
		"-map_metadata", "-1",
		"-f", "mjpeg",
		"-fs", strconv.Itoa(MaxConvertOutputBytes + 1),
	}
}

// burikMP4Args keeps v1's video codec and audio split: burik gets the 140k/
// 24k mono crush, while blur keeps the source audio track and only box-blurs.
func burikMP4Args(blur bool) []string {
	if blur {
		return []string{
			"-map", "0:v:0", "-map", "0:a?",
			"-vf", burikBlurFilter,
			"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p",
			"-q:v", "8",
			"-c:a", "aac",
			"-t", strconv.Itoa(MaxConvertSeconds),
			"-movflags", "+faststart",
			"-threads", "2",
			"-map_metadata", "-1",
			"-f", "mp4",
			"-fs", strconv.Itoa(MaxConvertOutputBytes + 1),
		}
	}
	return []string{
		"-map", "0:v:0", "-map", "0:a?",
		"-vf", burikVideoFilter(false),
		"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p",
		"-b:v", "140k", "-maxrate", "180k", "-bufsize", "280k", "-crf", "38",
		"-ac", "1", "-ar", "24000", "-b:a", "24k",
		"-c:a", "aac",
		"-t", strconv.Itoa(MaxConvertSeconds),
		"-movflags", "+faststart",
		"-threads", "2",
		"-map_metadata", "-1",
		"-f", "mp4",
		"-fs", strconv.Itoa(MaxConvertOutputBytes + 1),
	}
}

// burikAudioArgs keeps v1's 8k->44.1k/24k MP3 route. v1 normalizes reaction
// audio to the ordinary audio type, so this is never a PTT/Opus encode; source
// channels are preserved because v1's audio args did not force mono.
func burikAudioArgs() []string {
	return []string{
		"-vn", "-map", "0:a:0",
		"-af", burikAudioFilter,
		"-c:a", "libmp3lame", "-b:a", "24k", "-ar", "44100",
		"-t", strconv.Itoa(MaxConvertSeconds),
		"-threads", "2",
		"-map_metadata", "-1",
		"-f", "mp3",
		"-fs", strconv.Itoa(MaxConvertOutputBytes + 1),
	}
}

// burikStillInput extracts the first frame of an animated WebP in pure Go, so
// .burik does not depend on the host ffmpeg carrying an animated-WebP decoder.
// It validates the RIFF container and canvas against the existing 2048px
// pure-Go decode cap before decoding; static images pass through unchanged.
func burikStillInput(ctx context.Context, src []byte) ([]byte, error) {
	if !isAnimatedWebP(src) {
		return src, nil
	}
	if _, ok := riffEnd(src); !ok {
		return nil, fmt.Errorf("%w: animated webp container is truncated", ErrBurikInput)
	}
	canvasW, canvasH := webPCanvasSize(src)
	if canvasW <= 0 || canvasH <= 0 {
		return nil, fmt.Errorf("%w: animated webp canvas size is missing", ErrBurikInput)
	}
	if canvasW > maxConvertDimension || canvasH > maxConvertDimension {
		return nil, fmt.Errorf("%w: animated webp canvas is %dx%d, over the %dpx pure-Go decode cap", ErrBurikInput, canvasW, canvasH, maxConvertDimension)
	}
	if area := int64(canvasW) * int64(canvasH); area > burikMaxPixels {
		return nil, fmt.Errorf("%w: animated webp canvas is %dx%d (%d px), over the %dpx area cap", ErrBurikInput, canvasW, canvasH, area, burikMaxPixels)
	}
	frame, err := decodeStill(ctx, src)
	if err != nil {
		return nil, fmt.Errorf("%w: decode animated webp first frame: %w", ErrBurikInput, err)
	}
	w := &limitWriter{limit: MaxConvertOutputBytes}
	if err := png.Encode(w, frame); err != nil {
		if errors.Is(err, errOutputCap) {
			return nil, fmt.Errorf("%w: %w", ErrBurikInput, atLeast(fmt.Sprintf("animated first frame exceeds the %d byte output cap", MaxConvertOutputBytes), MaxConvertOutputBytes))
		}
		return nil, fmt.Errorf("ffmpeg: burik encode first frame: %w", err)
	}
	return w.buf.Bytes(), nil
}
