// download_hevc.go — HEVC configuration inspection for downloaded videos.
//
// One HEVC shape failed to play on the tested device: the MP4's hvcC record
// declared Main tier in its header while its VPS and SPS declared High tier.
// Decoders configure from that record, so an underreported tier is the specific
// configuration defect this check looks for. The check reads container metadata
// alone (-nofind_stream_info), never a decoded frame: a match makes the download
// path re-encode to H.264, and every other file is decided by the normal
// copy/remux path. VUI frame rates, box padding and file names are not
// evidence of a defect, and a header that advertises a higher tier than the
// parameter sets is legal upper-capability metadata, not an anomaly. The check
// is deliberately narrow: it may miss other playback defects, and the exact
// cause of the original failure was not confirmed.
package ffmpeg

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/proctree"
)

const (
	// maxHEVCExtradataBytes bounds the decoded hvcC record; a real one is a few
	// hundred bytes.
	maxHEVCExtradataBytes = 64 << 10
	// maxHvcCArrays and maxHvcCNalus bound the record's loops so a crafted
	// header cannot turn the parser into a long walk.
	maxHvcCArrays = 64
	maxHvcCNalus  = 64
	// maxCombinedProbeBytes bounds the combined MP4 probe. It dumps extradata for
	// every stream, not one record, so it needs more room than the shared probe
	// cap; a dump over this still fails instead of being parsed truncated.
	maxCombinedProbeBytes = 256 << 10
)

// hevcConfigProbeArgs reads the first video stream's codec and extradata from
// container metadata. -nofind_stream_info keeps ffprobe from reading packets to
// fill in missing stream information, so no decoder is opened. The demuxer
// whitelist is the same one the other download probes use.
func hevcConfigProbeArgs(path string) []string {
	return []string{
		"-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "file,pipe",
		"-format_whitelist", burikFormatWhitelist,
		"-nofind_stream_info",
		"-select_streams", "v:0",
		"-show_entries", "stream=codec_name,extradata",
		"-show_data",
		"-of", "json", path,
	}
}

// probeHEVCConfig runs the bounded configuration probe and returns the stream
// codec plus the raw hvcC record. Missing extradata is not an error: the caller
// treats it as "no anomaly".
func probeHEVCConfig(ctx context.Context, path string) (string, []byte, error) {
	probeCtx, cancel := context.WithTimeout(ctx, maxProbeSeconds*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, ffprobeBinary(), hevcConfigProbeArgs(path)...)
	proctree.Configure(cmd, 0)
	stdout := &cappedBuffer{limit: maxProbeOutputBytes}
	stderr := &cappedBuffer{limit: maxConvertStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if probeCtx.Err() != nil {
			return "", nil, fmt.Errorf("ffmpeg: hevc config probe aborted: %w", probeCtx.Err())
		}
		if errors.Is(err, exec.ErrNotFound) {
			return "", nil, errProbeUnavailable
		}
		return "", nil, fmt.Errorf("ffmpeg: hevc config probe failed: %w%s", err, stderr.suffix())
	}
	if stdout.truncated {
		return "", nil, errors.New("ffmpeg: hevc config probe output exceeds the inspection cap")
	}
	return parseHEVCConfigProbe(stdout.buf.Bytes())
}

type hevcConfigProbe struct {
	Streams []struct {
		CodecName string `json:"codec_name"`
		Extradata string `json:"extradata"`
	} `json:"streams"`
}

// parseHEVCConfigProbe decodes ffprobe's JSON. Only HEVC extradata is hex
// decoded; every other codec or an absent record means "nothing to inspect".
func parseHEVCConfigProbe(data []byte) (string, []byte, error) {
	var probe hevcConfigProbe
	if err := json.Unmarshal(data, &probe); err != nil {
		return "", nil, fmt.Errorf("ffmpeg: hevc config probe json: %w", err)
	}
	if len(probe.Streams) == 0 {
		return "", nil, nil
	}
	stream := probe.Streams[0]
	if !strings.EqualFold(stream.CodecName, "hevc") || stream.Extradata == "" {
		return stream.CodecName, nil, nil
	}
	extradata, err := parseFFprobeHexDump(stream.Extradata)
	if err != nil {
		return "", nil, fmt.Errorf("ffmpeg: hevc config extradata: %w", err)
	}
	return stream.CodecName, extradata, nil
}

// hevcMP4UnderreportsTier reports whether the MP4's hvcC header declares Main
// tier while both its VPS and SPS declare High tier at the same profile and
// level. Absent, truncated or unrecognized configuration is never a positive
// result, so an unreadable record cannot become a positive detection.
func hevcMP4UnderreportsTier(ctx context.Context, path string) (bool, error) {
	codec, extradata, err := probeHEVCConfig(ctx, path)
	if err != nil {
		return false, err
	}
	return hevcExtradataUnderreportsTier(codec, extradata), nil
}

// hevcExtradataUnderreportsTier is the pure form of the detector: it inspects an
// already-extracted record, so the combined MP4 probe can reuse it without a
// second ffprobe run. Non-HEVC codecs and empty records are never a positive.
func hevcExtradataUnderreportsTier(codec string, extradata []byte) bool {
	if !strings.EqualFold(codec, "hevc") || len(extradata) == 0 {
		return false
	}
	cfg, ok := parseHvcC(extradata)
	if !ok {
		return false
	}
	return hvcCUnderreportsTier(cfg)
}

// mp4ProbeArgs is one ffprobe for an MP4 download: the stream/format metadata the
// inline decision needs plus the first video stream's extradata, so the hvcC
// check rides on the same process. -nofind_stream_info keeps it on container
// metadata (moov) and never opens a decoder.
func mp4ProbeArgs(path string) []string {
	return []string{
		"-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "file,pipe",
		"-format_whitelist", burikFormatWhitelist,
		"-nofind_stream_info",
		"-show_entries", "stream=codec_type,codec_name,pix_fmt,width,height,duration,avg_frame_rate,r_frame_rate,extradata:format=duration,format_name",
		"-show_data",
		"-of", "json", path,
	}
}

// mp4ProbeStream is one stream row of the combined probe's JSON; parseProbe
// ignores the extradata field.
type mp4ProbeStream struct {
	CodecType string `json:"codec_type"`
	CodecName string `json:"codec_name"`
	Extradata string `json:"extradata"`
}

type mp4ProbeExtra struct {
	Streams []mp4ProbeStream `json:"streams"`
}

// probeDownloadVideoMP4 runs the bounded combined probe and returns the parsed
// metadata plus the first video stream's hvcC record (nil for another codec or
// an absent record). It applies the same source validation as probeDownloadVideo.
func probeDownloadVideoMP4(ctx context.Context, path string) (sourceMetadata, []byte, error) {
	probeCtx, cancel := context.WithTimeout(ctx, maxProbeSeconds*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, ffprobeBinary(), mp4ProbeArgs(path)...)
	proctree.Configure(cmd, 0)
	stdout := &cappedBuffer{limit: maxCombinedProbeBytes}
	stderr := &cappedBuffer{limit: maxConvertStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if probeCtx.Err() != nil {
			return sourceMetadata{}, nil, fmt.Errorf("ffmpeg: download probe aborted: %w", probeCtx.Err())
		}
		if errors.Is(err, exec.ErrNotFound) {
			return sourceMetadata{}, nil, errProbeUnavailable
		}
		return sourceMetadata{}, nil, fmt.Errorf("ffmpeg: download probe failed: %w%s", err, stderr.suffix())
	}
	if stdout.truncated {
		return sourceMetadata{}, nil, errors.New("ffmpeg: download probe output exceeds the inspection cap")
	}
	out := stdout.buf.Bytes()
	info, err := parseProbe(out)
	if err != nil {
		return sourceMetadata{}, nil, err
	}
	if err := validateSource(info, sourceVideo); err != nil {
		return sourceMetadata{}, nil, err
	}
	var raw mp4ProbeExtra
	if err := json.Unmarshal(out, &raw); err != nil {
		return sourceMetadata{}, nil, fmt.Errorf("ffmpeg: download probe json: %w", err)
	}
	extradata, err := firstHEVCExtradata(raw.Streams)
	if err != nil {
		return sourceMetadata{}, nil, err
	}
	return info, extradata, nil
}

// firstHEVCExtradata decodes the first video stream's -show_data hexdump when it
// is HEVC. Another codec, an absent record or no video stream means nil.
func firstHEVCExtradata(streams []mp4ProbeStream) ([]byte, error) {
	for _, s := range streams {
		if s.CodecType != "video" {
			continue
		}
		if !strings.EqualFold(s.CodecName, "hevc") || s.Extradata == "" {
			return nil, nil
		}
		extradata, err := parseFFprobeHexDump(s.Extradata)
		if err != nil {
			return nil, fmt.Errorf("ffmpeg: download probe extradata: %w", err)
		}
		return extradata, nil
	}
	return nil, nil
}

// parseFFprobeHexDump decodes the -show_data hexdump ffprobe prints for
// extradata. Each line is "AAAAAAAA: hhhh hhhh ...  ascii"; only the hex column
// before the double-space separator is decoded, and the ASCII rendering is
// never interpreted as data.
func parseFFprobeHexDump(dump string) ([]byte, error) {
	var out []byte
	for _, line := range strings.Split(dump, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(line) < 10 || line[8] != ':' {
			return nil, fmt.Errorf("hexdump line %q has no address", line)
		}
		addr, err := strconv.ParseUint(line[:8], 16, 32)
		if err != nil {
			return nil, fmt.Errorf("hexdump address %q: %w", line[:8], err)
		}
		if int(addr) != len(out) {
			return nil, fmt.Errorf("hexdump address %#x is not the next offset %#x", addr, len(out))
		}
		body := strings.TrimPrefix(line[9:], " ")
		if idx := strings.Index(body, "  "); idx >= 0 {
			body = body[:idx]
		}
		hexPart := strings.ReplaceAll(body, " ", "")
		if hexPart == "" {
			continue
		}
		if len(hexPart)%2 != 0 {
			return nil, fmt.Errorf("hexdump line %q has an odd hex length", line)
		}
		chunk, err := hex.DecodeString(hexPart)
		if err != nil {
			return nil, fmt.Errorf("hexdump line %q: %w", line, err)
		}
		if len(out)+len(chunk) > maxHEVCExtradataBytes {
			return nil, errors.New("ffmpeg: hevc extradata exceeds the inspection cap")
		}
		out = append(out, chunk...)
	}
	return out, nil
}

// hevcPTL is the profile_tier_level fields that matter for the tier check.
type hevcPTL struct {
	profileSpace int
	highTier     bool
	profileIDC   int
	levelIDC     int
}

type hevcConfig struct {
	header, vps, sps hevcPTL
}

// parseHvcC extracts the record header PTL and the first VPS/SPS PTLs from an
// HEVCDecoderConfigurationRecord. Any structural doubt reports !ok.
func parseHvcC(record []byte) (hevcConfig, bool) {
	var cfg hevcConfig
	if len(record) < 23 || record[0] != 1 {
		return cfg, false
	}
	cfg.header = hevcPTLFromBytes(record[1], record[12])
	arrays := int(record[22])
	if arrays <= 0 || arrays > maxHvcCArrays {
		return cfg, false
	}
	pos := 23
	haveVPS, haveSPS := false, false
	for a := 0; a < arrays; a++ {
		if pos >= len(record) {
			return cfg, false
		}
		if record[pos]&0x40 != 0 { // reserved bit must be zero
			return cfg, false
		}
		nalType := record[pos] & 0x3f
		pos++
		if pos+2 > len(record) {
			return cfg, false
		}
		nalus := int(binary.BigEndian.Uint16(record[pos:]))
		pos += 2
		if nalus <= 0 || nalus > maxHvcCNalus {
			return cfg, false
		}
		for n := 0; n < nalus; n++ {
			if pos+2 > len(record) {
				return cfg, false
			}
			size := int(binary.BigEndian.Uint16(record[pos:]))
			pos += 2
			if size <= 0 || pos+size > len(record) {
				return cfg, false
			}
			nal := record[pos : pos+size]
			pos += size
			switch nalType {
			case 32:
				if haveVPS { // a second VPS makes the record ambiguous
					return cfg, false
				}
				ptl, ok := parseParamSetPTL(nal, 32, 6)
				if !ok {
					return cfg, false
				}
				cfg.vps, haveVPS = ptl, true
			case 33:
				if haveSPS { // a second SPS makes the record ambiguous
					return cfg, false
				}
				ptl, ok := parseParamSetPTL(nal, 33, 3)
				if !ok {
					return cfg, false
				}
				cfg.sps, haveSPS = ptl, true
			}
		}
	}
	return cfg, haveVPS && haveSPS
}

// parseParamSetPTL reads the general PTL of a VPS (offset 6) or SPS (offset 3)
// NAL unit. The header must be a base-layer, non-zero-temporal-id unit of the
// expected type, and a VPS must describe the single-layer stream the PTL offset
// assumes. Emulation-prevention bytes are removed first; an invalid escape is
// not a usable parameter set.
func parseParamSetPTL(nal []byte, want byte, ptlOffset int) (hevcPTL, bool) {
	var ptl hevcPTL
	rbsp, ok := unescapeRBSP(nal)
	if !ok || len(rbsp) < 2 {
		return ptl, false
	}
	if rbsp[0]&0x80 != 0 { // forbidden_zero_bit
		return ptl, false
	}
	if (rbsp[0]>>1)&0x3f != want {
		return ptl, false
	}
	layerID := int(rbsp[0]&1)<<5 | int(rbsp[1]>>3)
	if layerID != 0 || rbsp[1]&0x07 == 0 {
		return ptl, false
	}
	// A parameter set that ends inside its own PTL is truncated; real ones carry
	// more syntax after it.
	if len(rbsp) < ptlOffset+13 {
		return ptl, false
	}
	if want == 32 && !validVPSHeader(rbsp) {
		return ptl, false
	}
	return hevcPTLFromBytes(rbsp[ptlOffset], rbsp[ptlOffset+11]), true
}

// validVPSHeader requires the single-layer header the PTL offset relies on:
// base layer present, exactly one layer, a legal sub-layer count, and the
// reserved 0xffff field that always precedes the PTL.
func validVPSHeader(rbsp []byte) bool {
	if rbsp[2]&0x08 == 0 { // vps_base_layer_internal_flag
		return false
	}
	maxLayers := int(rbsp[2]&0x03)<<4 | int(rbsp[3]>>4)
	if maxLayers != 0 { // single layer only
		return false
	}
	maxSubLayers := int(rbsp[3]>>1) & 0x07
	if maxSubLayers > 6 || (maxSubLayers == 0 && rbsp[3]&1 == 0) {
		return false
	}
	return rbsp[4] == 0xff && rbsp[5] == 0xff
}

// unescapeRBSP removes emulation-prevention bytes (00 00 03 -> 00 00). A 03
// that is not followed by a byte <= 3 is not a legal escape, so the parameter
// set is rejected rather than rewritten.
func unescapeRBSP(nal []byte) ([]byte, bool) {
	out := make([]byte, 0, len(nal))
	for i := 0; i < len(nal); i++ {
		if i+2 < len(nal) && nal[i] == 0 && nal[i+1] == 0 && nal[i+2] == 3 {
			if i+3 >= len(nal) || nal[i+3] > 3 {
				return nil, false
			}
			out = append(out, 0, 0)
			i += 2
			continue
		}
		out = append(out, nal[i])
	}
	return out, true
}

// hevcPTLFromBytes splits the PTL profile byte and level_idc byte.
func hevcPTLFromBytes(profile, level byte) hevcPTL {
	return hevcPTL{
		profileSpace: int(profile >> 6),
		highTier:     profile&0x20 != 0,
		profileIDC:   int(profile & 0x1f),
		levelIDC:     int(level),
	}
}

// hvcCUnderreportsTier is the specific defect this check looks for: the header
// says Main tier while both parameter sets say High tier at the same profile
// and level. Profile compatibility flags are not compared by this narrow tier
// check.
func hvcCUnderreportsTier(cfg hevcConfig) bool {
	if cfg.header.highTier || !cfg.vps.highTier || !cfg.sps.highTier {
		return false
	}
	return sameProfileLevel(cfg.vps, cfg.header) && sameProfileLevel(cfg.sps, cfg.header)
}

func sameProfileLevel(a, b hevcPTL) bool {
	return a.profileSpace == b.profileSpace && a.profileIDC == b.profileIDC && a.levelIDC == b.levelIDC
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
