package download

import (
	"encoding/json"
	"strconv"
	"strings"
)

// apiQualityCapHeight mirrors yt-dlp's 720p local default when an in-cap variant is available; if none is available, the picker retains the provider's best (highest) variant rather than returning all variants.
const apiQualityCapHeight = 720

// selectAPIRawItems chooses what to materialize. Single-media requests (video,
// audio) must pick one best item for the requested mode: providers such as
// RhinAPI's download.social can return every format variant as separate
// medias[] entries (2026-12-21: one YouTube video returned 13 video mp4 items,
// 144p-1080p), and sending all of them as an album both violates the requested
// shape and wastes one sequential download per variant. Gallery/mixed requests
// (single=false) keep every item in provider order.
func selectAPIRawItems(items []apiRawItem, requested MediaMode, requiredFormat string, single bool) []apiRawItem {
	if !single || len(items) <= 1 {
		return items
	}
	pool := items
	if requested != ModeUnknown {
		var matched []apiRawItem
		for _, item := range items {
			if item.mode == requested {
				matched = append(matched, item)
			}
		}
		if len(matched) > 0 {
			pool = matched
		} else {
			pool = items[:1]
		}
	}
	best := pool[0]
	for _, item := range pool[1:] {
		if apiRawItemBetter(item, best, requested, requiredFormat) {
			best = item
		}
	}
	return []apiRawItem{best}
}

func apiRawItemBetter(a, b apiRawItem, requested MediaMode, requiredFormat string) bool {
	if requiredFormat != "" {
		aFmt := strings.EqualFold(a.format, requiredFormat)
		bFmt := strings.EqualFold(b.format, requiredFormat)
		if aFmt != bFmt {
			return aFmt
		}
	}
	if requested == ModeVideo {
		aHeight, bHeight := apiQualityHeight(a.quality), apiQualityHeight(b.quality)
		aWithin := aHeight > 0 && aHeight <= apiQualityCapHeight
		bWithin := bHeight > 0 && bHeight <= apiQualityCapHeight
		if aWithin != bWithin {
			return aWithin
		}
		if aHeight != bHeight {
			return aHeight > bHeight
		}
		return a.size > b.size
	}
	if requested == ModeAudio {
		aRate, bRate := apiQualityBitrate(a.quality), apiQualityBitrate(b.quality)
		if aRate != bRate {
			return aRate > bRate
		}
		return a.size > b.size
	}
	return a.size > b.size
}

// apiQualityHeight normalizes provider quality labels ("720p", "1080p", hd/sd)
// into a pixel height; unknown labels return 0.
func apiQualityHeight(quality string) int {
	q := strings.ToLower(strings.TrimSpace(quality))
	switch q {
	case "4k", "2160p", "uhd":
		return 2160
	case "1440p", "2k":
		return 1440
	case "1080p", "fhd":
		return 1080
	case "720p", "hd":
		return 720
	case "480p", "sd":
		return 480
	case "360p":
		return 360
	case "240p":
		return 240
	case "144p":
		return 144
	}
	digits := 0
	for digits < len(q) && q[digits] >= '0' && q[digits] <= '9' {
		digits++
	}
	if digits > 0 {
		if n, err := strconv.Atoi(q[:digits]); err == nil {
			return n
		}
	}
	return 0
}

// apiQualityBitrate normalizes audio quality labels (bitrates or hd/music/sd
// tiers) so the best audio variant can be chosen deterministically.
func apiQualityBitrate(quality string) int {
	q := strings.ToLower(strings.TrimSpace(quality))
	mult := 0
	switch {
	case strings.Contains(q, "mbps"):
		mult = 1000
	case strings.Contains(q, "kbps"):
		mult = 1
	default:
		switch q {
		case "hd", "hq", "high":
			return 3
		case "music", "medium":
			return 2
		case "sd", "low":
			return 1
		}
		return 0
	}
	start := 0
	for start < len(q) && (q[start] < '0' || q[start] > '9') {
		start++
	}
	end := start
	for end < len(q) && ((q[end] >= '0' && q[end] <= '9') || q[end] == '.') {
		end++
	}
	if start == end {
		return 0
	}
	f, err := strconv.ParseFloat(q[start:end], 64)
	if err != nil {
		return 0
	}
	return int(f * float64(mult))
}

// apiItemSize parses the optional provider size hint (bytes) used only as a
// tie-breaker between same-quality variants.
func apiItemSize(value any) int64 {
	switch v := value.(type) {
	case float64:
		if v > 0 {
			return int64(v)
		}
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			return n
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return 0
}
