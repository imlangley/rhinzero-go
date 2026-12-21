package commands

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/proto/waCommon"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

type relayCapture struct {
	replies   []string
	replyChat []string
	sentChat  []string
	sent      []*waE2E.Message
	failSend  bool
}

func (m *relayCapture) ReplyText(_ context.Context, chat, _, _, text string) error {
	m.replies = append(m.replies, text)
	m.replyChat = append(m.replyChat, chat)
	return nil
}

func (m *relayCapture) React(context.Context, string, string, string) error { return nil }

func (m *relayCapture) RevokeMessage(context.Context, string, string, string) error { return nil }

func (m *relayCapture) Send(_ context.Context, chat string, msg *waE2E.Message) error {
	if m.failSend {
		return errors.New("send down")
	}
	m.sentChat = append(m.sentChat, chat)
	m.sent = append(m.sent, msg)
	return nil
}

const relayGroup = "120363000000000000@g.us"

func relayEnvelope(cmd, args, sender string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: "m1",
		ChatJID:   relayGroup,
		SenderJID: sender,
		Prefix:    ".",
		Command:   cmd,
		RawArgs:   args,
		Quoted:    &ingest.QuotedMessage{RawQuoted: &waE2E.Message{Conversation: proto.String("halo")}},
	}
}

func relayCommand(t *testing.T, p *PayloadRelay, env ingest.Envelope, m *relayCapture) error {
	t.Helper()
	cc := &dispatch.CommandContext{Envelope: env, Reply: m}
	if env.Command == "cp" || env.Command == "colongplay" {
		return p.playHandler()(context.Background(), cc)
	}
	return p.colongHandler()(context.Background(), cc)
}

func TestPayloadRelayRegisterNames(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := NewPayloadRelay().Register(reg); err != nil {
		t.Fatal(err)
	}
	router := reg.Freeze()
	for _, name := range []string{"colong", "c", "colongplay", "cp"} {
		if _, ok := router.Lookup(name); !ok {
			t.Errorf("route %q not registered", name)
		}
	}
}

func TestPayloadRelayRequiresQuote(t *testing.T) {
	p := NewPayloadRelay()
	err := relayCommand(t, p, ingest.Envelope{ChatJID: relayGroup, SenderJID: userJID, Command: "colong"}, &relayCapture{})
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("want UsageError, got %v", err)
	}
	// A present quote without a retained payload gets the honest missing hint.
	env := ingest.Envelope{ChatJID: relayGroup, SenderJID: userJID, Command: "colong",
		Quoted: &ingest.QuotedMessage{}}
	err = relayCommand(t, p, env, &relayCapture{})
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "sebelum gua restart") {
		t.Fatalf("missing payload = %v, want missing hint", err)
	}
}

func TestPayloadRelayColongDMsThenPlaysOnce(t *testing.T) {
	p := NewPayloadRelay()
	m := &relayCapture{}
	if err := relayCommand(t, p, relayEnvelope("colong", "", userJID), m); err != nil {
		t.Fatal(err)
	}
	// DM to the exact sender JID, instruction to the current chat.
	if len(m.sent) != 1 || m.sentChat[0] != userJID {
		t.Fatalf("DM = %v / %v, want one send to %q", m.sentChat, m.sent, userJID)
	}
	if len(m.replies) != 1 || m.replyChat[0] != relayGroup {
		t.Fatalf("instruction = %v / %v, want one reply in %q", m.replyChat, m.replies, relayGroup)
	}
	dm := m.sent[0].GetConversation()
	if !strings.Contains(dm, "Exp.sendContent("+relayGroup+",") || !strings.Contains(dm, "halo") {
		t.Fatalf("DM payload = %q, want Exp.sendContent wrapper + protojson", dm)
	}
	match := regexp.MustCompile(`cp (\d{6})`).FindStringSubmatch(m.replies[0])
	if match == nil {
		t.Fatalf("instruction %q has no 6-digit code", m.replies[0])
	}
	code := match[1]

	// Replay to the current chat once.
	if err := relayCommand(t, p, relayEnvelope("cp", code, userJID), m); err != nil {
		t.Fatal(err)
	}
	if len(m.sent) != 2 || m.sentChat[1] != relayGroup {
		t.Fatalf("replay send = %v / %v, want current chat %q", m.sentChat, m.sent, relayGroup)
	}
	// Second replay fails.
	err := relayCommand(t, p, relayEnvelope("cp", code, userJID), m)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("second replay = %v, want UsageError", err)
	}
}

func TestPayloadRelayWrongSenderDoesNotConsume(t *testing.T) {
	p := NewPayloadRelay()
	code, err := p.remember(userJID, &waE2E.Message{Conversation: proto.String("halo")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.take(code, ownerJID); !errors.Is(err, errPayloadCodeNotOwner) {
		t.Fatalf("wrong sender take = %v, want not-owner", err)
	}
	if _, err := p.take(code, userJID); err != nil {
		t.Fatalf("owner take after wrong sender = %v, want success", err)
	}
}

func TestPayloadRelayExpiredCodeIsDeleted(t *testing.T) {
	p := NewPayloadRelay()
	code, err := p.remember(userJID, &waE2E.Message{Conversation: proto.String("halo")})
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.pending[code].exp = time.Now().Add(-time.Second)
	p.mu.Unlock()
	if _, err := p.take(code, userJID); !errors.Is(err, errPayloadCodeMissing) {
		t.Fatalf("expired take = %v, want missing", err)
	}
	p.mu.Lock()
	_, exists := p.pending[code]
	p.mu.Unlock()
	if exists {
		t.Fatal("expired entry was not deleted")
	}
}

func TestPayloadRelayCapEvictsOldest(t *testing.T) {
	p := NewPayloadRelay()
	first := ""
	for i := 0; i < payloadRelayMax; i++ {
		code, err := p.remember(userJID, &waE2E.Message{Conversation: proto.String("halo")})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = code
		}
	}
	if _, err := p.remember(userJID, &waE2E.Message{Conversation: proto.String("halo")}); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	_, exists := p.pending[first]
	size := len(p.pending)
	p.mu.Unlock()
	if exists {
		t.Fatal("oldest entry survived the cap")
	}
	if size != payloadRelayMax {
		t.Fatalf("pending size = %d, want %d", size, payloadRelayMax)
	}
}

func TestPayloadRelayDMFailureKeepsCode(t *testing.T) {
	p := NewPayloadRelay()
	m := &relayCapture{failSend: true}
	if err := relayCommand(t, p, relayEnvelope("colong", "", userJID), m); err == nil {
		t.Fatal("want DM failure")
	}
	// v1 keeps the entry after a DM failure so .cp can still retrieve it.
	p.mu.Lock()
	size := len(p.pending)
	p.mu.Unlock()
	if size != 1 {
		t.Fatalf("pending size = %d after DM failure, want 1", size)
	}
	if len(m.replies) != 1 {
		t.Fatalf("instruction count = %d, want 1", len(m.replies))
	}
}

func relayNormalizedEnvelope(t *testing.T, quoted *waE2E.Message) ingest.Envelope {
	t.Helper()
	chat := types.JID{User: "12025550123", Server: "g.us"}
	sender := types.JID{User: "628111111111", Server: types.DefaultUserServer}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(".colong"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      proto.String("QUOTED1"),
			Participant:   proto.String(sender.String()),
			QuotedMessage: quoted,
		},
	}}
	evt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsGroup: true},
			ID:            "TESTID1",
			PushName:      "tester",
			Timestamp:     time.Unix(1700000000, 0),
		},
		Message: msg,
	}
	env, decision, reason := ingest.Normalize(evt, ingest.NormalizeOptions{Prefixes: []string{"."}})
	if decision != ingest.DecisionNext {
		t.Fatalf("normalize = %v (%s), want next", decision, reason)
	}
	return env
}

func relayRevoke() *waE2E.Message {
	return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_REVOKE.Enum(),
		Key:  &waCommon.MessageKey{ID: proto.String("TARGET")},
	}}
}

func TestPayloadRelayRejectsForgedQuotedRevoke(t *testing.T) {
	env := relayNormalizedEnvelope(t, relayRevoke())
	p := NewPayloadRelay()
	m := &relayCapture{}
	err := relayCommand(t, p, env, m)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("forged quoted REVOKE = %v, want UsageError", err)
	}
	if len(m.sent) != 0 || len(m.replies) != 0 {
		t.Fatalf("forged REVOKE produced output: sent=%v replies=%v", m.sentChat, m.replies)
	}
	p.mu.Lock()
	size := len(p.pending)
	p.mu.Unlock()
	if size != 0 {
		t.Fatalf("forged REVOKE retained %d entries", size)
	}
}

func TestPayloadRelayPayloadValidation(t *testing.T) {
	wrap := func(inner *waE2E.Message) *waE2E.Message {
		return &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: inner}}
	}
	cases := []struct {
		name string
		msg  *waE2E.Message
		want bool
	}{
		{"direct_protocol", relayRevoke(), false},
		{"direct_reaction", &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("x")}}, false},
		{"wrapped_protocol", wrap(relayRevoke()), false},
		{"mixed_content_control", &waE2E.Message{Conversation: proto.String("hi"), ProtocolMessage: relayRevoke().GetProtocolMessage()}, false},
		{"mixed_wrapper_content", &waE2E.Message{Conversation: proto.String("hi"), ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}}}, false},
		{"metadata_only", &waE2E.Message{MessageContextInfo: &waE2E.MessageContextInfo{}}, false},
		{"unsupported_protocol_key", &waE2E.Message{SenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{}}, false},
		{"text", &waE2E.Message{Conversation: proto.String("hi")}, true},
		{"text_with_metadata", &waE2E.Message{Conversation: proto.String("hi"), MessageContextInfo: &waE2E.MessageContextInfo{}}, true},
		{"buttons", &waE2E.Message{ButtonsMessage: &waE2E.ButtonsMessage{ContentText: proto.String("pilih")}}, true},
		{"sticker", &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}, true},
		{"document", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileName: proto.String("a.pdf")}}, true},
		{"view_once_image", wrap(&waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}), true},
		{"view_once_document", wrap(&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}}), true},
		{"document_with_caption", &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}}}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := relayPayloadSupported(tc.msg); got != tc.want {
				t.Fatalf("relayPayloadSupported = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPayloadRelayRelaysOrdinaryControlFreePayloads(t *testing.T) {
	cases := []struct {
		name   string
		quoted *waE2E.Message
	}{
		{"buttons", &waE2E.Message{ButtonsMessage: &waE2E.ButtonsMessage{ContentText: proto.String("pilih")}}},
		{"sticker", &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}},
		{"document", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileName: proto.String("a.pdf")}}},
		{"view_once_document", &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileName: proto.String("vo.pdf")}}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := NewPayloadRelay()
			m := &relayCapture{}
			env := relayNormalizedEnvelope(t, tc.quoted)
			if err := relayCommand(t, p, env, m); err != nil {
				t.Fatalf("colong = %v", err)
			}
			p.mu.Lock()
			size := len(p.pending)
			p.mu.Unlock()
			if size != 1 {
				t.Fatalf("retained = %d, want 1", size)
			}
			if len(m.sent) != 1 || m.sentChat[0] != env.SenderJID {
				t.Fatalf("DM = %v, want one send to %q", m.sentChat, env.SenderJID)
			}
			if len(m.replies) != 1 {
				t.Fatalf("instruction = %d, want 1", len(m.replies))
			}
		})
	}
}

func TestPayloadRelayPlayRejectsRetainedControl(t *testing.T) {
	p := NewPayloadRelay()
	code, err := p.remember(userJID, relayRevoke())
	if err != nil {
		t.Fatal(err)
	}
	m := &relayCapture{}
	err = relayCommand(t, p, relayEnvelope("cp", code, userJID), m)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("control replay = %v, want UsageError", err)
	}
	if len(m.sent) != 0 {
		t.Fatalf("control replay sent %d messages", len(m.sent))
	}
}
