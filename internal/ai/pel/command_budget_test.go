package pel

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// A slow command (an image edit may take 3 minutes) must not be cut by the AI
// turn budget, and the turn must still have its remaining time afterwards.
func TestCommandOutlivesTurnBudget(t *testing.T) {
	const budget = 2 * time.Second
	ran := false
	backend := func(ctx context.Context, _ ai.ToolContext, _ actions.Request) (ai.ToolResult, error) {
		ran = true
		if _, ok := ctx.Deadline(); ok {
			t.Error("the command inherited the turn budget")
		}
		select {
		case <-ctx.Done():
			t.Error("the command was cut short")
		case <-time.After(budget + 200*time.Millisecond):
		}
		return ai.ToolResult{Terminal: true, Content: "sticker sent"}, nil
	}
	p := providerFunc(func(ctx context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("the model call lost the turn budget")
		}
		return ai.ChatResponse{ToolCalls: []ai.ToolCall{
			{ID: "1", Name: "action_brat", Arguments: json.RawMessage(`{"msg":"bentar","text":"halo"}`)},
		}}, nil
	})
	db := testDB(t)
	e := testEngine(t, p, tools.NewCatalog(tools.NewCommandTools(backend), tools.CatalogOptions{}), db)
	e.Config.TurnBudget = budget

	out, err := e.RunTurn(context.Background(), TurnRequest{ChatJID: "slow@lid", SenderJID: "slow@lid", Text: "bikinin stiker brat halo"})
	if err != nil || !ran || !out.Terminal {
		t.Fatalf("turn = %+v err = %v ran = %t", out, err, ran)
	}
	// The delivery is saved after the command, on what is left of the budget.
	rows, err := db.ListAIMessages(context.Background(), "slow@lid", 0)
	if err != nil || len(rows) != 2 {
		t.Fatalf("saved rows = %d err = %v, want 2", len(rows), err)
	}
}
