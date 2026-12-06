package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// renderVideoFile renders one fixture straight to path with the real binary.
func renderVideoFile(t *testing.T, r *Runner, path string, args ...string) string {
	t.Helper()
	argv := append([]string{"-hide_banner", "-nostdin", "-y", "-loglevel", "error"}, args...)
	argv = append(argv, path)
	cmd := exec.Command(r.Bin, argv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("render fixture %s: %v: %s", filepath.Base(path), err, stderr.String())
	}
	return path
}

// probeVideoPacketHashes returns the SHA-256 of every video packet payload, in
// order. A copy/remux keeps them byte-identical; any re-encode changes them.
func probeVideoPacketHashes(t *testing.T, path string) []string {
	t.Helper()
	argv := []string{"-hide_banner", "-loglevel", "error",
		"-select_streams", "v:0", "-show_packets", "-show_data_hash", "sha256",
		"-show_entries", "packet=data_hash", "-of", "csv=p=0", path}
	cmd := exec.Command(ffprobeBin(), argv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffprobe packet hashes: %v: %s", err, stderr.String())
	}
	return strings.Fields(stdout.String())
}

// probeVideoGeometry returns ffprobe's width,height,avg_frame_rate line.
func probeVideoGeometry(t *testing.T, path string) string {
	t.Helper()
	argv := []string{"-hide_banner", "-loglevel", "error",
		"-select_streams", "v:0", "-show_entries", "stream=width,height,avg_frame_rate",
		"-of", "csv=p=0", path}
	out, err := exec.Command(ffprobeBin(), argv...).Output()
	if err != nil {
		t.Fatalf("ffprobe geometry: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// TestPrepareDownloadVideoFilePassesCompatibleThrough proves an already
// inline-safe MP4 is returned as the original path and no ffmpeg output is
// written, so the video is never transformed.
func TestPrepareDownloadVideoFilePassesCompatibleThrough(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	in := renderVideoFile(t, r, filepath.Join(t.TempDir(), "in.mp4"),
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", "-f", "mp4")
	out := filepath.Join(t.TempDir(), "prepared.mp4")

	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), in, out)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if !inline {
		t.Fatal("compatible H.264/AAC MP4 was not inline")
	}
	if prepared != in {
		t.Fatalf("prepared path = %q, want the untouched original %q", prepared, in)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("preparation wrote %q for a pass-through: %v", out, err)
	}
}

// TestPrepareDownloadVideoFileNormalizesHEVCTiming proves a HEVC bitstream
// whose VPS/VUI rate disagrees with the container is re-encoded, so the output
// declares the container rate and keeps the same frame count. The fixture is a
// clean 10fps HEVC MP4 relabelled to 30fps in the bitstream.
func TestPrepareDownloadVideoFileNormalizesHEVCTiming(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	src := optionalFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx265", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest",
		"-movflags", "+faststart", "-f", "mp4")
	in := filepath.Join(t.TempDir(), "in.mp4")
	if err := os.WriteFile(in, src, 0o600); err != nil {
		t.Fatal(err)
	}
	mismatch := filepath.Join(t.TempDir(), "mismatch.mp4")
	renderVideoFile(t, r, mismatch,
		"-i", in, "-c", "copy", "-bsf:v", "hevc_metadata=tick_rate=30",
		"-movflags", "+faststart", "-f", "mp4")

	info, err := probeDownloadVideo(context.Background(), mismatch)
	if err != nil {
		t.Fatalf("probe mismatch: %v", err)
	}
	if !hevcTimingMismatch(context.Background(), mismatch, info) {
		t.Fatalf("fixture did not produce a timing mismatch: %+v", info)
	}

	out := filepath.Join(t.TempDir(), "prepared.mp4")
	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), mismatch, out)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if !inline || prepared != out {
		t.Fatalf("inline=%v prepared=%q, want true %q", inline, prepared, out)
	}
	before := probeVideoPacketHashes(t, mismatch)
	after := probeVideoPacketHashes(t, out)
	if len(before) != len(after) {
		t.Fatalf("video packet count changed: %d -> %d", len(before), len(after))
	}
	if slices.Equal(before, after) {
		t.Fatal("timing mismatch path copied picture packets instead of re-encoding")
	}
	if beforeGeo, afterGeo := probeVideoGeometry(t, mismatch), probeVideoGeometry(t, out); beforeGeo != afterGeo {
		t.Fatalf("geometry changed on re-encode: %q -> %q", beforeGeo, afterGeo)
	}
	outInfo, err := probeDownloadVideo(context.Background(), out)
	if err != nil {
		t.Fatalf("probe output: %v", err)
	}
	if hevcTimingMismatch(context.Background(), out, outInfo) {
		t.Fatal("output still declares a different bitstream frame rate")
	}
	if !strings.EqualFold(outInfo.VideoCodec, "hevc") {
		t.Fatalf("output codec = %q, want hevc", outInfo.VideoCodec)
	}
}

// TestPrepareDownloadVideoFilePassesCleanHEVCThrough proves a normal faststart
// HEVC MP4 (bitstream timing matching the container, no Haze layout) is returned
// as the original path and no ffmpeg output is written; only anomalous HEVC is
// re-encoded.
func TestPrepareDownloadVideoFilePassesCleanHEVCThrough(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	src := optionalFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx265", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest",
		"-movflags", "+faststart", "-f", "mp4")
	in := filepath.Join(t.TempDir(), "in.mp4")
	if err := os.WriteFile(in, src, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := probeDownloadVideo(context.Background(), in)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if hevcTimingMismatch(context.Background(), in, info) {
		t.Fatalf("clean HEVC fixture reports a timing mismatch: %+v", info)
	}
	if mp4NeedsCleanRemux(in) {
		t.Fatal("clean faststart HEVC fixture needs a clean remux")
	}
	out := filepath.Join(t.TempDir(), "prepared.mp4")

	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), in, out)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if !inline || prepared != in {
		t.Fatalf("inline=%v prepared=%q, want true %q", inline, prepared, in)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("preparation wrote %q for a clean HEVC pass-through: %v", out, err)
	}
}

// TestPrepareDownloadVideoFileReencodesHazeHEVC proves a HEVC file with a Haze
// free-placeholder layout is re-encoded even when its bitstream timing matches
// the container, so the layout alone triggers the rewrite.
func TestPrepareDownloadVideoFileReencodesHazeHEVC(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	src := optionalFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx265", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest",
		"-movflags", "+faststart", "-f", "mp4")
	clean := filepath.Join(t.TempDir(), "clean.mp4")
	if err := os.WriteFile(clean, src, 0o600); err != nil {
		t.Fatal(err)
	}
	haze := appendHazeFreeBox(t, clean, 7280)

	info, err := probeDownloadVideo(context.Background(), haze)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if !mp4NeedsCleanRemux(haze) {
		t.Fatal("fixture is not a Haze layout")
	}
	if hevcTimingMismatch(context.Background(), haze, info) {
		t.Fatal("fixture timing mismatches; the layout trigger would not be isolated")
	}
	if !strings.EqualFold(info.VideoCodec, "hevc") {
		t.Fatalf("fixture codec = %q, want hevc", info.VideoCodec)
	}
	out := filepath.Join(t.TempDir(), "prepared.mp4")

	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), haze, out)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if !inline || prepared != out {
		t.Fatalf("inline=%v prepared=%q, want true %q", inline, prepared, out)
	}
	if before, after := probeVideoPacketHashes(t, haze), probeVideoPacketHashes(t, out); len(before) == 0 || slices.Equal(before, after) {
		t.Fatal("Haze HEVC path copied picture packets instead of re-encoding")
	}
}

// appendHazeFreeBox copies src and appends a large free box, the Haze signature.
// Appending after mdat keeps every existing box offset valid, so the fixture
// still decodes; the same idea is covered at the layout layer by
// TestMP4NeedsCleanRemux.
func appendHazeFreeBox(t *testing.T, src string, freeBytes int) string {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, mp4TestBox("free", freeBytes)...)
	out := filepath.Join(t.TempDir(), "haze.mp4")
	if err := os.WriteFile(out, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestReencodeHEVCArgs pins the libx265 recipe: ultrafast CRF23, 8-bit 4:2:0,
// hvc1, a bounded x265 pool, frame-rate passthrough (no -r/-s rescale), and
// audio copied unless it needed repair.
func TestReencodeHEVCArgs(t *testing.T) {
	plain := reencodeHEVCArgs(false, false)
	joined := strings.Join(plain, " ")
	for _, want := range []string{
		"-c:v libx265", "-preset ultrafast", "-crf 23", "-pix_fmt yuv420p",
		"-tag:v hvc1", "-c:a copy", "-fps_mode passthrough",
		"-movflags +faststart", "-f mp4",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("reencode args %q missing %q", joined, want)
		}
	}
	if !strings.Contains(joined, fmt.Sprintf("pools=%d:frame-threads=1", convertThreads)) {
		t.Fatalf("x265 native pool not bounded to convertThreads: %q", joined)
	}
	for _, banned := range []string{"-vf", "-s", "-r"} {
		if slices.Contains(plain, banned) {
			t.Fatalf("reencode args rescale the picture with %q: %q", banned, joined)
		}
	}
	repaired := strings.Join(reencodeHEVCArgs(true, false), " ")
	if !strings.Contains(repaired, "-c:a aac") {
		t.Fatalf("non-decodable audio not re-encoded: %q", repaired)
	}
	if strings.Contains(repaired, "channelmap=") {
		t.Fatalf("ordinary audio repair should not channel-map: %q", repaired)
	}
	malformed := strings.Join(reencodeHEVCArgs(true, true), " ")
	if !strings.Contains(malformed, "channelmap=map=0|1") || !strings.Contains(malformed, "-c:a aac") {
		t.Fatalf("malformed audio not channel-mapped to aac: %q", malformed)
	}
}

// TestPrepareDownloadVideoFileLeavesUnsupportedCodecAsDocument proves a
// decodable but non-inline codec stays a document and writes no output.
func TestPrepareDownloadVideoFileLeavesUnsupportedCodecAsDocument(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	src := optionalFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libvpx-vp9", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", "-f", "mp4")
	in := filepath.Join(t.TempDir(), "vp9.mp4")
	if err := os.WriteFile(in, src, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "prepared.mp4")

	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), in, out)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if inline {
		t.Fatal("VP9 source was treated as inline video")
	}
	if prepared != in {
		t.Fatalf("prepared path = %q, want the original %q", prepared, in)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("preparation wrote %q for an unsupported codec: %v", out, err)
	}
}

// TestPrepareDownloadVideoFileRemuxesWithoutVideoTranscode proves a supported
// H.264 source in Matroska is remuxed: MP4 output, same dimensions/frame rate,
// and byte-identical video packets (no frame decode/encode).
func TestPrepareDownloadVideoFileRemuxesWithoutVideoTranscode(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	in := renderVideoFile(t, r, filepath.Join(t.TempDir(), "in.mkv"),
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", "-f", "matroska")
	out := filepath.Join(t.TempDir(), "prepared.mp4")

	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), in, out)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if !inline || prepared != out {
		t.Fatalf("inline=%v prepared=%q, want true %q", inline, prepared, out)
	}
	if !isMP4VideoContainerFile(out) {
		t.Fatal("remuxed output is not an MP4 container")
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if streams := probeStreamSummary(t, data); !strings.Contains(streams, "h264") ||
		!strings.Contains(streams, "yuv420p") || !strings.Contains(streams, "aac") {
		t.Fatalf("remuxed streams = %q, want h264 yuv420p + aac", streams)
	}
	if before, after := probeVideoGeometry(t, in), probeVideoGeometry(t, out); before != after {
		t.Fatalf("geometry changed: %q -> %q", before, after)
	}
	before := probeVideoPacketHashes(t, in)
	after := probeVideoPacketHashes(t, out)
	if len(before) == 0 {
		t.Fatal("source fixture has no video packets")
	}
	if !slices.Equal(before, after) {
		t.Fatalf("video packets changed: %d source vs %d output", len(before), len(after))
	}
	decodeFully(t, data)
}

// TestPrepareDownloadVideoFileRejectsConcatPlaylist proves an offline concat
// list that references a real local video is never treated as inline video.
func TestPrepareDownloadVideoFileRejectsConcatPlaylist(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	video := renderVideoFile(t, r, filepath.Join(t.TempDir(), "in.mp4"),
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-an", "-f", "mp4")
	list := filepath.Join(t.TempDir(), "playlist.ffconcat")
	// Padding makes FFmpeg actually detect the concat demuxer, matching the
	// Burik manifest fixture; the demuxer whitelist must still refuse it.
	content := strings.Repeat(" ", 8192) + "ffconcat version 1.0\nfile '" + filepath.ToSlash(video) + "'\n"
	if err := os.WriteFile(list, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "prepared.mp4")

	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), list, out)
	if err != nil {
		t.Fatalf("playlist preparation: %v", err)
	}
	if inline || prepared != list {
		t.Fatalf("playlist inline=%v prepared=%q, want false %q", inline, prepared, list)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("preparation wrote %q for a playlist", out)
	}
}

// TestPrepareDownloadVideoFileReencodesOnlyIncompatibleAudio proves PCM audio
// in an H.264 file is repaired to AAC while every video packet survives.
func TestPrepareDownloadVideoFileReencodesOnlyIncompatibleAudio(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	in := renderVideoFile(t, r, filepath.Join(t.TempDir(), "in.mkv"),
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "pcm_s16le",
		"-shortest", "-f", "matroska")
	out := filepath.Join(t.TempDir(), "prepared.mp4")

	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), in, out)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if !inline || prepared != out {
		t.Fatalf("inline=%v prepared=%q, want true %q", inline, prepared, out)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if streams := probeStreamSummary(t, data); !strings.Contains(streams, "h264") ||
		!strings.Contains(streams, "yuv420p") || !strings.Contains(streams, "aac") ||
		strings.Contains(streams, "pcm") {
		t.Fatalf("repaired streams = %q, want h264 yuv420p + aac only", streams)
	}
	before := probeVideoPacketHashes(t, in)
	after := probeVideoPacketHashes(t, out)
	if len(before) == 0 || !slices.Equal(before, after) {
		t.Fatalf("video packets changed during an audio-only repair: %d source vs %d output", len(before), len(after))
	}
	decodeFully(t, data)
}

// TestPrepareDownloadVideoFileCancellation proves a canceled context is an
// error, never a document fallback, even for a compatible source.
func TestPrepareDownloadVideoFileCancellation(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	in := renderVideoFile(t, r, filepath.Join(t.TempDir(), "in.mp4"),
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-an", "-f", "mp4")
	out := filepath.Join(t.TempDir(), "prepared.mp4")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	inline, prepared, err := PrepareDownloadVideoFile(ctx, in, out)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled preparation error = %v, want context.Canceled", err)
	}
	if inline || prepared != in {
		t.Fatalf("canceled preparation returned inline=%v prepared=%q", inline, prepared)
	}
}

// TestPrepareDownloadVideoFileWithoutFFmpegStaysDocument proves a host without
// the binary falls back to the document instead of erroring.
func TestPrepareDownloadVideoFileWithoutFFmpegStaysDocument(t *testing.T) {
	in := filepath.Join(t.TempDir(), "in.bin")
	if err := os.WriteFile(in, bytes.Repeat([]byte{0}, 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FFMPEG_BINARY", filepath.Join(t.TempDir(), "missing-ffmpeg"))

	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), in, filepath.Join(t.TempDir(), "prepared.mp4"))
	if err != nil {
		t.Fatalf("prepare without ffmpeg: %v", err)
	}
	if inline || prepared != in {
		t.Fatalf("inline=%v prepared=%q, want false %q", inline, prepared, in)
	}
}

// TestPrepareDownloadVideoFileMissingInputErrors proves a genuine filesystem
// failure is reported instead of pretending the file can be sent as a document.
func TestPrepareDownloadVideoFileMissingInputErrors(t *testing.T) {
	in := filepath.Join(t.TempDir(), "missing.mp4")
	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), in, filepath.Join(t.TempDir(), "prepared.mp4"))
	if err == nil {
		t.Fatal("expected an error for a missing input file")
	}
	if inline || prepared != in {
		t.Fatalf("missing input returned inline=%v prepared=%q", inline, prepared)
	}
}

// TestPrepareDownloadVideoFileSkipsOversizedInput proves the inline cap is
// enforced before any probe or ffmpeg run.
func TestPrepareDownloadVideoFileSkipsOversizedInput(t *testing.T) {
	in := filepath.Join(t.TempDir(), "in.bin")
	f, err := os.Create(in)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(int64(media.MaxInlineVideoBytes) + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), in, filepath.Join(t.TempDir(), "prepared.mp4"))
	if err != nil {
		t.Fatalf("prepare oversized: %v", err)
	}
	if inline || prepared != in {
		t.Fatalf("inline=%v prepared=%q, want false %q", inline, prepared, in)
	}
}

// TestPreparedVideoRejectsTruncatedOutput proves a prepared file shorter than
// the source falls back to the document instead of counting as inline success.
func TestPreparedVideoRejectsTruncatedOutput(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	src := makeTestVideo(t, r) // 1 second
	prepared := filepath.Join(t.TempDir(), "prepared.mp4")
	if err := os.WriteFile(prepared, src, 0o600); err != nil {
		t.Fatal(err)
	}
	inline, got, err := verifyPreparedVideo(context.Background(), "source.mp4", prepared,
		sourceMetadata{HasDuration: true, DurationSec: 10})
	if err != nil {
		t.Fatalf("verify truncated output: %v", err)
	}
	if inline || got != "source.mp4" {
		t.Fatalf("truncated output inline=%v path=%q, want false source.mp4", inline, got)
	}
}

// TestPreparedVideoRejectsMissingVideoPackets proves a same-duration file with
// fewer video packets is rejected: size and duration alone are not completeness.
func TestPreparedVideoRejectsMissingVideoPackets(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	dir := t.TempDir()
	source := renderVideoFile(t, r, filepath.Join(dir, "source.mp4"),
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-an", "-f", "mp4")
	prepared := renderVideoFile(t, r, filepath.Join(dir, "prepared.mp4"),
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=20:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-an", "-f", "mp4")

	srcPackets, err := countDownloadVideoPackets(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	outPackets, err := countDownloadVideoPackets(context.Background(), prepared)
	if err != nil {
		t.Fatal(err)
	}
	if srcPackets == 0 || outPackets <= srcPackets {
		t.Fatalf("fixture packet counts = %d/%d, want a larger output count", srcPackets, outPackets)
	}
	inline, got, err := verifyPreparedVideo(context.Background(), source, prepared,
		sourceMetadata{HasDuration: true, DurationSec: 1})
	if err != nil {
		t.Fatalf("verify incomplete packets: %v", err)
	}
	if inline || got != source {
		t.Fatalf("incomplete packets inline=%v path=%q, want false %q", inline, got, source)
	}
}

// argIndex returns the first index of flag in args, or -1.
func argIndex(args []string, flag string) int {
	for i, arg := range args {
		if arg == flag {
			return i
		}
	}
	return -1
}

// TestDownloadPrepArgsCarrySafeDemuxerWhitelist pins the new path's demuxer
// scoping: the whitelist must be an input option (before -i), never an output
// flag, so a playlist cannot make FFmpeg open a referenced local file.
func TestDownloadPrepArgsCarrySafeDemuxerWhitelist(t *testing.T) {
	if !burikArgsContainPair(downloadSafeInArgs(), "-format_whitelist", burikFormatWhitelist) {
		t.Fatalf("download input args = %v, want -format_whitelist %s", downloadSafeInArgs(), burikFormatWhitelist)
	}
	if !burikArgsContainPair(burikProbeArgs("in.mp4"), "-format_whitelist", burikFormatWhitelist) {
		t.Fatal("probe args lack the demuxer whitelist")
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"audio decode", audioDecodeDownloadArgs("in.mp4")},
		{"packet count", packetCountArgs("in.mp4")},
	} {
		idx := argIndex(tc.args, "-format_whitelist")
		if idx < 0 || idx+1 >= len(tc.args) || tc.args[idx+1] != burikFormatWhitelist {
			t.Fatalf("%s args = %v, want -format_whitelist %s", tc.name, tc.args, burikFormatWhitelist)
		}
		input := argIndex(tc.args, "-i")
		if input < 0 {
			input = len(tc.args) - 1 // the trailing path is the input
		}
		if idx > input {
			t.Fatalf("%s puts -format_whitelist after the input: %v", tc.name, tc.args)
		}
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"remux", remuxMP4Args()},
		{"audio repair", audioRepairArgs()},
		{"malformed audio repair", malformedAudioRepairArgs()},
	} {
		if argIndex(tc.args, "-format_whitelist") >= 0 {
			t.Fatalf("%s carries -format_whitelist in outArgs; it must be an input option: %v", tc.name, tc.args)
		}
	}
	for _, manifest := range []string{"concat", "hls", "dash", "m3u", "pls", "xspf"} {
		if slices.Contains(strings.Split(burikFormatWhitelist, ","), manifest) {
			t.Fatalf("demuxer whitelist admits manifest format %q: %s", manifest, burikFormatWhitelist)
		}
	}
}

// TestInlineVideoCodec pins the inline codec policy, including the HEVC and
// full-range decisions (document, no universal incompatibility claim).
func TestInlineVideoCodec(t *testing.T) {
	cases := []struct {
		name string
		info sourceMetadata
		want bool
	}{
		{"h264 yuv420p", sourceMetadata{HasVideo: true, VideoCodec: "h264", PixelFormat: "yuv420p"}, true},
		{"h264 yuvj420p", sourceMetadata{HasVideo: true, VideoCodec: "h264", PixelFormat: "yuvj420p"}, false},
		{"h264 yuv444p", sourceMetadata{HasVideo: true, VideoCodec: "h264", PixelFormat: "yuv444p"}, false},
		{"hevc yuv420p", sourceMetadata{HasVideo: true, VideoCodec: "hevc", PixelFormat: "yuv420p"}, true},
		{"hevc yuv420p10le", sourceMetadata{HasVideo: true, VideoCodec: "hevc", PixelFormat: "yuv420p10le"}, false},
		{"no video", sourceMetadata{HasAudio: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := inlineVideoCodec(tc.info); got != tc.want {
				t.Fatalf("inlineVideoCodec(%+v) = %v, want %v", tc.info, got, tc.want)
			}
		})
	}
}
