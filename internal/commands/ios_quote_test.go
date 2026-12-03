package commands

// ios_quote_test.go — reply-sourced .qc/.iqc: an empty text with a quoted
// message renders that message as the bubble content; no text and no quote is
// still a usage miss.

import (
	"context"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestIQCReplyWithoutTextUsesQuotedContent(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("iqc", ingest.MediaNone, "")
	cc.Envelope.IsGroup = true
	cc.Envelope.PushName = "Raka"
	cc.Envelope.Quoted = &ingest.QuotedMessage{
		Text:        "info mabar malam ini ges",
		Participant: "62812@s.whatsapp.net",
	}
	if err := h.m.iqcCmd()(context.Background(), cc); err != nil {
		t.Fatalf("iqc reply: %v", err)
	}
	if len(h.media.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(h.media.stickers))
	}
	if h.gets != 0 || len(h.postBodies) != 0 {
		t.Fatalf("reply path touched the network: gets=%d posts=%d", h.gets, len(h.postBodies))
	}
}

func TestQCReplyWithoutTextUsesQuotedContent(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("qc", ingest.MediaNone, "")
	cc.Envelope.Quoted = &ingest.QuotedMessage{Text: "halo dari pesan lama"}
	if err := h.m.deps.qcCmd()(context.Background(), cc); err != nil {
		t.Fatalf("qc reply: %v", err)
	}
	if len(h.media.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(h.media.stickers))
	}
}

func TestQCReplyWithoutContentIsUsage(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("qc", ingest.MediaNone, "")
	cc.Envelope.Quoted = &ingest.QuotedMessage{}
	_ = requireUsage(t, h.m.deps.qcCmd()(context.Background(), cc))
	if len(h.media.stickers) != 0 {
		t.Fatal("empty reply content must not render a sticker")
	}
}
