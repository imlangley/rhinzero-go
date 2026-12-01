// ai_self_stats_regression_test.go — device regression for "stats gw" in a
// group. The sender's frame is authenticated as their PN (SenderAlt carries the
// verified LID), while the group roster lists only the LID form. Self stats
// must return the requester's real stored numbers instead of claiming the
// requester is not a member, and the PN/LID forms must stay separate people.

package app

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// TestGroupSelfStatsVerifiedLIDRosterActor drives a real inbound group frame
// (Sender=PN, SenderAlt=verified LID) through ingest → dispatcher → PEL with a
// scripted provider → the real store, with a roster that only lists the LID.
func TestGroupSelfStatsVerifiedLIDRosterActor(t *testing.T) {
	a, replies := e2eApp(t)
	const group = "120363000000000123@g.us"
	const phone = "6281111111111@s.whatsapp.net"
	const lid = "99000000000001@lid"

	lidJID, err := types.ParseJID(lid)
	if err != nil {
		t.Fatalf("lid jid: %v", err)
	}
	const botPN = "6280000000000@s.whatsapp.net"
	msg := groupEvent("self-stats-1", group, phone, ".rhin stats gw")
	msg.Info.SenderAlt = lidJID
	// The requester replies to a bot message: the quoted bot participant must
	// never become the stats target.
	msg.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(".rhin stats gw"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      proto.String("bot-stats-1"),
			Participant:   proto.String(botPN),
			QuotedMessage: &waE2E.Message{Conversation: proto.String("mau lihat stats?")},
		},
	}}

	// The stanza carries the verified pair; normalize must keep the PN form as
	// the canonical sender and the LID opaque.
	env, decision, reason := ingest.Normalize(msg, ingest.NormalizeOptions{})
	if decision != ingest.DecisionNext || env.SenderJID != phone || env.SenderLID != lid {
		t.Fatalf("normalized sender = %q lid %q decision %v reason %q", env.SenderJID, env.SenderLID, decision, reason)
	}
	if env.Quoted == nil || env.Quoted.Participant != botPN {
		t.Fatalf("quoted bot participant not parsed: %+v", env.Quoted)
	}
	if canonicalToolJID(lid) == canonicalToolJID(phone) {
		t.Fatal("PN and LID must stay different identities")
	}

	// Real profile row the tool must read.
	if err := a.Store.RecordAITurn(context.Background(), phone, 7); err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	// LID-addressed roster: the sender's own phone form is absent on purpose.
	groupAI(t, a, group, lid)

	p := &scriptedToolProvider{tool: "get_user_stats", args: `{}`, reply: "xp kamu 7, plan free."}
	a.pending.cmdDeps.AI.Provider = p

	if got := a.HandleInboundMessage(context.Background(), msg); got != dispatch.ResultOK {
		t.Fatalf("inbound self stats = %v", got)
	}

	tools := p.toolTexts()
	if len(tools) != 1 {
		t.Fatalf("tool results fed to provider = %d, want 1 (%v)", len(tools), tools)
	}
	got := tools[0]
	for _, want := range []string{`"ok":true`, `"scope":"group_self"`, `"jid":"` + phone + `"`, `"xp":7`, `"aiUsageCount":1`} {
		if !strings.Contains(got, want) {
			t.Fatalf("tool result missing %s: %s", want, got)
		}
	}
	for _, bad := range []string{"not verified", "not_a_group_member", "Tool failed", "credits", botPN} {
		if strings.Contains(got, bad) {
			t.Fatalf("self stats result %q contains %q", got, bad)
		}
	}
	if len(replies.texts) == 0 || !strings.Contains(replies.texts[0], "xp kamu 7") {
		t.Fatalf("reply = %v", replies.texts)
	}
}
