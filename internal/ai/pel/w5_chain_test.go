package pel

// W5 — in-turn compatible composition without an extra provider round.
//
// A terminal stage that produced a consumable artifact lets the engine run the
// next call the model already emitted in the SAME batch, keeping the stage's own
// delivery and skipping a duplicate synthesis. A lone action still ends the turn
// exactly as before, so existing single-action billing/latency is unchanged.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

func TestW5TerminalProducerChainsWithinBatch(t *testing.T) {
	db := testDB(t)
	var ran []string
	catalog := tools.NewCatalog(tools.NewCommandTools(func(_ context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		ran = append(ran, req.Source)
		if req.Source == "yt" {
			return ai.ToolResult{Content: "video delivered", Artifacts: []ai.ArtifactRef{{ID: "a1"}}}, nil
		}
		return ai.ToolResult{Content: "audio delivered"}, nil
	}), tools.CatalogOptions{})

	step := 0
	p := providerFunc(func(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		if step == 1 {
			return ai.ChatResponse{
				ToolCalls: []ai.ToolCall{
					{ID: "1", Name: "action_yt", Arguments: json.RawMessage(`{"url":"https://youtu.be/abc"}`)},
					{ID: "2", Name: "action_ytdlp", Arguments: json.RawMessage(`{"ref":"prev","type":"mp3"}`)},
				},
				FinishReason: "tool_calls",
			}, nil
		}
		return ai.ChatResponse{Text: "done"}, nil
	})
	engine := testEngine(t, p, catalog, db)
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "download video terus mp3-nya",
		ToolContext: ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", HasURL: true},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if step != 1 {
		t.Fatalf("provider rounds = %d, want 1 (chained in one batch)", step)
	}
	if len(ran) != 2 || ran[0] != "yt" || ran[1] != "ytdlp" {
		t.Fatalf("stages ran = %v, want [yt ytdlp]", ran)
	}
	if !res.Terminal || res.NoWork {
		t.Fatalf("result = %+v, want terminal success", res)
	}
}

func TestW5LoneTerminalProducerStillStops(t *testing.T) {
	db := testDB(t)
	step := 0
	catalog := tools.NewCatalog(tools.NewCommandTools(func(_ context.Context, _ ai.ToolContext, _ actions.Request) (ai.ToolResult, error) {
		return ai.ToolResult{Content: "video delivered", Artifacts: []ai.ArtifactRef{{ID: "a1"}}}, nil
	}), tools.CatalogOptions{})
	p := providerFunc(func(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		if step == 1 {
			return ai.ChatResponse{
				ToolCalls:    []ai.ToolCall{{ID: "1", Name: "action_yt", Arguments: json.RawMessage(`{"url":"https://youtu.be/abc"}`)}},
				FinishReason: "tool_calls",
			}, nil
		}
		return ai.ChatResponse{Text: "must not run"}, nil
	})
	engine := testEngine(t, p, catalog, db)
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "download video",
		ToolContext: ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", HasURL: true},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if step != 1 {
		t.Fatalf("provider rounds = %d, want 1", step)
	}
	if !res.Terminal {
		t.Fatalf("result = %+v, want terminal", res)
	}
}
