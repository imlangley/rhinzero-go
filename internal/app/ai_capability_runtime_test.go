package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func capabilityRuntimeRouter(t *testing.T) *dispatch.Router {
	t.Helper()
	reg := dispatch.NewRegistry()
	handler := func(context.Context, *dispatch.CommandContext) error { return nil }
	specs := []dispatch.RouteSpec{
		{Name: "menu", Aliases: []string{"help"}, Category: "umum", Description: "Daftar semua perintah", Handler: handler},
		{Name: "s", Aliases: []string{"stiker"}, Category: "maker", Description: "Sticker dari media", Handler: handler},
		{Name: "soundsticker", Aliases: []string{"ss", "sa", "stikeraudio"}, Category: "maker", Description: "Sticker animasi bersuara dari video (maks 10 detik)", Handler: handler},
		{Name: "set", Category: "owner", OwnerOnly: true, Description: "Pengaturan owner", Handler: handler},
	}
	for _, spec := range specs {
		if err := reg.Register(spec); err != nil {
			t.Fatalf("register %s: %v", spec.Name, err)
		}
	}
	return reg.Freeze()
}

// TestCapabilityGuideQuotedTextIsRelevanceOnly proves the quoted bubble can
// point the index at a topic (menu) but can never widen access: the quoted
// "set" text does not surface an owner-only route to a non-owner.
func TestCapabilityGuideQuotedTextIsRelevanceOnly(t *testing.T) {
	router := capabilityRuntimeRouter(t)
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{Router: router}}}
	env := ingest.Envelope{
		ChatJID: "6281111111111@s.whatsapp.net", SenderJID: "6281111111111@s.whatsapp.net",
		Prefix: ".", RawText: "bukain dong aw",
		Quoted: &ingest.QuotedMessage{Text: "mau lihat menu bot? coba set owner juga"},
	}
	turn := pel.TurnContext{UserText: "bukain dong aw", Access: &composer.AccessInput{}}
	guide := a.aiCapabilityGuide(a.pending, env, turn)
	if !strings.Contains(guide, ".menu") {
		t.Fatalf("quoted menu offer did not surface .menu:\n%s", guide)
	}
	if capabilityGuideHas(guide, ".", "set") {
		t.Fatalf("quoted text widened access to .set:\n%s", guide)
	}
}

// TestAITurnContextRebuildsCapabilityGuide proves a caller-supplied guide is
// cleared and rebuilt only from the matched envelope.
func TestAITurnContextRebuildsCapabilityGuide(t *testing.T) {
	router := capabilityRuntimeRouter(t)
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{Router: router}}}
	const chat, sender = "6281111111111@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	env := ingest.Envelope{ChatJID: chat, SenderJID: sender, RawText: "command apa buat stiker audio"}
	req := pel.TurnRequest{ChatJID: chat, SenderJID: sender, Turn: pel.TurnContext{CapabilityGuide: "FORGED"}}
	turn, err := a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil {
		t.Fatalf("aiTurnContext: %v", err)
	}
	if strings.Contains(turn.CapabilityGuide, "FORGED") {
		t.Fatal("caller-supplied capability guide survived")
	}
	for _, want := range []string{".soundsticker", ".stikeraudio"} {
		if !strings.Contains(turn.CapabilityGuide, want) {
			t.Errorf("rebuilt guide missing %q:\n%s", want, turn.CapabilityGuide)
		}
	}

	// A mismatched envelope must leave the guide cleared, not rebuilt.
	req.ChatJID = "6282222222222@s.whatsapp.net"
	turn, err = a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil {
		t.Fatalf("aiTurnContext mismatch: %v", err)
	}
	if turn.CapabilityGuide != "" {
		t.Fatalf("mismatched envelope kept a guide: %q", turn.CapabilityGuide)
	}
}

// TestAIHowToQuestionAnswersFromCapabilitiesWithoutExecuting proves a how-to
// question reaches the provider with the registered-feature index in the system
// prompt, gets a plain text answer, and executes no nested media action.
func TestAIHowToQuestionAnswersFromCapabilitiesWithoutExecuting(t *testing.T) {
	a, replies, media, _ := outputRuntimeApp(t)
	const answer = "buat stiker suara: reply video lalu ketik .soundsticker (maks 10 detik)"
	p := wirePassive(t, a, answer, false)
	bridgeDispatch(t, a, dmEvent("howto-sticker-audio", passiveUser, passiveUser, "command apa buat stiker audio"))

	if len(p.reqs) != 1 {
		t.Fatalf("provider completions = %d, want 1", len(p.reqs))
	}
	sys := capabilitySystemPrompt(p.reqs[0])
	for _, want := range []string{"[BOT CAPABILITIES", ".soundsticker", ".stikeraudio", "maks 10 detik"} {
		if !strings.Contains(sys, want) {
			t.Errorf("provider prompt missing capability %q", want)
		}
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], ".soundsticker") {
		t.Fatalf("reply = %q, want the plain how-to answer", replies.texts)
	}
	if got := media.count(func(m *bridgeMedia) int {
		return m.images + m.stickers + m.videos + m.audios + m.docs + m.sounds
	}); got != 0 {
		t.Fatalf("how-to turn sent %d media outputs, want 0", got)
	}
}

// TestAIQuotedMenuOfferExecutesActionMenuOnce proves a quoted bot menu offer
// plus an affirmative reply accepts action_menu{} once and emits exactly one
// native interactive menu (never text plus a second bubble).
func TestAIQuotedMenuOfferExecutesActionMenuOnce(t *testing.T) {
	a, replies, _, sender := outputRuntimeApp(t)
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_menu", `{}`))
	evt := capabilityQuotedEvent("menu-offer-1", passiveUser, passiveUser,
		"bukain dong aw", "Mau lihat menu bot? balas iya")
	bridgeDispatch(t, a, evt)

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_menu") {
		t.Fatalf("menu action not offered: reqs=%d", len(p.reqs))
	}
	if sys := capabilitySystemPrompt(p.reqs[0]); !strings.Contains(sys, ".menu") {
		t.Errorf("quoted menu offer did not reach the capability index")
	}
	if len(sender.sent) != 1 {
		t.Fatalf("interactive sends = %d, want exactly one", len(sender.sent))
	}
	if len(replies.texts) != 0 {
		t.Fatalf("menu emitted extra text: %q", replies.texts)
	}
	leaf, _ := ingest.UnwrapMessage(sender.sent[0])
	if leaf.GetInteractiveMessage() == nil {
		t.Fatal("menu deliverable is not a native interactive message")
	}
}

func capabilitySystemPrompt(req ai.ChatRequest) string {
	var b strings.Builder
	for _, m := range req.Messages {
		if m.Role == ai.RoleSystem {
			b.WriteString(m.Text)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func capabilityQuotedEvent(id, chat, sender, text, quoted string) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(sender)
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID},
			ID:            id, PushName: "tester", Timestamp: time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(text),
			ContextInfo: &waE2E.ContextInfo{
				StanzaID:      proto.String("bot-offer-" + id),
				Participant:   proto.String("999000@s.whatsapp.net"),
				QuotedMessage: &waE2E.Message{Conversation: proto.String(quoted)},
			},
		}},
	}
}
