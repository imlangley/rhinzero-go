package pel

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// toolAvailabilityProbe counts eligibility filtering, which AvailableTools runs
// per offered tool and ExecuteCall rechecks once per execution. Spec() is not
// counted: it also runs at catalog construction and would blur the signal.
type toolAvailabilityProbe struct{ eligible int }

func (p *toolAvailabilityProbe) Spec() ai.ToolSpec {
	return ai.ToolSpec{Name: "test_availability_probe", Description: "test probe", SafeBroadly: true}
}

func (p *toolAvailabilityProbe) Eligible(ai.ToolContext) bool { p.eligible++; return true }

func (p *toolAvailabilityProbe) Execute(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
	return ai.ToolResult{Content: "probe ok"}, nil
}

// TestToolListComputedOnceForPlanningOnly is a regression for the removed
// redundant availability pass: direct turns must filter zero times, and a tool
// round must filter exactly once before planning plus the one execution
// recheck. The old turnPrompt ran AvailableTools on direct/synthesis too, which
// this counter would catch. Only the planning prompt advertises tools.
func TestToolListComputedOnceForPlanningOnly(t *testing.T) {
	const chat = "62811@s.whatsapp.net"
	probe := &toolAvailabilityProbe{}
	catalog := tools.NewCatalog([]ai.Tool{probe}, tools.CatalogOptions{})

	directCalls := 0
	direct := testEngine(t, providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		directCalls++
		if len(req.Tools) != 0 {
			t.Errorf("direct exposed %d tools", len(req.Tools))
		}
		if strings.Contains(req.Messages[0].Text, "[AVAILABLE TOOL CAPABILITIES]") {
			t.Error("direct prompt advertised tools")
		}
		return ai.ChatResponse{Text: "halo"}, nil
	}), catalog, testDB(t))
	if _, err := direct.RunTurn(context.Background(), TurnRequest{
		ChatJID: chat, SenderJID: chat, Text: "halo", ForceDirect: true,
		ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
	}); err != nil {
		t.Fatalf("direct: %v", err)
	}
	if directCalls != 1 || probe.eligible != 0 {
		t.Fatalf("direct provider calls=%d availability passes=%d, want 1/0", directCalls, probe.eligible)
	}

	var reqs []ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		reqs = append(reqs, req)
		if len(reqs) == 1 {
			if probe.eligible != 1 {
				t.Errorf("planning availability passes = %d, want 1", probe.eligible)
			}
			args, _ := json.Marshal(map[string]any{})
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "c1", Name: "test_availability_probe", Arguments: args}}}, nil
		}
		return ai.ChatResponse{Text: "jawaban sintetis"}, nil
	})
	e := testEngine(t, p, catalog, testDB(t))
	if _, err := e.RunTurn(context.Background(), TurnRequest{
		ChatJID: chat, SenderJID: chat, Text: "telusuri topik sintetis ini",
		ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
	}); err != nil {
		t.Fatalf("pel: %v", err)
	}
	if len(reqs) != 3 {
		t.Fatalf("provider calls = %d, want planning + tool round + synthesis", len(reqs))
	}
	if probe.eligible != 2 {
		t.Fatalf("availability+execution passes = %d, want 2 (1 planning + 1 execution recheck)", probe.eligible)
	}
	planning := reqs[0]
	if len(planning.Tools) == 0 {
		t.Fatal("planning round offered no tools")
	}
	block := planning.Messages[0].Text
	if strings.Count("\n"+block, "\n[AVAILABLE TOOL CAPABILITIES]") != 1 || !strings.Contains(block, "- test_availability_probe:") {
		t.Fatalf("planning tool block missing/duplicated:\n%s", block)
	}
	synthesis := reqs[len(reqs)-1]
	if len(synthesis.Tools) != 0 {
		t.Fatalf("synthesis exposed %d tools", len(synthesis.Tools))
	}
	if strings.Contains(synthesis.Messages[0].Text, "[AVAILABLE TOOL CAPABILITIES]") {
		t.Fatal("synthesis prompt advertised tools")
	}
}
