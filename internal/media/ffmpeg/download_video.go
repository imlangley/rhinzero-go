// download_video.go — inline preparation for downloaded video files.
//
// The old large-video path re-encoded the whole clip with libx264 whenever the
// container was not MP4 or the codec/pixel format was not inline-safe, decoding
// and re-encoding every frame just to normalize it. This path keeps frames
// wherever copying is enough: an already inline-safe source is passed through,
// a supported source in another container is remuxed with -c copy, and
// incompatible or malformed audio is re-encoded on its own. One HEVC case is
// re-encoded: TikTok/Haze-style output that failed to play on the tested device
// and that a copy remux (even with repaired parameter sets) did not fix; the
// exact cause was not confirmed. Anything the phone would have to decode
// differently (other pixel formats) stays a document instead of earning a codec
// claim.
//
// Every probe, audio-only decode, packet count and transform here is scoped to
// burikFormatWhitelist, so an offline playlist (concat/HLS/DASH/M3U/PLS/XSPF)
// is refused before FFmpeg can open a referenced local file. The shared
// converter probe/convert path is deliberately left unchanged.
package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/proctree"
)

// PrepareDownloadVideoFile prepares one on-disk download for an inline video
// send. The video track is copied as-is unless the source is a TikTok/Haze-style
// HEVC file that failed to play on the tested device; that case is re-encoded.
// The caller checks the 100 MB inline cap before calling and owns cleanup of
// outputPath's temp directory.
//
// It returns inline=true with preparedPath (the original file when nothing had
// to change, otherwise outputPath). A source that cannot ship inline safely —
// unsupported codec/pixel format, missing probe/ffmpeg, unbounded metadata, or
// a preparation that failed or produced a short/oversized/incomplete result —
// returns false with the original inputPath and no error, so the caller sends
// it as a document. Only cancellation and genuine input filesystem errors are
// returned as errors; cancellation is never turned into a document fallback.
func PrepareDownloadVideoFile(ctx context.Context, inputPath, outputPath string) (bool, string, error) {
	if err := ctx.Err(); err != nil {
		return false, inputPath, fmt.Errorf("ffmpeg: video preparation canceled: %w", err)
	}
	if inputPath == "" || outputPath == "" {
		return false, inputPath, errors.New("ffmpeg: video preparation needs an input and output path")
	}
	st, err := os.Stat(inputPath)
	if err != nil {
		return false, inputPath, fmt.Errorf("ffmpeg: stat download video: %w", err)
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 {
		return false, inputPath, errors.New("ffmpeg: download video is not a regular non-empty file")
	}
	if st.Size() > int64(media.MaxInlineVideoBytes) {
		return false, inputPath, nil
	}
	if !NewRunner().Available() {
		return false, inputPath, nil
	}
	info, err := probeDownloadVideo(ctx, inputPath)
	if err != nil {
		return docFallback(ctx, inputPath)
	}
	if !inlineVideoCodec(info) {
		return false, inputPath, nil
	}
	// Audio MP4 cannot carry, or AAC that does not decode, is fixed by an
	// audio-only pass; the video packets are copied. The re-encode path below
	// reuses the same audio decision.
	audioRepair := false
	malformedAudio := false
	var audioArgs []string
	if info.HasAudio && !allAudioAAC(info.AudioCodecs) {
		audioRepair = true
		audioArgs = audioRepairArgs()
	} else if info.HasAudio {
		if err := audioDecodesDownload(ctx, inputPath); err != nil {
			if ctx.Err() != nil {
				return false, inputPath, fmt.Errorf("ffmpeg: video preparation canceled: %w", ctx.Err())
			}
			audioRepair = true
			malformedAudio = true
			audioArgs = malformedAudioRepairArgs()
		}
	}
	// A Haze-style rebuild (large free placeholder, second silent mdat, moov
	// after mdat) is cleaned by a copy remux. A normal faststart MP4 is passed
	// through unchanged.
	mp4Input := isMP4VideoContainerFile(inputPath)
	hazeLayout := mp4Input && mp4NeedsCleanRemux(inputPath)
	containerNeedsClean := !mp4Input || hazeLayout
	// A HEVC bitstream whose VPS/VUI rate disagrees with the container, or a
	// HEVC stream in a rebuilt Haze layout, is the shape of the TikTok/Haze output
	// that failed to play on the tested device; a copy remux (even with repaired
	// parameter sets) did not fix it, so those pictures are re-encoded instead of
	// copied.
	reencodeVideo := hevcTimingMismatch(ctx, inputPath, info) ||
		(strings.EqualFold(info.VideoCodec, "hevc") && hazeLayout)
	if audioArgs == nil && !containerNeedsClean && !reencodeVideo {
		return true, inputPath, nil
	}
	if reencodeVideo {
		return prepareDownloadTransform(ctx, inputPath, outputPath, info,
			reencodeHEVCArgs(audioRepair, malformedAudio))
	}
	outArgs := remuxMP4Args()
	if audioArgs != nil {
		outArgs = audioArgs
	}
	return prepareDownloadTransform(ctx, inputPath, outputPath, info, outArgs)
}

// downloadSafeInArgs is the input-side demuxer scope for every download
// transform. runConvertTo places inArgs before -i; keeping it out of outArgs is
// what actually scopes the demuxer (an output-side flag would be too late).
func downloadSafeInArgs() []string {
	return []string{"-format_whitelist", burikFormatWhitelist}
}

// prepareDownloadTransform runs one bounded transform with the demuxer
// whitelist on the input side, then validates duration/packet completeness.
func prepareDownloadTransform(ctx context.Context, inputPath, outputPath string, info sourceMetadata, outArgs []string) (bool, string, error) {
	if err := runConvertTo(ctx, inputPath, outputPath, downloadSafeInArgs(), outArgs, int64(media.MaxInlineVideoBytes)); err != nil {
		return docFallback(ctx, inputPath)
	}
	return verifyPreparedVideo(ctx, inputPath, outputPath, info)
}

// remuxMP4Args copies both streams into a faststart MP4. -fs stops a run that
// would grow past the inline cap; the completeness check still decides success,
// because a size cut can exit 0 with a partial file.
func remuxMP4Args() []string {
	return []string{
		"-map", "0:v:0", "-map", "0:a:0?",
		"-c", "copy",
		"-movflags", "+faststart",
		"-fs", strconv.Itoa(media.MaxInlineVideoBytes),
		"-f", "mp4",
	}
}

// audioRepairArgs re-encodes only the audio track for a source whose audio
// codec MP4 cannot carry. Video packets are copied; no -t (the source duration
// is already bounded by the probe) and -fs bounds the run.
func audioRepairArgs() []string {
	return []string{
		"-map", "0:v:0", "-map", "0:a:0",
		"-c:v", "copy",
		"-c:a", "aac", "-b:a", "128k",
		"-movflags", "+faststart",
		"-fs", strconv.Itoa(media.MaxInlineVideoBytes),
		"-f", "mp4",
	}
}

// malformedAudioRepairArgs is the same audio-only pass for AAC that does not
// decode: channelmap maps channels by index, avoiding the layout negotiation
// swresample rejects on the malformed streams seen in downloads.
func malformedAudioRepairArgs() []string {
	return []string{
		"-map", "0:v:0", "-map", "0:a:0?",
		"-c:v", "copy",
		"-af", "channelmap=map=0|1:channel_layout=stereo",
		"-c:a", "aac", "-b:a", "128k",
		"-movflags", "+faststart",
		"-fs", strconv.Itoa(media.MaxInlineVideoBytes),
		"-f", "mp4",
	}
}

// reencodeHEVCArgs replaces the video track with the libx265 ultrafast CRF23
// recipe used for the HEVC that failed to play on the tested device. It keeps
// 8-bit 4:2:0, resolution and frame rate, and re-encodes the audio only when the
// copy path would have. runConvertTo's -threads does not bound x265's native
// pool, so pools/frame-threads are pinned to convertThreads here; fps_mode
// passthrough keeps the source cadence instead of duplicating or dropping
// frames.
func reencodeHEVCArgs(audioRepair, malformedAudio bool) []string {
	args := []string{
		"-map", "0:v:0", "-map", "0:a:0?",
		"-c:v", "libx265", "-preset", "ultrafast", "-crf", "23",
		"-pix_fmt", "yuv420p",
		"-x265-params", fmt.Sprintf("pools=%d:frame-threads=1:log-level=error", convertThreads),
		"-tag:v", "hvc1",
		"-fps_mode", "passthrough",
	}
	switch {
	case malformedAudio:
		args = append(args, "-af", "channelmap=map=0|1:channel_layout=stereo",
			"-c:a", "aac", "-b:a", "128k")
	case audioRepair:
		args = append(args, "-c:a", "aac", "-b:a", "128k")
	default:
		args = append(args, "-c:a", "copy")
	}
	return append(args,
		"-movflags", "+faststart",
		"-fs", strconv.Itoa(media.MaxInlineVideoBytes),
		"-f", "mp4",
	)
}

// probeDownloadVideo uses the safe demuxer whitelist, so
// a playlist cannot make the probe read another local file.
func probeDownloadVideo(ctx context.Context, path string) (sourceMetadata, error) {
	info, err := burikProbeMedia(ctx, path)
	if err != nil {
		return sourceMetadata{}, err
	}
	if err := validateSource(info, sourceVideo); err != nil {
		return sourceMetadata{}, err
	}
	return info, nil
}

// audioDecodeDownloadArgs is split out so the whitelist is unit-assertable.
func audioDecodeDownloadArgs(path string) []string {
	return []string{
		"-hide_banner", "-nostdin", "-v", "error",
		"-protocol_whitelist", "file,pipe",
		"-format_whitelist", burikFormatWhitelist,
		"-i", path,
		"-map", "0:a:0?", "-f", "null", "-",
	}
}

// audioDecodesDownload decodes only the first audio stream to null, so a
// malformed AAC layout is detected without touching video frames.
func audioDecodesDownload(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ffmpeg: audio decode canceled: %w", err)
	}
	decodeCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(decodeCtx, NewRunner().Bin, audioDecodeDownloadArgs(path)...)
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

// packetCountArgs is split out so the whitelist is unit-assertable.
func packetCountArgs(path string) []string {
	return []string{
		"-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "file,pipe",
		"-format_whitelist", burikFormatWhitelist,
		"-count_packets",
		"-select_streams", "v:0",
		"-show_entries", "stream=nb_read_packets",
		"-of", "csv=p=0", path,
	}
}

// countDownloadVideoPackets counts video packets without decoding frames. A
// remux or an audio-only repair must carry every source packet, which is the
// completeness proof a size or duration check alone cannot give.
func countDownloadVideoPackets(ctx context.Context, path string) (int64, error) {
	probeCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, ffprobeBinary(), packetCountArgs(path)...)
	proctree.Configure(cmd, 0)
	stdout := &cappedBuffer{limit: maxProbeOutputBytes}
	stderr := &cappedBuffer{limit: maxConvertStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if probeCtx.Err() != nil {
			return 0, fmt.Errorf("ffmpeg: packet count aborted: %w", probeCtx.Err())
		}
		if errors.Is(err, exec.ErrNotFound) {
			return 0, errProbeUnavailable
		}
		return 0, fmt.Errorf("ffmpeg: packet count failed: %w%s", err, stderr.suffix())
	}
	fields := strings.Fields(stdout.buf.String())
	if len(fields) == 0 {
		return 0, errors.New("ffmpeg: packet count is empty")
	}
	n, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("ffmpeg: packet count %q is not a number", fields[0])
	}
	return n, nil
}

// verifyPreparedVideo accepts outputPath only when the actual file is a
// complete, inline-safe MP4: real size under the cap, MP4 container, H.264/HEVC
// 4:2:0 video, AAC/no audio, no measurable duration loss, and every source
// video packet present. A cut or partial result falls back to the document.
func verifyPreparedVideo(ctx context.Context, sourcePath, preparedPath string, source sourceMetadata) (bool, string, error) {
	st, err := os.Stat(preparedPath)
	if err != nil {
		return docFallback(ctx, sourcePath)
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > int64(media.MaxInlineVideoBytes) {
		return docFallback(ctx, sourcePath)
	}
	if !isMP4VideoContainerFile(preparedPath) {
		return docFallback(ctx, sourcePath)
	}
	out, err := burikProbeMedia(ctx, preparedPath)
	if err != nil {
		return docFallback(ctx, sourcePath)
	}
	if !inlineVideoCodec(out) || (out.HasAudio && !allAudioAAC(out.AudioCodecs)) {
		return docFallback(ctx, sourcePath)
	}
	if source.HasDuration && (!out.HasDuration || burikOutputTooShort(source.DurationSec, out.DurationSec)) {
		return docFallback(ctx, sourcePath)
	}
	sourcePackets, err := countDownloadVideoPackets(ctx, sourcePath)
	if err != nil {
		return docFallback(ctx, sourcePath)
	}
	outPackets, err := countDownloadVideoPackets(ctx, preparedPath)
	if err != nil {
		return docFallback(ctx, sourcePath)
	}
	if !videoPacketsComplete(sourcePackets, outPackets) {
		return docFallback(ctx, sourcePath)
	}
	return true, preparedPath, nil
}

// docFallback reports "ship the original as a document", but keeps a canceled
// context an error: cancellation must never be reported as a safe fallback.
func docFallback(ctx context.Context, inputPath string) (bool, string, error) {
	if err := ctx.Err(); err != nil {
		return false, inputPath, fmt.Errorf("ffmpeg: video preparation canceled: %w", err)
	}
	return false, inputPath, nil
}

// inlineVideoCodec reports whether the video stream needs no frame decode to
// ship inline: H.264 or HEVC in 8-bit 4:2:0. yuvj420p is excluded because the
// previous path always converted it, so it stays a document until device-verified.
func inlineVideoCodec(info sourceMetadata) bool {
	return info.HasVideo &&
		strings.EqualFold(info.PixelFormat, "yuv420p") &&
		(strings.EqualFold(info.VideoCodec, "h264") || strings.EqualFold(info.VideoCodec, "hevc"))
}

// videoPacketsComplete requires every source video packet in the prepared
// file. A non-positive source count proves nothing, so it never passes.
func videoPacketsComplete(source, output int64) bool {
	return source > 0 && output == source
}
