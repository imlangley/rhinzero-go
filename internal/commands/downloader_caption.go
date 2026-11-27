package commands

import (
	"math"
	"strconv"
	"strings"
	"unicode"

	"github.com/imlangley/rhinzero-go/internal/download"
)

// maxDownloadCaptionRunes bounds one metadata card. The frame and field names
// are short; a pathological provider title must not turn into a chat-flooding
// message.
const maxDownloadCaptionRunes = 1500

// buildDownloadCaption mirrors v1 helpers/Events/downloader/formatting.js
// buildCaption: header frame, only available fields, closing frame. A metadata
// miss still yields platform + filename + real size, never an empty caption.
func buildDownloadCaption(meta download.MediaMetadata, platform download.Platform, size int64, fileName string) string {
	if meta.Platform == download.PlatformUnknown {
		meta.Platform = platform
	}
	if meta.Platform == download.PlatformUnknown {
		meta.Platform = download.Platform("download")
	}
	name := captionField(meta.Title)
	if name == "" {
		name = captionField(fileName)
	}
	uploader := captionField(meta.Uploader)
	if uploader == "" {
		uploader = captionField(meta.Channel)
	}
	if size <= 0 {
		size = meta.FileSize
	}
	if name == "" {
		name = "-"
	}

	lines := []string{"╭─ *" + strings.ToUpper(string(meta.Platform)) + "*"}
	lines = append(lines, "│ file: "+name)
	if uploader != "" {
		lines = append(lines, "│ uploader: "+uploader)
	}
	if meta.ViewCount > 0 {
		lines = append(lines, "│ views: "+captionCount(meta.ViewCount))
	}
	if meta.LikeCount > 0 {
		lines = append(lines, "│ likes: "+captionCount(meta.LikeCount))
	}
	if meta.Duration > 0 {
		lines = append(lines, "│ duration: "+captionDuration(meta.Duration))
	}
	if meta.UploadDate != "" {
		lines = append(lines, "│ uploaded: "+captionDate(meta.UploadDate))
	}
	if format := captionField(meta.Format); format != "" {
		lines = append(lines, "│ format: "+format)
	}
	if size > 0 {
		lines = append(lines, "│ size: "+captionBytes(size))
	}
	lines = append(lines, "╰─")
	return clampDownloadCaption(strings.Join(lines, "\n"))
}

func captionField(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsControl(r) {
			b.WriteRune(' ')
			continue
		}
		b.WriteRune(r)
	}
	field := strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(field)
	if len(runes) > 180 {
		return string(runes[:180])
	}
	return field
}

func captionCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return strconv.FormatFloat(float64(n)/1_000_000, 'f', 1, 64) + "M"
	case n >= 1000:
		return strconv.FormatFloat(float64(n)/1000, 'f', 1, 64) + "K"
	default:
		return strconv.FormatInt(n, 10)
	}
}

func captionDuration(seconds float64) string {
	total := int64(seconds)
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return strconv.FormatInt(h, 10) + ":" + twoDigits(m) + ":" + twoDigits(s)
	}
	return strconv.FormatInt(m, 10) + ":" + twoDigits(s)
}

func twoDigits(n int64) string {
	if n < 10 {
		return "0" + strconv.FormatInt(n, 10)
	}
	return strconv.FormatInt(n, 10)
}

func captionDate(s string) string {
	s = captionField(s)
	if len(s) == 8 {
		digits := true
		for _, r := range s {
			if r < '0' || r > '9' {
				digits = false
				break
			}
		}
		if digits {
			return s[:4] + "-" + s[4:6] + "-" + s[6:8]
		}
	}
	if len(s) > 10 {
		s = s[:10]
	}
	return s
}

func captionBytes(bytes int64) string {
	if bytes <= 0 {
		return "0 B"
	}
	units := []string{"B", "KB", "MB", "GB"}
	index := int(math.Log(float64(bytes)) / math.Log(1024))
	if index >= len(units) {
		index = len(units) - 1
	}
	value := float64(bytes) / math.Pow(1024, float64(index))
	if index == 0 {
		return strconv.FormatInt(bytes, 10) + " B"
	}
	return strconv.FormatFloat(value, 'f', 1, 64) + " " + units[index]
}

func clampDownloadCaption(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\n' && unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	runes := []rune(b.String())
	if len(runes) <= maxDownloadCaptionRunes {
		return string(runes)
	}
	return string(runes[:maxDownloadCaptionRunes-5]) + "...\n╰─"
}
