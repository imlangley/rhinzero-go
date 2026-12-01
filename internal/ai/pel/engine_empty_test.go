package pel

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// assertEmptyCompletionFailure proves an empty (or tool-syntax-only that
// sanitizes to empty) completion is an ACTUAL provider failure: an ordinary
// error, no usable answer, and only the retained user row — never an assistant
// row or a +1 usage / +3 XP accounting bump.
func assertEmptyCompletionFailure(t *testing.T, db *store.DB, chat string, result TurnResult, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("empty completion = %+v, nil error; want an ordinary completion failure", result)
	}
	if strings.TrimSpace(result.Text) != "" {
		t.Fatalf("result.Text = %q, want no usable answer on failure", result.Text)
	}
	rows, rerr := db.ListAIMessages(context.Background(), chat, 0)
	if rerr != nil || len(rows) != 1 || rows[0].Role != string(ai.RoleUser) {
		t.Fatalf("history = %+v err=%v, want only the retained user row", rows, rerr)
	}
	profile, perr := db.GetProfile(context.Background(), chat)
	if perr != nil && !errors.Is(perr, store.ErrNotFound) {
		t.Fatalf("GetProfile: %v", perr)
	}
	if profile != nil && (profile.AIUsageCount != 0 || profile.XP != 0) {
		t.Fatalf("failed completion recorded usage: usage=%d xp=%d, want 0/0", profile.AIUsageCount, profile.XP)
	}
}

// TestEmptyDirectCompletionFails covers the direct path (whitespace, and tool
// syntax that sanitizes to nothing) plus the offline direct path. All three
// select the cheap/fast direct tier and expose no tools; a single provider
// call proves the requested path was taken, with no invented auto-retry.
func TestEmptyDirectCompletionFails(t *testing.T) {
	cases := []struct {
		name    string
		text    string // provider output
		reqText string
		offline bool
	}{
		{name: "whitespace", text: " \n\t", reqText: "oi"},
		{name: "tool-syntax-only", text: `{"tool_calls":[{"name":"web_search","arguments":{"query":"x"}}]}`, reqText: "oi"},
		{name: "offline-whitespace", text: " \n\t", reqText: "halo bot apa kabar", offline: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := testDB(t)
			calls := 0
			var gotTier ai.ModelTier
			var gotTools int
			p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
				calls++
				gotTier = req.Tier
				gotTools = len(req.Tools)
				return ai.ChatResponse{Text: tc.text}, nil
			})
			engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
			const chat = "628120000001@s.whatsapp.net"
			result, err := engine.RunTurn(context.Background(), TurnRequest{
				ChatJID: chat, SenderJID: chat, Text: tc.reqText, Offline: tc.offline,
				ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
			})
			assertEmptyCompletionFailure(t, db, chat, result, err)
			if calls != 1 {
				t.Fatalf("provider calls = %d, want 1 (direct path, no auto-retry)", calls)
			}
			if gotTools != 0 {
				t.Fatalf("direct path exposed %d tools, want 0", gotTools)
			}
			if gotTier != ai.TierFast {
				t.Fatalf("direct tier = %v, want fast", gotTier)
			}
		})
	}
}

// TestEmptyPlannerOnlyPELCompletionFails covers the no-tool PEL branch: the
// planning call returns plain whitespace (not a tool handoff), so no tools are
// invoked and the empty answer must fail rather than persist the canned
// apology. The initial planning call carries the advertised tools on the main
// tier, proving the PEL path was selected.
func TestEmptyPlannerOnlyPELCompletionFails(t *testing.T) {
	db := testDB(t)
	calls := 0
	var gotTier ai.ModelTier
	var gotTools int
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		gotTier = req.Tier
		gotTools = len(req.Tools)
		return ai.ChatResponse{Text: " \n\t"}, nil
	})
	catalog := tools.NewCatalog(nil, tools.CatalogOptions{
		SearchBackend: func(context.Context, string) (string, error) { return "synthetic result", nil },
	})
	engine := testEngine(t, p, catalog, db)
	const chat = "628120000002@s.whatsapp.net"
	result, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: chat, SenderJID: chat, Text: "Please research this synthetic subject in detail",
		ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
	})
	assertEmptyCompletionFailure(t, db, chat, result, err)
	if calls != 1 {
		t.Fatalf("provider calls = %d, want 1 (tool-free planning path)", calls)
	}
	if gotTools == 0 || gotTier != ai.TierMain {
		t.Fatalf("planning request tools=%d tier=%v, want advertised tools on the main tier", gotTools, gotTier)
	}
}

// TestEmptyToolSynthesisCompletionFails covers the tool-backed final synthesis
// branch: one web_search round, then a synthesis call that returns empty or
// tool syntax that sanitizes to nothing. The synthesis call is tool-free on the
// main tier; the whole turn must fail without persisting/accounting an answer.
func TestEmptyToolSynthesisCompletionFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
	}{
		{name: "whitespace", text: " \n\t"},
		{name: "tool-syntax-only", text: `{"tool_calls":[{"name":"web_search","arguments":{"query":"x"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testDB(t)
			step := 0
			var planTools, synthTools int
			var synthTier ai.ModelTier
			p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
				step++
				switch step {
				case 1:
					planTools = len(req.Tools)
					return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "s1", Name: "web_search", Arguments: json.RawMessage(`{"query":"synthetic query"}`)}}, FinishReason: "tool_calls"}, nil
				case 2:
					return ai.ChatResponse{Text: "done planning"}, nil
				default:
					synthTools = len(req.Tools)
					synthTier = req.Tier
					return ai.ChatResponse{Text: tc.text}, nil
				}
			})
			catalog := tools.NewCatalog(nil, tools.CatalogOptions{
				SearchBackend: func(context.Context, string) (string, error) { return "synthetic result", nil },
			})
			engine := testEngine(t, p, catalog, db)
			const chat = "628120000003@s.whatsapp.net"
			result, err := engine.RunTurn(context.Background(), TurnRequest{
				ChatJID: chat, SenderJID: chat, Text: "Please research this synthetic subject in detail",
				ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
			})
			assertEmptyCompletionFailure(t, db, chat, result, err)
			if step != 3 {
				t.Fatalf("provider calls = %d, want 3 (planning, tool round, synthesis)", step)
			}
			if planTools == 0 {
				t.Fatalf("planning call had no tools")
			}
			if synthTools != 0 || synthTier != ai.TierMain {
				t.Fatalf("synthesis request tools=%d tier=%v, want tool-free main tier", synthTools, synthTier)
			}
		})
	}
}
