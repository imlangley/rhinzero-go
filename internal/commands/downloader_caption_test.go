package commands

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
)

func TestDownloadCaptionUsesHumanIndonesianMetadata(t *testing.T) {
	caption := buildDownloadCaption(download.MediaMetadata{Title: "Video", Format: "137+140", Duration: 12, ViewCount: 1400}, download.PlatformYouTube, 1024, "hasil.mp4")
	for _, want := range []string{"*YouTube*", "*Judul*: Video", "*Media*: Video · MP4", "*Ditonton*: 1.400", "*Durasi*: 0:12", "_nih videonya._"} {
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

func TestCaptionDoesNotExposeTechnicalSize(t *testing.T) {
	want := buildDownloadCaption(download.MediaMetadata{}, download.PlatformYouTube, 0, "hasil.mp4")
	for _, size := range []int64{0, 1024, 1536, 2048, 1 << 20, 100_000_000, 1 << 30} {
		got := buildDownloadCaption(download.MediaMetadata{FileSize: size}, download.PlatformYouTube, size, "hasil.mp4")
		if got != want || strings.Contains(got, "Ukuran") || !strings.Contains(got, "hasil.mp4") {
			t.Errorf("caption for %d bytes = %q", size, got)
		}
	}
}
