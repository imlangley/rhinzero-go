package pel

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// recordingProvider captures EVERY request (not just the last) so a test can
// assert on planning AND synthesis calls. It never touches the network.
type recordingProvider struct {
	reqs  []ai.ChatRequest
	reply string
}

func (r *recordingProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	r.reqs = append(r.reqs, req)
	return ai.ChatResponse{Text: r.reply, Model: "fake"}, nil
}

// firstSystem returns the first system message text across all captured
// requests (planning or direct whichever ran).
func (r *recordingProvider) firstSystem() string {
	for _, req := range r.reqs {
		for _, m := range req.Messages {
			if m.Role == ai.RoleSystem {
				return m.Text
			}
		}
	}
	return ""
}

func (r *recordingProvider) called() int { return len(r.reqs) }

// TestTurnContextReachesProviderAtEveryPath drives a DM turn through each
// provider-facing path (direct, offline, PEL planning) with a provider that
// captures the real request, and asserts the per-turn name, profile, affinity
// and quote ride the system prompt — not just a comment.
func TestTurnContextReachesProviderAtEveryPath(t *testing.T) {
	turn := TurnContext{
		Profile:  &composer.ProfileBlockInput{PushName: "Budi", Plan: "pro", IsGroup: false},
		Affinity: &composer.AffinityBlockInput{Tier: "homie", Label: "Homie"},
		Quoted:   &QuotedContext{SenderName: "Siti", SenderTag: "628222", Text: "pesan lama", MediaType: "text"},
	}

	cases := []struct {
		name    string
		pel     bool
		offline bool
		text    string
	}{
		{name: "direct", pel: false, text: "oi"},
		{name: "offline", pel: false, offline: true, text: "halo bot"},
		{name: "pel", pel: true, text: "jelasin black hole secara mendetail panjang lebar"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := testDB(t)
			p := &recordingProvider{reply: "oke"}
			engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{
				SearchBackend: func(context.Context, string) (string, error) { return "x", nil },
			}), db)
			engine.Config.PELEnabled = tc.pel
			engine.Prompt = composer.ComposeInput{Cache: testCache(t)}

			if _, err := engine.RunTurn(context.Background(), TurnRequest{
				ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net",
				Text: tc.text, Offline: tc.offline,
				ToolContext: ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"},
				Turn:        turn,
			}); err != nil {
				t.Fatalf("RunTurn: %v", err)
			}
			if p.called() == 0 {
				t.Fatal("provider was never called")
			}
			sys := p.firstSystem()
			for _, want := range []string{"[SELF PROFILE]", "Budi", "[REPLY CONTEXT]", "Siti", "pesan lama"} {
				if !strings.Contains(sys, want) {
					t.Errorf("path %s system prompt missing %q:\n%s", tc.name, want, sys)
				}
			}
			// Every provider request carries a user turn with the actual words
			// (never empty) and no unknown role.
			var sawUser bool
			for _, req := range p.reqs {
				for _, m := range req.Messages {
					if m.Role == ai.RoleUser && strings.TrimSpace(m.Text) != "" {
						sawUser = true
					}
					if m.Role == "model" {
						t.Errorf("path %s leaked raw role model", tc.name)
					}
				}
			}
			if !sawUser {
				t.Errorf("path %s: no non-empty user message reached the provider", tc.name)
			}
		})
	}
}

// TestTurnContextQuotePrivacyGroup proves a GROUP turn carries the quoted
// speaker + affinity but never the paid profile fields — at the provider.
func TestTurnContextQuotePrivacyGroup(t *testing.T) {
	db := testDB(t)
	p := &recordingProvider{reply: "oke"}
	engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	engine.Prompt = composer.ComposeInput{Cache: testCache(t)}
	_, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "g@g.us", SenderJID: "62811@s.whatsapp.net", Text: "halo grup semua",
		ToolContext: ai.ToolContext{ChatJID: "g@g.us", SenderJID: "62811@s.whatsapp.net", IsGroup: true},
		Turn: TurnContext{
			Profile:  &composer.ProfileBlockInput{PushName: "Budi", Plan: "soulbound", Credits: 9999, DailyCredits: 50, IsGroup: true},
			Affinity: &composer.AffinityBlockInput{Tier: "homie", Label: "Homie"},
			Quoted:   &QuotedContext{SenderName: "Siti", SenderTag: "628222", Text: "rahasia grup", MediaType: "text"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sys := p.firstSystem()
	if !strings.Contains(sys, "Siti") || !strings.Contains(sys, "[RELASI — HARD]") {
		t.Errorf("group prompt missing public context:\n%s", sys)
	}
	for _, leak := range []string{"soulbound", "9999", "- Paket:", "- Kredit:", "Sisa kredit hari ini"} {
		if strings.Contains(sys, leak) {
			t.Errorf("group prompt leaked private field %q:\n%s", leak, sys)
		}
	}
}

// TestTurnContextReachesSynthesis asserts the FINAL synthesis request (after a
// tool round) carries the same per-turn context and the vision input — the
// path where an image turn previously lost its picture.
func TestTurnContextReachesSynthesis(t *testing.T) {
	db := testDB(t)
	step := 0
	var synthesisReq ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "s1", Name: "web_search", Arguments: []byte(`{"query":"x"}`)}}, FinishReason: "tool_calls"}, nil
		case 2:
			return ai.ChatResponse{Text: "enough"}, nil
		default:
			synthesisReq = req
			return ai.ChatResponse{Text: "final", Model: "fake"}, nil
		}
	})
	engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{
		SearchBackend: func(context.Context, string) (string, error) { return "result", nil },
	}), db)
	engine.Prompt = composer.ComposeInput{Cache: testCache(t)}
	_, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net",
		Text:        "jelasin gambar ini secara mendetail panjang lebar sekali",
		Images:      []ai.MediaPart{{MimeType: "image/jpeg", Data: []byte("img")}},
		ToolContext: ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", HasMedia: true},
		Turn: TurnContext{
			Profile: &composer.ProfileBlockInput{PushName: "Budi"},
			Quoted:  &QuotedContext{SenderName: "Siti", SenderTag: "628222", Text: "pesan lama", MediaType: "text"},
		},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if synthesisReq.Messages == nil {
		t.Fatal("synthesis provider call never happened")
	}
	var sys string
	images := 0
	for _, m := range synthesisReq.Messages {
		if m.Role == ai.RoleSystem {
			sys = m.Text
		}
		if m.Role == ai.RoleUser {
			images += len(m.ImageInputs)
		}
	}
	for _, want := range []string{"Budi", "[REPLY CONTEXT]", "Siti", "pesan lama"} {
		if !strings.Contains(sys, want) {
			t.Errorf("synthesis prompt missing %q:\n%s", want, sys)
		}
	}
	if images != 1 {
		t.Errorf("synthesis carried %d vision inputs, want 1", images)
	}
}
