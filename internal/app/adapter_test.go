package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// pngPayload is a minimal valid PNG header (http.DetectContentType → image/png).
var pngPayload = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0}

// webmPayload is a minimal WebM header (http.DetectContentType → video/webm).
var webmPayload = []byte{0x1a, 0x45, 0xdf, 0xa3, 0, 0, 0, 0}

// okDownload is the injected DownloadAny seam: records the message it got and
// returns payload.
func okDownload(payload []byte, got **waE2E.Message) func(context.Context, *waE2E.Message) ([]byte, error) {
	return func(_ context.Context, m *waE2E.Message) ([]byte, error) {
		*got = m
		return payload, nil
	}
}

// TestDownloadMediaSelection proves the adapter downloads the quoted raw when
// the quote carries media, resolves the MIME from magic bytes (declared MIME is
// a fallback only), and errors (never empty+nil, so the command layer refunds)
// when no media is present.
func TestDownloadMediaSelection(t *testing.T) {
	quoted := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	attached := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}}
	env := ingest.Envelope{
		MessageID: "m1",
		Media:     ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/webm"},
		Raw:       attached,
		Quoted: &ingest.QuotedMessage{
			Media:     ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
			RawQuoted: quoted,
		},
	}
	w := &waAdapter{}

	// 1) Quoted media wins over attached; the sniffed PNG type overrides the
	// declared image/jpeg (magic bytes are authoritative — safe contract).
	var got *waE2E.Message
	w.download = okDownload(pngPayload, &got)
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
	if mime != "image/png" {
		t.Fatalf("mime = %q, want sniffed image/png over the declared image/jpeg", mime)
	}

	// 2) Quote without media falls back to the attached message; its declared
	// MIME is kept when it agrees with the sniffed bytes.
	env.Quoted = &ingest.QuotedMessage{Text: "just text"}
	got = nil
	w.download = okDownload(webmPayload, &got)
	_, mime, err = w.downloadMedia(context.Background(), env)
	if err != nil {
		t.Fatalf("attached download: %v", err)
	}
	if got != attached {
		t.Fatalf("downloaded %v, want the attached raw message", got)
	}
	if mime != "video/webm" {
		t.Fatalf("mime = %q, want video/webm", mime)
	}

	// 3) No declared MIME anywhere: sniff from the bytes.
	env.Quoted = nil
	env.Media.MimeType = ""
	w.download = okDownload(pngPayload, &got)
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
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/webm"}
	w.download = func(context.Context, *waE2E.Message) ([]byte, error) {
		return nil, context.DeadlineExceeded
	}
	data, _, err = w.downloadMedia(context.Background(), env)
	if err == nil || data != nil {
		t.Fatalf("failed download = (%v, %v), want nil data + error", data, err)
	}
}

// fakeDownloader records which concrete DownloadableMessage downloadLeaf
// selected, proving the typed Download wiring (not DownloadAny) picks the leaf.
type fakeDownloader struct {
	got whatsmeow.DownloadableMessage
}

func (f *fakeDownloader) Download(_ context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error) {
	f.got = msg
	return []byte("typed"), nil
}

func TestDownloadLeafSelectsTypedMessage(t *testing.T) {
	img := &waE2E.ImageMessage{}
	vid := &waE2E.VideoMessage{}
	aud := &waE2E.AudioMessage{}
	doc := &waE2E.DocumentMessage{}
	stk := &waE2E.StickerMessage{}
	cases := []struct {
		name string
		msg  *waE2E.Message
		want whatsmeow.DownloadableMessage
	}{
		{"image", &waE2E.Message{ImageMessage: img}, img},
		{"video", &waE2E.Message{VideoMessage: vid}, vid},
		{"audio", &waE2E.Message{AudioMessage: aud}, aud},
		{"document", &waE2E.Message{DocumentMessage: doc}, doc},
		{"sticker", &waE2E.Message{StickerMessage: stk}, stk},
	}
	for _, tc := range cases {
		f := &fakeDownloader{}
		got, err := downloadLeaf(context.Background(), f, tc.msg)
		if err != nil || string(got) != "typed" {
			t.Fatalf("%s: downloadLeaf = (%q, %v)", tc.name, got, err)
		}
		if f.got != tc.want {
			t.Fatalf("%s: selected %T, want %T", tc.name, f.got, tc.want)
		}
	}

	// A wrapper frame resolves to its inner leaf (ingest unwrap), not the wrapper.
	wrapped := &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{ImageMessage: img},
	}}
	f := &fakeDownloader{}
	if _, err := downloadLeaf(context.Background(), f, wrapped); err != nil {
		t.Fatalf("wrapped download: %v", err)
	}
	if f.got != whatsmeow.DownloadableMessage(img) {
		t.Fatalf("wrapped leaf selected %T, want *waE2E.ImageMessage", f.got)
	}

	// No downloadable leaf keeps DownloadAny's "nothing downloadable" error.
	if _, err := downloadLeaf(context.Background(), &fakeDownloader{}, &waE2E.Message{}); !errors.Is(err, whatsmeow.ErrNothingDownloadableFound) {
		t.Fatalf("empty message err = %v, want ErrNothingDownloadableFound", err)
	}
	if _, err := downloadLeaf(context.Background(), &fakeDownloader{}, nil); !errors.Is(err, whatsmeow.ErrNothingDownloadableFound) {
		t.Fatalf("nil message err = %v, want ErrNothingDownloadableFound", err)
	}
}

// TestSendStickerCapturesSuccessfulSend proves the live capture hook records a
// freshly generated sticker after a successful send, scoped to the same chat.
func TestSendStickerCapturesSuccessfulSend(t *testing.T) {
	st := newPackStore(t)
	w := &waAdapter{
		logger:    slog.New(slog.DiscardHandler),
		packCache: st.Store,
		sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
			return wapkg.SendResult{}, nil
		},
	}
	if err := w.SendSticker(context.Background(), packChat, "quote-1", mustWebP(t, 1)); err != nil {
		t.Fatalf("send sticker: %v", err)
	}
	stats, err := st.Stats(context.Background(), packChat)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 1 {
		t.Fatalf("same-chat capture total = %d, want 1", stats.Total)
	}
	other, err := st.Stats(context.Background(), "628999999999@s.whatsapp.net")
	if err != nil {
		t.Fatal(err)
	}
	if other.Total != 0 {
		t.Fatalf("other chat saw %d stickers, want 0 (no cross-chat capture)", other.Total)
	}
}

// TestSendStickerFailedSendNotCaptured proves a send error suppresses capture:
// a sticker that never went out must not enter the pack.
func TestSendStickerFailedSendNotCaptured(t *testing.T) {
	st := newPackStore(t)
	w := &waAdapter{
		logger:    slog.New(slog.DiscardHandler),
		packCache: st.Store,
		sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
			return wapkg.SendResult{}, errors.New("socket down")
		},
	}
	if err := w.SendSticker(context.Background(), packChat, "quote-1", mustWebP(t, 2)); err == nil {
		t.Fatal("failed send returned nil")
	}
	stats, err := st.Stats(context.Background(), packChat)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 0 {
		t.Fatalf("failed send captured %d stickers, want 0", stats.Total)
	}
}

// TestSendStickerReplayNotRecaptured proves a replay (empty quote id) skips the
// capture hook even for distinct bytes, so `.pack send` replays never grow the
// pack. A different sticker is used so this tests the empty-id guard, not the
// content-address dedupe.
func TestSendStickerReplayNotRecaptured(t *testing.T) {
	st := newPackStore(t)
	w := &waAdapter{
		logger:    slog.New(slog.DiscardHandler),
		packCache: st.Store,
		sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
			return wapkg.SendResult{}, nil
		},
	}
	if err := w.SendSticker(context.Background(), packChat, "quote-1", mustWebP(t, 3)); err != nil {
		t.Fatalf("first send: %v", err)
	}
	if err := w.SendSticker(context.Background(), packChat, "", mustWebP(t, 4)); err != nil {
		t.Fatalf("replay send: %v", err)
	}
	stats, err := st.Stats(context.Background(), packChat)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 1 {
		t.Fatalf("replay recaptured: total = %d, want 1", stats.Total)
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
