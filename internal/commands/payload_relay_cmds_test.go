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
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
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
	// A present quote without a stored payload gets the v1 missing-store hint.
	env := ingest.Envelope{ChatJID: relayGroup, SenderJID: userJID, Command: "colong",
		Quoted: &ingest.QuotedMessage{}}
	err = relayCommand(t, p, env, &relayCapture{})
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "store") {
		t.Fatalf("missing payload = %v, want store hint", err)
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
