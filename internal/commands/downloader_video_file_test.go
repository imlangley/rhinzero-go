package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
	mediaffmpeg "github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
)

type videoFileMedia struct {
	fakeMedia
	path    string
	caption string
	data    []byte
}

func (m *videoFileMedia) SendVideoFile(_ context.Context, _, _, caption, path string) error {
	m.path, m.caption = path, caption
	m.data, _ = os.ReadFile(path)
	return nil
}

func makeVideoFixture(t *testing.T, codec string) string {
	t.Helper()
	r := mediaffmpeg.NewRunner()
	if !r.Available() {
		t.Skipf("SKIP (ffmpeg %q not available): file video path NOT exercised", r.Bin)
	}
	path := filepath.Join(t.TempDir(), codec+".mp4")
	args := []string{"-hide_banner", "-nostdin", "-y", "-v", "error",
		"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=24:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:a", "aac", "-shortest"}
	switch codec {
	case "hevc":
		args = append(args, "-c:v", "libx265", "-threads", "1",
			"-x265-params", "log-level=error:pools=1:frame-threads=1", "-pix_fmt", "yuv420p")
	default:
		args = append(args, "-c:v", "libx264", "-pix_fmt", "yuv420p")
	}
	args = append(args, "-f", "mp4", path)
	if out, err := exec.Command(r.Bin, args...).CombinedOutput(); err != nil {
		if strings.Contains(string(out), "Unknown encoder") || strings.Contains(string(out), "not found") {
			t.Skipf("ffmpeg lacks %s fixture encoder: %v: %s", codec, err, out)
		}
		t.Fatalf("%s fixture: %v: %s", codec, err, out)
	}
	return path
}

func probeCodec(t *testing.T, path string) string {
	t.Helper()
	probe := os.Getenv("FFPROBE_BINARY")
	if probe == "" {
		probe = "ffprobe"
	}
	raw, err := exec.Command(probe, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name", "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("probe %s: %v", filepath.Base(path), err)
	}
	var info struct {
		Streams []struct {
			Codec string `json:"codec_name"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(raw, &info); err != nil || len(info.Streams) != 1 {
		t.Fatalf("probe %s: %v / %+v", filepath.Base(path), err, info)
	}
	return info.Streams[0].Codec
}

// TestSendYtVideoFilePassThrough keeps an already-compatible large video on
// disk and streams the original path.
func TestSendYtVideoFilePassThrough(t *testing.T) {
	path := makeVideoFixture(t, "h264")
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	media := &videoFileMedia{}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	if err := d.sendYtVideoFile(context.Background(), "chat", "q", path, planVideo, download.PlatformTikTok, stat.Size()); err != nil {
		t.Fatal(err)
	}
	if media.path != path {
		t.Fatalf("streamed %q, want original %q", media.path, path)
	}
	if probeCodec(t, media.path) != "h264" {
		t.Fatal("pass-through codec changed")
	}
}

// TestSendYtVideoFileConvertsHEVC proves an incompatible file is converted to
// a temp file and that exact file is streamed, then removed.
func TestSendYtVideoFileConvertsHEVC(t *testing.T) {
	path := makeVideoFixture(t, "hevc")
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	media := &videoFileMedia{}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	if err := d.sendYtVideoFile(context.Background(), "chat", "q", path, planVideo, download.PlatformTikTok, stat.Size()); err != nil {
		t.Fatal(err)
	}
	if media.path == path {
		t.Fatal("HEVC file was streamed without conversion")
	}
	out := filepath.Join(t.TempDir(), "converted.mp4")
	if err := os.WriteFile(out, media.data, 0o600); err != nil {
		t.Fatal(err)
	}
	if probeCodec(t, out) != "h264" {
		t.Fatalf("converted codec = %q, want h264", probeCodec(t, out))
	}
	if _, err := os.Stat(media.path); !os.IsNotExist(err) {
		t.Fatalf("temp converted file %q still exists after send", media.path)
	}
}
