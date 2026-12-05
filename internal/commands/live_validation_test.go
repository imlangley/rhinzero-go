//go:build livedl

// Live downloader validation harness: exercises the real command engine,
// runners, cookies, FFmpeg repair/normalization and send-path capture against
// one operator-supplied URL. It never opens a WhatsApp socket or sends a
// message; run it manually on the service host with a private env.
package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/download"
)

type liveCaptureMedia struct {
	videos     [][]byte
	videoFiles []string
	images     [][]byte
	audio      [][]byte
	captureDir string
}

func (m *liveCaptureMedia) SendSticker(context.Context, string, string, []byte) error { return nil }
func (m *liveCaptureMedia) SendImage(_ context.Context, _, _, _ string, data []byte) error {
	m.images = append(m.images, data)
	return nil
}
func (m *liveCaptureMedia) SendVideo(_ context.Context, _, _, _ string, data []byte) error {
	m.videos = append(m.videos, data)
	return nil
}
func (m *liveCaptureMedia) SendVideoFile(_ context.Context, _, _, _ string, path string) error {
	dst := filepath.Join(m.captureDir, "sent-large.mp4")
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, src); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	m.videoFiles = append(m.videoFiles, dst)
	return nil
}
func (m *liveCaptureMedia) SendAudio(_ context.Context, _, _ string, data []byte, _ bool) error {
	m.audio = append(m.audio, data)
	return nil
}

func liveProbe(t *testing.T, path string, entries string) map[string]any {
	t.Helper()
	probe := os.Getenv("FFPROBE_BINARY")
	if probe == "" {
		probe = "ffprobe"
	}
	raw, err := exec.Command(probe, "-v", "error", "-show_entries", entries, "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("probe %s: %v", filepath.Base(path), err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("parse probe: %v", err)
	}
	return out
}

func TestLiveDownloaderURL(t *testing.T) {
	url := strings.TrimSpace(os.Getenv("LIVE_DL_URL"))
	if url == "" {
		t.Skip("SKIP: set LIVE_DL_URL to run one real download")
	}
	env := config.LoadEnv(os.LookupEnv)
	dir := t.TempDir()
	media := &liveCaptureMedia{captureDir: t.TempDir()}
	deps := &Deps{
		Env: &env, TempDir: dir, Media: media,
		Queue: download.NewQueue("live-yt", 1, 1), NormalizeDownloadVideo: true,
	}
	start := time.Now()
	if err := deps.downloadAndSend(context.Background(), "live-validation", "", url, planVideo); err != nil {
		t.Fatalf("downloadAndSend: %v", err)
	}
	t.Logf("pipeline elapsed: %s", time.Since(start).Round(time.Millisecond))
	var out string
	switch {
	case len(media.videos) == 1:
		out = filepath.Join(dir, "sent.mp4")
		if err := os.WriteFile(out, media.videos[0], 0o600); err != nil {
			t.Fatal(err)
		}
	case len(media.videoFiles) == 1:
		out = media.videoFiles[0]
		if st, err := os.Stat(out); err == nil {
			t.Logf("streamed file: %d bytes", st.Size())
		}
	default:
		t.Fatalf("video sends = %d bytes / %d files, want exactly 1", len(media.videos), len(media.videoFiles))
	}
	probe := liveProbe(t, out, "stream=codec_type,codec_name,pix_fmt,width,height,avg_frame_rate:format=duration,size")
	streams, _ := probe["streams"].([]any)
	for _, item := range streams {
		stream, _ := item.(map[string]any)
		kind, _ := stream["codec_type"].(string)
		if kind == "video" {
			t.Logf("sent video: codec=%v pix_fmt=%v %vx%v fps=%v", stream["codec_name"], stream["pix_fmt"], stream["width"], stream["height"], stream["avg_frame_rate"])
			if codec, _ := stream["codec_name"].(string); codec != "h264" {
				t.Fatalf("sent video codec = %q, want h264 (fast WhatsApp rendition)", codec)
			}
		}
		if kind == "audio" {
			t.Logf("sent audio: codec=%v", stream["codec_name"])
		}
	}
	ff := os.Getenv("FFMPEG_BINARY")
	if ff == "" {
		ff = "ffmpeg"
	}
	decodeArgs := []string{"-hide_banner", "-nostdin", "-v", "error", "-i", out}
	if st, err := os.Stat(out); err == nil && st.Size() > 64<<20 {
		// A full 4K decode is unnecessary for the send-path proof; five
		// seconds exercises the decoder and container without burning minutes.
		decodeArgs = append(decodeArgs, "-t", "5")
	}
	decodeArgs = append(decodeArgs, "-f", "null", "-")
	if diag, err := exec.Command(ff, decodeArgs...).CombinedOutput(); err != nil {
		t.Fatalf("sent media does not decode: %v: %s", err, diag)
	}
	format, _ := probe["format"].(map[string]any)
	t.Logf("sent bytes: %v duration: %v", format["size"], format["duration"])
	fmt.Println("LIVE_DL_OK")
}
