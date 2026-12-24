package app

// ai_multitool_flow_test.go — a multi-call batch that stops on a stage awaiting
// the user. A confirmation prompt or an interactive picker already owns the
// delivery: later calls the model emitted in the same batch must not run, and
// the turn records a neutral pending line instead of claiming the mutation ran.

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/store"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// batchCallProvider emits every call in ONE response; a second round means the
// engine ignored the awaiting stage and asked the model again.
type batchCallProvider struct {
	reqs  []ai.ChatRequest
	calls []ai.ToolCall
}

func (p *batchCallProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.reqs = append(p.reqs, req)
	if len(p.reqs) == 1 {
		return ai.ChatResponse{Model: "test", FinishReason: "tool_calls", ToolCalls: p.calls}, nil
	}
	return ai.ChatResponse{Model: "test", Text: "must not run a second round"}, nil
}

// TestAIMultiToolConfirmationStopsBatch: a group mutation needs the clicker's
// confirmation. The search the model also emitted in that batch must not run,
// nothing may be mutated, and no assistant turn may claim it was executed.
func TestAIMultiToolConfirmationStopsBatch(t *testing.T) {
	const (
		chat   = "120363021212121299@g.us"
		sender = "6282222222222@s.whatsapp.net"
		target = "6283333333333@s.whatsapp.net"
	)
	a, _ := e2eApp(t)
	interactive := &captureInteractive{}
	actions := &recordingGroupActions{}
	deps := a.pending.cmdDeps
	deps.InteractiveSender = interactive
	deps.GroupsTransport = actions
	deps.GroupLister = &confirmGroupLister{
		info:    commands.GroupDetail{JID: chat, IsUserAdmin: true, IsBotAdmin: true},
		members: []string{target},
	}
	a.pending.dispatcher.Groups = bridgeAdminInspector{}
	tr := newSearchTransport(t)
	tr.attach(t, a)
	wirePassive(t, a, "unused", false)
	p := &batchCallProvider{calls: []ai.ToolCall{
		*bridgeActionCall(t, "action_kick", `{"target":"6283333333333"}`),
		*bridgeActionCall(t, "action_image_search", `{"source":"google","query":"sakura"}`),
	}}
	wireChainProvider(t, a, p)

	src := groupEvent("multitool-confirm-src", chat, sender, ".rhin kick dia terus cari gambar sakura")
	src.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String(".rhin kick dia terus cari gambar sakura"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{target}},
	}}
	bridgeDispatch(t, a, src)

	if len(p.reqs) != 1 {
		t.Fatalf("provider rounds=%d, want the single planning round", len(p.reqs))
	}
	if len(interactive.sent) != 1 || actions.kicks != 0 {
		t.Fatalf("offers=%d kicks=%d, want one confirmation and no mutation", len(interactive.sent), actions.kicks)
	}
	if tr.total() != 0 {
		t.Fatalf("search ran after an awaiting confirmation (%d fetches)", tr.total())
	}
	rows, err := a.Store.ListAIMessages(context.Background(), chat, 0)
	if err != nil {
		t.Fatalf("ListAIMessages: %v", err)
	}
	assertPendingNote(t, rows)
}

// TestAIMultiToolOutputAwaitingStopsBatch: an interactive picker delivered to the
// chat awaits the user's choice. The search the model also emitted in the same
// batch must not run, and the turn keeps a pending note instead of a delivered
// claim.
func TestAIMultiToolOutputAwaitingStopsBatch(t *testing.T) {
	a, _ := e2eApp(t)
	interactive := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = interactive
	tr := newSearchTransport(t)
	tr.attach(t, a)
	wirePassive(t, a, "unused", false)
	p := &batchCallProvider{calls: []ai.ToolCall{
		*bridgeActionCall(t, "action_image_source_chooser", `{"msg":"pilih sumber","query":"sakura"}`),
		*bridgeActionCall(t, "action_image_search", `{"source":"google","query":"sakura"}`),
	}}
	wireChainProvider(t, a, p)

	bridgeDispatch(t, a, dmEvent("multitool-chooser", passiveUser, passiveUser, "cari gambar sakura, pilih sumbernya"))

	if len(p.reqs) != 1 {
		t.Fatalf("provider rounds=%d, want the single planning round", len(p.reqs))
	}
	if len(interactive.sent) != 1 {
		t.Fatalf("interactive messages=%d, want the one picker", len(interactive.sent))
	}
	if tr.total() != 0 {
		t.Fatalf("search ran after an awaiting picker (%d fetches)", tr.total())
	}
	rows, err := a.Store.ListAIMessages(context.Background(), passiveUser, 0)
	if err != nil {
		t.Fatalf("ListAIMessages: %v", err)
	}
	assertPendingNote(t, rows)
}

// assertPendingNote keeps the truthful pending history: the turn records the
// awaiting state (sending a picker/confirmation is real work) and never claims
// the awaited action was executed or delivered.
func assertPendingNote(t *testing.T, rows []store.AIMessage) {
	t.Helper()
	if len(rows) != 2 {
		t.Fatalf("persisted rows=%d, want the user turn plus one pending note: %+v", len(rows), rows)
	}
	pending := rows[1]
	if pending.Role != "assistant" || !strings.Contains(pending.Content, "menunggu") ||
		!strings.Contains(pending.Content, "belum dijalankan") {
		t.Fatalf("pending note = %q, want an explicit awaiting state", pending.Content)
	}
	for _, claim := range []string{"confirmation sent", "Output delivered", "delivered:"} {
		if strings.Contains(pending.Content, claim) {
			t.Fatalf("pending note claims an executed action: %q", pending.Content)
		}
	}
}
