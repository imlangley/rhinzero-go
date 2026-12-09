package pel

// Tool-eligibility loop bound: a denied or unknown tool call gets exactly ONE
// deterministic corrective tool result, then an exact repeat or the next denial
// ends the turn. After a committed delivery the turn reports what actually
// happened instead of refunding or replaying. Fake provider + real command
// tools only — no network, no child backend work for a denied call.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

func stickerCall(id string) ai.ToolCall {
	return ai.ToolCall{ID: id, Name: "action_sticker", Arguments: json.RawMessage(`{}`)}
}

func TestDenialTextOnlyStickerGetsOneCorrectionNoChild(t *testing.T) {
	db := testDB(t)
	backendCalls := 0
	catalog := tools.NewCatalog(tools.NewCommandTools(func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		backendCalls++
		return ai.ToolResult{Content: "should not run"}, nil
	}), tools.CatalogOptions{})

	step := 0
	var toolMsg string
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{stickerCall("d1")}, FinishReason: "tool_calls"}, nil
		case 2:
			for _, m := range req.Messages {
				if m.Role == ai.RoleTool && m.ToolCallID == "d1" {
					toolMsg = m.Text
				}
			}
			return ai.ChatResponse{Text: "kirim gambar dulu ya"}, nil
		default:
			return ai.ChatResponse{Text: "kirim gambar dulu ya"}, nil
		}
	})
	engine := testEngine(t, p, catalog, db)
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "denial1@lid", SenderJID: "denial1@lid", Text: "bikin sticker",
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if backendCalls != 0 {
		t.Fatalf("child backend calls = %d, want 0 (denied before execution)", backendCalls)
	}
	if toolMsg == "" {
		t.Fatal("corrective tool result missing")
	}
	if !strings.Contains(toolMsg, "not eligible") || !strings.Contains(toolMsg, "Do not call this tool again") {
		t.Fatalf("corrective tool result = %q", toolMsg)
	}
	if step != 3 {
		t.Fatalf("provider calls = %d, want 3 (denial, answer, synthesis)", step)
	}
	if res.Terminal || res.NoWork {
		t.Fatalf("result = %+v, want a normal answered turn", res)
	}
}

func TestDenialExactRepeatEndsNoWork(t *testing.T) {
	db := testDB(t)
	backendCalls := 0
	catalog := tools.NewCatalog(tools.NewCommandTools(func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		backendCalls++
		return ai.ToolResult{Content: "should not run"}, nil
	}), tools.CatalogOptions{})

	step := 0
	p := providerFunc(func(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		return ai.ChatResponse{ToolCalls: []ai.ToolCall{stickerCall("same")}, FinishReason: "tool_calls"}, nil
	})
	engine := testEngine(t, p, catalog, db)
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "denial2@lid", SenderJID: "denial2@lid", Text: "bikin sticker",
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if backendCalls != 0 {
		t.Fatalf("child backend calls = %d, want 0", backendCalls)
	}
	if step != 2 {
		t.Fatalf("provider calls = %d, want 2 (one correction, then terminal)", step)
	}
	if !res.Terminal || !res.NoWork {
		t.Fatalf("result = %+v, want terminal no-work", res)
	}
	if res.Text != denialNoWorkHint {
		t.Fatalf("hint = %q, want %q", res.Text, denialNoWorkHint)
	}
	for _, leaked := range []string{"action_sticker", "artifact:", "not eligible"} {
		if strings.Contains(res.Text, leaked) {
			t.Fatalf("internal detail leaked %q: %q", leaked, res.Text)
		}
	}
}

func TestDenialNextDifferentCallEnds(t *testing.T) {
	db := testDB(t)
	backendCalls := 0
	catalog := tools.NewCatalog(tools.NewCommandTools(func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		backendCalls++
		return ai.ToolResult{Content: "should not run"}, nil
	}), tools.CatalogOptions{})

	step := 0
	p := providerFunc(func(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		if step == 1 {
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{stickerCall("a")}, FinishReason: "tool_calls"}, nil
		}
		return ai.ChatResponse{ToolCalls: []ai.ToolCall{{
			ID: "b", Name: "no_such_tool", Arguments: json.RawMessage(`{}`),
		}}, FinishReason: "tool_calls"}, nil
	})
	engine := testEngine(t, p, catalog, db)
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "denial4@lid", SenderJID: "denial4@lid", Text: "bikin sticker",
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if backendCalls != 0 {
		t.Fatalf("child backend calls = %d, want 0", backendCalls)
	}
	if step != 2 {
		t.Fatalf("provider calls = %d, want 2 (one correction, then terminal)", step)
	}
	if !res.Terminal || !res.NoWork || res.Text != denialNoWorkHint {
		t.Fatalf("result = %+v, want terminal no-work hint", res)
	}
}

func TestUnknownToolGetsOneRefusal(t *testing.T) {
	db := testDB(t)
	step := 0
	var toolMsg string
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{
				ID: "u1", Name: "no_such_tool", Arguments: json.RawMessage(`{}`),
			}}, FinishReason: "tool_calls"}, nil
		case 2:
			for _, m := range req.Messages {
				if m.Role == ai.RoleTool && m.ToolCallID == "u1" {
					toolMsg = m.Text
				}
			}
			return ai.ChatResponse{Text: "aku jawab langsung aja"}, nil
		default:
			return ai.ChatResponse{Text: "aku jawab langsung aja"}, nil
		}
	})
	engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	if _, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "unknown@lid", SenderJID: "unknown@lid", Text: "pakai tool aneh",
	}); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if !strings.Contains(toolMsg, "unknown tool") || !strings.Contains(toolMsg, "Do not call this tool again") {
		t.Fatalf("refusal = %q", toolMsg)
	}
	if step != 3 {
		t.Fatalf("provider calls = %d, want 3", step)
	}
}

// deliveredProducer issues a text artifact and asks for continuation, so the
// turn records a committed delivery before the denied sticker call.
type deliveredProducer struct {
	calls *int
}

func (p deliveredProducer) Spec() ai.ToolSpec {
	return ai.ToolSpec{Name: "deliver_text_audit", Parameters: json.RawMessage(`{"type":"object"}`)}
}

func (p deliveredProducer) Execute(ctx context.Context, _ ai.ToolContext, _ json.RawMessage) (ai.ToolResult, error) {
	*p.calls++
	result := ai.ToolResult{Content: "hasil pertama terkirim", Terminal: true, Continue: true}
	if reg, ok := ai.ArtifactRegistryFrom(ctx); ok {
		if id, ok := reg.Issue(ai.ArtifactText, "produced", "produced text", time.Now()); ok {
			result.Artifacts = append(result.Artifacts, ai.ArtifactRef{ID: id})
		}
	}
	return result, nil
}

func TestDenialAfterDeliveredChildIsTruthfulNotRefunded(t *testing.T) {
	db := testDB(t)
	producerCalls := 0
	catalog := tools.NewCatalog(append(
		tools.NewCommandTools(func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
			return ai.ToolResult{Content: "should not run"}, nil
		}),
		deliveredProducer{calls: &producerCalls},
	), tools.CatalogOptions{})

	step := 0
	p := providerFunc(func(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{
				ID: "p1", Name: "deliver_text_audit", Arguments: json.RawMessage(`{}`),
			}}, FinishReason: "tool_calls"}, nil
		default:
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{stickerCall("d2")}, FinishReason: "tool_calls"}, nil
		}
	})
	engine := testEngine(t, p, catalog, db)
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "denial3@lid", SenderJID: "denial3@lid", Text: "kirim hasil lalu sticker",
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if producerCalls != 1 {
		t.Fatalf("producer calls = %d, want 1 (no replay)", producerCalls)
	}
	if step != 3 {
		t.Fatalf("provider calls = %d, want 3 (deliver, denial, repeat)", step)
	}
	if res.Terminal {
		t.Fatalf("result = %+v, want a text reply that reports the delivered child", res)
	}
	if res.NoWork {
		t.Fatalf("result = %+v, want the committed child preserved (no refund)", res)
	}
	if res.Text != denialAfterDeliveryHint {
		t.Fatalf("hint = %q, want %q", res.Text, denialAfterDeliveryHint)
	}
}

func TestArtifactExposureWordingSaysSingleUse(t *testing.T) {
	now := time.Now()
	reg := ai.NewArtifactRegistry("c", "u", "turn", ai.ArtifactTTL)
	defer reg.Close()
	id, ok := reg.Issue(ai.ArtifactText, "produced", "produced text", now)
	if !ok {
		t.Fatal("issue failed")
	}
	if _, ok := reg.Take(id, "c", "u", now); !ok {
		t.Fatal("first consume failed")
	}
	if _, ok := reg.Take(id, "c", "u", now); ok {
		t.Fatal("second consume succeeded; handle must be single-use")
	}

	msg := toolMessageWithArtifacts(
		ai.ToolCall{ID: "a1", Name: "deliver_text_audit"},
		ai.ToolResult{Content: "ok"},
		[]ai.ArtifactInfo{{ID: id, Kind: ai.ArtifactText, Summary: "produced text"}},
	)
	if !strings.Contains(msg.Text, "single-use") || !strings.Contains(msg.Text, "consume once") {
		t.Fatalf("exposure wording = %q", msg.Text)
	}
	if strings.Contains(msg.Text, "REUSABLE") {
		t.Fatalf("stale reusable wording: %q", msg.Text)
	}
}
