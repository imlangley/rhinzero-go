package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
	mediaffmpeg "github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/wa"
)

type galleryExec func(download.ExecOptions) error

func TestGalleryVideoSpecNormalizesCodec(t *testing.T) {
	converterVideoBytes(t) // Reuse the existing native-tool availability check.
	dir := t.TempDir()
	path := filepath.Join(dir, "vp9.mp4")
	cmd := exec.Command(mediaffmpeg.NewRunner().Bin, "-v", "error", "-nostdin",
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-c:v", "libvpx-vp9", "-pix_fmt", "yuv420p", "-an", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("VP9 fixture: %v: %s", err, out)
	}
	d := &Deps{}
	spec, err := d.galleryItemSpec(context.Background(), path, "caption")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Kind != wa.MediaKindVideo || spec.MimeType != "video/mp4" || spec.Caption != "caption" {
		t.Fatalf("normalized spec = %s/%s/%q", spec.Kind, spec.MimeType, spec.Caption)
	}
	output := filepath.Join(dir, "normalized.mp4")
	if err := os.WriteFile(output, spec.Data, 0o600); err != nil {
		t.Fatal(err)
	}
	probe := os.Getenv("FFPROBE_BINARY")
	if probe == "" {
		probe = "ffprobe"
	}
	data, err := exec.Command(probe, "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,pix_fmt", "-of", "json", output).Output()
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		Streams []struct {
			Codec  string `json:"codec_name"`
			Pixels string `json:"pix_fmt"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(data, &info); err != nil {
		t.Fatal(err)
	}
	if len(info.Streams) != 1 || info.Streams[0].Codec != "h264" || info.Streams[0].Pixels != "yuv420p" {
		t.Fatalf("uploaded gallery codec remains incompatible: %s", data)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.galleryItemSpec(ctx, path, "caption"); !errors.Is(err, context.Canceled) {
		t.Fatalf("normalization lost cancellation: %v", err)
	}
}

func TestYTDLPVideoResultConvertsHEVCBeforeSend(t *testing.T) {
	converterVideoBytes(t) // Require the pinned native tools and ffprobe.
	r := mediaffmpeg.NewRunner()
	dir := t.TempDir()
	input := filepath.Join(dir, "hevc.mp4")
	cmd := exec.Command(r.Bin, "-hide_banner", "-nostdin", "-y", "-v", "error",
		"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=24:duration=1",
		"-c:v", "libx265", "-threads", "1", "-x265-params", "log-level=error:pools=1:frame-threads=1",
		"-pix_fmt", "yuv420p", "-an", "-f", "mp4", input)
	if out, err := cmd.CombinedOutput(); err != nil {
		if strings.Contains(string(out), "Unknown encoder") || strings.Contains(string(out), "not found") {
			t.Skipf("ffmpeg lacks libx265 fixture encoder: %v: %s", err, out)
		}
		t.Fatalf("HEVC fixture: %v: %s", err, out)
	}

	data, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "download.mp4")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	media := &fakeMedia{}
	deps := &Deps{Media: media, NormalizeDownloadVideo: true}
	if err := deps.sendYtResult(context.Background(), "chat", "", path, planVideo, download.PlatformTikTok); err != nil {
		t.Fatalf("sendYtResult: %v", err)
	}
	if len(media.videos) != 1 {
		t.Fatalf("video sends = %d, want 1", len(media.videos))
	}
	output := filepath.Join(dir, "sent.mp4")
	if err := os.WriteFile(output, media.videos[0], 0o600); err != nil {
		t.Fatal(err)
	}
	probe := os.Getenv("FFPROBE_BINARY")
	if probe == "" {
		probe = "ffprobe"
	}
	raw, err := exec.Command(probe, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name,width,height,avg_frame_rate",
		"-of", "json", output).Output()
	if err != nil {
		t.Fatalf("probe sent video: %v", err)
	}
	var info struct {
		Streams []struct {
			Codec   string `json:"codec_name"`
			Width   int    `json:"width"`
			Height  int    `json:"height"`
			AvgRate string `json:"avg_frame_rate"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatalf("parse sent probe: %v", err)
	}
	if len(info.Streams) != 1 {
		t.Fatalf("sent video streams = %d, want 1", len(info.Streams))
	}
	got := info.Streams[0]
	if got.Codec != "h264" {
		t.Fatalf("sent video codec = %q, want h264", got.Codec)
	}
	if got.Width != 160 || got.Height != 90 || got.AvgRate != "24/1" {
		t.Fatalf("sent video = %dx%d@%s, want source 160x90@24/1 (no resize or fps cap)", got.Width, got.Height, got.AvgRate)
	}
	if out, err := exec.Command(r.Bin, "-hide_banner", "-nostdin", "-v", "error", "-i", output, "-f", "null", "-").CombinedOutput(); err != nil {
		t.Fatalf("sent video does not fully decode: %v: %s", err, out)
	}
}

func (f galleryExec) Run(_ context.Context, opts download.ExecOptions) (string, string, error) {
	return "", "", f(opts)
}

func TestDownloadPhotoTargetUsesGalleryAndSendsAllItems(t *testing.T) {
	media := &fakeMedia{}
	deps := newDownloadDeps(t, media)
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	previous := downloadExec
	downloadExec = func() download.ExecRunner {
		return galleryExec(func(opts download.ExecOptions) error {
			if opts.Binary != download.GalleryDLBinary || hasArg(opts.Args, "--print") {
				t.Fatalf("photo routed to wrong/non-downloading process: %s %v", opts.Binary, opts.Args)
			}
			for _, name := range []string{"photo_1.png", "photo_2.png", "photo_3.png.part"} {
				if err := os.WriteFile(filepath.Join(opts.Dir, name), pngBytes.Bytes(), 0o600); err != nil {
					return err
				}
			}
			return nil
		})
	}
	t.Cleanup(func() { downloadExec = previous })
	if err := deps.downloadAndSend(context.Background(), "chat", "quote", "https://www.tiktok.com/@fixture/photo/1", planVideo); err != nil {
		t.Fatal(err)
	}
	if len(media.images) != 2 || len(media.videos) != 0 {
		t.Fatalf("photo outputs: images=%d videos=%d", len(media.images), len(media.videos))
	}
}

func TestGalleryMalformedResultNeverSends(t *testing.T) {
	media := &fakeMedia{}
	deps := newDownloadDeps(t, media)
	bad := galleryExec(func(opts download.ExecOptions) error {
		return os.WriteFile(filepath.Join(opts.Dir, "fake.png"), []byte("not an image"), 0o600)
	})
	err := deps.sendGalleryDownload(context.Background(), bad, "chat", "quote", "https://example.com/gallery", t.TempDir(), download.GalleryDLOptions{})
	if err == nil || len(media.images)+len(media.videos) != 0 {
		t.Fatalf("invalid result sent: err=%v images=%d videos=%d", err, len(media.images), len(media.videos))
	}
}

func TestReadMediaFileRejectsEmptyOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.png")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readMediaFile(path, 1024); err == nil {
		t.Fatal("zero-byte download treated as a result")
	}
}

func TestDownloaderClassificationPreservesCancellation(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, download.ErrUnsupportedURL, download.ErrOutputTruncated} {
		// Runner tests cover the process boundary; here the command layer must
		// preserve the same cause for the dispatcher's finalization policy.
		media := &fakeMedia{}
		deps := newDownloadDeps(t, media)
		previous := downloadTarget
		downloadTarget = func(context.Context, string) (download.Target, error) { return download.Target{}, cause }
		err := deps.downloadAndSend(context.Background(), "chat", "quote", "https://vt.tiktok.com/fixture", planVideo)
		downloadTarget = previous
		if !errors.Is(err, cause) || len(media.images)+len(media.videos) != 0 {
			t.Fatalf("cause=%v err=%v", cause, err)
		}
	}
}
