package app

import (
	"bytes"
	"context"
	"strings"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// TestMenuDocumentSeamRoutesOneDocument proves the menu document seam sends ONE
// document (no separate caption message) carrying the exact v1 opaque bytes, caption,
// filename, raw JPEG thumbnail and a quote taken from the trusted dispatch
// envelope: the exact leaf and participant, nothing derived.
func TestMenuDocumentSeamRoutesOneDocument(t *testing.T) {
	var got wapkg.MediaSpec
	calls := 0
	w := &waAdapter{sendMedia: func(_ context.Context, _ types.JID, s wapkg.MediaSpec) (wapkg.SendResult, error) {
		calls++
		got = s
		return wapkg.SendResult{}, nil
	}}
	const chat = "120363021212121212@g.us"
	leaf := &waE2E.Message{Conversation: proto.String("menu please")}
	ctx := dispatch.WithReplyEnvelope(context.Background(), ingest.Envelope{
		MessageID: "CMD1", ChatJID: chat, SenderJID: "628111@s.whatsapp.net", Raw: leaf,
	})
	thumb := []byte{0xff, 0xd8, 0xff, 1}
	data := []byte("Rhinzero Menu")
	if err := w.SendMenuDocument(ctx, chat, "CMD1", "Rhinzero Menu.pdf", "application/pdf", "menu", data, thumb); err != nil {
		t.Fatalf("SendMenuDocument: %v", err)
	}
	if calls != 1 {
		t.Fatalf("send calls = %d, want 1 document with no separate caption send", calls)
	}
	if got.Kind != wapkg.MediaKindDocument || got.FileName != "Rhinzero Menu.pdf" || got.Caption != "menu" ||
		!bytes.Equal(got.Data, data) || !bytes.Equal(got.JPEGThumbnail, thumb) || got.MimeType != "application/pdf" {
		t.Fatalf("spec = %+v", got)
	}
	if got.Quote == nil || got.Quote.ID != "CMD1" || got.Quote.Participant != "628111@s.whatsapp.net" ||
		got.Quote.Quoted != leaf || got.Quote.RemoteJID != chat {
		t.Fatalf("quote = %+v, want envelope leaf + real participant for CMD1", got.Quote)
	}
}

// TestMenuDocumentSeamDropsUnresolvedQuote proves a bare, unknown or wrong-chat
// id never fabricates a quote: the send still happens once, unquoted.
func TestMenuDocumentSeamDropsUnresolvedQuote(t *testing.T) {
	const chat = "120363021212121212@g.us"
	leaf := &waE2E.Message{Conversation: proto.String("menu please")}
	envCtx := dispatch.WithReplyEnvelope(context.Background(), ingest.Envelope{
		MessageID: "CMD1", ChatJID: chat, SenderJID: "628111@s.whatsapp.net", Raw: leaf,
	})
	cases := []struct {
		name    string
		ctx     context.Context
		chatJID string
		quoteID string
	}{
		{"bare no envelope", context.Background(), chat, "CMD1"},
		{"unknown id", envCtx, chat, "NOPE"},
		{"wrong chat", envCtx, "999999999999999999@g.us", "CMD1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got wapkg.MediaSpec
			calls := 0
			w := &waAdapter{sendMedia: func(_ context.Context, _ types.JID, s wapkg.MediaSpec) (wapkg.SendResult, error) {
				calls++
				got = s
				return wapkg.SendResult{}, nil
			}}
			if err := w.SendMenuDocument(tc.ctx, tc.chatJID, tc.quoteID, "Rhinzero Menu.pdf", "application/pdf", "menu", []byte("Rhinzero Menu"), nil); err != nil {
				t.Fatalf("SendMenuDocument: %v", err)
			}
			if calls != 1 {
				t.Fatalf("send calls = %d, want 1", calls)
			}
			if got.Quote != nil {
				t.Fatalf("quote = %+v, want nil for unresolved provenance", got.Quote)
			}
		})
	}
}

// TestMenuDocumentSeamValidation proves empty/oversize/blank-name input is
// rejected before any send.
func TestMenuDocumentSeamValidation(t *testing.T) {
	cases := []struct {
		name     string
		fileName string
		data     []byte
		wantSub  string
	}{
		{"empty payload", "x.pdf", nil, "empty payload"},
		{"blank name", "  ", []byte("%PDF-1.4\n"), "empty file name"},
		{"oversize", "x.pdf", make([]byte, (32<<20)+1), "exceeds"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			w := &waAdapter{sendMedia: func(_ context.Context, _ types.JID, _ wapkg.MediaSpec) (wapkg.SendResult, error) {
				calls++
				return wapkg.SendResult{}, nil
			}}
			err := w.SendMenuDocument(context.Background(), "120363021212121212@g.us", "", tc.fileName, "application/pdf", "c", tc.data, nil)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantSub)
			}
			if calls != 0 {
				t.Fatalf("send ran %d times before validation", calls)
			}
		})
	}
}
