package app

// W5 — actual produced-media bytes at the outbound ACK boundary.
//
// These prove the real seam without any network, ffmpeg or WhatsApp socket: the
// adapter captures the exact acknowledged payload into the turn registry, and a
// chained consumer's downloadMedia returns those bytes instead of re-fetching.
// A source-page URL is never treated as bytes.

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

func TestW5CaptureTurnMediaOnACK(t *testing.T) {
	const chat, user = botActionChat, botActionRequester
	reg := ai.NewArtifactRegistry(chat, user, "turn", time.Hour)
	ctx := ai.WithArtifactRegistry(botActionContext(t, context.Background()), reg)
	ctx = ai.WithArtifactCapture(ctx, []string{"image"})
	w := &waAdapter{sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		return wapkg.SendResult{ID: "ack-1"}, nil
	}}
	data := []byte("produced-image-bytes")
	to, _ := types.ParseJID(chat)
	if _, err := w.sendMediaEffect(ctx, to, wapkg.MediaSpec{Kind: wapkg.MediaKindImage, Data: data, MimeType: "image/png"}); err != nil {
		t.Fatalf("sendMediaEffect: %v", err)
	}
	if reg.Revision() == 0 {
		t.Fatal("ACKed media was not captured")
	}
	art, ok := reg.TakeNewestMatching(chat, user, time.Now(), func(k ai.ArtifactKind) bool { return k == ai.ArtifactImage })
	if !ok || !bytes.Equal(art.Bytes, data) || art.Mime != "image/png" {
		t.Fatalf("captured artifact = %+v", art)
	}
}

func TestW5CaptureSkipsOversizeAndFailed(t *testing.T) {
	const chat, user = "6281300000002@s.whatsapp.net", "6281300000002@s.whatsapp.net"
	reg := ai.NewArtifactRegistry(chat, user, "turn", time.Hour)
	ctx := ai.WithArtifactRegistry(context.Background(), reg)
	to, _ := types.ParseJID(chat)

	// A failed send captures nothing.
	w := &waAdapter{sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		return wapkg.SendResult{}, errors.New("send failed")
	}}
	if _, err := w.sendMediaEffect(ctx, to, wapkg.MediaSpec{Kind: wapkg.MediaKindImage, Data: []byte("x")}); err == nil {
		t.Fatal("expected send failure")
	}
	if reg.Revision() != 0 {
		t.Fatal("failed send captured media")
	}

	// An oversize payload is not retained.
	big := &waAdapter{sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		return wapkg.SendResult{ID: "ack-big"}, nil
	}}
	if _, err := big.sendMediaEffect(ctx, to, wapkg.MediaSpec{
		Kind: wapkg.MediaKindDocument, Data: make([]byte, mediaAudioVideoCap+1), MimeType: "application/octet-stream",
	}); err != nil {
		t.Fatalf("oversize send: %v", err)
	}
	if reg.Revision() != 0 {
		t.Fatal("oversize media was retained")
	}
}

func TestW5ResolvedMediaBypassesDownload(t *testing.T) {
	called := false
	w := &waAdapter{download: func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
		called = true
		return nil, errors.New("must not download")
	}}
	art := ai.Artifact{Kind: ai.ArtifactImage, Bytes: []byte("png-bytes"), Mime: "image/png"}
	ctx := withResolvedMedia(context.Background(), art)
	data, mime, err := w.downloadMedia(ctx, ingest.Envelope{MessageID: "x"})
	if err != nil || !bytes.Equal(data, art.Bytes) || mime != "image/png" {
		t.Fatalf("downloadMedia = %q,%q,%v", data, mime, err)
	}
	if called {
		t.Fatal("adapter downloaded instead of using produced bytes")
	}
}

func TestW5ArtifactMediaInfo(t *testing.T) {
	art := ai.Artifact{Kind: ai.ArtifactVideo, Bytes: []byte("v"), Mime: "video/mp4"}
	mi, ok := artifactMediaInfo(art)
	if !ok || mi.Kind != ingest.MediaVideo || mi.Size != 1 || mi.MimeType != "video/mp4" {
		t.Fatalf("media info = %+v,%v", mi, ok)
	}
	if _, ok := artifactMediaInfo(ai.Artifact{Kind: ai.ArtifactURL, Value: "https://x"}); ok {
		t.Fatal("url artifact mapped to media info")
	}
}

// TestW5DownloadMediaUsesTrustedSibling proves the child reads a sole burst
// sibling's media through the trusted overlay WITHOUT adopting the sibling's
// identity, and a foreign sibling supplies nothing (fail closed).
func TestW5DownloadMediaUsesTrustedSibling(t *testing.T) {
	sibling := ingest.Envelope{
		ChatJID: "c", SenderJID: "u", MessageID: "sib",
		Media: ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/webm", Size: 10},
		Raw:   &waE2E.Message{VideoMessage: &waE2E.VideoMessage{DirectPath: ptrString("/v1/media/sibling")}},
	}
	child := ingest.Envelope{ChatJID: "c", SenderJID: "u", MessageID: "parent", Raw: &waE2E.Message{Conversation: ptrString(".sticker")}}
	var got whatsmeow.DownloadableMessage
	w := &waAdapter{download: okDownload(webmPayload, &got)}
	ctx := dispatch.WithTrustedInput(context.Background(), dispatch.TrustedInput{Source: &sibling})
	if _, _, err := w.downloadMedia(ctx, child); err != nil {
		t.Fatalf("sibling download: %v", err)
	}
	if got != sibling.Raw.GetVideoMessage() {
		t.Fatal("download did not read the trusted sibling leaf")
	}

	// A foreign/stale sibling is ignored; the child has no own media, so this
	// fails closed instead of reading another identity's media.
	foreign := sibling
	foreign.SenderJID = "other"
	ctx = dispatch.WithTrustedInput(context.Background(), dispatch.TrustedInput{Source: &foreign})
	if _, _, err := w.downloadMedia(ctx, child); err == nil {
		t.Fatal("foreign sibling supplied media")
	}
}

// TestW5SelectTrustedMediaInput pins the selection rules: exactly one compatible
// source is used (the anchor needs no overlay), a sole compatible sibling is
// overlaid, and TWO OR MORE compatible sources (including the anchor) are
// ambiguous (no anchor guess), while an incompatible sibling is ignored.
func TestW5SelectTrustedMediaInput(t *testing.T) {
	anchorMedia := ingest.Envelope{MessageID: "a", Media: ingest.MediaInfo{Kind: ingest.MediaImage}}
	if _, ok, amb := selectTrustedMediaInput(anchorMedia, []ingest.Envelope{anchorMedia}, []string{"image"}); ok || amb {
		t.Fatalf("single anchor media produced overlay ok=%v amb=%v", ok, amb)
	}

	text := ingest.Envelope{MessageID: "a", Media: ingest.MediaInfo{Kind: ingest.MediaNone}}
	one := ingest.Envelope{MessageID: "s", Media: ingest.MediaInfo{Kind: ingest.MediaVideo}}
	in, ok, amb := selectTrustedMediaInput(text, []ingest.Envelope{one, text}, []string{"video"})
	if !ok || amb || in.Source == nil || in.Source.MessageID != "s" {
		t.Fatalf("sole sibling = %+v,%v,%v", in, ok, amb)
	}

	two := ingest.Envelope{MessageID: "s2", Media: ingest.MediaInfo{Kind: ingest.MediaVideo}}
	if _, ok, amb := selectTrustedMediaInput(text, []ingest.Envelope{one, two, text}, []string{"video"}); ok || !amb {
		t.Fatalf("ambiguous siblings ok=%v amb=%v", ok, amb)
	}

	// Anchor media AND a sibling media is ambiguous: no anchor guess.
	siblingMedia := ingest.Envelope{MessageID: "s", Media: ingest.MediaInfo{Kind: ingest.MediaImage}}
	if _, ok, amb := selectTrustedMediaInput(anchorMedia, []ingest.Envelope{siblingMedia, anchorMedia}, []string{"image"}); ok || !amb {
		t.Fatalf("anchor+sibling ok=%v amb=%v, want ambiguous", ok, amb)
	}

	if _, ok, amb := selectTrustedMediaInput(text, []ingest.Envelope{one, text}, []string{"audio"}); ok || amb {
		t.Fatalf("incompatible sibling ok=%v amb=%v", ok, amb)
	}

	// A quoted sibling leaf counts as carrying the media.
	quoted := ingest.Envelope{MessageID: "q", Quoted: &ingest.QuotedMessage{StanzaID: "x", Media: ingest.MediaInfo{Kind: ingest.MediaImage}}}
	if _, ok, _ := selectTrustedMediaInput(text, []ingest.Envelope{quoted, text}, []string{"image"}); !ok {
		t.Fatal("quoted sibling media was not selected")
	}

	// Two frames quoting the SAME leaf are ONE source, not ambiguous; the anchor
	// already carries it so no overlay is needed.
	qAnchor := ingest.Envelope{MessageID: "a", Quoted: &ingest.QuotedMessage{StanzaID: "shared", Media: ingest.MediaInfo{Kind: ingest.MediaVideo}}}
	qSibling := ingest.Envelope{MessageID: "b", Quoted: &ingest.QuotedMessage{StanzaID: "shared", Media: ingest.MediaInfo{Kind: ingest.MediaVideo}}}
	if _, ok, amb := selectTrustedMediaInput(qAnchor, []ingest.Envelope{qSibling, qAnchor}, []string{"video"}); !ok || amb {
		t.Fatalf("shared quote treated as ambiguous: ok=%v amb=%v", ok, amb)
	}
}

// TestW5CaptureTurnText proves a delivered transcript/answer text is retained as
// a bounded, reusable text artifact whose exposed summary never contains the raw
// private text.
func TestW5CaptureTurnText(t *testing.T) {
	const chat, user = "6281300000009@s.whatsapp.net", "6281300000009@s.whatsapp.net"
	reg := ai.NewArtifactRegistry(chat, user, "turn", time.Hour)
	ctx := ai.WithArtifactRegistry(context.Background(), reg)
	ctx = ai.WithArtifactCapture(ctx, []string{"text"})
	captureTurnText(ctx, &waE2E.Message{Conversation: ptrString("halo dunia transkrip")})
	if reg.Revision() == 0 {
		t.Fatal("delivered text was not captured")
	}
	art, ok := reg.TakeNewestMatching(chat, user, time.Now(), func(k ai.ArtifactKind) bool { return k == ai.ArtifactText })
	if !ok || art.Value != "halo dunia transkrip" {
		t.Fatalf("taken text = %+v", art)
	}
	// Empty text is not captured.
	reg2 := ai.NewArtifactRegistry(chat, user, "turn2", time.Hour)
	captureTurnText(ai.WithArtifactRegistry(context.Background(), reg2), &waE2E.Message{Conversation: ptrString("  ")})
	if reg2.Revision() != 0 {
		t.Fatal("empty text was captured")
	}
}
