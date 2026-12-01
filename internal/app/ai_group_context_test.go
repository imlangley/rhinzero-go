package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestAIGroupContextScopeBoundsPrivacyAndDedupe(t *testing.T) {
	var cache groupContext
	now := time.Now()
	env := ingest.Envelope{ChatJID: "group@g.us", SenderJID: "a@lid", MessageID: "one", IsGroup: true, RawText: "jadwal besok"}
	cache.remember(env, now)
	cache.remember(env, now)
	if got := cache.recent(env.ChatJID, now); len(got) != 1 || got[0].SenderJID != "a@lid" || got[0].Text != "jadwal besok" {
		t.Fatal("ambient context lost speaker/text or duplicated redelivery")
	}
	if len(cache.recent("other@g.us", now)) != 0 {
		t.Fatal("ambient context leaked across chats")
	}
	for i, bad := range []ingest.Envelope{
		{IsGroup: true, ChatJID: env.ChatJID, SenderJID: "b@lid", IsViewOnce: true},
		{IsGroup: true, ChatJID: env.ChatJID, SenderJID: "b@lid", EphemeralExpiration: 60},
		{IsGroup: true, ChatJID: env.ChatJID, SenderJID: "b@lid", Command: "rhin"},
		{ChatJID: "private@lid", SenderJID: "b@lid"},
	} {
		bad.MessageID, bad.RawText = string(rune('a'+i)), "must not retain"
		cache.remember(bad, now)
	}
	if len(cache.recent(env.ChatJID, now)) != 1 {
		t.Fatal("private/ephemeral/viewonce/AI turn captured as ambient")
	}
	for i := 0; i < aiGroupContextLines+5; i++ {
		env.MessageID = string(rune(100 + i))
		env.RawText = strings.Repeat("界", 600)
		cache.remember(env, now)
	}
	if len(cache.recent(env.ChatJID, now)) != aiGroupContextLines || len(cache.recent(env.ChatJID, now.Add(aiGroupContextTTL+time.Second))) != 0 {
		t.Fatal("ambient context cap/expiry not enforced")
	}
}

func TestAITurnContextBotQuoteIdentityNamespaces(t *testing.T) {
	const botPN, botLID = "6280000000000@s.whatsapp.net", "987000000@lid"
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{BotJID: botPN}, botLID: botLID}}
	for _, tc := range []struct {
		participant string
		want        bool
	}{
		{botPN, true}, {botLID, true}, {"6280000000000@lid", false}, {"987000000@s.whatsapp.net", false}, {"", false},
	} {
		env := ingest.Envelope{ChatJID: "group@g.us", SenderJID: "actor@lid", IsGroup: true, Quoted: &ingest.QuotedMessage{Participant: tc.participant, Text: "synthetic"}}
		original := &pel.QuotedContext{IsBot: !tc.want, Text: "synthetic"}
		req := pel.TurnRequest{ChatJID: env.ChatJID, SenderJID: env.SenderJID, ToolContext: ai.ToolContext{IsGroup: true}, Turn: pel.TurnContext{Quoted: original}}
		turn, err := a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
		if err != nil || turn.Quoted.IsBot != tc.want || original.IsBot == tc.want {
			t.Fatalf("quoted identity=%q bot=%v want=%v err=%v", tc.participant, turn.Quoted.IsBot, tc.want, err)
		}
	}
}

func TestAIGroupAmbientContextReachesActualProvider(t *testing.T) {
	a, _ := e2eApp(t)
	p := &offlineCaptureProvider{reply: "jawaban"}
	wireOfflineProvider(t, a, p)
	a.pending.cmdDeps.AI.Config.PELEnabled = false
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error { fc.Cfg.AIInteractive.Group = true; return nil }); err != nil {
		t.Fatal(err)
	}
	const group = "120363021212121299@g.us"
	const speaker = "6281111111111@s.whatsapp.net"
	if got := a.HandleInboundMessage(context.Background(), groupEvent("ambient", group, speaker, "kita sepakat berangkat jam tujuh")); got != dispatch.ResultOK {
		t.Fatalf("ambient ingress=%v", got)
	}
	if len(p.reqs) != 0 {
		t.Fatal("ambient chatter triggered provider")
	}
	if got := a.HandleInboundMessage(context.Background(), groupEvent("context-turn", group, "6282222222222@s.whatsapp.net", ".rhin tadi berangkat jam berapa?")); got != dispatch.ResultOK {
		t.Fatalf("AI context ingress=%v", got)
	}
	if len(p.reqs) != 1 || !strings.Contains(p.reqs[0].Messages[0].Text, "kita sepakat berangkat jam tujuh") || !strings.Contains(p.reqs[0].Messages[0].Text, speaker) {
		t.Fatal("admitted ambient group text/speaker not passed to actual provider request")
	}
}

func TestAIGroupContextBoundedAcrossChatsAndPurge(t *testing.T) {
	var cache groupContext
	now := time.Now()
	for i := 0; i < aiGroupContextChats+4; i++ {
		cache.remember(ingest.Envelope{ChatJID: string(rune(100+i)) + "@g.us", SenderJID: "a@lid", MessageID: "one", IsGroup: true, RawText: "synthetic"}, now.Add(time.Duration(i)*time.Millisecond))
	}
	if len(cache.chats) != aiGroupContextChats || len(cache.recent(string(rune(100))+"@g.us", now)) != 0 {
		t.Fatal("ambient group cache did not evict oldest chat")
	}
	cache.purge("")
	if len(cache.chats) != 0 {
		t.Fatal("shutdown purge retained group context")
	}
}
