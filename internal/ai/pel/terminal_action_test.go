package pel

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

type terminalTool struct {
	result ai.ToolResult
	err    error
	calls  *int
}

func (t terminalTool) Spec() ai.ToolSpec {
	return ai.ToolSpec{Name: "action_test", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (t terminalTool) Execute(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
	*t.calls++
	return t.result, t.err
}

func TestAIParityTerminalActionStopsWithoutSynthesisOrReplay(t *testing.T) {
	cause := errors.New("synthetic send failure")
	for _, tc := range []struct {
		name   string
		result ai.ToolResult
		err    error
		rows   int
	}{
		{"delivered", ai.ToolResult{Content: "action delivered", Terminal: true}, nil, 2},
		{"usage", ai.ToolResult{Terminal: true, NoWork: true, IsError: true}, nil, 1},
		{"failed", ai.ToolResult{Terminal: true, IsError: true}, cause, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			providerCalls, effects := 0, 0
			p := providerFunc(func(context.Context, ai.ChatRequest) (ai.ChatResponse, error) {
				providerCalls++
				return ai.ChatResponse{ToolCalls: []ai.ToolCall{
					{ID: "first", Name: "action_test", Arguments: json.RawMessage(`{}`)},
					{ID: "replay", Name: "action_test", Arguments: json.RawMessage(`{}`)},
				}, Usage: ai.TokenUsage{TotalTokens: 7}}, nil
			})
			db := testDB(t)
			e := testEngine(t, p, tools.NewCatalog([]ai.Tool{terminalTool{tc.result, tc.err, &effects}}, tools.CatalogOptions{}), db)
			out, err := e.RunTurn(context.Background(), TurnRequest{ChatJID: "terminal@lid", SenderJID: "terminal@lid", Text: "jalankan aksi ini"})
			if !errors.Is(err, tc.err) || !out.Terminal || out.NoWork != tc.result.NoWork || out.Usage.TotalTokens != 7 || effects != 1 || providerCalls != 1 {
				t.Fatalf("terminal=%+v err=%v effects=%d provider=%d", out, err, effects, providerCalls)
			}
			rows, err := db.ListAIMessages(context.Background(), "terminal@lid", 0)
			if err != nil || len(rows) != tc.rows {
				t.Fatalf("rows=%d err=%v", len(rows), err)
			}
		})
	}
}
