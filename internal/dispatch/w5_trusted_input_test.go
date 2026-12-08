package dispatch

// W5 — trusted nested input overlay. A child may read a sole burst sibling's
// media (or a runtime artifact descriptor) without adopting the sibling's
// identity or changing the parent's outbound quote leaf.

import (
	"context"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestW5ApplyTrustedInputKeepsParentIdentity(t *testing.T) {
	parent := ingest.Envelope{ChatJID: "c", SenderJID: "u", MessageID: "p"}
	child := ingest.Envelope{ChatJID: "c", SenderJID: "u", MessageID: "p"}
	sibling := &ingest.Envelope{
		ChatJID: "c", SenderJID: "u", MessageID: "s",
		Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png", Size: 3},
	}
	got := applyTrustedInput(parent, child, TrustedInput{Source: sibling})
	if got.Media.Kind != ingest.MediaImage || got.Media.MimeType != "image/png" {
		t.Fatalf("overlay media = %+v", got.Media)
	}
	// Identity and quote leaf stay the parent's, never the sibling's.
	if got.ChatJID != "c" || got.SenderJID != "u" || got.MessageID != "p" {
		t.Fatalf("identity changed: %+v", got)
	}
}

func TestW5ApplyTrustedInputRejectsForeignSibling(t *testing.T) {
	parent := ingest.Envelope{ChatJID: "c", SenderJID: "u", MessageID: "p"}
	child := ingest.Envelope{ChatJID: "c", SenderJID: "u", MessageID: "p"}
	for _, sibling := range []*ingest.Envelope{
		{ChatJID: "c", SenderJID: "other", MessageID: "s", Media: ingest.MediaInfo{Kind: ingest.MediaImage}},
		{ChatJID: "other", SenderJID: "u", MessageID: "s", Media: ingest.MediaInfo{Kind: ingest.MediaImage}},
		{ChatJID: "", SenderJID: "", MessageID: "s", Media: ingest.MediaInfo{Kind: ingest.MediaImage}},
	} {
		got := applyTrustedInput(parent, child, TrustedInput{Source: sibling})
		if got.Media.Kind != ingest.MediaNone {
			t.Fatalf("foreign sibling overlayed: %+v", got.Media)
		}
	}
}

func TestW5ApplyTrustedInputArtifactMedia(t *testing.T) {
	parent := ingest.Envelope{ChatJID: "c", SenderJID: "u", MessageID: "p"}
	child := ingest.Envelope{ChatJID: "c", SenderJID: "u", MessageID: "p"}
	mi := ingest.MediaInfo{Kind: ingest.MediaAudio, MimeType: "audio/mpeg", Size: 9}
	got := applyTrustedInput(parent, child, TrustedInput{Media: &mi})
	if got.Media.Kind != ingest.MediaAudio || got.Media.Size != 9 {
		t.Fatalf("artifact overlay = %+v", got.Media)
	}
	if got.MessageID != "p" {
		t.Fatalf("identity changed: %+v", got)
	}
}

func TestW5TrustedInputContextRoundTrip(t *testing.T) {
	if _, ok := TrustedInputFrom(context.Background()); ok {
		t.Fatal("bare context returned a trusted input")
	}
	mi := ingest.MediaInfo{Kind: ingest.MediaImage}
	ctx := WithTrustedInput(context.Background(), TrustedInput{Media: &mi})
	in, ok := TrustedInputFrom(ctx)
	if !ok || in.Media == nil || in.Media.Kind != ingest.MediaImage {
		t.Fatalf("round trip = %+v,%v", in, ok)
	}
	if WithTrustedInput(ctx, TrustedInput{}) != ctx {
		t.Fatal("zero trusted input changed the context")
	}
}

// TestW5ApplyTrustedInputQuotedSibling proves a sibling whose media is a QUOTED
// leaf still yields the right media descriptor, while identity and the parent's
// own quote leaf stay the parent's (the outbound quote is never rewritten).
func TestW5ApplyTrustedInputQuotedSibling(t *testing.T) {
	parentQuoted := &ingest.QuotedMessage{StanzaID: "pq", Media: ingest.MediaInfo{Kind: ingest.MediaImage}}
	parent := ingest.Envelope{ChatJID: "c", SenderJID: "u", MessageID: "p", Quoted: parentQuoted}
	child := ingest.Envelope{ChatJID: "c", SenderJID: "u", MessageID: "p", Quoted: parentQuoted}
	sibling := &ingest.Envelope{
		ChatJID: "c", SenderJID: "u", MessageID: "s",
		Quoted: &ingest.QuotedMessage{StanzaID: "sq", Media: ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4"}},
	}
	got := applyTrustedInput(parent, child, TrustedInput{Source: sibling})
	if got.Media.Kind != ingest.MediaVideo || got.Media.MimeType != "video/mp4" {
		t.Fatalf("quoted sibling overlay = %+v", got.Media)
	}
	if got.Quoted != sibling.Quoted || got.MessageID != "p" {
		t.Fatalf("selected input/parent identity changed: %+v", got)
	}
}
