package commands

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/wa"
)

// withFakePrepareVideo swaps the mediaffmpeg file-preparation seam for one test
// and returns a counter of how many times it ran.
func withFakePrepareVideo(t *testing.T, fn func(ctx context.Context, input, output string) (bool, string, error)) *int {
	t.Helper()
	calls := 0
	prev := prepareDownloadVideoFile
	prepareDownloadVideoFile = func(ctx context.Context, input, output string) (bool, string, error) {
		calls++
		return fn(ctx, input, output)
	}
	t.Cleanup(func() { prepareDownloadVideoFile = prev })
	return &calls
}

// TestVideoH264UnderCapSendsInline proves a supported small video is prepared and
// sent inline as a RAM payload; no document is produced.
func TestVideoH264UnderCapSendsInline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "video.mp4")
	writeFakeMP4(t, path, 4096)
	calls := withFakePrepareVideo(t, func(_ context.Context, in, out string) (bool, string, error) {
		data, err := os.ReadFile(in)
		if err != nil {
			return false, "", err
		}
		if err := os.WriteFile(out, data, 0o600); err != nil {
			return false, "", err
		}
		return true, out, nil
	})
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	if err := d.sendYtResult(context.Background(), "chat", "q", path, planVideo, download.PlatformTikTok, downloadRefSource{}); err != nil {
		t.Fatalf("sendYtResult: %v", err)
	}
	if *calls != 1 {
		t.Fatalf("prepare calls = %d, want 1", *calls)
	}
	if len(media.videos) != 1 || len(media.docs) != 0 {
		t.Fatalf("inline video sends = %d videos/%d docs", len(media.videos), len(media.docs))
	}
}

// TestVideoOverInlineCapShipsDocument proves a >100 MB video is never prepared or
// probed: it goes straight to the original document (delivered from RAM).
func TestVideoOverInlineCapShipsDocument(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.mp4")
	writeFakeMP4(t, path, 4096) // small on disk; the cap decision is exercised directly
	calls := withFakePrepareVideo(t, func(context.Context, string, string) (bool, string, error) {
		t.Fatal("prepare ran for an over-cap video")
		return false, "", nil
	})
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	item, err := d.classifyDownloadVideo(context.Background(), path, "big.mp4", "video/mp4", maxInlineVideoBytes+1)
	if err != nil {
		t.Fatalf("classifyDownloadVideo: %v", err)
	}
	if *calls != 0 {
		t.Fatalf("prepare calls = %d, want 0", *calls)
	}
	if item.kind != wa.MediaKindDocument {
		t.Fatalf("kind = %v, want document", item.kind)
	}
	if err := d.sendDownloadItem(context.Background(), "chat", "q", item, "caption", nil); err != nil {
		t.Fatalf("sendDownloadItem: %v", err)
	}
	if len(media.docs) != 1 || len(media.videos) != 0 {
		t.Fatalf("over-cap video sends: docs=%d videos=%d", len(media.docs), len(media.videos))
	}
}

// TestVideoOverDownloadCapRejectedBeforeSend proves a file above the buffered
// document cap fails before any preparation or upload.
func TestVideoOverDownloadCapRejectedBeforeSend(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "huge.mp4")
	writeSparseMP4(t, path, maxDownloadBytes+1)
	calls := withFakePrepareVideo(t, func(context.Context, string, string) (bool, string, error) {
		t.Fatal("prepare ran for an over-cap file")
		return false, "", nil
	})
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	err := d.sendYtResult(context.Background(), "chat", "q", path, planVideo, download.PlatformTikTok, downloadRefSource{})
	if !errors.Is(err, download.ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
	if *calls != 0 || len(media.docs)+len(media.videos) != 0 {
		t.Fatal("over-cap file reached preparation or send")
	}
}

// TestVideoAnomalyPreparationRefusalShipsOriginalDocument proves that an
// accurately detected anomaly (the preparation seam returns inline=false) ships
// the original file as exactly one document: original name, MIME, bytes and
// caption, and no video stanza.
//
// The fake seam pins the caller's routing only. It cannot prove the media layer
// really detected the anomaly or skipped decode/encode; that proof belongs to the
// mediaffmpeg detector tests.
func TestVideoAnomalyPreparationRefusalShipsOriginalDocument(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "anomalous.mp4")
	writeFakeMP4(t, path, 4096)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	calls := withFakePrepareVideo(t, func(_ context.Context, in, _ string) (bool, string, error) {
		return false, in, nil // anomaly: no usable inline output, original kept
	})
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	if err := d.sendYtResult(context.Background(), "chat", "q", path, planVideo, download.PlatformTikTok, downloadRefSource{}); err != nil {
		t.Fatalf("sendYtResult: %v", err)
	}
	if *calls != 1 {
		t.Fatalf("prepare calls = %d, want 1", *calls)
	}
	if len(media.docs) != 1 || len(media.videos) != 0 {
		t.Fatalf("anomaly sends = %d docs/%d videos, want exactly one document", len(media.docs), len(media.videos))
	}
	doc := media.docs[0]
	if doc.name != "anomalous.mp4" || doc.mime != "video/mp4" {
		t.Fatalf("document = %q/%q, want anomalous.mp4 video/mp4", doc.name, doc.mime)
	}
	if !bytes.Equal(doc.data, original) {
		t.Fatalf("document bytes = %d, want the original %d bytes", len(doc.data), len(original))
	}
	if !strings.Contains(doc.caption, "anomalous.mp4") {
		t.Fatalf("caption = %q, want the original filename", doc.caption)
	}
}

// TestVideoAnomalyGalleryShipsOriginalDocument proves the same anomaly refusal in
// a gallery batch keeps the original file as one document and never sends a video.
func TestVideoAnomalyGalleryShipsOriginalDocument(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "anomalous.mp4")
	writeFakeMP4(t, path, 4096)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	withFakePrepareVideo(t, func(_ context.Context, in, _ string) (bool, string, error) {
		return false, in, nil
	})
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	if err := d.sendPreparedGallery(context.Background(), "chat", "q", []string{path}, nil, download.MediaMetadata{}, download.PlatformTikTok, ""); err != nil {
		t.Fatalf("sendPreparedGallery: %v", err)
	}
	if len(media.docs) != 1 || len(media.videos) != 0 {
		t.Fatalf("anomaly gallery sends = %d docs/%d videos, want exactly one document", len(media.docs), len(media.videos))
	}
	if !bytes.Equal(media.docs[0].data, original) || media.docs[0].name != "anomalous.mp4" {
		t.Fatalf("document = %q (%d bytes), want the original file", media.docs[0].name, len(media.docs[0].data))
	}
}

// TestDocumentSendErrorIsNotReplayed proves an ambiguous document send failure
// is final: the same file is not retried as a video or a second document.
func TestDocumentSendErrorIsNotReplayed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hevc.mp4")
	writeFakeMP4(t, path, 4096)
	withFakePrepareVideo(t, func(_ context.Context, in, _ string) (bool, string, error) {
		return false, in, nil
	})
	boom := errors.New("document send ambiguous")
	media := &routingMedia{fakeMedia: &fakeMedia{}, docErr: boom}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	err := d.sendYtResult(context.Background(), "chat", "q", path, planVideo, download.PlatformTikTok, downloadRefSource{})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the send cause", err)
	}
	if len(media.docs) != 1 {
		t.Fatalf("document attempts = %d, want exactly 1", len(media.docs))
	}
	if len(media.videos) != 0 {
		t.Fatal("failed document was replayed as a video")
	}
}
