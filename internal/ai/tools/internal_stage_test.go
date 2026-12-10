package tools

// Internal staging through the command bridge: a successful stage_only
// preparation must not end the turn, while delivery, failure and no-work keep
// the terminal contract.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
)

func TestInternalStageStagedResultNotTerminal(t *testing.T) {
	var got actions.Request
	c := newActionCatalog(t, func(_ context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		got = req
		return ai.ToolResult{Content: "prepared", Staged: true}, nil
	})
	tc := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net", HasURL: true}
	result, err := c.ExecuteCall(context.Background(), tc, NewTurnState(), ai.ToolCall{
		Name: "action_tt", Arguments: json.RawMessage(`{"url":"https://example.com/v","stage_only":true}`),
	})
	if err != nil || result.IsError {
		t.Fatalf("staged = %+v, %v", result, err)
	}
	if !got.StageOnly {
		t.Fatalf("backend request lost stage_only: %+v", got)
	}
	if !result.Staged || result.Terminal {
		t.Fatalf("result = %+v, want staged and non-terminal", result)
	}
}

func TestInternalStageNormalResultTerminal(t *testing.T) {
	c := newActionCatalog(t, func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		return ai.ToolResult{Content: "sent"}, nil
	})
	tc := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net", HasURL: true}
	result, err := c.ExecuteCall(context.Background(), tc, NewTurnState(), ai.ToolCall{
		Name: "action_tt", Arguments: json.RawMessage(`{"url":"https://example.com/v"}`),
	})
	if err != nil || result.IsError {
		t.Fatalf("normal = %+v, %v", result, err)
	}
	if result.Staged || !result.Terminal {
		t.Fatalf("result = %+v, want delivered and terminal", result)
	}
}

func TestInternalStageFailureStaysTerminal(t *testing.T) {
	tc := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net", HasURL: true}
	sentinel := errors.New("stage failed")
	cases := []struct {
		name   string
		result ai.ToolResult
		err    error
	}{
		{"backend error", ai.ToolResult{Content: "prep failed", IsError: true, Staged: true}, sentinel},
		{"error flag", ai.ToolResult{Content: "prep failed", IsError: true, Staged: true}, nil},
		// A staged result that did no work is not a completed preparation: it
		// must stay terminal so the parent's no-work refund still applies.
		{"no work", ai.ToolResult{Content: "nothing", NoWork: true, Staged: true}, nil},
	}
	for _, tc2 := range cases {
		t.Run(tc2.name, func(t *testing.T) {
			c := newActionCatalog(t, func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
				return tc2.result, tc2.err
			})
			result, err := c.ExecuteCall(context.Background(), tc, NewTurnState(), ai.ToolCall{
				Name: "action_tt", Arguments: json.RawMessage(`{"url":"https://example.com/v","stage_only":true}`),
			})
			if !errors.Is(err, tc2.err) {
				t.Fatalf("err = %v, want %v", err, tc2.err)
			}
			if !result.Terminal || !result.Staged || result.IsError != tc2.result.IsError || result.NoWork != tc2.result.NoWork {
				t.Fatalf("result = %+v, want terminal staged failure with flags preserved", result)
			}
		})
	}
}
