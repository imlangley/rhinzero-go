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
	"github.com/imlangley/rhinzero-go/internal/config"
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
	for _, want := range []string{"[BOT CAPABILITIES", ".soundsticker", ".stikeraudio", "maksimal 10 detik",
		"do or offer it directly", "If none is offered", "Only tools listed this turn are callable"} {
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

// TestCapabilityGuideRuntimeNoPrefixConfig proves explicit empty prefixes use
// bare names while nil prefixes keep the "." default.
func TestCapabilityGuideRuntimeNoPrefixConfig(t *testing.T) {
	router := capabilityRuntimeRouter(t)
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{Router: router}}}
	env := ingest.Envelope{ChatJID: "6281111111111@s.whatsapp.net", SenderJID: "6281111111111@s.whatsapp.net", RawText: "help"}
	turn := pel.TurnContext{UserText: "help", Access: &composer.AccessInput{}}

	a.ConfigMgr = config.NewManager("", &config.FileConfig{Cfg: config.RuntimeCfg{Prefixes: []string{}}})
	guide := a.aiCapabilityGuide(a.pending, env, turn)
	if !strings.Contains(guide, "Tanpa prefix") || !capabilityGuideHas(guide, "", "menu") || capabilityGuideHas(guide, ".", "menu") {
		t.Fatalf("no-prefix config guide wrong:\n%s", guide)
	}

	a.ConfigMgr = config.NewManager("", &config.FileConfig{Cfg: config.RuntimeCfg{}})
	guide = a.aiCapabilityGuide(a.pending, env, turn)
	if !capabilityGuideHas(guide, ".", "menu") {
		t.Fatalf("nil-prefix config lost '.' default:\n%s", guide)
	}
}

// TestCapabilityGuideLiveRouterTutorialsAndCoverage drives the real booted
// router: every permitted visible command and category is in the full index,
// every alias retrieves its real tutorial (including later aliases past the
// display cap), hidden routes stay hidden, and live how-to queries surface the
// actual usage metadata from the router/action manifest.
func TestCapabilityGuideLiveRouterTutorialsAndCoverage(t *testing.T) {
	a, _ := e2eApp(t)
	routes := a.Router.Routes()
	accs := []capabilityAccess{
		{isOwner: true},
		{isOwner: true, isGroup: true, adminKnown: true, isAdmin: true, isBotAdmin: true},
	}
	checked := map[string]bool{}
	for _, acc := range accs {
		guide := buildCapabilityGuide(routes, ".", "", acc)
		if len(guide) > capabilityGuideBudget {
			t.Fatalf("live guide = %d chars, budget %d", len(guide), capabilityGuideBudget)
		}
		if !strings.Contains(guide, "Indeks fitur terdaftar") {
			t.Fatalf("live guide lost full-name index:\n%s", guide)
		}
		for _, r := range routes {
			if !capabilityAllowed(r.Spec, acc) {
				if r.Spec.Hidden && capabilityGuideHas(guide, ".", r.Spec.Name) {
					t.Errorf("hidden route .%s leaked into live guide", r.Spec.Name)
				}
				continue
			}
			checked[r.Spec.Name] = true
			if !capabilityGuideHas(guide, ".", r.Spec.Name) {
				t.Errorf("live guide missing permitted command .%s", r.Spec.Name)
			}
			if cat := capabilityCategory(r.Spec); !strings.Contains(guide, cat) {
				t.Errorf("live guide missing category %q for .%s", cat, r.Spec.Name)
			}
			for _, rawAlias := range r.Spec.Aliases {
				alias := strings.ToLower(strings.TrimSpace(rawAlias))
				if alias == "" {
					continue
				}
				got := buildCapabilityGuide(routes, ".", alias, acc)
				relevant, _, ok := strings.Cut(got, "Indeks fitur terdaftar")
				if !ok {
					t.Fatalf("alias %q of .%s lost full index", alias, r.Spec.Name)
				}
				display := capabilityClean(alias, 32)
				if !capabilityGuideHas(relevant, ".", r.Spec.Name) || !capabilityGuideHas(relevant, ".", display) {
					t.Errorf("alias %q of .%s missing from relevant tutorial:\n%s", alias, r.Spec.Name, relevant)
				}
				if desc := capabilityClean(r.Spec.Description, 140); desc != "" && !strings.Contains(relevant, desc) {
					t.Errorf("alias %q of .%s lost description %q:\n%s", alias, r.Spec.Name, desc, relevant)
				}
			}
		}
	}
	for _, want := range []string{"soundsticker", "remind", "cuaca", "cektiktok", "menu", "kbbi"} {
		if !checked[want] {
			t.Errorf("live router coverage never checked expected command %q", want)
		}
	}

	plain := capabilityAccess{}
	examples := []struct {
		query string
		want  []string
	}{
		{"bikin audiosticker dari video", []string{".soundsticker", ".audiosticker", "maksimal 10 detik"}},
		{"cara remind 1m minum obat", []string{".remind", "Buat dan atur pengingat", ".remind 1m tes"}},
		{"cuaca Yogyakarta", []string{".cuaca", "Prakiraan cuaca", ".cuaca <kota atau kabupaten>", ".cuaca Yogyakarta"}},
		{"stalk tiktok", []string{".cektiktok", "Cek profil publik TikTok", ".cektiktok <username>"}},
		{"cekmlbb", []string{".cekmlbb", ".cekmlbb <id> <server>"}},
		{"help", []string{".menu", ".help", "Buka menu utama"}},
	}
	for _, tc := range examples {
		guide := buildCapabilityGuide(routes, ".", tc.query, plain)
		relevant, _, ok := strings.Cut(guide, "Indeks fitur terdaftar")
		if !ok || !strings.Contains(relevant, "Fitur paling relevan") {
			t.Fatalf("query %q produced no relevant tutorial:\n%s", tc.query, guide)
		}
		// The relevant usage must never cost the full-name index.
		if !strings.Contains(guide, "Indeks fitur terdaftar (nama):") && !strings.Contains(guide, "Indeks fitur terdaftar:") {
			t.Errorf("query %q lost full-name index:\n%s", tc.query, guide)
		}
		for _, want := range tc.want {
			if !strings.Contains(relevant, want) {
				t.Errorf("query %q missing %q:\n%s", tc.query, want, relevant)
			}
		}
	}
	for _, name := range []string{"cuaca", "remind"} {
		route, ok := a.Router.Lookup(name)
		if !ok || len(route.Spec.Usage) == 0 {
			t.Fatalf("live route %s missing registered usage metadata", name)
		}
		guide := buildCapabilityGuide(routes, ".", name, plain)
		usage := capabilityUsage(route.Spec.Usage, ".")
		if usage == "" || !strings.Contains(guide, usage) {
			t.Errorf("%s tutorial missing registered usage %q:\n%s", name, usage, guide)
		}
		if strings.Contains(guide, "Kategori fitur:") {
			t.Errorf("%s tutorial degraded to category counts:\n%s", name, guide)
		}
	}

	overview := buildCapabilityGuide(routes, ".", "apa yang bisa bot lakukan", plain)
	if strings.Contains(overview, "Fitur paling relevan") {
		t.Errorf("overview query invented relevance:\n%s", overview)
	}
	if !capabilityGuideHas(overview, ".", "soundsticker") || !capabilityGuideHas(overview, ".", "cuaca") {
		t.Errorf("overview query dropped full index:\n%s", overview)
	}
}
