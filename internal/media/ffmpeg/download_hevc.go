// download_hevc.go — HEVC timing inspection for downloaded videos.
//
// A source can carry container timing (stts/avg_frame_rate) that disagrees with
// the timing declared in its HEVC VPS/VUI. The failing TikTok specimen did:
// MP4 60fps while the bitstream declared fixed 30fps. Decoders may trust either
// side, so the download path normalizes the bitstream to the container before
// sending. This is metadata-only: hevc_metadata rewrites parameter sets and
// every VCL picture packet is copied unchanged.
package ffmpeg

import (
	"context"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/proctree"
)

// hevcTimingTraceArgs reads the first access unit's parameter sets without
// decoding a picture. The demuxer whitelist is the same one used by the other
// download probes, so a playlist cannot steer the trace at another local file.
func hevcTimingTraceArgs(path string) []string {
	return []string{
		"-hide_banner", "-nostdin", "-v", "info",
		"-protocol_whitelist", "file,pipe",
		"-format_whitelist", burikFormatWhitelist,
		"-i", path,
		"-map", "0:v:0",
		"-c:v", "copy",
		"-bsf:v", "trace_headers",
		"-frames:v", "1",
		"-f", "null", "-",
	}
}

var hevcTimingField = regexp.MustCompile(`\b(vps_num_units_in_tick|vps_time_scale|vui_num_units_in_tick|vui_time_scale)\s+\S+\s*=\s*(\d+)\s*$`)

// hevcTraceStderrBytes bounds one access unit's trace. The observed trace for a
// single 1080p parameter set was ~35 KiB; 64 KiB keeps the VUI fields without
// allowing a crafted stream to balloon memory.
const hevcTraceStderrBytes = 64 << 10

type hevcTiming struct {
	vpsNum   int
	vpsScale int
	vuiNum   int
	vuiScale int
}

// fps prefers VUI timing and falls back to VPS timing. HEVC expresses the rate
// as time_scale / num_units_in_tick.
func (t hevcTiming) fps() (float64, bool) {
	num, scale := t.vuiNum, t.vuiScale
	if num == 0 || scale == 0 {
		num, scale = t.vpsNum, t.vpsScale
	}
	if num == 0 || scale == 0 {
		return 0, false
	}
	return float64(scale) / float64(num), true
}

// parseHEVCTiming extracts the first VPS/VUI timing pair from trace_headers
// stderr. Missing fields stay zero.
func parseHEVCTiming(stderr string) hevcTiming {
	var out hevcTiming
	for _, line := range strings.Split(stderr, "\n") {
		match := hevcTimingField.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if match == nil {
			continue
		}
		value, err := strconv.Atoi(match[2])
		if err != nil || value <= 0 {
			continue
		}
		switch match[1] {
		case "vps_num_units_in_tick":
			if out.vpsNum == 0 {
				out.vpsNum = value
			}
		case "vps_time_scale":
			if out.vpsScale == 0 {
				out.vpsScale = value
			}
		case "vui_num_units_in_tick":
			if out.vuiNum == 0 {
				out.vuiNum = value
			}
		case "vui_time_scale":
			if out.vuiScale == 0 {
				out.vuiScale = value
			}
		}
	}
	return out
}

// hevcTimingMismatch reports whether a HEVC source declares a bitstream frame
// rate different from the container's. It is deliberately conservative: an
// unreadable trace or absent timing means "do not rewrite".
func hevcTimingMismatch(ctx context.Context, path string, info sourceMetadata) bool {
	if !strings.EqualFold(info.VideoCodec, "hevc") {
		return false
	}
	container, ok := parseFrameRate(info.FrameRate)
	if !ok {
		return false
	}
	traceCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(traceCtx, NewRunner().Bin, hevcTimingTraceArgs(path)...)
	proctree.Configure(cmd, 0)
	stderr := &cappedBuffer{limit: hevcTraceStderrBytes}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return false
	}
	bitstream, ok := parseHEVCTiming(stderr.buf.String()).fps()
	if !ok {
		return false
	}
	return !frameRatesClose(container, bitstream)
}

// hevcTimingArgs rewrites VPS/VUI timing to the container rate while copying
// every picture packet. It is only added when a mismatch was measured.
func hevcTimingArgs(frameRate string) []string {
	return []string{"-bsf:v", hevcMetadataFilter + "=tick_rate=" + frameRate}
}

// parseFrameRate parses ffprobe's "num/den" frame-rate form. Zero, negative and
// malformed values are rejected so they never become a tick_rate argument.
func parseFrameRate(value string) (float64, bool) {
	parts := strings.Split(strings.TrimSpace(value), "/")
	if len(parts) != 2 {
		return 0, false
	}
	num, errNum := strconv.ParseFloat(parts[0], 64)
	den, errDen := strconv.ParseFloat(parts[1], 64)
	if errNum != nil || errDen != nil || num <= 0 || den <= 0 {
		return 0, false
	}
	return num / den, true
}

// frameRatesClose treats sub-1% differences as the same rate. Integer and
// 1001-based NTSC forms should not trigger a rewrite.
func frameRatesClose(a, b float64) bool {
	if a <= 0 || b <= 0 {
		return false
	}
	return math.Abs(a-b)/b < 0.01
}

// firstValidFrameRate returns avg when it is usable and agrees with r, else r.
// ffprobe reports "0/0" for streams without a constant frame rate; a real
// disagreement between avg and r means VFR, which this path must not rewrite.
func firstValidFrameRate(avg, r string) string {
	a, okA := parseFrameRate(avg)
	b, okB := parseFrameRate(r)
	switch {
	case okA && okB:
		if frameRatesClose(a, b) {
			return avg
		}
		return ""
	case okA:
		return avg
	case okB:
		return r
	default:
		return ""
	}
}

// hevcMetadataFilter is kept as a named string so tests can pin the exact
// filter option without duplicating the ffmpeg spelling.
const hevcMetadataFilter = "hevc_metadata"
