package app

import (
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/panel"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestPanelChatHidesWhatMustNotLeaveTheBot(t *testing.T) {
	secret := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("rahasia")}}
	if m := heardMessage(ingest.Envelope{IsViewOnce: true, RawText: "rahasia"}, secret); m.Kind != "view_once" || m.Text != "" || m.Media != nil {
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
	var chrome panel.ChatMessage
	if panelContent(&waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("x")}}, &chrome); chrome.Kind != "" {
		t.Fatalf("a reaction became %q", chrome.Kind)
	}
}

func TestPanelChatKeepsTheWayToAFile(t *testing.T) {
	at := time.UnixMilli(1_700_000_000_000)
	photo := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("lihat"), DirectPath: proto.String("/v/a"), MediaKey: []byte{7}, JPEGThumbnail: make([]byte, 20_000),
		ContextInfo: &waE2E.ContextInfo{Expiration: proto.Uint32(3600)}}}
	m := heardMessage(ingest.Envelope{Timestamp: at}, photo)
	var kept waE2E.Message
	if err := proto.Unmarshal(m.Media, &kept); err != nil || m.Text != "lihat" || kept.GetImageMessage().GetDirectPath() != "/v/a" || len(kept.GetImageMessage().GetMediaKey()) != 1 || kept.GetImageMessage().JPEGThumbnail != nil {
		t.Fatalf("photo = %+v, %v", m, err)
	}
	if !m.Expires.Equal(at.Add(time.Hour)) || photo.ImageMessage.JPEGThumbnail == nil {
		t.Fatalf("expires %v, or the live message was changed", m.Expires)
	}
	wrapped := &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{Message: photo}}
	if m := heardMessage(ingest.Envelope{Timestamp: at}, wrapped); m.Media != nil || m.Text != "" {
		t.Fatalf("a view-once photo was kept: %+v", m)
	}
}
