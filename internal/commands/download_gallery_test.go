package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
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

func TestGalleryVideoClassifyRemuxesWrongContainer(t *testing.T) {
	converterVideoBytes(t) // Reuse the existing native-tool availability check.
	dir := t.TempDir()
	path := filepath.Join(dir, "h264.mkv")
	cmd := exec.Command(mediaffmpeg.NewRunner().Bin, "-v", "error", "-nostdin",
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-an", "-f", "matroska", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("MKV fixture: %v: %s", err, out)
	}
	d := &Deps{TempDir: t.TempDir()}
	items, err := d.classifyDownloadFiles(context.Background(), []string{path})
	if err != nil {
		t.Fatal(err)
	}
	defer releaseDownloadItems(items)
	if len(items) != 1 || items[0].kind != wa.MediaKindVideo || items[0].mime != "video/mp4" {
		t.Fatalf("classified item = %+v, want an inline MP4 video", items)
	}
	probe := os.Getenv("FFPROBE_BINARY")
	if probe == "" {
		probe = "ffprobe"
	}
	data, err := exec.Command(probe, "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,pix_fmt", "-of", "json", items[0].path).Output()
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
		t.Fatalf("prepared gallery video remains incompatible: %s", data)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.classifyDownloadFiles(ctx, []string{path}); !errors.Is(err, context.Canceled) {
		t.Fatalf("video preparation lost cancellation: %v", err)
	}
}

// TestYTDLPVideoPrepareRejectsShipsDocument pins the seam contract: when the
// preparation step declines a file (unsupported codec/pixel format), the
// original ships as a document instead of being transcoded.
func TestYTDLPVideoPrepareRejectsShipsDocument(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "hevc.mp4")
	data := make([]byte, 4096)
	copy(data[4:], "ftypisom")
	if err := os.WriteFile(input, data, 0o600); err != nil {
		t.Fatal(err)
	}
	calls := withFakePrepareVideo(t, func(_ context.Context, in, _ string) (bool, string, error) {
		return false, in, nil
	})
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	deps := &Deps{Media: media, TempDir: t.TempDir()}
	if err := deps.sendYtResult(context.Background(), "chat", "", input, planVideo, download.PlatformTikTok, downloadRefSource{}); err != nil {
		t.Fatalf("sendYtResult: %v", err)
	}
	if *calls != 1 {
		t.Fatalf("prepare calls = %d, want 1", *calls)
	}
	if len(media.videos) != 0 {
		t.Fatalf("HEVC video was sent inline: %d", len(media.videos))
	}
	if len(media.docs) != 1 || media.docs[0].name != "hevc.mp4" || media.docs[0].mime != "video/mp4" {
		t.Fatalf("documents = %+v, want the original file", media.docs)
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
			if got := argValue(opts.Args, "--filesize-max"); got != "200000000" {
				t.Errorf("gallery --filesize-max = %q, want the exact 200000000-byte policy cap", got)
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

// TestGalleryMalformedImageShipsDocument pins the approved fallback: bytes that
// cannot be a valid inline image are delivered as the original document instead
// of failing the upload or being silently dropped.
func TestGalleryMalformedImageShipsDocument(t *testing.T) {
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	deps := &Deps{Media: media, TempDir: t.TempDir()}
	bad := galleryExec(func(opts download.ExecOptions) error {
		return os.WriteFile(filepath.Join(opts.Dir, "fake.png"), []byte("not an image"), 0o600)
	})
	if err := deps.sendGalleryDownload(context.Background(), bad, "chat", "quote", "https://example.com/gallery", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if len(media.images)+len(media.videos) != 0 {
		t.Fatalf("malformed image was sent inline: images=%d videos=%d", len(media.images), len(media.videos))
	}
	if len(media.docs) != 1 || media.docs[0].name != "fake.png" {
		t.Fatalf("documents = %+v, want the original fake.png", media.docs)
	}
}

// TestClassifiedImagesStayPathBacked proves a gallery batch keeps each image
// path-backed (the original file, or a staged temp for a transformed still) so
// the batch never retains all images in RAM; the send path materializes one
// item just-in-time.
func TestClassifiedImagesStayPathBacked(t *testing.T) {
	dir := t.TempDir()
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, 3)
	for _, name := range []string{"a.png", "b.png", "c.png"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pngBytes.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	deps := &Deps{TempDir: t.TempDir()}
	items, err := deps.classifyDownloadFiles(context.Background(), paths)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseDownloadItems(items)
	for i, item := range items {
		if item.kind != wa.MediaKindImage {
			t.Fatalf("item %d kind = %v, want image", i, item.kind)
		}
		if len(item.data) != 0 {
			t.Fatalf("item %d retained %d bytes in RAM; want path-backed", i, len(item.data))
		}
		if item.path == "" {
			t.Fatalf("item %d has no backing path", i)
		}
		got, rerr := downloadItemImageData(item)
		if rerr != nil {
			t.Fatalf("item %d materialize: %v", i, rerr)
		}
		if !bytes.Equal(got, pngBytes.Bytes()) {
			t.Fatalf("item %d bytes changed: got %d, want %d", i, len(got), pngBytes.Len())
		}
	}
}

// TestInlinePNGStaysPNG proves an inline PNG keeps its original bytes and
// image/png MIME; the JPEG compressor is never invoked for it (operator
// 2026-12-06).
func TestInlinePNGStaysPNG(t *testing.T) {
	origCompress := compressDownloadImage
	compressDownloadImage = func(context.Context, []byte, int64) ([]byte, error) {
		t.Fatal("inline PNG was routed to the JPEG compressor")
		return nil, nil
	}
	t.Cleanup(func() { compressDownloadImage = origCompress })

	dir := t.TempDir()
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "small.png")
	if err := os.WriteFile(path, pngBytes.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	deps := &Deps{TempDir: t.TempDir()}
	items, err := deps.classifyDownloadFiles(context.Background(), []string{path})
	if err != nil {
		t.Fatal(err)
	}
	defer releaseDownloadItems(items)
	if len(items) != 1 || items[0].kind != wa.MediaKindImage || items[0].mime != "image/png" {
		t.Fatalf("items = %+v, want one inline PNG", items)
	}
	if len(items[0].data) != 0 {
		t.Fatalf("inline PNG retained %d bytes in RAM; want path-backed", len(items[0].data))
	}
	if items[0].path != path {
		t.Fatalf("inline PNG path = %q, want the original %q", items[0].path, path)
	}
	got, rerr := downloadItemImageData(items[0])
	if rerr != nil {
		t.Fatal(rerr)
	}
	if !bytes.Equal(got, pngBytes.Bytes()) {
		t.Fatalf("inline PNG bytes changed: got %d, want %d", len(got), pngBytes.Len())
	}
}

// TestOversizedJPEGCompressedIsLabeledJPEG keeps the compression seam covered:
// a JPEG above the inline cap is re-compressed to JPEG (faked), stays image/jpeg,
// and is staged to a temp file instead of retained in RAM; release removes it.
func TestOversizedJPEGCompressedIsLabeledJPEG(t *testing.T) {
	origCompress := compressDownloadImage
	compressDownloadImage = func(context.Context, []byte, int64) ([]byte, error) {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	t.Cleanup(func() { compressDownloadImage = origCompress })

	dir := t.TempDir()
	path := filepath.Join(dir, "big.jpg")
	writeSparseFile(t, path, maxSendImageBytes+1, []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0})

	deps := &Deps{TempDir: t.TempDir()}
	items, err := deps.classifyDownloadFiles(context.Background(), []string{path})
	if err != nil {
		t.Fatal(err)
	}
	defer releaseDownloadItems(items)
	if len(items) != 1 || items[0].kind != wa.MediaKindImage || items[0].mime != "image/jpeg" {
		t.Fatalf("items = %+v, want one compressed JPEG image", items)
	}
	if len(items[0].data) != 0 {
		t.Fatalf("compressed JPEG retained %d bytes in RAM; want a staged temp path", len(items[0].data))
	}
	if items[0].path == path || items[0].path == "" {
		t.Fatalf("compressed JPEG path = %q, want a staged temp file", items[0].path)
	}
	staged := items[0].path
	items[0].release()
	if _, serr := os.Stat(staged); !os.IsNotExist(serr) {
		t.Fatalf("staged file not cleaned up: err=%v", serr)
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
