package wa

import (
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestReplyAndStickerQuoteDoNotRetagLID(t *testing.T) {
	leaf := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("@111222333444555 bangun"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"111222333444555@lid"},
			RemoteJID: proto.String("status@broadcast")},
	}}
	original := proto.Clone(leaf)
	key := ReplyKey{ID: "original", Participant: "777888999:4@lid", Quoted: leaf}
	text := ReplyProto("pagi", key)
	sticker := buildMediaMessage(MediaSpec{Kind: MediaKindSticker, Quote: &key}, whatsmeow.UploadResponse{})
	for name, ci := range map[string]*waE2E.ContextInfo{
		"text":    text.GetExtendedTextMessage().GetContextInfo(),
		"sticker": sticker.GetStickerMessage().GetContextInfo(),
	} {
		q := ci.GetQuotedMessage().GetExtendedTextMessage()
		if ci.GetStanzaID() != key.ID || ci.GetParticipant() != "777888999@lid" || q.GetText() != "@111222333444555 bangun" {
			t.Errorf("%s: incorrect quote: %v", name, ci)
		}
		if len(ci.GetMentionedJID()) != 0 || ci.GetRemoteJID() != "" ||
			!proto.Equal(q.GetContextInfo(), &waE2E.ContextInfo{MentionedJID: []string{"111222333444555@lid"}}) {
			t.Errorf("%s: inherited mention or status context", name)
		}
	}
	if !proto.Equal(original, leaf) {
		t.Fatal("reply modified the original message")
	}
}
