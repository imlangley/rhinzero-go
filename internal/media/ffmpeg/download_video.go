// download_video.go — inline preparation for downloaded video files.
//
// The old large-video path re-encoded the whole clip with libx264 whenever the
// container was not MP4 or the codec/pixel format was not inline-safe, decoding
// and re-encoding every frame just to normalize it. This path keeps frames
// wherever copying is enough: an already inline-safe MP4 is passed through
// unchanged, a supported source in another container is remuxed with -c copy,
// and incompatible or malformed audio is re-encoded on its own.
//
// Two shapes are re-encoded to H.264 instead of shipped as-is: one specific
// HEVC configuration defect, an hvcC record whose header underreports the tier
// of its VPS/SPS (see download_hevc.go), and a codec/pixel format WhatsApp
// cannot take inline. Device evidence: those original bytes were refused inline
// as a document while a plain H.264 encode of the same clip played. Everything
// else keeps its packets: copy, remux, or an audio-only repair. Layout padding,
// VUI frame rates and file names are not treated as defects, and the detector
// stays narrow — it is not a playback oracle and may miss other anomalies.
//
// Every probe, audio-only decode, packet count and transform here is scoped to
// burikFormatWhitelist, so an offline playlist (concat/HLS/DASH/M3U/PLS/XSPF)
// is refused before FFmpeg can open a referenced local file. The shared
// converter probe/convert path is deliberately left unchanged.
package ffmpeg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/proctree"
)

// PrepareDownloadVideoFile prepares one on-disk download for an inline video
// send. An already inline-safe MP4 is returned untouched. A detected hvcC tier
// underreport, or a video codec/pixel format WhatsApp cannot take inline, is
// re-encoded to H.264 (the only shape device-verified to play); every other
// source keeps its video packets. The caller checks the 100 MB inline cap before
// calling and owns cleanup of outputPath's temp directory.
//
// It returns inline=true with preparedPath (the original file when nothing had
// to change, otherwise outputPath). A source that cannot ship inline safely —
// missing probe/ffmpeg, unbounded metadata, or a preparation that failed or
// produced a short/oversized/incomplete result — returns false with the
// original inputPath and no error, so the caller sends it as a document. Only
// cancellation and genuine input filesystem errors are returned as errors;
// cancellation is never turned into a document fallback.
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
	mp4Input := isMP4VideoContainerFile(inputPath)
	if !NewRunner().Available() {
		return false, inputPath, nil
	}
	// For an MP4 the audio decode starts alongside one combined metadata+extradata
	// probe, so the two processes overlap and the hvcC check needs no second
	// ffprobe. Other containers keep the plain probe and decode in sequence.
	var audioWG sync.WaitGroup
	var audioErr error
	if mp4Input {
		audioWG.Add(1)
		go func() {
			defer audioWG.Done()
			audioErr = audioDecodesDownload(ctx, inputPath)
		}()
		// Wait before returning so the decode cannot outlive the caller's temp
		// file. Wait is idempotent, so the normal path may also wait earlier.
		defer audioWG.Wait()
	}
	var info sourceMetadata
	anomaly := false
	if mp4Input {
		extradata := []byte(nil)
		info, extradata, err = probeDownloadVideoMP4(ctx, inputPath)
		if err != nil {
			return docFallback(ctx, inputPath)
		}
		// -nofind_stream_info reads the MP4 header only. If a build leaves the
		// pixel format unset, take the full probe rather than re-encode a file
		// whose format is unknown.
		if info.PixelFormat == "" {
			if info, err = probeDownloadVideo(ctx, inputPath); err != nil {
				return docFallback(ctx, inputPath)
			}
		}
		anomaly = hevcExtradataUnderreportsTier(info.VideoCodec, extradata)
	} else if info, err = probeDownloadVideo(ctx, inputPath); err != nil {
		return docFallback(ctx, inputPath)
	}
	// Audio MP4 cannot carry, or AAC that does not decode, is fixed by an
	// audio-only pass when the video itself ships unchanged; a re-encode carries
	// the same repair. A non-AAC stream needs no decode, and a decode failure is
	// ignored when the probe reports no audio.
	audioRepair, malformedAudio := false, false
	if info.HasAudio && !allAudioAAC(info.AudioCodecs) {
		audioRepair = true
	} else if info.HasAudio {
		if mp4Input {
			audioWG.Wait()
		} else {
			audioErr = audioDecodesDownload(ctx, inputPath)
		}
		if audioErr != nil {
			if ctx.Err() != nil {
				return false, inputPath, fmt.Errorf("ffmpeg: video preparation canceled: %w", ctx.Err())
			}
			malformedAudio = true
		}
	}
	// A detected defect or a codec/pixel format WhatsApp cannot take inline is
	// decoded and re-encoded to H.264, the shape that played on the device.
	if anomaly || !inlineVideoCodec(info) {
		return prepareDownloadTransform(ctx, inputPath, outputPath, info, encodeH264Args(audioRepair, malformedAudio))
	}
	// A normal MP4 needs no transform: padding, extra boxes and box ordering are
	// not defects. Only a non-MP4 container is copy-remuxed, and incompatible or
	// malformed audio is repaired on its own.
	if !audioRepair && !malformedAudio && mp4Input {
		return true, inputPath, nil
	}
	outArgs := remuxMP4Args()
	if malformedAudio {
		outArgs = malformedAudioRepairArgs()
	} else if audioRepair {
		outArgs = audioRepairArgs()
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

// encodeH264Args re-encodes the video to H.264 4:2:0 with no scaling or frame
// rate change: ultrafast/CRF 23 keeps the cost and size down on the one defect
// and unsupported-codec paths, while -fps_mode passthrough keeps timestamps so
// the packet count still matches the source. The audio branch mirrors the
// audio-only repair above; -fs bounds the larger H.264 output.
func encodeH264Args(audioRepair, malformedAudio bool) []string {
	args := []string{
		"-map", "0:v:0", "-map", "0:a:0?",
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "23",
		"-pix_fmt", "yuv420p", "-tag:v", "avc1",
		"-fps_mode", "passthrough",
		"-threads", strconv.Itoa(convertThreads),
	}
	switch {
	case malformedAudio:
		args = append(args,
			"-af", "channelmap=map=0|1:channel_layout=stereo",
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

// downloadPacketTimeout bounds a full-file -count_packets enumeration. It reads
// every packet, which on a large or slow input can exceed the 15s header-probe
// budget, so the packet scan keeps the one-minute budget. Shrinking this would
// abort a slow scan and fall a valid transformed file back to a document.
const downloadPacketTimeout = time.Minute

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
	probeCtx, cancel := context.WithTimeout(ctx, downloadPacketTimeout)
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

// outputProbeArgs is one ffprobe for a prepared file: the stream/format
// metadata the inline decision needs plus the first video stream's packet count.
// -count_packets reads packets without decoding frames, so one bounded process
// replaces the separate metadata probe and packet-count probe (a process count
// reduction, not a speed claim: keeping every stream to preserve the audio codec
// check also enumerates audio packets that the old v:0-only count skipped).
func outputProbeArgs(path string) []string {
	return []string{
		"-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "file,pipe",
		"-format_whitelist", burikFormatWhitelist,
		"-count_packets",
		"-show_entries", "stream=codec_type,codec_name,pix_fmt,width,height,duration,avg_frame_rate,r_frame_rate,nb_read_packets:format=duration,format_name",
		"-of", "json", path,
	}
}

// probeOutputComplete runs the combined output probe once and returns the
// metadata plus the first video stream's packet count. Truncated or unparsable
// JSON is an error, never a partial pass, and a missing packet count for a
// present video stream is an error rather than a silent zero. It reads every
// packet, so it uses the full-scan budget, not the 15s header-probe budget.
func probeOutputComplete(ctx context.Context, path string) (sourceMetadata, int64, error) {
	probeCtx, cancel := context.WithTimeout(ctx, downloadPacketTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, ffprobeBinary(), outputProbeArgs(path)...)
	proctree.Configure(cmd, 0)
	stdout := &cappedBuffer{limit: maxProbeOutputBytes}
	stderr := &cappedBuffer{limit: maxConvertStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if probeCtx.Err() != nil {
			return sourceMetadata{}, 0, fmt.Errorf("ffmpeg: output probe aborted: %w", probeCtx.Err())
		}
		if errors.Is(err, exec.ErrNotFound) {
			return sourceMetadata{}, 0, errProbeUnavailable
		}
		return sourceMetadata{}, 0, fmt.Errorf("ffmpeg: output probe failed: %w%s", err, stderr.suffix())
	}
	if stdout.truncated {
		return sourceMetadata{}, 0, errors.New("ffmpeg: output probe exceeds the inspection cap")
	}
	return parseOutputProbe(stdout.buf.Bytes())
}

// parseOutputProbe decodes one combined-probe JSON dump. Truncated or unparsable
// JSON is an error, never a partial pass; the first video stream's packet count
// must be present and numeric. nb_read_packets may be a JSON string or a number,
// so it is kept raw and trimmed of quotes.
func parseOutputProbe(out []byte) (sourceMetadata, int64, error) {
	var raw probeJSON
	if err := json.Unmarshal(out, &raw); err != nil {
		return sourceMetadata{}, 0, fmt.Errorf("ffmpeg: parse output probe: %w", err)
	}
	var packets int64
	for _, s := range raw.Streams {
		if s.CodecType != "video" {
			continue
		}
		if len(s.NbReadPackets) == 0 {
			return sourceMetadata{}, 0, errors.New("ffmpeg: output probe has no video packet count")
		}
		n, err := strconv.ParseInt(strings.Trim(string(s.NbReadPackets), `"`), 10, 64)
		if err != nil || n < 0 {
			return sourceMetadata{}, 0, fmt.Errorf("ffmpeg: output packet count %q is not a number", string(s.NbReadPackets))
		}
		packets = n
		break
	}
	return parseProbeJSON(raw), packets, nil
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
	out, outPackets, err := probeOutputComplete(ctx, preparedPath)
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
// ship inline. The list is evidence-based, not a codec-support oracle: H.264 in
// 8-bit 4:2:0, and HEVC in 4:2:0 8-bit or 10-bit. yuvj420p is the same 8-bit
// 4:2:0 stream with full-range VUI, and the WhatsApp-origin VID-*-WA files the
// operator downloads play from the device in that format, so the range naming is
// not a compatibility signal. H.264 10-bit, 4:2:2, 4:4:4 and 12-bit have no such
// evidence and are re-encoded.
func inlineVideoCodec(info sourceMetadata) bool {
	if !info.HasVideo {
		return false
	}
	switch {
	case strings.EqualFold(info.VideoCodec, "h264"):
		return strings.EqualFold(info.PixelFormat, "yuv420p") ||
			strings.EqualFold(info.PixelFormat, "yuvj420p")
	case strings.EqualFold(info.VideoCodec, "hevc"):
		return strings.EqualFold(info.PixelFormat, "yuv420p") ||
			strings.EqualFold(info.PixelFormat, "yuvj420p") ||
			strings.EqualFold(info.PixelFormat, "yuv420p10le")
	}
	return false
}

// videoPacketsComplete requires every source video packet in the prepared
// file. A non-positive source count proves nothing, so it never passes.
func videoPacketsComplete(source, output int64) bool {
	return source > 0 && output == source
}
