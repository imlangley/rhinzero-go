// ai_burst_media_test.go - W6 coalesced-burst media assembly at the handler
// level: every ACCEPTED source contributes its OWN document/quote exactly once,
// and a shared quote is never processed once per bubble.
package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func burstPDFEnv(id, caption string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: id, ChatJID: userJID, SenderJID: userJID, Kind: ingest.KindMessage,
		Command: "rhin", RawArgs: caption, RawText: caption,
		Media: ingest.MediaInfo{
			Kind: ingest.MediaDocument, MimeType: "application/pdf",
			FileName: id + ".pdf", Size: uint64(len(samplePDF)),
		},
	}
}

// burstCC builds the merged anchor the dispatcher hands a handler: the anchor's
// RawArgs already carries every accepted source's text (mergeBurst), and
// BurstSources keeps each original with its own media in arrival order.
func burstCC(anchor ingest.Envelope, sources ...ingest.Envelope) *dispatch.CommandContext {
	var texts []string
	for _, src := range sources {
		if t := strings.TrimSpace(src.RawArgs); t != "" {
			texts = append(texts, t)
		}
	}
	anchor.RawArgs = strings.Join(texts, "\n")
	anchor.RawText = anchor.RawArgs
	return &dispatch.CommandContext{
		Envelope:     anchor,
		Timer:        observability.StartTiming(anchor.Command, observability.ChatDM),
		BurstSources: sources,
	}
}

// TestRhinBurstDocumentsPerSourceOnce: two accepted PDF bubbles are extracted
// once each and both document blocks reach the model.
func TestRhinBurstDocumentsPerSourceOnce(t *testing.T) {
	h, provider := rhinHarness(t)
	runs := 0
	withExtractor(t, docExtractor(
		func() ([]byte, []byte, error) { runs++; return []byte("isi dokumen\n\f"), nil, nil },
		func() ([]byte, []byte, error) { return []byte("Pages: 1\n"), nil, nil },
	))
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return samplePDF, "application/pdf", nil
	}
	first := burstPDFEnv("pdf1", "ringkas satu")
	anchor := burstPDFEnv("pdf2", "ringkas dua")
	cc := burstCC(anchor, first, anchor)
	cc.Reply = h.msgr

	if err := h.deps.rhinCommand()(context.Background(), cc); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if runs != 2 {
		t.Fatalf("PDF extractions = %d, want one per accepted source", runs)
	}
	text := lastUserText(provider)
	if n := strings.Count(text, "[DOCUMENT TEXT:"); n != 2 {
		t.Fatalf("document blocks = %d, want one per source: %q", n, text)
	}
	if !strings.Contains(text, "ringkas satu") || !strings.Contains(text, "ringkas dua") {
		t.Fatalf("merged text lost a source: %q", text)
	}
}

// TestRhinBurstSharedQuotedPDFOnce: both bubbles quote the SAME PDF; it is
// downloaded and extracted at most once for the turn.
func TestRhinBurstSharedQuotedPDFOnce(t *testing.T) {
	h, provider := rhinHarness(t)
	runs := 0
	withExtractor(t, docExtractor(
		func() ([]byte, []byte, error) { runs++; return []byte("isi kutipan\n\f"), nil, nil },
		func() ([]byte, []byte, error) { return []byte("Pages: 1\n"), nil, nil },
	))
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return samplePDF, "application/pdf", nil
	}
	quoted := &ingest.QuotedMessage{
		StanzaID: "qpdf-1", Participant: "628222@s.whatsapp.net",
		Media: ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: "application/pdf", FileName: "q.pdf"},
	}
	first := ingest.Envelope{
		MessageID: "qp1", ChatJID: userJID, SenderJID: userJID, Kind: ingest.KindMessage,
		Command: "rhin", RawArgs: "ringkas satu", RawText: "ringkas satu", Quoted: quoted,
	}
	anchor := ingest.Envelope{
		MessageID: "qp2", ChatJID: userJID, SenderJID: userJID, Kind: ingest.KindMessage,
		Command: "rhin", RawArgs: "ringkas dua", RawText: "ringkas dua", Quoted: quoted,
	}
	cc := burstCC(anchor, first, anchor)
	cc.Reply = h.msgr

	if err := h.deps.rhinCommand()(context.Background(), cc); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if runs != 1 {
		t.Fatalf("quoted PDF extractions = %d, want exactly once for the shared quote", runs)
	}
	if n := strings.Count(lastUserText(provider), "[DOCUMENT TEXT:"); n != 1 {
		t.Fatalf("document blocks = %d, want one for the shared quote", n)
	}
}
