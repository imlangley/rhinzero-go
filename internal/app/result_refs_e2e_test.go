// result_refs_e2e_test.go — W4 source → acknowledged send → later turn.
//
// This drives the REAL .rhin handler through a dispatcher whose reply seam is
// the waAdapter (fake transport ack), so the result reference is captured by
// the production success path and read back by the next turn's prompt. The
// provider is faked and the media download is stubbed exactly like the provider;
// no network, no WhatsApp socket.
package app

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// w4PNG is a real, decodable PNG: vision.ValidateImage performs a bounded
// decode, so a header-only stub would be rejected before the turn.
func w4PNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func TestResultRefFromAcknowledgedSendFeedsLaterTurn(t *testing.T) {
	a, _ := e2eApp(t)
	p := &offlineCaptureProvider{reply: "gambarnya kucing oren lagi duduk di sofa"}
	wireOfflineProvider(t, a, p)
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	// Only the media bytes are stubbed; the handler, capture seam, store and
	// next-turn prompt are the real ones.
	deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return w4PNG(t), "image/png", nil
	}

	const chat = "628111000222@s.whatsapp.net"
	const sender = "628111000222@s.whatsapp.net"
	adapter := &waAdapter{db: a.Store, sendProto: protoSender("wamid.w4-1", nil)}
	d := &dispatch.Dispatcher{
		Router:  a.Router,
		Credits: credits.NewService(a.Store),
		DB:      a.Store,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   adapter,
		Owner:   func(string, string) bool { return true },
		Config:  func() bool { return true },
		Logger:  slog.New(slog.DiscardHandler),
	}
	env := ingest.Envelope{
		MessageID: "w4-in-1", ChatJID: chat, SenderJID: sender,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".", Command: "rhin",
		RawArgs: "ini gambar apa", Args: []string{"ini", "gambar", "apa"},
		Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"},
	}
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("first turn dispatch = %v, want OK", got)
	}
	refs, err := a.Store.ListResultRefs(context.Background(), chat, sender)
	if err != nil || len(refs) != 1 {
		t.Fatalf("stored refs = %v err=%v", refs, err)
	}
	if refs[0].MessageID != "wamid.w4-1" || refs[0].Kind != "vision_analysis" ||
		refs[0].ItemOrdinal != 1 || refs[0].RequesterJID != sender ||
		refs[0].Summary != p.reply || refs[0].SourceURL != "" {
		t.Fatalf("ref row = %+v", refs[0])
	}

	// Later turn, no media and no quote: the prompt must carry the bounded
	// reference instead of re-running vision.
	env2 := ingest.Envelope{
		MessageID: "w4-in-2", ChatJID: chat, SenderJID: sender,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".", Command: "rhin",
		RawArgs: "tadi gambar yang aku kirim apaan", Args: strings.Fields("tadi gambar yang aku kirim apaan"),
	}
	p.reply = "tadi kucing oren di sofa"
	if got := d.Dispatch(context.Background(), env2, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("second turn dispatch = %v, want OK", got)
	}
	if len(p.reqs) != 2 {
		t.Fatalf("provider calls = %d, want 2 (no hidden vision/OCR call)", len(p.reqs))
	}
	var system strings.Builder
	for _, msg := range p.reqs[1].Messages {
		if msg.Role == ai.RoleSystem {
			system.WriteString(msg.Text)
		}
	}
	for _, want := range []string{"[RECENT RESULT REFERENCES", `kind="vision_analysis"`, `item=1`,
		`summary="gambarnya kucing oren lagi duduk di sofa"`, "The original media is NOT stored"} {
		if !strings.Contains(system.String(), want) {
			t.Fatalf("second prompt missing %q:\n%s", want, system.String())
		}
	}
	if strings.Contains(system.String(), "[REPLY CONTEXT]") {
		t.Fatal("unquoted follow-up fabricated a reply context")
	}
}
