package app

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// statusReplyMessage builds a reply to a WhatsApp status: only the status id
// rides ContextInfo (remoteJid=status@broadcast), never a quoted leaf.
func statusReplyMessage(text, statusID string) *waE2E.Message {
	return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(text),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:    proto.String(statusID),
			RemoteJID:   proto.String(ingest.StatusBroadcastJID),
			Participant: proto.String(passiveUser),
		},
	}}
}

func providerImageCount(req ai.ChatRequest) int {
	n := 0
	for _, m := range req.Messages {
		n += len(m.ImageInputs)
	}
	return n
}

func providerText(req ai.ChatRequest) string {
	var b strings.Builder
	for _, m := range req.Messages {
		b.WriteString(m.Text)
		b.WriteString("\n")
	}
	return b.String()
}

// TestAIStatusReplyResolvesContent proves a reply to a bot-posted status reaches
// the AI turn with the status caption and (for media statuses) a vision image,
// never the "quoted content unavailable" block.
func TestAIStatusReplyResolvesContent(t *testing.T) {
	cases := []struct {
		name       string
		kind       string
		mime       string
		caption    string
		image      []byte
		wantImages int
		wantText   []string
	}{
		{
			name: "video caption and thumbnail", kind: "video", mime: "image/jpeg",
			caption: "waspadalah\n\nBroadcast from langg", image: passivePNG(t),
			wantImages: 1, wantText: []string{"waspadalah", "Broadcast from langg", "[QUOTED MEDIA]"},
		},
		{
			name: "image bytes without caption", kind: "image", mime: "image/png",
			image: passivePNG(t), wantImages: 1, wantText: []string{"[QUOTED MEDIA]"},
		},
		{
			name: "text caption only", kind: "", caption: "halo dari status",
			wantImages: 0, wantText: []string{"halo dari status"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, replies := e2eApp(t)
			p := wirePassive(t, a, "itu status waspadalah", false)
			if err := a.Store.RecordStatusContent(context.Background(), store.StatusContent{
				StatusID: "STATUS-1", MediaKind: tc.kind, Mime: tc.mime,
				Caption: tc.caption, Image: tc.image,
			}); err != nil {
				t.Fatalf("record status: %v", err)
			}
			msg := statusReplyMessage("apa ini jir", "STATUS-1")
			if got := a.HandleInboundMessage(context.Background(),
				passiveEvent("status-reply-1", passiveChat, passiveUser, msg)); got != dispatch.ResultOK {
				t.Fatalf("dispatch = %v", got)
			}
			if len(p.reqs) != 1 {
				t.Fatalf("provider calls = %d, want 1", len(p.reqs))
			}
			prompt := providerText(p.reqs[0])
			for _, want := range tc.wantText {
				if !strings.Contains(prompt, want) {
					t.Fatalf("prompt missing %q:\n%s", want, prompt)
				}
			}
			if strings.Contains(prompt, "Quoted content is NOT AVAILABLE") {
				t.Fatalf("status reply reported as unavailable:\n%s", prompt)
			}
			if got := providerImageCount(p.reqs[0]); got != tc.wantImages {
				t.Fatalf("vision images = %d, want %d", got, tc.wantImages)
			}
			// Billing stays the reply bubble's text price (1): the stored status
			// image is derived content, never a second charge.
			if rows := passiveLedger(t, a); len(rows) != 1 || rows[0].Cost != 1 || rows[0].Status != "committed" {
				t.Fatalf("ledger = %+v, want one committed text turn", rows)
			}
			if len(replies.texts) == 0 || !strings.Contains(strings.Join(replies.texts, " "), "waspadalah") {
				t.Fatalf("delivered reply = %v, want one referencing the status", replies.texts)
			}
		})
	}
}

// TestAIStatusReplyUnknownStatusStaysUnavailable proves an unknown status id
// keeps the honest unavailable marker instead of inventing content.
func TestAIStatusReplyUnknownStatusStaysUnavailable(t *testing.T) {
	a, _ := e2eApp(t)
	p := wirePassive(t, a, "oke", false)
	msg := statusReplyMessage("apa ini jir", "MISSING-STATUS")
	if got := a.HandleInboundMessage(context.Background(),
		passiveEvent("status-reply-missing", passiveChat, passiveUser, msg)); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v", got)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(p.reqs))
	}
	if prompt := providerText(p.reqs[0]); !strings.Contains(prompt, "Quoted content is NOT AVAILABLE") {
		t.Fatalf("unknown status must stay unavailable:\n%s", prompt)
	}
}
