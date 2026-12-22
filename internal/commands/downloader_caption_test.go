package commands

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
)

func TestDownloadCaptionUsesHumanIndonesianMetadata(t *testing.T) {
	caption := buildDownloadCaption(download.MediaMetadata{Title: "Video", Format: "137+140", Duration: 12, ViewCount: 1400}, download.PlatformYouTube, 1024, "hasil.mp4")
	for _, want := range []string{"*YOUTUBE*", "*Judul*: Video", "*Media*: Video · MP4", "*Ditonton*: 1.4K", "*Durasi*: 0:12", "*Ukuran*: 1.0 KiB", "_nih videonya._"} {
		if !strings.Contains(caption, want) {
			t.Errorf("caption missing %q: %s", want, caption)
		}
	}
	if strings.Contains(caption, "137+140") || strings.Contains(caption, "Format ID") {
		t.Fatalf("caption exposes downloader format identifier: %s", caption)
	}
	staleAudio := buildDownloadCaption(download.MediaMetadata{Format: "mp4"}, download.PlatformYouTube, 20, "hasil.mp3")
	if !strings.Contains(staleAudio, "Audio · MP3") || strings.Contains(staleAudio, "Video · MP4") {
		t.Fatalf("actual output extension must take precedence: %s", staleAudio)
	}
	knownQuality := buildDownloadCaption(download.MediaMetadata{Format: "298 - 720p ... +140"}, download.PlatformYouTube, 20, "hasil.mp4")
	if !strings.Contains(knownQuality, "Kualitas*: 720p") || strings.Contains(knownQuality, "298 -") {
		t.Fatalf("known quality or format ID rendering = %s", knownQuality)
	}
}

func TestCaptionBytesUsesBinaryUnits(t *testing.T) {
	cases := []struct {
		bytes int64
		want  string
	}{
		{0, "0 B"},
		{1024, "1.0 KiB"},
		{1536, "1.5 KiB"},
		{2048, "2.0 KiB"},
		{1 << 20, "1.0 MiB"},
		{100_000_000, "95.4 MiB"},
		{1 << 30, "1.0 GiB"},
	}
	for _, tc := range cases {
		if got := captionBytes(tc.bytes); got != tc.want {
			t.Errorf("captionBytes(%d) = %q, want %q", tc.bytes, got, tc.want)
		}
	}
}
