package pel

// Audit finding 18 / tool-status contract: a tool's safe failure message must
// survive into model evidence, and a raw error cause (SQL/keys/internal detail)
// must never become tool-role content. These tests use a fake provider and fake
// catalog only — no network, no store writes beyond the test DB.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// failingTool returns a safe message alongside a raw error cause.
type failingTool struct{}

func (failingTool) Spec() ai.ToolSpec {
	return ai.ToolSpec{Name: "safe_fail", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (failingTool) Execute(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
	return ai.ToolResult{Content: "aman: alasan aman", IsError: true},
		errors.New("RAW_SQL_LEAK SELECT secret FROM vault")
}

func TestAuditToolErrorKeepsSafeContentNotRawCause(t *testing.T) {
	db := testDB(t)
	step := 0
	var toolMsg string
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return ai.ChatResponse{
				ToolCalls:    []ai.ToolCall{{ID: "t1", Name: "safe_fail", Arguments: json.RawMessage(`{}`)}},
				FinishReason: "tool_calls",
			}, nil
		case 2:
			for _, m := range req.Messages {
				if m.Role == ai.RoleTool && m.ToolCallID == "t1" {
					toolMsg = m.Text
				}
			}
			return ai.ChatResponse{Text: "final"}, nil
		default:
			return ai.ChatResponse{Text: "final"}, nil
		}
	})
	engine := testEngine(t, p, tools.NewCatalog([]ai.Tool{failingTool{}}, tools.CatalogOptions{}), db)
	if _, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "audit@lid", SenderJID: "audit@lid", Text: "pakai tool ini",
	}); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if toolMsg == "" {
		t.Fatal("tool message missing from planning continuation")
	}
	if !strings.Contains(toolMsg, "alasan aman") {
		t.Fatalf("safe content dropped: %q", toolMsg)
	}
	if strings.Contains(toolMsg, "RAW_SQL_LEAK") || strings.Contains(toolMsg, "SELECT") {
		t.Fatalf("raw error cause reached model evidence: %q", toolMsg)
	}
}

// ownerOnlyTool is filtered from the offered list, so a model that hallucinates
// it exercises the registry's permission re-check and its specific reason.
type ownerOnlyTool struct{}

func (ownerOnlyTool) Spec() ai.ToolSpec {
	return ai.ToolSpec{Name: "owner_only_audit", OwnerOnly: true, Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (ownerOnlyTool) Execute(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
	return ai.ToolResult{Content: "owner data"}, nil
}

func TestAuditPermissionReasonSurvivesOverwrite(t *testing.T) {
	db := testDB(t)
	step := 0
	var toolMsg string
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return ai.ChatResponse{
				ToolCalls:    []ai.ToolCall{{ID: "p1", Name: "owner_only_audit", Arguments: json.RawMessage(`{}`)}},
				FinishReason: "tool_calls",
			}, nil
		case 2:
			for _, m := range req.Messages {
				if m.Role == ai.RoleTool && m.ToolCallID == "p1" {
					toolMsg = m.Text
				}
			}
			return ai.ChatResponse{Text: "final"}, nil
		default:
			return ai.ChatResponse{Text: "final"}, nil
		}
	})
	engine := testEngine(t, p, tools.NewCatalog([]ai.Tool{ownerOnlyTool{}}, tools.CatalogOptions{}), db)
	if _, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "audit2@lid", SenderJID: "audit2@lid", Text: "panggil owner tool",
	}); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if !strings.Contains(toolMsg, "owner-only") {
		t.Fatalf("specific permission reason lost: %q", toolMsg)
	}
	if strings.Contains(toolMsg, "tool not allowed for this context") {
		t.Fatalf("generic registry error replaced the reason: %q", toolMsg)
	}
}
