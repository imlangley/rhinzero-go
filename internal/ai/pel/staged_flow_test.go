package pel

// staged_flow_test.go — the stage_only producer contract.
//
// A producer marked stage_only prepares its result for a later action instead
// of delivering it: nothing is persisted as a delivered summary, the prepared
// handle is exposed to the next round, and the turn only succeeds when a
// consumer actually delivers. A model that answers without consuming the
// preparation gets ONE corrective round; a turn that still ends with only
// internal preparations reports a truthful no-work instead of a fake success.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
)

func stagedProducerBackend(t *testing.T) func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
	t.Helper()
	return func(ctx context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		switch req.Source {
		case "text2img":
			if !req.StageOnly {
				t.Fatalf("stage_only lost before the backend: %+v", req)
			}
			reg, ok := ai.ArtifactRegistryFrom(ctx)
			if !ok {
				t.Fatal("staged backend saw no turn registry")
			}
			id, ok := reg.IssueMedia(ai.ArtifactImage, []byte("png-1"), "image/png", "prepared image", time.Now())
			if !ok {
				t.Fatal("staged producer failed to issue the image artifact")
			}
			return ai.ToolResult{
				Staged: true, Content: "Prepared for the next step: text2img",
				Artifacts: []ai.ArtifactRef{{ID: id}},
			}, nil
		case "imageedit":
			return ai.ToolResult{Content: "edited image delivered"}, nil
		}
		return ai.ToolResult{Content: "unexpected stage " + req.Source}, nil
	}
}

// TestStagedProducerDeliversOnlyConsumerOutput: the staged image never counts
// as a delivery; only the consumer's output is persisted and the turn ends
// terminal on it.
func TestStagedProducerDeliversOnlyConsumerOutput(t *testing.T) {
	m := newMultiToolTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_text2img", `{"args":"a cat","stage_only":true}`),
			}}
		},
		func(req ai.ChatRequest) ai.ChatResponse {
			if lastArtifactHandle(req.Messages) == "" {
				t.Fatal("the staged round did not expose the artifact handle")
			}
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("2", "action_imageedit", `{"ref":"prev","prompt":"make blue"}`),
			}}
		},
	)
	res, err := m.run(m.catalog(stagedProducerBackend(t)), "buat gambar terus edit, kirim hasil editnya aja")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(m.reqs) != 2 {
		t.Fatalf("provider rounds=%d, want the staged round plus the consumer round", len(m.reqs))
	}
	if m.stages() != "text2img,imageedit" {
		t.Fatalf("stages ran=%q", m.stages())
	}
	if !res.Terminal || res.NoWork {
		t.Fatalf("result=%+v, want terminal success on the consumer", res)
	}
	rows := m.rows()
	if len(rows) != 2 || rows[1].Content != "edited image delivered" {
		t.Fatalf("rows=%d, want user + the consumer summary only: %+v", len(rows), rows)
	}
}

// TestStagedProducerPlainAnswerGetsOneCorrectiveRound: answering without
// consuming the preparation is not a delivery. The engine corrects once, then
// the consumer runs and the turn still ends on the real delivery.
func TestStagedProducerPlainAnswerGetsOneCorrectiveRound(t *testing.T) {
	m := newMultiToolTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_text2img", `{"args":"a cat","stage_only":true}`),
			}}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", Text: "udah jadi nih gambarnya"}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("2", "action_imageedit", `{"ref":"prev","prompt":"make blue"}`),
			}}
		},
	)
	res, err := m.run(m.catalog(stagedProducerBackend(t)), "buat gambar terus edit")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(m.reqs) != 3 {
		t.Fatalf("provider rounds=%d, want one corrective round before the consumer", len(m.reqs))
	}
	if !res.Terminal || res.NoWork {
		t.Fatalf("result=%+v, want terminal success after the corrected consumer", res)
	}
	rows := m.rows()
	if len(rows) != 2 || rows[1].Content != "edited image delivered" {
		t.Fatalf("rows=%d, want the fake text never persisted: %+v", len(rows), rows)
	}
}

// TestStagedProducerUnconsumedIsNoWork: two plain answers after staging end the
// turn truthfully. Nothing was delivered, so the result is no-work with an
// explicit hint instead of the model's claim.
func TestStagedProducerUnconsumedIsNoWork(t *testing.T) {
	m := newMultiToolTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_text2img", `{"args":"a cat","stage_only":true}`),
			}}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", Text: "udah jadi nih"}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", Text: "udah dikirim kok"}
		},
	)
	res, err := m.run(m.catalog(stagedProducerBackend(t)), "buat gambar terus edit")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if !res.Terminal || !res.NoWork {
		t.Fatalf("result=%+v, want a truthful terminal no-work", res)
	}
	if !strings.Contains(res.Text, "belum jadi terkirim") {
		t.Fatalf("no-work text = %q, want an explicit not-delivered hint", res.Text)
	}
	rows := m.rows()
	if len(rows) != 1 {
		t.Fatalf("rows=%d, want only the user turn (no fake delivery): %+v", len(rows), rows)
	}
}
