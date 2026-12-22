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
// buildCaption: heading, only available fields. A metadata miss still yields
// platform + filename + real size, never an empty caption.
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

	rows := []string{uiFact("Judul", name)}
	if quality := captionQuality(meta.Format); quality != "" {
		rows = append(rows, uiFact("Kualitas", quality))
	}
	if kind := captionMediaKind(fileName, meta.Format); kind != "" {
		rows = append(rows, uiFact("Media", kind))
	}
	if uploader != "" {
		rows = append(rows, uiFact("Kanal", uploader))
	}
	if meta.ViewCount > 0 {
		rows = append(rows, uiFact("Ditonton", captionCount(meta.ViewCount)))
	}
	if meta.LikeCount > 0 {
		rows = append(rows, uiFact("Disukai", captionCount(meta.LikeCount)))
	}
	if meta.Duration > 0 {
		rows = append(rows, uiFact("Durasi", captionDuration(meta.Duration)))
	}
	if meta.UploadDate != "" {
		rows = append(rows, uiFact("Diunggah", captionDate(meta.UploadDate)))
	}
	if size > 0 {
		rows = append(rows, uiFact("Ukuran", captionBytes(size)))
	}
	heading := "Unduhan"
	if meta.Platform != download.PlatformUnknown {
		heading = strings.ToUpper(string(meta.Platform))
	}
	status := "nih hasil unduhannya."
	if strings.HasPrefix(strings.ToLower(captionMediaKind(fileName, meta.Format)), "video") {
		status = "nih videonya."
	} else if strings.HasPrefix(strings.ToLower(captionMediaKind(fileName, meta.Format)), "audio") {
		status = "nih audionya."
	}
	return clampDownloadCaption(uiJoin(uiCard(heading, rows...), uiNote(status)))
}

func captionQuality(format string) string {
	fields := strings.Fields(strings.TrimSpace(format))
	for _, field := range fields {
		field = strings.Trim(field, "()[]{};,")
		lower := strings.ToLower(field)
		if strings.HasSuffix(lower, "p") && len(lower) > 1 {
			if _, err := strconv.Atoi(strings.TrimSuffix(lower, "p")); err == nil {
				return lower
			}
		}
	}
	return ""
}

func captionMediaKind(fileName, format string) string {
	for _, candidate := range []string{fileName, format} {
		candidate = strings.ToLower(strings.TrimSpace(candidate))
		if dot := strings.LastIndex(candidate, "."); dot >= 0 {
			candidate = candidate[dot+1:]
		}
		switch candidate {
		case "mp3":
			return "Audio · MP3"
		case "m4a":
			return "Audio · M4A"
		case "opus", "ogg":
			return "Audio · " + strings.ToUpper(candidate)
		case "mp4":
			return "Video · MP4"
		case "webm":
			return "Video · WebM"
		case "mkv":
			return "Video · MKV"
		case "jpg", "jpeg":
			return "Gambar · JPEG"
		case "png":
			return "Gambar · PNG"
		case "gif":
			return "Gambar · GIF"
		}
	}
	return ""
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
	units := []string{"B", "KiB", "MiB", "GiB"}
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
	return string(runes[:maxDownloadCaptionRunes-3]) + "..."
}
