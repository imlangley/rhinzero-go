package app

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestGroupDetailFromInfoMapsEphemeralAndApproval(t *testing.T) {
	const group = "120363000000000111@g.us"
	bot := types.NewJID("62999", types.DefaultUserServer)
	viewer := types.NewJID("62811", types.DefaultUserServer)
	gi := &types.GroupInfo{
		JID:              types.NewJID("120363000000000111", types.GroupServer),
		OwnerJID:         viewer,
		GroupName:        types.GroupName{Name: "Keluarga"},
		GroupTopic:       types.GroupTopic{Topic: "topik"},
		GroupCreated:     time.Date(2026, 11, 20, 3, 4, 5, 0, time.UTC),
		ParticipantCount: 3,
		GroupAnnounce:    types.GroupAnnounce{IsAnnounce: true},
		GroupLocked:      types.GroupLocked{IsLocked: true},
		GroupEphemeral:   types.GroupEphemeral{IsEphemeral: true, DisappearingTimer: 86400},
		GroupMembershipApprovalMode: types.GroupMembershipApprovalMode{
			IsJoinApprovalRequired: true,
		},
		Participants: []types.GroupParticipant{
			{JID: bot, IsAdmin: true},
			{JID: viewer, IsSuperAdmin: true},
		},
	}
	got := groupDetailFromInfo(gi, bot.String(), viewer.String())
	if got.JID != group || got.Subject != "Keluarga" || got.Topic != "topik" ||
		got.EphemeralSeconds != 86400 || !got.JoinApproval ||
		!got.Announce || !got.Locked || !got.IsBotAdmin || !got.IsUserAdmin ||
		got.Size != 3 || len(got.Admins) != 2 {
		t.Fatalf("mapping = %+v", got)
	}

	off := groupDetailFromInfo(&types.GroupInfo{
		JID:            types.NewJID("120363000000000111", types.GroupServer),
		GroupEphemeral: types.GroupEphemeral{DisappearingTimer: 0},
	}, "", "")
	if off.EphemeralSeconds != 0 || off.JoinApproval || off.IsBotAdmin || off.IsUserAdmin {
		t.Fatalf("off mapping invented state: %+v", off)
	}
	if zero := groupDetailFromInfo(nil, "", ""); zero.JID != "" || zero.EphemeralSeconds != 0 || zero.JoinApproval || len(zero.Admins) != 0 {
		t.Fatalf("nil info must map to zero detail: %+v", zero)
	}
}

func TestAIGroupInfoBackendMapsEphemeralAndApproval(t *testing.T) {
	a := &App{}
	deps := &commands.Deps{GroupLister: fakeToolGroupLister{
		info: commands.GroupDetail{
			JID: toolContextGroup, Size: 3, Admins: []string{"62811@s.whatsapp.net"},
			EphemeralSeconds: 86400, JoinApproval: true,
		},
		members: []string{"62811@s.whatsapp.net", "62812@lid"},
	}}
	info, err := a.aiGroupInfoBackend(context.Background(), deps, toolContextGroup, "62811@s.whatsapp.net")
	if err != nil || info.EphemeralH != 24 || !info.JoinApproval {
		t.Fatalf("enabled mapping = %+v err=%v", info, err)
	}

	deps.GroupLister = fakeToolGroupLister{
		info:    commands.GroupDetail{JID: toolContextGroup, Size: 1},
		members: []string{"62811@s.whatsapp.net"},
	}
	info, err = a.aiGroupInfoBackend(context.Background(), deps, toolContextGroup, "62811@s.whatsapp.net")
	if err != nil || info.EphemeralH != 0 || info.JoinApproval {
		t.Fatalf("off mapping = %+v err=%v", info, err)
	}
}

type countingGroupLister struct {
	commands.GroupLister
	info  commands.GroupDetail
	calls int
}

func (l *countingGroupLister) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	l.calls++
	return l.info, nil
}

func TestAITurnGroupFactsUseSingleSameChatRead(t *testing.T) {
	const chat = "120363000000000112@g.us"
	const speaker = "62811@s.whatsapp.net"
	env := ingest.Envelope{ChatJID: chat, SenderJID: speaker, IsGroup: true}
	req := pel.TurnRequest{ChatJID: chat, SenderJID: speaker, ToolContext: ai.ToolContext{IsGroup: true}}
	lister := &countingGroupLister{info: commands.GroupDetail{
		JID: chat, Subject: "Keluarga", Topic: "topik", Size: 7, Announce: true, Locked: true,
		IsBotAdmin: true, EphemeralSeconds: 86400, JoinApproval: true,
		Admins: []string{"62811@s.whatsapp.net", "62812@lid"},
	}}
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: lister}}}
	turn, err := a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil {
		t.Fatalf("turn context: %v", err)
	}
	if lister.calls != 1 {
		t.Fatalf("group info reads = %d, want 1 reused read", lister.calls)
	}
	if turn.GroupFacts == nil || turn.GroupFacts.ChatJID != chat || turn.GroupFacts.Subject != "Keluarga" ||
		turn.GroupFacts.Description != "topik" || turn.GroupFacts.MemberCount != 7 ||
		turn.GroupFacts.AdminCount != 2 || turn.GroupFacts.EphemeralSeconds != 86400 ||
		!turn.GroupFacts.BotAdmin {
		t.Fatalf("group facts = %+v", turn.GroupFacts)
	}
	if turn.Access == nil || !turn.Access.AdminKnown || !turn.Access.IsBotAdmin {
		t.Fatalf("access = %+v", turn.Access)
	}
	msgs, err := composer.Compose(composer.ComposeInput{Path: ai.PathDirectDefault, GroupFacts: turn.GroupFacts})
	if err != nil {
		t.Fatalf("compose group prompt: %v", err)
	}
	if !strings.Contains(msgs[0].Text, "[GROUP]") || !strings.Contains(msgs[0].Text, "Keluarga") {
		t.Fatalf("group facts did not reach the prompt:\n%s", msgs[0].Text)
	}

	// Wrong chat: no facts, no access, never a false OFF state.
	lister.info = commands.GroupDetail{JID: "other@g.us", EphemeralSeconds: 0}
	turn, err = a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil || turn.GroupFacts != nil || turn.Access.AdminKnown {
		t.Fatalf("wrong chat facts=%+v access=%+v err=%v", turn.GroupFacts, turn.Access, err)
	}

	// Missing source: no facts.
	a.pending.cmdDeps.GroupLister = nil
	turn, err = a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil || turn.GroupFacts != nil {
		t.Fatalf("missing source facts=%+v err=%v", turn.GroupFacts, err)
	}
}

func TestAITurnClearsCallerGroupMetadataBeforeEnvelopeMatch(t *testing.T) {
	const chat = "120363000000000113@g.us"
	req := pel.TurnRequest{ChatJID: chat, SenderJID: "62811@s.whatsapp.net", ToolContext: ai.ToolContext{IsGroup: true},
		Turn: pel.TurnContext{
			GroupFacts: &composer.GroupFactsInput{ChatJID: "stale@g.us"},
			Mentioned:  []composer.MentionedUserInput{{JID: "62811@s.whatsapp.net", Name: "stale"}},
		}}
	env := ingest.Envelope{ChatJID: "other@g.us", SenderJID: req.SenderJID, IsGroup: true}
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{}}}
	turn, err := a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil {
		t.Fatalf("turn context: %v", err)
	}
	if turn.GroupFacts != nil || len(turn.Mentioned) != 0 {
		t.Fatalf("stale caller metadata survived: facts=%+v mentioned=%+v", turn.GroupFacts, turn.Mentioned)
	}
}

func TestAIMentionedUsersAuthoritativeNamespacesAndCap(t *testing.T) {
	const chat = "120363000000000114@g.us"
	const sender = "62811@s.whatsapp.net"
	const botPN, botLID = "62999@s.whatsapp.net", "999@lid"
	db := newBotActionStore(t)
	if _, err := db.GetOrCreateProfile(context.Background(), "62813@s.whatsapp.net", "Andi"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	wiring := &pendingWiring{cmdDeps: &commands.Deps{BotJID: botPN}, botLID: botLID}
	wiring.aiGroup.remember(ingest.Envelope{ChatJID: chat, SenderJID: "62812@lid", PushName: "Siti", MessageID: "prev", IsGroup: true, RawText: "halo"}, time.Now())

	mentions := []string{
		botPN, botLID, "123@g.us",
		"62811:4@s.whatsapp.net", "62811@s.whatsapp.net", // dedupe to one
		"62811@lid",            // distinct namespace from the PN above
		"62812@lid",            // same-chat recent name
		"62813@s.whatsapp.net", // exact profile name
		"62814@s.whatsapp.net", // unknown stays bare
		"111@lid",              // sender's own LID form uses the env pushname
	}
	for i := 0; i < 10; i++ {
		mentions = append(mentions, fmt.Sprintf("6289%d@s.whatsapp.net", i))
	}
	env := ingest.Envelope{ChatJID: chat, SenderJID: sender, SenderLID: "111@lid", PushName: "Budi",
		IsGroup: true, MentionedJIDs: mentions}
	req := pel.TurnRequest{ChatJID: chat, SenderJID: sender, ToolContext: ai.ToolContext{IsGroup: true}}
	a := &App{Store: db, pending: wiring}
	turn, err := a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil {
		t.Fatalf("turn context: %v", err)
	}
	if len(turn.Mentioned) != aiMentionedMax {
		t.Fatalf("mention cap = %d, want %d", len(turn.Mentioned), aiMentionedMax)
	}
	byJID := make(map[string]string, len(turn.Mentioned))
	for _, m := range turn.Mentioned {
		byJID[m.JID] = m.Name
	}
	for _, skipped := range []string{botPN, botLID, "123@g.us"} {
		if _, ok := byJID[skipped]; ok {
			t.Fatalf("bot/system mention leaked: %s", skipped)
		}
	}
	if name := byJID["62811@s.whatsapp.net"]; name != "Budi" {
		t.Fatalf("sender pushname = %q", name)
	}
	if name := byJID["62812@lid"]; name != "Siti" {
		t.Fatalf("recent line name = %q", name)
	}
	if name := byJID["62813@s.whatsapp.net"]; name != "Andi" {
		t.Fatalf("profile name = %q", name)
	}
	if _, ok := byJID["62811@lid"]; !ok {
		t.Fatal("LID namespace collapsed into the PN")
	}
	if name := byJID["111@lid"]; name != "Budi" {
		t.Fatalf("sender LID form name = %q", name)
	}
	if name, ok := byJID["62814@s.whatsapp.net"]; !ok || name != "" {
		t.Fatalf("unknown name must stay empty: %q ok=%v", name, ok)
	}
}

func TestAITurnQuotedSpeakerNameAndUnavailableStub(t *testing.T) {
	const chat = "120363000000000115@g.us"
	const actor = "62811@s.whatsapp.net"
	const other = "62822@s.whatsapp.net"
	db := newBotActionStore(t)
	if _, err := db.GetOrCreateProfile(context.Background(), other, "Siti"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	a := &App{Store: db, pending: &pendingWiring{cmdDeps: &commands.Deps{BotJID: "62999@s.whatsapp.net"}}}
	req := pel.TurnRequest{ChatJID: chat, SenderJID: actor, ToolContext: ai.ToolContext{IsGroup: true}}
	env := ingest.Envelope{ChatJID: chat, SenderJID: actor, PushName: "Budi", IsGroup: true,
		Quoted: &ingest.QuotedMessage{Participant: other, StanzaID: "q1", Text: "pesan lama"}}
	turn, err := a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil || turn.Quoted == nil {
		t.Fatalf("quoted context: %+v err=%v", turn.Quoted, err)
	}
	if turn.Quoted.SenderName != "Siti" || turn.Quoted.SenderTag != "62822" || turn.Quoted.IsBot || turn.Quoted.IsCurrentSpeaker {
		t.Fatalf("other-speaker quote = %+v", turn.Quoted)
	}

	// Current speaker quote keeps the speaker identity.
	env.Quoted = &ingest.QuotedMessage{Participant: actor, StanzaID: "q2", Text: "pesan sendiri"}
	turn, err = a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil || turn.Quoted == nil || !turn.Quoted.IsCurrentSpeaker || turn.Quoted.SenderName != "Budi" {
		t.Fatalf("current-speaker quote = %+v err=%v", turn.Quoted, err)
	}

	// Content-unavailable stub: identity stays, no fabricated text.
	env.Quoted = &ingest.QuotedMessage{Participant: "62833@lid", StanzaID: "q3"}
	req.Turn.Quoted = nil
	turn, err = a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil || turn.Quoted == nil {
		t.Fatalf("stub quote: %+v err=%v", turn.Quoted, err)
	}
	if !turn.Quoted.ContentUnavailable || turn.Quoted.Text != "" || turn.Quoted.SenderTag != "62833" || turn.Quoted.IsBot {
		t.Fatalf("stub invented content: %+v", turn.Quoted)
	}
}

func TestOfflineQuoteKeepsSpecialAndUnavailableIdentity(t *testing.T) {
	a := &App{}
	env := ingest.Envelope{ChatJID: "u@s.whatsapp.net", SenderJID: "u@s.whatsapp.net",
		Quoted: &ingest.QuotedMessage{Participant: "62822@s.whatsapp.net", StanzaID: "q1",
			RawQuoted: &waE2E.Message{PollCreationMessage: &waE2E.PollCreationMessage{
				Name:    proto.String("P"),
				Options: []*waE2E.PollCreationMessage_Option{{OptionName: proto.String("A")}},
			}}}}
	q := a.offlineQuote(context.Background(), env, "")
	if q == nil || q.Text != "[poll: P - A]" || q.ContentUnavailable {
		t.Fatalf("offline poll quote = %+v", q)
	}

	env.Quoted = &ingest.QuotedMessage{Participant: "62833@lid", StanzaID: "q2"}
	q = a.offlineQuote(context.Background(), env, "")
	if q == nil || !q.ContentUnavailable || q.Text != "" || q.SenderTag != "62833" {
		t.Fatalf("offline stub = %+v", q)
	}
}

func quotedSpecialEvent(id, chat, sender string, quoted *waE2E.Message) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(sender)
	return &events.Message{Info: types.MessageInfo{
		MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID, IsGroup: true},
		ID:            id, PushName: "member", Timestamp: time.Now(),
	}, Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(".rhin jelasin ini"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      proto.String("quoted-" + id),
			Participant:   proto.String("6282222222222@s.whatsapp.net"),
			QuotedMessage: quoted,
		},
	}}}
}

func TestQuotedSpecialContentReachesProvider(t *testing.T) {
	a, _ := e2eApp(t)
	p := &offlineCaptureProvider{reply: "oke"}
	wireOfflineProvider(t, a, p)
	const chat = "120363021212121311@g.us"
	const sender = "6281111111111@s.whatsapp.net"
	cases := []struct {
		name   string
		quoted *waE2E.Message
		want   string
	}{
		{"poll", &waE2E.Message{PollCreationMessage: &waE2E.PollCreationMessage{
			Name: proto.String("Makan apa?"),
			Options: []*waE2E.PollCreationMessage_Option{
				{OptionName: proto.String("Nasi")}, {OptionName: proto.String("Mie")},
			},
		}}, "[poll: Makan apa? - Nasi / Mie]"},
		{"contact", &waE2E.Message{ContactMessage: &waE2E.ContactMessage{
			DisplayName: proto.String("Budi"),
			Vcard:       proto.String("BEGIN:VCARD\nTEL;waid=628123456789:+62 812\nEND:VCARD"),
		}}, "[kontak: Budi]"},
		{"location", &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
			DegreesLatitude:  proto.Float64(-6.2),
			DegreesLongitude: proto.Float64(106.8),
			Name:             proto.String("Monas"),
		}}, "[lokasi: Monas (-6.2000,106.8000)]"},
	}
	for i, tc := range cases {
		id := "special-" + string(rune('a'+i))
		if got := a.HandleInboundMessage(context.Background(), quotedSpecialEvent(id, chat, sender, tc.quoted)); got != dispatch.ResultOK {
			t.Fatalf("%s dispatch = %v", tc.name, got)
		}
		if len(p.reqs) != i+1 {
			t.Fatalf("%s provider calls = %d", tc.name, len(p.reqs))
		}
		system := p.reqs[i].Messages[0].Text
		if !strings.Contains(system, tc.want) {
			t.Fatalf("%s prompt missing %q:\n%s", tc.name, tc.want, system)
		}
		if tc.name == "contact" && strings.Contains(system, "628123456789") {
			t.Fatal("vcard phone leaked into provider prompt")
		}
	}
}
