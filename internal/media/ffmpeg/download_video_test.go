package ffmpeg

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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

// TestPrepareDownloadVideoFilePassesCleanHEVCThrough proves a normal faststart
// HEVC MP4 is returned as the original path and no ffmpeg output is written.
func TestPrepareDownloadVideoFilePassesCleanHEVCThrough(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	in := writeHEVCFixture(t, r, "")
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

// TestPrepareDownloadVideoFilePassesHighTierHEVCThrough proves a consistent
// High-tier file (hvcC header and VPS/SPS all High) is normal: a header that
// advertises the same tier as its parameter sets is not an anomaly.
func TestPrepareDownloadVideoFilePassesHighTierHEVCThrough(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	in := writeHEVCFixture(t, r, highTierParams)
	requireHighTierConfig(t, in)
	out := filepath.Join(t.TempDir(), "prepared.mp4")

	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), in, out)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if !inline || prepared != in {
		t.Fatalf("inline=%v prepared=%q, want true %q", inline, prepared, in)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("preparation wrote %q for a consistent High-tier HEVC: %v", out, err)
	}
}

// TestPrepareDownloadVideoFilePassesHEVC10BitThrough proves 10-bit HEVC 4:2:0 is
// inline as-is: the operator's own yuv420p10le files play from the device, so the
// file must not be decoded and re-encoded to H.264.
func TestPrepareDownloadVideoFilePassesHEVC10BitThrough(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	src := optionalFFmpegForTest(t, r,
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx265", "-pix_fmt", "yuv420p10le", "-c:a", "aac", "-shortest",
		"-movflags", "+faststart", "-f", "mp4")
	in := filepath.Join(t.TempDir(), "hevc10.mp4")
	if err := os.WriteFile(in, src, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := probeDownloadVideo(context.Background(), in)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if info.PixelFormat != "yuv420p10le" {
		t.Fatalf("fixture pix_fmt = %q, want yuv420p10le", info.PixelFormat)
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
		t.Fatalf("preparation wrote %q for a 10-bit HEVC pass-through: %v", out, err)
	}
}

// TestPrepareDownloadVideoFilePassesYUVJ420PThrough proves full-range 8-bit
// 4:2:0 is inline as-is: WhatsApp-origin VID-*-WA downloads carry yuvj420p and
// play from the device, so they must not be decoded and re-encoded.
func TestPrepareDownloadVideoFilePassesYUVJ420PThrough(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	render := func(pixArgs ...string) string {
		args := []string{
			"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
			"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
			"-c:v", "libx264",
		}
		args = append(args, pixArgs...)
		args = append(args, "-c:a", "aac", "-shortest", "-movflags", "+faststart", "-f", "mp4")
		src := optionalFFmpegForTest(t, r, args...)
		in := filepath.Join(t.TempDir(), "fullrange.mp4")
		if err := os.WriteFile(in, src, 0o600); err != nil {
			t.Fatal(err)
		}
		return in
	}
	in := render("-pix_fmt", "yuvj420p")
	info, err := probeDownloadVideo(context.Background(), in)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if info.PixelFormat != "yuvj420p" {
		// Some builds normalize the deprecated yuvj name; a full-range VUI
		// reports it again.
		in = render("-pix_fmt", "yuv420p", "-color_range", "pc")
		if info, err = probeDownloadVideo(context.Background(), in); err != nil {
			t.Fatalf("probe: %v", err)
		}
	}
	if info.PixelFormat != "yuvj420p" {
		t.Skipf("host ffmpeg reports %q for a full-range 4:2:0 fixture; cannot assert yuvj420p", info.PixelFormat)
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
		t.Fatalf("preparation wrote %q for a yuvj420p pass-through: %v", out, err)
	}
}

// TestProbeDownloadVideoMP4MatchesProbe proves the combined probe returns the
// same metadata as the plain probe and still yields a parseable hvcC record, so
// the anomaly check no longer needs a second ffprobe.
func TestProbeDownloadVideoMP4MatchesProbe(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	in := writeHEVCFixture(t, r, "")

	combined, extradata, err := probeDownloadVideoMP4(context.Background(), in)
	if err != nil {
		t.Fatalf("combined probe: %v", err)
	}
	full, err := probeDownloadVideo(context.Background(), in)
	if err != nil {
		t.Fatalf("plain probe: %v", err)
	}
	if combined.VideoCodec != full.VideoCodec || combined.Width != full.Width ||
		combined.Height != full.Height {
		t.Fatalf("combined %+v != plain %+v", combined, full)
	}
	if !combined.HasVideo || !combined.HasAudio || combined.AudioCodecs[0] != "aac" {
		t.Fatalf("combined metadata = %+v, want hevc+aac", combined)
	}
	// -nofind_stream_info may leave these unset on some builds; the caller falls
	// back to the full probe on a missing pixel format.
	t.Logf("combined pix_fmt=%q frame_rate=%q", combined.PixelFormat, combined.FrameRate)
	if combined.PixelFormat != "" && combined.PixelFormat != full.PixelFormat {
		t.Fatalf("combined pix_fmt %q != plain %q", combined.PixelFormat, full.PixelFormat)
	}
	if combined.FrameRate != "" && combined.FrameRate != full.FrameRate {
		t.Fatalf("combined frame rate %q != plain %q", combined.FrameRate, full.FrameRate)
	}
	if combined.HasDuration != full.HasDuration || math.Abs(combined.DurationSec-full.DurationSec) > 0.05 {
		t.Fatalf("combined duration %v/%v != plain %v/%v",
			combined.DurationSec, combined.HasDuration, full.DurationSec, full.HasDuration)
	}
	if len(extradata) == 0 {
		t.Fatal("combined probe returned no hvcC extradata")
	}
	if _, ok := parseHvcC(extradata); !ok {
		t.Fatalf("extradata is not a parseable hvcC record: %x", extradata)
	}
}

// TestProbeDownloadVideoMP4CapBoundsExtradata proves the combined probe has its
// own output cap: a dump one byte over it is flagged for the caller's error path,
// while a normal fixture stays under it and probes cleanly.
func TestProbeDownloadVideoMP4CapBoundsExtradata(t *testing.T) {
	if maxCombinedProbeBytes <= maxProbeOutputBytes {
		t.Fatalf("combined cap %d must exceed the shared probe cap %d",
			maxCombinedProbeBytes, maxProbeOutputBytes)
	}
	buf := &cappedBuffer{limit: maxCombinedProbeBytes}
	if _, err := buf.Write(make([]byte, maxCombinedProbeBytes)); err != nil {
		t.Fatalf("write at cap: %v", err)
	}
	if buf.truncated {
		t.Fatal("a dump exactly at the combined cap was flagged as truncated")
	}
	if _, err := buf.Write([]byte{0}); err != nil {
		t.Fatalf("write over cap: %v", err)
	}
	if !buf.truncated {
		t.Fatal("a dump over the combined cap was not flagged; a truncated probe would be parsed")
	}

	r := requireFFmpeg(t)
	requireFFprobe(t)
	in := writeHEVCFixture(t, r, "")
	if _, _, err := probeDownloadVideoMP4(context.Background(), in); err != nil {
		t.Fatalf("normal fixture probe: %v", err)
	}
}

// TestProbeDownloadVideoMP4NoExtradata proves a non-HEVC first video stream
// yields no hvcC record and no error.
func TestProbeDownloadVideoMP4NoExtradata(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	in := renderVideoFile(t, r, filepath.Join(t.TempDir(), "in.mp4"),
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest",
		"-movflags", "+faststart", "-f", "mp4")

	info, extradata, err := probeDownloadVideoMP4(context.Background(), in)
	if err != nil {
		t.Fatalf("combined probe: %v", err)
	}
	if len(extradata) != 0 {
		t.Fatalf("h264 extradata = %x, want none", extradata)
	}
	if info.VideoCodec != "h264" || !info.HasVideo || !info.HasAudio {
		t.Fatalf("combined metadata = %+v, want h264+aac", info)
	}
}

// TestPrepareDownloadVideoFileNormalPaddingPassesThrough proves a normal HEVC
// MP4 with a large placeholder or an extra mdat still ships as the original:
// layout padding alone is not evidence the file is corrupt.
func TestPrepareDownloadVideoFileNormalPaddingPassesThrough(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	clean := writeHEVCFixture(t, r, "")
	cases := []struct {
		name    string
		kind    string
		payload int
	}{
		{"large free placeholder", "free", 7280},
		{"large skip placeholder", "skip", 7280},
		{"second empty mdat", "mdat", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := appendMP4TestBox(t, clean, tc.kind, tc.payload)
			before, err := os.ReadFile(in)
			if err != nil {
				t.Fatal(err)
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
				t.Fatalf("preparation wrote %q for a padded but normal MP4: %v", out, err)
			}
			after, err := os.ReadFile(in)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("preparation modified the original source file")
			}
		})
	}
}

// TestPrepareDownloadVideoFileNominalTimingPassesThrough proves a HEVC file
// whose bitstream declares a nominal 30fps while the container says 10fps still
// ships as the original: a lone VUI rate difference is not a defect.
func TestPrepareDownloadVideoFileNominalTimingPassesThrough(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	clean := writeHEVCFixture(t, r, "")
	in := filepath.Join(t.TempDir(), "nominal.mp4")
	renderVideoFile(t, r, in,
		"-i", clean, "-c", "copy", "-bsf:v", "hevc_metadata=tick_rate=30",
		"-movflags", "+faststart", "-f", "mp4")

	info, err := probeDownloadVideo(context.Background(), in)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if info.FrameRate != "10/1" {
		t.Fatalf("container frame rate = %q, want 10/1", info.FrameRate)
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
		t.Fatalf("preparation wrote %q for a nominal-timing MP4: %v", out, err)
	}
}

// TestPrepareDownloadVideoFileUnderreportedTierReencodesToH264 proves the one
// configuration defect this check looks for is no longer shipped as a document:
// the hvcC header underreports the tier of its VPS/SPS, so the file is
// re-encoded to H.264 (the only shape device-verified to play) while geometry
// and every frame survive and the untouched source stays on disk.
func TestPrepareDownloadVideoFileUnderreportedTierReencodesToH264(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	in := writeHEVCFixture(t, r, highTierParams)
	requireHighTierConfig(t, in)
	patchHvcCTierToMain(t, in)
	info, extradata, err := probeDownloadVideoMP4(context.Background(), in)
	if err != nil || !hevcExtradataUnderreportsTier(info.VideoCodec, extradata) {
		t.Fatalf("patched fixture not detected as anomalous: codec=%q extradata=%x err=%v", info.VideoCodec, extradata, err)
	}
	before, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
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
		t.Fatalf("anomaly preparation wrote no output: %v", err)
	}
	if streams := probeStreamSummary(t, data); !strings.Contains(streams, "h264") {
		t.Fatalf("re-encoded streams = %q, want h264", streams)
	}
	if src, dst := probeVideoGeometry(t, in), probeVideoGeometry(t, out); src != dst {
		t.Fatalf("geometry changed: %q -> %q", src, dst)
	}
	srcPackets, err := countDownloadVideoPackets(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	outPackets, err := countDownloadVideoPackets(context.Background(), out)
	if err != nil {
		t.Fatal(err)
	}
	if srcPackets == 0 || outPackets != srcPackets {
		t.Fatalf("packet count = %d source vs %d output, want equal", srcPackets, outPackets)
	}
	if src, dst := probeVideoPacketHashes(t, in), probeVideoPacketHashes(t, out); len(src) == 0 || slices.Equal(src, dst) {
		t.Fatal("video packets unchanged: the anomaly path did not re-encode")
	}
	decodeFully(t, data)
	after, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("anomaly path modified the original source file")
	}
}

// TestPrepareDownloadVideoFileUnderreportedTierWithoutFFmpegStaysDocument proves
// a detected anomaly on a host without the encoder still falls back to the
// original document rather than claiming a prepared video: detection needs only
// container metadata, but the re-encode cannot run.
func TestPrepareDownloadVideoFileUnderreportedTierWithoutFFmpegStaysDocument(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	in := writeHEVCFixture(t, r, highTierParams)
	requireHighTierConfig(t, in)
	patchHvcCTierToMain(t, in)
	info, extradata, err := probeDownloadVideoMP4(context.Background(), in)
	if err != nil || !hevcExtradataUnderreportsTier(info.VideoCodec, extradata) {
		t.Fatalf("patched fixture not detected as anomalous: codec=%q extradata=%x err=%v", info.VideoCodec, extradata, err)
	}
	t.Setenv("FFMPEG_BINARY", filepath.Join(t.TempDir(), "missing-ffmpeg"))
	out := filepath.Join(t.TempDir(), "prepared.mp4")

	inline, prepared, err := PrepareDownloadVideoFile(context.Background(), in, out)
	if err != nil {
		t.Fatalf("prepare without ffmpeg: %v", err)
	}
	if inline || prepared != in {
		t.Fatalf("inline=%v prepared=%q, want document original %q", inline, prepared, in)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("preparation wrote %q without ffmpeg: %v", out, err)
	}
}

// highTierParams forces High tier at a level that permits it: x265 ignores
// high-tier below level 4, and 64x48 alone auto-selects a lower level.
const highTierParams = "level-idc=4.1:high-tier=1"

// requireHighTierConfig proves the fixture really declares High tier in the
// hvcC header and in both parameter sets before a test depends on that.
func requireHighTierConfig(t *testing.T, path string) {
	t.Helper()
	info, extradata, err := probeDownloadVideoMP4(context.Background(), path)
	if err != nil {
		t.Fatalf("combined probe: %v", err)
	}
	if !strings.EqualFold(info.VideoCodec, "hevc") {
		t.Fatalf("fixture codec = %q, want hevc", info.VideoCodec)
	}
	cfg, ok := parseHvcC(extradata)
	if !ok {
		t.Fatal("fixture hvcC is not parseable")
	}
	if !cfg.header.highTier || !cfg.vps.highTier || !cfg.sps.highTier {
		t.Fatalf("fixture tier flags header=%v vps=%v sps=%v, want all High",
			cfg.header.highTier, cfg.vps.highTier, cfg.sps.highTier)
	}
}

// writeHEVCFixture writes a clean 64x48 10fps x265/AAC faststart MP4. Extra
// x265 params (e.g. highTierParams) are appended to the encoder settings.
func writeHEVCFixture(t *testing.T, r *Runner, x265Params string) string {
	t.Helper()
	args := []string{
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx265",
	}
	if x265Params != "" {
		args = append(args, "-x265-params", x265Params)
	}
	args = append(args,
		"-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest",
		"-movflags", "+faststart", "-f", "mp4")
	src := optionalFFmpegForTest(t, r, args...)
	in := filepath.Join(t.TempDir(), "clean.mp4")
	if err := os.WriteFile(in, src, 0o600); err != nil {
		t.Fatal(err)
	}
	return in
}

// mp4TestBox builds one ISO-BMFF box with a zero payload.
func mp4TestBox(kind string, payload int) []byte {
	size := payload + 8
	box := make([]byte, size)
	binary.BigEndian.PutUint32(box[:4], uint32(size))
	copy(box[4:8], kind)
	return box
}

// patchHvcCTierToMain rewrites the MP4's hvcC record header to declare Main
// tier while its VPS and SPS keep the encoder's High tier, the underreported
// shape the detector must catch.
func patchHvcCTierToMain(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	off, size, ok := mp4TopLevelBox(data, "moov")
	if !ok {
		t.Fatal("fixture has no moov box")
	}
	rel := bytes.Index(data[off:off+size], []byte("hvcC"))
	if rel < 0 {
		t.Fatal("fixture has no hvcC box")
	}
	payload := off + rel + 4
	if payload+23 > len(data) {
		t.Fatal("fixture hvcC record is truncated")
	}
	if data[payload] != 1 {
		t.Fatalf("fixture hvcC version = %d, want 1", data[payload])
	}
	if data[payload+1]&0x20 == 0 {
		t.Fatal("fixture hvcC header is not High tier")
	}
	data[payload+1] &^= 0x20
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// mp4TopLevelBox returns the offset and size of the first top-level box of the
// given kind.
func mp4TopLevelBox(data []byte, kind string) (int, int, bool) {
	for off := 0; off+8 <= len(data); {
		size := int(binary.BigEndian.Uint32(data[off:]))
		switch size {
		case 0:
			size = len(data) - off
		case 1:
			if off+16 > len(data) {
				return 0, 0, false
			}
			size = int(binary.BigEndian.Uint64(data[off+8:]))
		}
		if size < 8 || off+size > len(data) {
			return 0, 0, false
		}
		if string(data[off+4:off+8]) == kind {
			return off, size, true
		}
		off += size
	}
	return 0, 0, false
}

// appendMP4TestBox copies src and appends one top-level box. Appending after
// mdat keeps every existing box offset valid, so the fixture still decodes; the
// padding alone must not trigger any rewrite.
func appendMP4TestBox(t *testing.T, src, kind string, payload int) string {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, mp4TestBox(kind, payload)...)
	out := filepath.Join(t.TempDir(), "padded.mp4")
	if err := os.WriteFile(out, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestPrepareDownloadVideoFileReencodesUnsupportedCodecToH264 proves a decodable
// but non-inline codec is re-encoded to H.264 instead of shipping as a document,
// keeping geometry and every frame.
func TestPrepareDownloadVideoFileReencodesUnsupportedCodecToH264(t *testing.T) {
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
	if !inline || prepared != out {
		t.Fatalf("inline=%v prepared=%q, want true %q", inline, prepared, out)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("re-encoded output missing: %v", err)
	}
	if streams := probeStreamSummary(t, data); !strings.Contains(streams, "h264") ||
		strings.Contains(streams, "vp9") {
		t.Fatalf("re-encoded streams = %q, want h264 only", streams)
	}
	if src, dst := probeVideoGeometry(t, in), probeVideoGeometry(t, out); src != dst {
		t.Fatalf("geometry changed: %q -> %q", src, dst)
	}
	srcPackets, err := countDownloadVideoPackets(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	outPackets, err := countDownloadVideoPackets(context.Background(), out)
	if err != nil {
		t.Fatal(err)
	}
	if srcPackets == 0 || outPackets != srcPackets {
		t.Fatalf("packet count = %d source vs %d output, want equal", srcPackets, outPackets)
	}
	decodeFully(t, data)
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

// TestOutputProbeArgsLayout pins the combined output probe: one process that
// carries the metadata fields, the packet count, and the demuxer whitelist, with
// every stream kept so the audio codec check still sees them all.
func TestOutputProbeArgsLayout(t *testing.T) {
	args := outputProbeArgs("prepared.mp4")
	if !burikArgsContainPair(args, "-format_whitelist", burikFormatWhitelist) {
		t.Fatalf("args lack the demuxer whitelist: %v", args)
	}
	if !slices.Contains(args, "-count_packets") {
		t.Fatalf("args lack -count_packets: %v", args)
	}
	if slices.Contains(args, "-select_streams") {
		t.Fatalf("args must keep every stream for the audio check: %v", args)
	}
	idx := argIndex(args, "-show_entries")
	if idx < 0 || idx+1 >= len(args) {
		t.Fatalf("args lack -show_entries: %v", args)
	}
	entries := args[idx+1]
	for _, field := range []string{"nb_read_packets", "codec_type", "codec_name", "pix_fmt", "format=duration"} {
		if !strings.Contains(entries, field) {
			t.Fatalf("show_entries %q lacks %q", entries, field)
		}
	}
	if input := argIndex(args, "-i"); input >= 0 {
		t.Fatal("the trailing path is the input, not -i")
	}
}

// TestParseOutputProbe pins the fail-closed parse: valid JSON yields the first
// video packet count and all audio codecs, truncated JSON is an error, and a
// video stream without a count is an error rather than a silent zero.
func TestParseOutputProbe(t *testing.T) {
	valid := `{"streams":[{"codec_type":"video","codec_name":"h264","pix_fmt":"yuv420p","nb_read_packets":"42"},{"codec_type":"audio","codec_name":"aac"}],"format":{"duration":"10.0","format_name":"mov"}}`
	info, packets, err := parseOutputProbe([]byte(valid))
	if err != nil {
		t.Fatalf("valid: %v", err)
	}
	if packets != 42 || !info.HasVideo || !info.HasAudio || len(info.AudioCodecs) != 1 || info.AudioCodecs[0] != "aac" {
		t.Fatalf("valid parse = packets %d info %+v", packets, info)
	}
	if !info.HasDuration || info.DurationSec != 10 {
		t.Fatalf("duration = %v/%v", info.HasDuration, info.DurationSec)
	}
	// ffprobe may emit the count as a JSON string or a bare number; both parse.
	if _, packets, err := parseOutputProbe([]byte(`{"streams":[{"codec_type":"video","nb_read_packets":7}]}`)); err != nil || packets != 7 {
		t.Fatalf("numeric packet count = %d/%v, want 7/nil", packets, err)
	}

	if _, _, err := parseOutputProbe([]byte(`{"streams":[{"codec_type":"video"`)); err == nil {
		t.Fatal("truncated JSON must fail closed")
	}
	if _, _, err := parseOutputProbe([]byte(`{"streams":[{"codec_type":"video","codec_name":"h264"}]}`)); err == nil {
		t.Fatal("a video stream without a packet count must fail closed")
	}
	if _, _, err := parseOutputProbe([]byte(`{"streams":[{"codec_type":"video","nb_read_packets":"-1"}]}`)); err == nil {
		t.Fatal("a negative packet count must fail closed")
	}
	// No video stream yields zero packets, which videoPacketsComplete rejects.
	if _, packets, err := parseOutputProbe([]byte(`{"streams":[{"codec_type":"audio","codec_name":"aac"}]}`)); err != nil || packets != 0 {
		t.Fatalf("no-video parse = %d/%v, want 0/nil", packets, err)
	}
}

// TestProbeOutputCompleteMatchesPacketCount proves the combined probe's packet
// count equals the dedicated counter on a real file, so folding the two probes
// into one process did not change completeness detection.
func TestProbeOutputCompleteMatchesPacketCount(t *testing.T) {
	r := requireFFmpeg(t)
	requireFFprobe(t)
	path := renderVideoFile(t, r, filepath.Join(t.TempDir(), "probe.mp4"),
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-an", "-f", "mp4")
	want, err := countDownloadVideoPackets(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	info, got, err := probeOutputComplete(context.Background(), path)
	if err != nil {
		t.Fatalf("combined probe: %v", err)
	}
	if !info.HasVideo || got != want {
		t.Fatalf("combined packets = %d, want %d (info %+v)", got, want, info)
	}
}

// TestDownloadPacketBudgetCoversFullScan pins the packet-enumeration budget. A
// full-file -count_packets scan can exceed the 15s header-probe budget; a
// shorter budget would abort a slow scan and fall a valid transformed file back
// to a document, so it must stay at a full minute above the header-probe cap.
func TestDownloadPacketBudgetCoversFullScan(t *testing.T) {
	if downloadPacketTimeout < time.Minute {
		t.Fatalf("packet budget %v is below one minute; a slow full scan would abort", downloadPacketTimeout)
	}
	if downloadPacketTimeout <= time.Duration(maxProbeSeconds)*time.Second {
		t.Fatalf("packet budget %v must exceed the %ds header-probe budget", downloadPacketTimeout, maxProbeSeconds)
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
		{"download mp4 probe", mp4ProbeArgs("in.mp4")},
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
		{"h264 re-encode", encodeH264Args(false, false)},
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

// TestEncodeH264Args pins the re-encode flags: ultrafast/CRF 23 4:2:0 H.264 with
// passthrough timing, no scale/rate override, and the same audio repair branch.
func TestEncodeH264Args(t *testing.T) {
	base := encodeH264Args(false, false)
	for _, pair := range [][2]string{
		{"-c:v", "libx264"}, {"-preset", "ultrafast"}, {"-crf", "23"},
		{"-pix_fmt", "yuv420p"}, {"-tag:v", "avc1"}, {"-fps_mode", "passthrough"},
		{"-threads", strconv.Itoa(convertThreads)}, {"-c:a", "copy"}, {"-f", "mp4"},
	} {
		if !burikArgsContainPair(base, pair[0], pair[1]) {
			t.Fatalf("encode args %v lack %s %s", base, pair[0], pair[1])
		}
	}
	for _, flag := range []string{"-vf", "-s", "-r"} {
		if argIndex(base, flag) >= 0 {
			t.Fatalf("encode args carry %s, which would change geometry or rate: %v", flag, base)
		}
	}
	if repair := encodeH264Args(true, false); !burikArgsContainPair(repair, "-c:a", "aac") {
		t.Fatalf("audio repair args = %v, want aac", repair)
	}
	if malformed := encodeH264Args(false, true); !burikArgsContainPair(malformed, "-c:a", "aac") ||
		!burikArgsContainPair(malformed, "-af", "channelmap=map=0|1:channel_layout=stereo") {
		t.Fatalf("malformed audio args = %v, want channelmap + aac", malformed)
	}
}

// TestInlineVideoCodec pins the inline codec policy: H.264 8-bit 4:2:0, HEVC
// 4:2:0 8/10-bit, and full-range yuvj420p for both (WhatsApp-origin files play
// from the device in that format). H.264 10-bit, 4:2:2, 4:4:4 and 12-bit are
// encoded.
func TestInlineVideoCodec(t *testing.T) {
	cases := []struct {
		name string
		info sourceMetadata
		want bool
	}{
		{"h264 yuv420p", sourceMetadata{HasVideo: true, VideoCodec: "h264", PixelFormat: "yuv420p"}, true},
		{"h264 yuvj420p", sourceMetadata{HasVideo: true, VideoCodec: "h264", PixelFormat: "yuvj420p"}, true},
		{"h264 yuv420p10le", sourceMetadata{HasVideo: true, VideoCodec: "h264", PixelFormat: "yuv420p10le"}, false},
		{"h264 yuv444p", sourceMetadata{HasVideo: true, VideoCodec: "h264", PixelFormat: "yuv444p"}, false},
		{"hevc yuv420p", sourceMetadata{HasVideo: true, VideoCodec: "hevc", PixelFormat: "yuv420p"}, true},
		{"hevc yuvj420p", sourceMetadata{HasVideo: true, VideoCodec: "hevc", PixelFormat: "yuvj420p"}, true},
		{"hevc yuv420p10le", sourceMetadata{HasVideo: true, VideoCodec: "hevc", PixelFormat: "yuv420p10le"}, true},
		{"hevc yuv420p12le", sourceMetadata{HasVideo: true, VideoCodec: "hevc", PixelFormat: "yuv420p12le"}, false},
		{"hevc yuv422p10le", sourceMetadata{HasVideo: true, VideoCodec: "hevc", PixelFormat: "yuv422p10le"}, false},
		{"hevc yuv444p", sourceMetadata{HasVideo: true, VideoCodec: "hevc", PixelFormat: "yuv444p"}, false},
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
