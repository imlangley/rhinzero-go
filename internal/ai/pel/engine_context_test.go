package pel

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// captureProvider records the last request it was handed; it never touches the
// network.
type captureProvider struct {
	req  ai.ChatRequest
	text string
}

func (c *captureProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	c.req = req
	return ai.ChatResponse{Text: c.text, Model: "fake"}, nil
}

// TestRunTurnNormalizesStoredModelRole: a persisted v1 role "model" must reach
// the provider as "assistant", never as an unknown role.
func TestRunTurnNormalizesStoredModelRole(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	// Seed a v1-style assistant turn stored with role "model".
	if err := db.AppendAIMessage(ctx, "62811@s.whatsapp.net", "62811@s.whatsapp.net", "model", "halo juga", 3); err != nil {
		t.Fatal(err)
	}
	p := &captureProvider{text: "oi"}
	engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	if _, err := engine.RunTurn(ctx, TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "oi lagi",
		ToolContext: ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"},
	}); err != nil {
		t.Fatal(err)
	}
	var sawModel, sawAssistant bool
	for _, m := range p.req.Messages {
		switch m.Role {
		case "model":
			sawModel = true
		case ai.RoleAssistant:
			if m.Text == "halo juga" {
				sawAssistant = true
			}
		}
	}
	if sawModel {
		t.Error("provider received raw role \"model\"")
	}
	if !sawAssistant {
		t.Errorf("stored model turn not normalized to assistant: %+v", p.req.Messages)
	}
}

// TestRunTurnCarriesTurnContext: the per-turn profile/affinity/reply overlay
// reaches the composed system prompt without mutating the shared base prompt.
func TestRunTurnCarriesTurnContext(t *testing.T) {
	db := testDB(t)
	base := composer.ComposeInput{Cache: testCache(t)}
	engine := testEngine(t, &captureProvider{text: "ok"}, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	engine.Prompt = base

	p := &captureProvider{text: "ok"}
	engine.Provider = p
	_, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "halo bot",
		ToolContext: ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"},
		Turn: TurnContext{
			Profile:  &composer.ProfileBlockInput{PushName: "Budi", Plan: "pro", IsGroup: false},
			Affinity: &composer.AffinityBlockInput{Tier: "homie", Label: "Homie"},
			Quoted:   &QuotedContext{SenderName: "Siti", SenderTag: "628222", Text: "pesan lama", MediaType: "text"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sys := p.req.Messages[0].Text
	for _, want := range []string{"[SELF PROFILE]", "Budi", "[REPLY CONTEXT]", "Siti", "pesan lama"} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt missing %q:\n%s", want, sys)
		}
	}
	// The shared base prompt must be untouched (no per-turn bleed).
	if engine.Prompt.Profile != nil || engine.Prompt.Affinity != nil || engine.Prompt.Reply != nil {
		t.Error("engine base prompt was mutated by a turn")
	}
}

// TestRunTurnGroupDropsPaidFields: a group turn must never leak plan/balance
// text into the prompt.
func TestRunTurnGroupDropsPaidFields(t *testing.T) {
	db := testDB(t)
	p := &captureProvider{text: "ok"}
	engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	_, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "g@g.us", SenderJID: "62811@s.whatsapp.net", Text: "halo grup",
		ToolContext: ai.ToolContext{ChatJID: "g@g.us", SenderJID: "62811@s.whatsapp.net", IsGroup: true},
		Turn: TurnContext{Profile: &composer.ProfileBlockInput{
			PushName: "Budi", Plan: "pro", Credits: 500, DailyCredits: 20, IsGroup: true,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sys := p.req.Messages[0].Text
	// The [SELF PROFILE] block is present but paid fields are dropped.
	if strings.Contains(sys, "- Paket:") || strings.Contains(sys, "- Kredit:") ||
		strings.Contains(sys, "Sisa kredit hari ini") {
		t.Errorf("group prompt leaked a paid field:\n%s", sys)
	}
	if !strings.Contains(sys, "[SELF PROFILE]") || !strings.Contains(sys, "Budi") {
		t.Errorf("group prompt missing name-only self profile:\n%s", sys)
	}
}

// TestSynthesisCarriesConversationTail proves the final synthesis call keeps
// recent conversation context (v1 buildFinalSynthesisMessages) while never
// pulling another chat's rows, and still ends with the evidence packet.
func TestSynthesisCarriesConversationTail(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	chat := "62811@s.whatsapp.net"
	other := "62899@s.whatsapp.net"
	// Prior conversation in the same chat.
	if err := db.AppendAIMessage(ctx, chat, chat, "user", "namaku Budi", 4); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendAIMessage(ctx, chat, chat, "assistant", "halo Budi", 3); err != nil {
		t.Fatal(err)
	}
	// A different chat that must never appear in this synthesis.
	if err := db.AppendAIMessage(ctx, other, other, "user", "RAHASIA CHAT LAIN", 5); err != nil {
		t.Fatal(err)
	}

	step := 0
	var synth ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "s1", Name: "web_search", Arguments: []byte(`{"query":"x"}`)}}, FinishReason: "tool_calls"}, nil
		case 2:
			return ai.ChatResponse{Text: "done"}, nil
		default:
			synth = req
			return ai.ChatResponse{Text: "final", Model: "fake"}, nil
		}
	})
	engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{
		SearchBackend: func(context.Context, string) (string, error) { return "result", nil },
	}), db)
	engine.Prompt = composer.ComposeInput{Cache: testCache(t)}
	if _, err := engine.RunTurn(ctx, TurnRequest{
		ChatJID: chat, SenderJID: chat, Text: "tadi namaku siapa ya jelasin panjang lebar",
		ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
	}); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}

	var blob strings.Builder
	for _, m := range synth.Messages {
		blob.WriteString(m.Text + "\n")
	}
	all := blob.String()
	if !strings.Contains(all, "namaku Budi") {
		t.Errorf("synthesis lost prior conversation context:\n%s", all)
	}
	if strings.Contains(all, "RAHASIA CHAT LAIN") {
		t.Errorf("synthesis leaked another chat's history:\n%s", all)
	}
	// Evidence packet must be the LAST message (v1 order).
	last := synth.Messages[len(synth.Messages)-1]
	if !strings.Contains(last.Text, "GROUNDED EVIDENCE") {
		t.Errorf("evidence packet is not the final message: %q", last.Text)
	}
}

func testCache(t *testing.T) *composer.PersonaCache {
	t.Helper()
	cache, err := composer.NewPersonaCache("../../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	return cache
}

// TestRunTurnDoesNotMutateSharedEngine: RunTurn must not write any engine field
// (e.Now was assigned here before — a data race on the shared engine). After a
// turn with Now unset, the field must still be nil.
func TestRunTurnDoesNotMutateSharedEngine(t *testing.T) {
	db := testDB(t)
	p := &captureProvider{text: "ok"}
	engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	engine.Now = nil // explicit: default path must not persist it
	if _, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "halo bot",
		ToolContext: ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"},
	}); err != nil {
		t.Fatal(err)
	}
	if engine.Now != nil {
		t.Error("RunTurn mutated the shared engine.Now (race on concurrent turns)")
	}
}

// TestRunTurnSameChatOrdering is the core-integrity invariant: when the caller
// drives turns serially on one chat (the ingest pump's model), history order is
// exactly input order and each turn sees the prior turn's reply. The engine
// itself adds NO lock — ordering is the pump's, not a mutex after normalization.
func TestRunTurnSameChatOrdering(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	chat := "62811@s.whatsapp.net"
	var replies []string
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		// Each turn's request must contain every earlier user turn, in order.
		var users []string
		for _, m := range req.Messages {
			if m.Role == ai.RoleUser {
				users = append(users, m.Text)
			}
		}
		replies = append(replies, strings.Join(users, "|"))
		return ai.ChatResponse{Text: "r" + string(rune('0'+len(replies))), Model: "fake"}, nil
	})
	engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	for _, text := range []string{"first", "second", "third"} {
		if _, err := engine.RunTurn(ctx, TurnRequest{
			ChatJID: chat, SenderJID: chat, Text: text,
			ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
		}); err != nil {
			t.Fatalf("turn %q: %v", text, err)
		}
	}
	want := []string{"first", "first|second", "first|second|third"}
	for i, got := range replies {
		if got != want[i] {
			t.Errorf("turn %d saw history %q, want %q", i, got, want[i])
		}
	}
}
