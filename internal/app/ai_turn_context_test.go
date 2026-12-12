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
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestReplyToBotResultShowsActualToolRequesterAndCurrentSpeaker(t *testing.T) {
	a, _ := e2eApp(t)
	p := &offlineCaptureProvider{reply: "yang minta hasilnya A, lu cuma reply ke bot"}
	wireOfflineProvider(t, a, p)
	a.pending.cmdDeps.BotJID = a.Env.WAPhoneNumber + "@s.whatsapp.net"
	const chat = "120363021212121277@g.us"
	const requester = "6281111111111@s.whatsapp.net"
	const reactor = "6282222222222@s.whatsapp.net"
	if err := a.Store.SetGroupFeature(context.Background(), chat, func(f *store.GroupFeatures) { enabled := true; f.AIInteractive = &enabled }); err != nil {
		t.Fatal(err)
	}
	for _, action := range []store.BotAction{
		{ChatJID: chat, MessageID: "bot-result-a", RequesterJID: requester, Command: "download", Kind: "video"},
		{ChatJID: chat, MessageID: "bot-result-b", RequesterJID: reactor, Command: "sticker", Kind: "sticker"},
		{ChatJID: chat, MessageID: "bot-result-other", RequesterJID: requester, Command: "imageedit", Kind: "image"},
	} {
		if err := a.Store.AppendBotAction(context.Background(), action); err != nil {
			t.Fatal(err)
		}
	}
	group, _ := types.ParseJID(chat)
	sender, _ := types.ParseJID(reactor)
	quoted := &waE2E.Message{Conversation: proto.String("hasil dari bot")}
	evt := &events.Message{Info: types.MessageInfo{
		MessageSource: types.MessageSource{Chat: group, Sender: sender, IsGroup: true},
		ID:            "reply-to-result", PushName: "Reactor", Timestamp: time.Now(),
	}, Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String(".rhin ini yang mana punya gua? jelasin detailnya"),
		ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("bot-result-a"), Participant: proto.String(a.pending.cmdDeps.BotJID), QuotedMessage: quoted},
	}}}
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("reply AI dispatch=%v", got)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("provider calls=%d", len(p.reqs))
	}
	var system strings.Builder
	for _, msg := range p.reqs[0].Messages {
		if msg.Role == ai.RoleSystem {
			system.WriteString(msg.Text)
		}
	}
	for _, want := range []string{"BOT/YOU", "Confirmed quoted bot result", `requester="` + requester + `"`, `command="download"`, `kind="video"`, "do not credit the reacting speaker", "[RECENT BOT ACTIONS]", `requester="` + reactor + `"`, "[CURRENT SPEAKER]", reactor} {
		if !strings.Contains(system.String(), want) {
			t.Errorf("provider prompt missing %q:\n%s", want, system.String())
		}
	}
	if strings.Contains(system.String(), `command="imageedit"`) {
		t.Fatal("another requester’s action leaked into current requester’s recent-action list")
	}
}

func TestAITurnActionsWithoutQuoteAreRequesterScoped(t *testing.T) {
	db := newBotActionStore(t)
	const chat, requester = "group@g.us", "requester@lid"
	ctx := context.Background()
	for _, action := range []store.BotAction{
		{ChatJID: chat, MessageID: "mine", RequesterJID: requester, Command: "sticker", Kind: "sticker"},
		{ChatJID: chat, MessageID: "other", RequesterJID: "other@lid", Command: "download", Kind: "video"},
		{ChatJID: "other@g.us", MessageID: "mine", RequesterJID: requester, Command: "imageedit", Kind: "image"},
	} {
		if err := db.AppendBotAction(ctx, action); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{Store: db, pending: &pendingWiring{cmdDeps: &commands.Deps{BotJID: "bot@lid"}}}
	env := ingest.Envelope{ChatJID: chat, SenderJID: requester, IsGroup: true}
	req := pel.TurnRequest{ChatJID: chat, SenderJID: requester, ToolContext: ai.ToolContext{IsGroup: true}}
	turn, err := a.aiTurnContext(dispatch.WithReplyEnvelope(ctx, env), req)
	if err != nil || len(turn.Actions) != 1 || turn.Actions[0].MessageID != "mine" || turn.Quoted != nil {
		t.Fatalf("no-quote action scope: actions=%v quoted=%v err=%v", turn.Actions, turn.Quoted, err)
	}
	env.Quoted = &ingest.QuotedMessage{Participant: "other@lid", StanzaID: "mine", Text: "copied output"}
	req.Turn.Quoted = &pel.QuotedContext{IsBot: true, Action: &composer.BotActionInput{Command: "fabricated"}}
	turn, err = a.aiTurnContext(dispatch.WithReplyEnvelope(ctx, env), req)
	if err != nil || turn.Quoted.IsBot || turn.Quoted.Action != nil || turn.Quoted.StanzaID != "mine" {
		t.Fatalf("non-bot quote acquired output provenance: quoted=%v err=%v", turn.Quoted, err)
	}
}

func TestAITurnResultRefsAreRequesterScopedAndQuoted(t *testing.T) {
	db := newBotActionStore(t)
	ctx := context.Background()
	const chat, requester, reactor = "group@g.us", "requester@lid", "reactor@lid"
	for _, ref := range []store.ResultRef{
		{ChatJID: chat, RequesterJID: requester, MessageID: "bot-ref", Command: "gis",
			Kind: "image", ItemOrdinal: 2, Summary: "kucing oren", SourceURL: "https://example.com/2"},
		{ChatJID: chat, RequesterJID: reactor, MessageID: "bot-other", Command: "gis",
			Kind: "image", ItemOrdinal: 1, Summary: "hasil reactor"},
		{ChatJID: "other@g.us", RequesterJID: requester, MessageID: "bot-foreign", Command: "gis",
			Kind: "image", ItemOrdinal: 1, Summary: "chat lain"},
	} {
		if err := db.AppendResultRef(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AppendBotAction(ctx, store.BotAction{ChatJID: chat, MessageID: "bot-ref",
		RequesterJID: requester, Command: "gis", Kind: "image"}); err != nil {
		t.Fatal(err)
	}

	a := &App{Store: db, pending: &pendingWiring{cmdDeps: &commands.Deps{BotJID: "bot@lid"}}}
	env := ingest.Envelope{ChatJID: chat, SenderJID: requester, IsGroup: true}
	req := pel.TurnRequest{ChatJID: chat, SenderJID: requester, ToolContext: ai.ToolContext{IsGroup: true}}
	turn, err := a.aiTurnContext(dispatch.WithReplyEnvelope(ctx, env), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(turn.Results) != 1 || turn.Results[0].ItemOrdinal != 2 || turn.Results[0].Summary != "kucing oren" {
		t.Fatalf("requester results = %+v, want only their own item 2", turn.Results)
	}

	env.Quoted = &ingest.QuotedMessage{Participant: "bot@lid", StanzaID: "bot-ref", Text: "hasil bot"}
	turn, err = a.aiTurnContext(dispatch.WithReplyEnvelope(ctx, env), req)
	if err != nil || turn.Quoted == nil {
		t.Fatalf("quote turn: quoted=%v err=%v", turn.Quoted, err)
	}
	if turn.Quoted.Result == nil || turn.Quoted.Result.ItemOrdinal != 2 || turn.Quoted.Result.Summary != "kucing oren" {
		t.Fatalf("own quoted result = %+v, want the stored summary", turn.Quoted.Result)
	}
	if turn.Quoted.Action == nil || turn.Quoted.Action.RequesterJID != requester {
		t.Fatalf("quoted action = %+v, want the real requester", turn.Quoted.Action)
	}

	// A reactor quoting someone else's result keeps the requester attribution
	// but never receives the richer summary.
	reactorEnv := env
	reactorEnv.SenderJID = reactor
	reactorReq := req
	reactorReq.SenderJID = reactor
	turn, err = a.aiTurnContext(dispatch.WithReplyEnvelope(ctx, reactorEnv), reactorReq)
	if err != nil || turn.Quoted == nil {
		t.Fatalf("reactor quote: quoted=%v err=%v", turn.Quoted, err)
	}
	if turn.Quoted.Result != nil {
		t.Fatalf("reactor received another requester's summary: %+v", turn.Quoted.Result)
	}
	if turn.Quoted.Action == nil || turn.Quoted.Action.RequesterJID != requester {
		t.Fatalf("reactor lost the requester attribution: %+v", turn.Quoted.Action)
	}
	if len(turn.Results) != 1 || turn.Results[0].Summary != "hasil reactor" {
		t.Fatalf("reactor recent results = %+v, want only their own", turn.Results)
	}
}

type aiContextGroupLister struct {
	commands.GroupLister
	info commands.GroupDetail
	err  error
}

func (l aiContextGroupLister) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	return l.info, l.err
}

// TestAITurnMentionedJIDsComeOnlyFromMatchedStanza proves the profile-photo
// authorization list is rebuilt from the current matched frame only: a stale or
// foreign envelope grants nothing, and caller-supplied values are cleared.
func TestAITurnMentionedJIDsComeOnlyFromMatchedStanza(t *testing.T) {
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{BotJID: "bot@lid"}}}
	const chat = "mention-group@g.us"
	env := ingest.Envelope{
		ChatJID: chat, SenderJID: "sender@lid", IsGroup: true,
		MentionedJIDs: []string{"6281234567890:4@s.whatsapp.net", "999@lid", ""},
	}
	req := pel.TurnRequest{
		ChatJID: chat, SenderJID: env.SenderJID,
		ToolContext: ai.ToolContext{IsGroup: true, MentionedJIDs: []string{"caller-supplied@lid"}},
	}
	turn, err := a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(turn.MentionedJIDs) != 2 || turn.MentionedJIDs[0] != "6281234567890@s.whatsapp.net" || turn.MentionedJIDs[1] != "999@lid" {
		t.Fatalf("mentioned = %v, want the device-stripped stanza list", turn.MentionedJIDs)
	}

	foreign := env
	foreign.ChatJID = "other@g.us"
	turn, err = a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), foreign), req)
	if err != nil || len(turn.MentionedJIDs) != 0 {
		t.Fatalf("foreign stanza granted mentions: %v err=%v", turn.MentionedJIDs, err)
	}
}

func TestAITurnAccessRequiresMatchingTrustedGroup(t *testing.T) {
	const chat = "context-group@g.us"
	env := ingest.Envelope{ChatJID: chat, SenderJID: "speaker@lid", IsGroup: true}
	req := pel.TurnRequest{ChatJID: chat, SenderJID: env.SenderJID, ToolContext: ai.ToolContext{IsGroup: true}}
	for _, tc := range []struct {
		name, group string
		want        bool
	}{
		{"current group", chat, true}, {"wrong group", "other@g.us", false}, {"missing group", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: aiContextGroupLister{
				info: commands.GroupDetail{JID: tc.group, IsUserAdmin: true, IsBotAdmin: true},
			}}}}
			turn, err := a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
			if err != nil || turn.Access == nil || turn.Access.AdminKnown != tc.want || turn.Access.IsAdmin != tc.want || turn.Access.IsBotAdmin != tc.want || turn.Access.IsOwner {
				t.Fatalf("access=%+v err=%v", turn.Access, err)
			}
		})
	}
}

func TestReplyToLIDOwnedBotMessagePreservesNamespace(t *testing.T) {
	a, _ := e2eApp(t)
	p := &offlineCaptureProvider{reply: "aku yang kirim sebelumnya"}
	wireOfflineProvider(t, a, p)
	a.pending.botLID = "999000@lid"
	const chat = "120363021212121278@g.us"
	const sender = "6282222222222@s.whatsapp.net"
	group, _ := types.ParseJID(chat)
	from, _ := types.ParseJID(sender)
	evt := &events.Message{Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: group, Sender: from, IsGroup: true}, ID: "reply-lid", PushName: "Reactor", Timestamp: time.Now()},
		Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(".rhin jawab ini"), ContextInfo: &waE2E.ContextInfo{
			StanzaID: proto.String("bot-lid-message"), Participant: proto.String(a.pending.botLID), QuotedMessage: &waE2E.Message{Conversation: proto.String("oi")},
		}}}}
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("LID quote dispatch=%v", got)
	}
	if len(p.reqs) != 1 || !strings.Contains(p.reqs[0].Messages[0].Text, "BOT/YOU") {
		t.Fatal("opaque bot LID quote was not recognized as bot-owned")
	}
}
