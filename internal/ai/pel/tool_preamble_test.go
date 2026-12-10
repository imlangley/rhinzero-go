package pel

// tool_preamble_test.go — the once-per-turn waiting line.
//
// The model already writes one short waiting sentence in the planning response
// that carries its tool calls. That sentence used to be dropped. The engine now
// hands it to an optional caller seam right before the FIRST tool of the turn
// executes, so the user sees an in-persona acknowledgement while the tool runs:
// no extra provider call, no keyword routing, no second line on later rounds.
// The seam is caller-wired progress text; nothing here is a final reply, a
// persisted turn or a claimed effect.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// preambleTurn wires one fake action backend, a scripted provider and a
// recording OnToolStart callback for a single turn.
type preambleTurn struct {
	t             *testing.T
	db            *store.DB
	steps         []func(ai.ChatRequest) ai.ChatResponse
	order         []string
	acks          []string
	ran           int
	rounds        int
	continueFirst bool
	errAck        error
}

func newPreambleTurn(t *testing.T, steps ...func(ai.ChatRequest) ai.ChatResponse) *preambleTurn {
	t.Helper()
	return &preambleTurn{t: t, db: testDB(t), steps: steps}
}

func (p *preambleTurn) catalog() *tools.Catalog {
	return tools.NewCatalog(tools.NewCommandTools(
		func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
			p.order = append(p.order, "tool")
			p.ran++
			res := ai.ToolResult{Content: "aksi selesai", Terminal: true}
			if p.continueFirst && p.ran == 1 {
				res.Continue, res.ContinueSet = true, true
			}
			return res, nil
		}), tools.CatalogOptions{})
}

func (p *preambleTurn) run(ctx context.Context, text string) (TurnResult, error) {
	p.t.Helper()
	pv := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		p.rounds++
		if p.rounds > len(p.steps) {
			p.t.Fatalf("unexpected provider round %d (want at most %d)", p.rounds, len(p.steps))
		}
		return p.steps[p.rounds-1](req), nil
	})
	engine := testEngine(p.t, pv, p.catalog(), p.db)
	return engine.RunTurn(ctx, TurnRequest{
		ChatJID: multiToolChat, SenderJID: multiToolChat, Text: text,
		ToolContext: ai.ToolContext{ChatJID: multiToolChat, SenderJID: multiToolChat},
		OnToolStart: func(_ context.Context, line string) error {
			p.order = append(p.order, "ack")
			p.acks = append(p.acks, line)
			return p.errAck
		},
	})
}

func (p *preambleTurn) rows() []store.AIMessage {
	p.t.Helper()
	rows, err := p.db.ListAIMessages(context.Background(), multiToolChat, 0)
	if err != nil {
		p.t.Fatalf("ListAIMessages: %v", err)
	}
	return rows
}

// The planning sentence reaches the caller before the tool runs, exactly once,
// and is never stored as the turn's final reply.
func TestToolPreambleUsesPlanningTextBeforeFirstTool(t *testing.T) {
	const planning = "sebentar, gua buka menu-nya dulu ya"
	p := newPreambleTurn(t, func(ai.ChatRequest) ai.ChatResponse {
		return ai.ChatResponse{Model: "test", Text: planning, ToolCalls: []ai.ToolCall{
			toolCall("1", "action_menu", `{}`),
		}}
	})
	res, err := p.run(context.Background(), "menu dong")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(p.acks) != 1 || p.acks[0] != planning {
		t.Fatalf("acks = %q, want one %q", p.acks, planning)
	}
	if got := strings.Join(p.order, ","); got != "ack,tool" {
		t.Fatalf("order = %q, want the ack before the tool", got)
	}
	if !res.Terminal || res.ToolsInvoked != 1 {
		t.Fatalf("result = %+v, want one terminal delivery", res)
	}
	if rows := p.rows(); len(rows) != 2 || rows[1].Content != "aksi selesai" {
		t.Fatalf("stored rows = %+v, want the action summary, not the ack", rows)
	}
}

// One turn = one waiting line: a later round that hands off to another action
// must not send a second acknowledgement.
func TestToolPreambleOncePerTurn(t *testing.T) {
	p := newPreambleTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", Text: "bentar ya, gua siapin dulu", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_menu", `{}`),
			}}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", Text: "lanjut, ini hasilnya", ToolCalls: []ai.ToolCall{
				toolCall("2", "action_checklist", `{"action":"add","title":"Belanja","items":["beras"]}`),
			}}
		},
	)
	p.continueFirst = true
	if _, err := p.run(context.Background(), "siapin menu terus checklist belanja"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if p.rounds != 2 {
		t.Fatalf("provider rounds = %d, want 2", p.rounds)
	}
	if len(p.acks) != 1 {
		t.Fatalf("acks = %q, want exactly one per turn", p.acks)
	}
	if p.ran != 2 {
		t.Fatalf("tools ran = %d, want 2", p.ran)
	}
}

// A blank, oversize or tool-syntax planning response sends no waiting line at
// all: V1 never fabricated a preamble, and a partial answer is never clipped
// into a misleading ack. The tool still runs.
func TestToolPreambleSkipsEmptyOrInvalid(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
	}{
		{"blank", ""},
		{"whitespace", "   \n\t "},
		{"oversize", strings.Repeat("a", toolPreambleMaxRunes+1)},
		{"leaked tool json", `{"tool_calls":[{"name":"action_menu","arguments":{}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPreambleTurn(t, func(ai.ChatRequest) ai.ChatResponse {
				return ai.ChatResponse{Model: "test", Text: tc.text, ToolCalls: []ai.ToolCall{
					toolCall("1", "action_menu", `{}`),
				}}
			})
			if _, err := p.run(context.Background(), "menu dong"); err != nil {
				t.Fatalf("RunTurn: %v", err)
			}
			if len(p.acks) != 0 {
				t.Fatalf("acks = %q, want no fabricated waiting line", p.acks)
			}
			if p.ran != 1 {
				t.Fatalf("tools ran = %d, want the tool to still run", p.ran)
			}
		})
	}
}

// A plain direct reply (no tool call) sends no waiting line at all.
func TestToolPreambleSkippedOnDirectText(t *testing.T) {
	p := newPreambleTurn(t, func(ai.ChatRequest) ai.ChatResponse {
		return ai.ChatResponse{Model: "fast", Text: "oi juga"}
	})
	res, err := p.run(context.Background(), "oi")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(p.acks) != 0 {
		t.Fatalf("acks = %q, want none on a direct reply", p.acks)
	}
	if res.Path != ai.PathDirectDefault {
		t.Fatalf("path = %v, want the direct path", res.Path)
	}
}

// A callback failure aborts the turn BEFORE any tool runs, keeps the cause and
// stores no assistant row: the ack is progress, not a claimed effect.
func TestToolPreambleErrorAbortsBeforeTools(t *testing.T) {
	sentinel := errors.New("progress send failed")
	p := newPreambleTurn(t, func(ai.ChatRequest) ai.ChatResponse {
		return ai.ChatResponse{Model: "test", Text: "bentar ya", ToolCalls: []ai.ToolCall{
			toolCall("1", "action_menu", `{}`),
		}}
	})
	p.errAck = sentinel
	res, err := p.run(context.Background(), "menu dong")
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want the callback cause", err)
	}
	if p.ran != 0 {
		t.Fatalf("tools ran = %d, want none after a failed ack", p.ran)
	}
	if res.Terminal || res.ToolsInvoked != 0 {
		t.Fatalf("result = %+v, want no delivery and no tool count", res)
	}
	if rows := p.rows(); len(rows) != 1 || rows[0].Role != "user" {
		t.Fatalf("stored rows = %+v, want only the user message", rows)
	}
}

// A canceled turn sends no waiting line and runs no tool; the cancellation is
// still visible to the caller.
func TestToolPreambleRespectsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newPreambleTurn(t, func(ai.ChatRequest) ai.ChatResponse {
		cancel()
		return ai.ChatResponse{Model: "test", Text: "bentar ya", ToolCalls: []ai.ToolCall{
			toolCall("1", "action_menu", `{}`),
		}}
	})
	_, err := p.run(ctx, "menu dong")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(p.acks) != 0 || p.ran != 0 {
		t.Fatalf("acks = %q ran = %d, want neither after cancellation", p.acks, p.ran)
	}
}
