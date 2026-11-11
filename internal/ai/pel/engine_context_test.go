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

func testCache(t *testing.T) *composer.PersonaCache {
	t.Helper()
	cache, err := composer.NewPersonaCache("../../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	return cache
}
