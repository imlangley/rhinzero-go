// instance_seam_test.go — per-instance (per-Deps) seams for the PDF and
// downloader families. These replace the process-global swap pattern so callers
// outside this package (the app integration matrix) can inject a lowest-level
// fake without mutating package state shared across parallel tests.
package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
)

// TestDocumentPerInstanceExtractorSeam proves Deps.DocExtractor is preferred
// over the package default: the fake Run is used and .docinfo never extracts.
func TestDocumentPerInstanceExtractorSeam(t *testing.T) {
	h := newDocHarness(t, samplePDF)
	calls := 0
	h.deps.DocExtractor = docExtractor(
		func() ([]byte, []byte, error) { calls++; return []byte("seam-text\f"), nil, nil },
		func() ([]byte, []byte, error) { return []byte("Pages: 1\n"), nil, nil },
	)
	if err := h.run(t, "pdftext", ""); err != nil {
		t.Fatalf("pdftext: %v", err)
	}
	if calls == 0 {
		t.Fatal("per-instance extractor was not used")
	}
	if len(h.media.replies) != 1 || !strings.Contains(h.media.replies[0], "seam-text") {
		t.Fatalf("replies = %v, want the seam text", h.media.replies)
	}

	calls = 0
	if err := h.run(t, "docinfo", ""); err != nil {
		t.Fatalf("docinfo: %v", err)
	}
	if calls != 0 {
		t.Fatalf("docinfo extracted text through the seam (%d calls)", calls)
	}
}

// TestDownloadPerInstanceExecSeam proves Deps.DownloadExec and
// Deps.ResolveDownloadTarget replace the package globals without touching them.
func TestDownloadPerInstanceExecSeam(t *testing.T) {
	fake := &fakeDownloadExec{}
	// Header-only fixture: this test proves the per-instance runner seam.
	withFakePrepareVideo(t, func(_ context.Context, in, _ string) (bool, string, error) {
		return true, in, nil
	})
	media := &fakeMedia{}
	targetCalls := 0
	d := &Deps{
		Media:        media,
		TempDir:      t.TempDir(),
		DownloadExec: fake,
		ResolveDownloadTarget: func(_ context.Context, raw string) (download.Target, error) {
			targetCalls++
			return download.Target{URL: raw, Plan: download.PlanForURL(raw)}, nil
		},
	}
	if err := d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("ytmp4")); err != nil {
		t.Fatalf("downloadAndSend: %v", err)
	}
	if targetCalls != 1 {
		t.Fatalf("target seam calls = %d, want 1", targetCalls)
	}
	if len(media.videos) != 1 || len(media.audios) != 0 {
		t.Fatalf("video plan: videos=%d audios=%d, want 1/0", len(media.videos), len(media.audios))
	}
	if got := fake.lastArgs(); argValue(got, "--merge-output-format") != "mp4" {
		t.Fatalf("video args = %v, want --merge-output-format mp4", got)
	}
}

// TestDownloadPerInstanceMP3Mime proves the typed document MIME label survives
// the per-instance seam. It asserts the plan's declared MIME (audio/mpeg) on the
// delivered document; real container validity is proven in the app matrix with
// ffmpeg-encoded bytes, not here.
func TestDownloadPerInstanceMP3Mime(t *testing.T) {
	fake := &fakeDownloadExec{}
	media := &docMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{
		Media:        media,
		TempDir:      t.TempDir(),
		DownloadExec: fake,
		ResolveDownloadTarget: func(_ context.Context, raw string) (download.Target, error) {
			return download.Target{URL: raw, Plan: download.PlanForURL(raw)}, nil
		},
	}
	if err := d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("ytmp3")); err != nil {
		t.Fatalf("downloadAndSend: %v", err)
	}
	doc, ok := media.lastDoc()
	if !ok || doc.mime != "audio/mpeg" || len(doc.data) == 0 {
		t.Fatalf("ytmp3 document = %+v ok=%v, want audio/mpeg with bytes", doc, ok)
	}
}
