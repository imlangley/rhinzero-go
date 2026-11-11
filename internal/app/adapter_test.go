package app

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// pngPayload is a minimal valid PNG header (http.DetectContentType → image/png).
var pngPayload = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0}

// okDownload is the injected DownloadAny seam: records the message it got and
// returns pngPayload.
func okDownload(got **waE2E.Message) func(context.Context, *waE2E.Message) ([]byte, error) {
	return func(_ context.Context, m *waE2E.Message) ([]byte, error) {
		*got = m
		return pngPayload, nil
	}
}

// TestDownloadMediaSelection proves the adapter downloads the quoted raw when
// the quote carries media, prefers the declared MIME, and errors (never
// empty+nil, so the command layer refunds) when no media is present.
func TestDownloadMediaSelection(t *testing.T) {
	quoted := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	attached := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}}
	env := ingest.Envelope{
		MessageID: "m1",
		Media:     ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4"},
		Raw:       attached,
		Quoted: &ingest.QuotedMessage{
			Media:     ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
			RawQuoted: quoted,
		},
	}
	w := &waAdapter{}

	// 1) Quoted media wins over attached; declared quoted MIME returned.
	var got *waE2E.Message
	w.download = okDownload(&got)
	data, mime, err := w.downloadMedia(context.Background(), env)
	if err != nil {
		t.Fatalf("quoted download: %v", err)
	}
	if got != quoted {
		t.Fatalf("downloaded %v, want the quoted raw message", got)
	}
	if len(data) == 0 {
		t.Fatal("expected non-empty payload")
	}
	if mime != "image/jpeg" {
		t.Fatalf("mime = %q, want declared image/jpeg", mime)
	}

	// 2) Quote without media falls back to the attached message + its MIME.
	env.Quoted = &ingest.QuotedMessage{Text: "just text"}
	got = nil
	data, mime, err = w.downloadMedia(context.Background(), env)
	if err != nil {
		t.Fatalf("attached download: %v", err)
	}
	if got != attached {
		t.Fatalf("downloaded %v, want the attached raw message", got)
	}
	if mime != "video/mp4" {
		t.Fatalf("mime = %q, want declared video/mp4", mime)
	}

	// 3) No declared MIME anywhere: sniff from the bytes.
	env.Quoted = nil
	env.Media.MimeType = ""
	_, mime, err = w.downloadMedia(context.Background(), env)
	if err != nil {
		t.Fatalf("sniff download: %v", err)
	}
	if mime != "image/png" {
		t.Fatalf("mime = %q, want sniffed image/png", mime)
	}

	// 4) No media at all: error, nil data — the refund invariant.
	env.Raw = nil
	env.Media = ingest.MediaInfo{}
	data, mime, err = w.downloadMedia(context.Background(), env)
	if err == nil || data != nil || mime != "" {
		t.Fatalf("no-media = (%v, %q, %v), want nil data + error for the credit refund", data, mime, err)
	}
	if !strings.Contains(err.Error(), "no media") {
		t.Fatalf("error = %v, want a clear no-media message", err)
	}

	// 5) Download failure: error propagates — refund again.
	env.Raw = attached
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4"}
	w.download = func(context.Context, *waE2E.Message) ([]byte, error) {
		return nil, context.DeadlineExceeded
	}
	data, _, err = w.downloadMedia(context.Background(), env)
	if err == nil || data != nil {
		t.Fatalf("failed download = (%v, %v), want nil data + error", data, err)
	}
}

// TestGroupSetOpenAnnouncePolarity pins the v1 semantic (group.js: open ->
// announcement=false, close -> announcement=true) so the argument can never
// silently invert again.
func TestGroupSetOpenAnnouncePolarity(t *testing.T) {
	var gotAnnounce bool
	var called bool
	w := &waAdapter{setAnnounce: func(_ context.Context, _ types.JID, announce bool) error {
		called, gotAnnounce = true, announce
		return nil
	}}

	if err := w.GroupSetOpen(context.Background(), "120363000000000000@g.us", false); err != nil {
		t.Fatalf("GroupSetOpen(open): %v", err)
	}
	if !called || gotAnnounce {
		t.Fatalf("open -> announce=%v, want false (group is open)", gotAnnounce)
	}
	if err := w.GroupSetOpen(context.Background(), "120363000000000000@g.us", true); err != nil {
		t.Fatalf("GroupSetOpen(close): %v", err)
	}
	if gotAnnounce != true {
		t.Fatalf("close -> announce=%v, want true (admins-only)", gotAnnounce)
	}
}
