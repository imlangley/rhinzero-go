package pel

// w5_round_test.go — W5 multi-round compatible composition.
//
// A producer that opts in (validated "continue" argument) delivers its output
// and opens a NEXT provider round. The engine exposes the produced handle
// (opaque id + kind + bounded summary) to the model and refreshes ONLY the
// artifact-dependent offered set on the frozen base facts, so a compatible
// consumer becomes offered and can consume the trusted handle without a
// model-supplied URL/path. A lone producer without continuation stays terminal.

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

func TestW5ProducerContinuesToNextRound(t *testing.T) {
	db := testDB(t)
	const chat = "62811@s.whatsapp.net"
	var ran []string
	var handle string
	catalog := tools.NewCatalog(tools.NewCommandTools(func(ctx context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		ran = append(ran, req.Source)
		reg, ok := ai.ArtifactRegistryFrom(ctx)
		if !ok {
			t.Fatal("backend saw no turn registry")
		}
		switch req.Source {
		case "text2img":
			// Simulate the ACK capture of a produced image.
			id, ok := reg.IssueMedia(ai.ArtifactImage, []byte("png-bytes"), "image/png", "produced image", time.Now())
			if !ok {
				t.Fatal("producer failed to issue image artifact")
			}
			handle = id
			return ai.ToolResult{Content: "image delivered", Continue: req.Continue, Artifacts: []ai.ArtifactRef{{ID: id}}}, nil
		case "sticker":
			// The consumer must resolve the trusted handle it was given, never a
			// model path/URL.
			art, ok := reg.Take(strings.TrimPrefix(req.Ref, "artifact:"), chat, chat, time.Now())
			if !ok || art.Kind != ai.ArtifactImage || string(art.Bytes) != "png-bytes" {
				t.Fatalf("consumer did not resolve the trusted image handle: %+v ok=%v", art, ok)
			}
			return ai.ToolResult{Content: "sticker delivered", Continue: req.Continue}, nil
		}
		return ai.ToolResult{Content: "unexpected"}, nil
	}), tools.CatalogOptions{})

	step := 0
	var round2Offered bool
	var round2SawHandle bool
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return ai.ChatResponse{
				ToolCalls:    []ai.ToolCall{{ID: "1", Name: "action_text2img", Arguments: json.RawMessage(`{"args":"a cat","continue":true}`)}},
				FinishReason: "tool_calls",
			}, nil
		case 2:
			// The consumer is offered ONLY because the producer's actual image
			// artifact widened the media eligibility on the frozen base.
			round2Offered = offeredTool(req, "action_sticker")
			round2SawHandle = messagesContain(req.Messages, "artifact:"+handle)
			args, _ := json.Marshal(map[string]string{"ref": "artifact:" + handle})
			return ai.ChatResponse{
				ToolCalls:    []ai.ToolCall{{ID: "2", Name: "action_sticker", Arguments: args}},
				FinishReason: "tool_calls",
			}, nil
		}
		return ai.ChatResponse{Text: "must not synthesize"}, nil
	})
	engine := testEngine(t, p, catalog, db)
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: chat, SenderJID: chat, Text: "bikin gambar terus jadiin stiker",
		ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if step != 2 {
		t.Fatalf("provider rounds = %d, want 2 (producer then consumer)", step)
	}
	if len(ran) != 2 || ran[0] != "text2img" || ran[1] != "sticker" {
		t.Fatalf("stages ran = %v, want [text2img sticker]", ran)
	}
	if !round2Offered {
		t.Fatal("media consumer was not offered after the producer's actual artifact")
	}
	if !round2SawHandle {
		t.Fatal("produced handle was not exposed to the next provider round")
	}
	if !res.Terminal || res.NoWork {
		t.Fatalf("result = %+v, want terminal success", res)
	}
}

func offeredTool(req ai.ChatRequest, name string) bool {
	for _, t := range req.Tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

func messagesContain(msgs []ai.Message, substr string) bool {
	for _, m := range msgs {
		if strings.Contains(m.Text, substr) {
			return true
		}
	}
	return false
}
