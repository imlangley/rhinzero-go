package pel

// Command-action schema recovery: a malformed model action must not surface as
// a terminal media/send error. PEL gives the model exactly ONE corrected call;
// a second malformed result ends the turn with a single safe no-work hint and
// no backend call. Fake provider + real command tools only — no network.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

func TestAuditCommandSchemaErrorAllowsOneCorrection(t *testing.T) {
	db := testDB(t)
	backendCalls := 0
	catalog := tools.NewCatalog(tools.NewCommandTools(func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		backendCalls++
		return ai.ToolResult{Content: "menu delivered"}, nil
	}), tools.CatalogOptions{})

	step := 0
	p := providerFunc(func(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return ai.ChatResponse{
				ToolCalls: []ai.ToolCall{{
					ID:        "bad",
					Name:      "action_image_search",
					Arguments: json.RawMessage(`{"query":"x","jid":"6281@s.whatsapp.net"}`),
				}},
				FinishReason: "tool_calls",
			}, nil
		case 2:
			return ai.ChatResponse{
				ToolCalls:    []ai.ToolCall{{ID: "ok", Name: "action_menu", Arguments: json.RawMessage(`{}`)}},
				FinishReason: "tool_calls",
			}, nil
		default:
			return ai.ChatResponse{Text: "final"}, nil
		}
	})
	engine := testEngine(t, p, catalog, db)
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "schema@lid", SenderJID: "schema@lid", Text: "jalankan aksi",
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if backendCalls != 1 {
		t.Fatalf("backend calls = %d, want 1 (corrected call only)", backendCalls)
	}
	if !res.Terminal || res.NoWork {
		t.Fatalf("result = %+v, want terminal success", res)
	}
}

func TestAuditCommandSchemaErrorRepeatsEndAsOneSafeNoWork(t *testing.T) {
	db := testDB(t)
	backendCalls := 0
	catalog := tools.NewCatalog(tools.NewCommandTools(func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		backendCalls++
		return ai.ToolResult{Content: "should not run"}, nil
	}), tools.CatalogOptions{})

	step := 0
	p := providerFunc(func(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		return ai.ChatResponse{
			ToolCalls: []ai.ToolCall{{
				ID:        fmt.Sprintf("bad-%d", step),
				Name:      "action_image_search",
				Arguments: json.RawMessage(`{"query":"x","jid":"6281@s.whatsapp.net"}`),
			}},
			FinishReason: "tool_calls",
		}, nil
	})
	engine := testEngine(t, p, catalog, db)
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "schema2@lid", SenderJID: "schema2@lid", Text: "jalankan aksi",
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if backendCalls != 0 {
		t.Fatalf("backend calls = %d, want 0", backendCalls)
	}
	if !res.Terminal || !res.NoWork {
		t.Fatalf("result = %+v, want terminal no-work", res)
	}
	if !strings.Contains(res.Text, "format aksi AI-nya ga valid") {
		t.Fatalf("safe hint missing: %q", res.Text)
	}
	for _, leaked := range []string{"unknown field", "jid", "6281", "query"} {
		if strings.Contains(res.Text, leaked) {
			t.Fatalf("raw schema content leaked %q: %q", leaked, res.Text)
		}
	}
	if step != 2 {
		t.Fatalf("provider calls = %d, want 2 (one correction attempt)", step)
	}
}
