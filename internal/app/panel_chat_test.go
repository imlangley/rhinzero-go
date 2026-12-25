package app

import (
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestPanelChatHidesWhatMustNotLeaveTheBot(t *testing.T) {
	secret := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("rahasia")}}
	if m := heardMessage(ingest.Envelope{IsViewOnce: true, RawText: "rahasia"}, secret); m.Kind != "view_once" || m.Text != "" {
		t.Fatalf("view once = %+v", m)
	}
	typed := &waE2E.Message{Conversation: proto.String(".set apikey rahasia")}
	if m := heardMessage(ingest.Envelope{Command: "set", RawArgs: "apikey rahasia", RawText: ".set apikey rahasia"}, typed); m.Kind != "hidden" || m.Text != "" {
		t.Fatalf("credential = %+v", m)
	}
	if m := heardMessage(ingest.Envelope{IsGroup: true, SenderJID: "1@s.whatsapp.net", SenderAddress: "2@lid"}, &waE2E.Message{Conversation: proto.String("halo")}); m.Text != "halo" || m.Sender != "2@lid" {
		t.Fatalf("text = %+v", m)
	}
	if m := heardMessage(ingest.Envelope{Quoted: &ingest.QuotedMessage{StanzaID: "Q1", Text: "rahasia"}}, &waE2E.Message{Conversation: proto.String("ya")}); m.Quote != "Q1" || m.Text != "ya" {
		t.Fatalf("answer = %+v", m)
	}
	if kind, _ := panelContent(&waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("x")}}); kind != "" {
		t.Fatalf("a reaction became %q", kind)
	}
}
