package ingest

// Local ingest normalization benchmarks: command/alias, reaction, quote,
// view-once unwrap and text URL shapes. All events are synthetic in-memory
// protos; nothing touches WhatsApp or media download.

import (
	"testing"
	"time"

	waCommon "go.mau.fi/whatsmeow/proto/waCommon"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func localBenchEvent(chat, sender types.JID, msg *waE2E.Message) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsGroup: chat.Server == "g.us"},
			ID:            "BENCHID1",
			PushName:      "Bench",
			Timestamp:     time.Unix(1700000000, 0),
		},
		Message: msg,
	}
}

func localBenchText(conversation string) *waE2E.Message {
	return &waE2E.Message{Conversation: proto.String(conversation)}
}

func BenchmarkLocalIngestShapes(b *testing.B) {
	opts := NormalizeOptions{Prefixes: []string{"."}, KnownCommand: func(string) bool { return false }}
	chat := types.NewJID("12025550123", "g.us")
	sender := types.NewJID("628111111111", types.DefaultUserServer)
	cases := []struct {
		name string
		msg  *waE2E.Message
	}{
		{"command", localBenchText(".menu owner")},
		{"alias", localBenchText(".help")},
		{"plain-text", localBenchText("halo semua")},
		{"text-urls", localBenchText("cek https://example.com/a?b=1 dan youtu.be/abc123 lalu ftp://x.example")},
		{"quote", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(".sticker"),
			ContextInfo: &waE2E.ContextInfo{
				StanzaID:      proto.String("quoted-1"),
				Participant:   proto.String("628222@s.whatsapp.net"),
				QuotedMessage: localBenchText("gambar asli"),
			},
		}}},
		{"viewonce", &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
				Caption: proto.String(".sticker"), Mimetype: proto.String("image/jpeg"),
			}},
		}}},
		{"reaction", &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
			Text: proto.String("👍"),
			Key: &waCommon.MessageKey{
				RemoteJID:   proto.String(chat.String()),
				FromMe:      proto.Bool(false),
				ID:          proto.String("target-1"),
				Participant: proto.String(sender.String()),
			},
		}}},
	}
	for _, c := range cases {
		c := c
		b.Run(c.name, func(b *testing.B) {
			ev := localBenchEvent(chat, sender, c.msg)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				env, decision, _ := Normalize(ev, opts)
				if decision != DecisionNext || env.MessageID != "BENCHID1" {
					b.Fatalf("decision=%v env=%+v", decision, env)
				}
				if c.name == "text-urls" && len(env.URLs) == 0 {
					b.Fatal("text URLs not extracted")
				}
			}
		})
	}
}
