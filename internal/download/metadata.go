package download

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// maxMetadataBytes bounds one info/metadata sidecar. Metadata is best-effort:
// a malformed or oversized blob is ignored, never a partial success, and never
// a reason to fail an already-downloaded file.
const maxMetadataBytes = 1 << 20

// maxGalleryMetadataFiles bounds sidecar work for one gallery job.
const maxGalleryMetadataFiles = 16

// MediaMetadata is the bounded caption input shared by yt-dlp JSON dumps and
// gallery-dl .json sidecars. FileName and Size are filled by the caller from
// the finished file, so a caption is possible even when provider metadata is
// absent.
type MediaMetadata struct {
	Platform   Platform
	Title      string
	Uploader   string
	Channel    string
	Duration   float64
	ViewCount  int64
	LikeCount  int64
	UploadDate string
	Format     string
	FileSize   int64
	FileName   string
}

// ReadMediaMetadata reads the yt-dlp --write-info-json sidecar written by the
// SAME download process. With ytdlpOutputTemplate, `name.ext` gets
// `name.info.json`; exact same-base lookup plus a case-insensitive directory
// fallback keeps Windows filename casing from hiding the sidecar.
func ReadMediaMetadata(mediaPath string) (MediaMetadata, error) {
	if mediaPath == "" {
		return MediaMetadata{}, fmt.Errorf("download: media path is empty")
	}
	want := filepath.Base(strings.TrimSuffix(mediaPath, filepath.Ext(mediaPath)) + ".info.json")
	path := filepath.Join(filepath.Dir(mediaPath), want)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		entries, readErr := os.ReadDir(filepath.Dir(mediaPath))
		if readErr != nil {
			return MediaMetadata{}, fmt.Errorf("download: info json lookup: %w", readErr)
		}
		found := ""
		for _, entry := range entries {
			if !entry.IsDir() && strings.EqualFold(entry.Name(), want) {
				found = filepath.Join(filepath.Dir(mediaPath), entry.Name())
				break
			}
		}
		if found == "" {
			return MediaMetadata{}, fmt.Errorf("download: info json not found")
		}
		path = found
		info, err = os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return MediaMetadata{}, fmt.Errorf("download: info json is not a regular file")
		}
	}
	return readBoundedMetadata(path)
}

func readBoundedMetadata(path string) (MediaMetadata, error) {
	info, err := os.Stat(path)
	if err != nil {
		return MediaMetadata{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxMetadataBytes {
		return MediaMetadata{}, fmt.Errorf("download: metadata size %d rejected", info.Size())
	}
	f, err := os.Open(path)
	if err != nil {
		return MediaMetadata{}, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxMetadataBytes+1))
	_ = f.Close()
	if err != nil {
		return MediaMetadata{}, err
	}
	if len(data) > maxMetadataBytes {
		return MediaMetadata{}, fmt.Errorf("download: metadata size %d rejected", len(data))
	}
	return ParseMetadata(string(data))
}

// ParseMetadata decodes exactly one bounded JSON object. Trailing data (e.g. a
// partial second dump) is rejected instead of being read as success.
func ParseMetadata(data string) (MediaMetadata, error) {
	if len(data) == 0 || len(data) > maxMetadataBytes {
		return MediaMetadata{}, fmt.Errorf("download: metadata size %d rejected", len(data))
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(data)))
	dec.UseNumber()
	obj := make(map[string]any)
	if err := dec.Decode(&obj); err != nil {
		return MediaMetadata{}, fmt.Errorf("download: metadata json: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return MediaMetadata{}, errors.New("download: metadata has trailing data")
	}
	return metadataFromObject(obj), nil
}

// ReadGalleryMetadata merges bounded .json sidecars in stable filename order.
// A bad or oversized sidecar is skipped: the media files decide job success.
func ReadGalleryMetadata(dir string) (MediaMetadata, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return MediaMetadata{}, err
	}
	var names []string
	for _, entry := range entries {
		name := strings.ToLower(entry.Name())
		// yt-dlp's .info.json is not gallery metadata: a mixed temp dir must
		// never feed a video dump into a gallery caption.
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".info.json") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	if len(names) > maxGalleryMetadataFiles {
		names = names[:maxGalleryMetadataFiles]
	}
	var merged MediaMetadata
	for _, name := range names {
		meta, err := readBoundedMetadata(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		mergeMetadata(&merged, &meta)
	}
	return merged, nil
}

func mergeMetadata(dst, src *MediaMetadata) {
	if src.Title != "" {
		dst.Title = src.Title
	}
	if src.Uploader != "" {
		dst.Uploader = src.Uploader
	}
	if src.Channel != "" {
		dst.Channel = src.Channel
	}
	if src.Duration <= 0 {
		src.Duration = 0
	}
	if src.Duration > dst.Duration {
		dst.Duration = src.Duration
	}
	if src.ViewCount > dst.ViewCount {
		dst.ViewCount = src.ViewCount
	}
	if src.LikeCount > dst.LikeCount {
		dst.LikeCount = src.LikeCount
	}
	if src.UploadDate != "" {
		dst.UploadDate = src.UploadDate
	}
	if src.Format != "" {
		dst.Format = src.Format
	}
	if src.FileSize > dst.FileSize {
		dst.FileSize = src.FileSize
	}
}

func metadataFromObject(obj map[string]any) MediaMetadata {
	return MediaMetadata{
		Title:      metaText(obj, "title", "description", "name"),
		Uploader:   metaText(obj, "uploader", "author", "username", "channel", "accountName"),
		Channel:    metaText(obj, "channel", "uploader", "author"),
		Duration:   metaNumber(obj, "duration", "trackDuration"),
		ViewCount:  metaInt(obj, "view_count", "viewCount", "views"),
		LikeCount:  metaInt(obj, "like_count", "likeCount", "likes"),
		UploadDate: metaText(obj, "upload_date", "uploadDate", "date", "timestamp"),
		Format:     metaText(obj, "format", "format_id", "ext", "extension"),
		FileSize:   metaInt(obj, "filesize", "file_size", "sizeBytes"),
		Platform:   Platform(metaText(obj, "extractor_key", "webpage_url_domain", "platform")),
	}
}

func metaText(obj map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := obj[key]
		if !ok || value == nil {
			continue
		}
		switch v := value.(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" && s != "NA" {
				return s
			}
		case json.Number:
			return v.String()
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			return strconv.FormatBool(v)
		}
	}
	return ""
}

func metaNumber(obj map[string]any, keys ...string) float64 {
	for _, key := range keys {
		value, ok := obj[key]
		if !ok || value == nil {
			continue
		}
		var raw string
		switch v := value.(type) {
		case json.Number:
			raw = v.String()
		case string:
			raw = strings.TrimSpace(v)
		case float64:
			return v
		}
		if raw == "" || raw == "NA" {
			continue
		}
		if f, err := strconv.ParseFloat(raw, 64); err == nil && f > 0 {
			return f
		}
	}
	return 0
}

func metaInt(obj map[string]any, keys ...string) int64 {
	if f := metaNumber(obj, keys...); f > 0 {
		return int64(f)
	}
	return 0
}
