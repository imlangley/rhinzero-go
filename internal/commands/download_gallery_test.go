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
