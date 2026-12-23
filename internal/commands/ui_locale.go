package commands

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// These formatters take typed metadata, never free text, identifiers or code.
func uiDate(raw string) string {
	s := strings.TrimSpace(raw)
	for _, layout := range []string{time.DateOnly, "20060102", "01/02/2006", "01/02/2006 15:04:05", time.RFC3339Nano, time.DateTime, "2006-01-02 15:04", time.RFC1123Z, time.RFC1123} {
		t, err := time.Parse(layout, s)
		if err != nil {
			continue
		}
		if layout == "01/02/2006" && t.Day() <= 12 && t.Day() != int(t.Month()) {
			return s // day and month cannot be told apart, so keep the source text
		}
		suffix := ""
		switch layout {
		case time.RFC3339Nano, time.RFC1123Z, time.RFC1123:
			t = t.In(wibZone)
			suffix = t.Format(" · 15.04 WIB")
		case time.DateTime, "2006-01-02 15:04", "01/02/2006 15:04:05":
			suffix = t.Format(" · 15.04")
		}
		months := [...]string{"", "Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"}
		return fmt.Sprintf("%d %s %d%s", t.Day(), months[t.Month()], t.Year(), suffix)
	}
	return s
}

// DateWIB writes a millisecond stamp like every other date the bot shows.
func DateWIB(ms int64) string { return uiDate(time.UnixMilli(ms).Format(time.RFC3339)) }

// uiClock writes a media length: 1:30, 1:01:01.
func uiClock(seconds int64) string {
	seconds = max(0, seconds)
	if h := seconds / 3600; h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, seconds%3600/60, seconds%60)
	}
	return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
}

func uiMetric(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	suffix := ""
	switch s[len(s)-1] {
	case '%':
		suffix = "%"
	case 'K', 'k':
		suffix = " ribu"
	case 'M':
		suffix = " juta"
	case 'B':
		suffix = " miliar"
	}
	if suffix != "" {
		s = strings.TrimSpace(s[:len(s)-1])
	}
	sign := ""
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		sign, s = s[:1], s[1:]
	}
	whole, frac, decimal := strings.Cut(s, ".")
	if whole == "" || decimal && frac == "" || strings.Trim(whole+frac, "0123456789") != "" {
		return raw
	}
	if suffix == "%" && len(frac) > 1 {
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			whole, frac, _ = strings.Cut(strconv.FormatFloat(n, 'f', 1, 64), ".")
		}
	}
	var b strings.Builder
	b.WriteString(sign)
	for i := range len(whole) {
		if i != 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteByte(whole[i])
	}
	if f := strings.TrimRight(frac, "0"); f != "" {
		b.WriteByte(',')
		b.WriteString(f)
	}
	return b.String() + suffix
}

func uiMetadata(key, value string) string {
	switch strings.ToLower(key) {
	case "date", "tanggal", "published_at", "updated_at", "created_at", "release_date", "rilis", "diperbarui", "dibuat", "dibuat pada", "kedaluwarsa", "created", "expires_at":
		return uiDate(value)
	case "followers", "following", "pengikut", "mengikuti", "unduhan", "downloads", "bintang", "stars", "fork", "forks", "harga", "price", "score", "skor", "rating", "plays", "views", "likes", "suka", "total", "avg_likes", "avg_comments", "total_heroes", "total_skins":
		return uiMetric(value)
	}
	return value
}
