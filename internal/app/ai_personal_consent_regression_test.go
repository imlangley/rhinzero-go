package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// wireProvider installs a hermetic provider on the live engine (persona cache
// included) without changing the catalog.
func wireProvider(t *testing.T, a *App, p ai.Provider) {
	t.Helper()
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	if deps == nil || deps.AI == nil {
		t.Fatal("runtime did not wire the AI engine")
	}
	deps.AI.Provider = p
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	deps.AI.Prompt.Cache = cache
}

// repeatToolProvider emits its tool call on every request that has no tool
// result yet, and fails the post-tool synthesis. A replayed turn therefore
// executes the mutation a second time unless the frame is marked no-retry.
type repeatToolProvider struct {
	call ai.ToolCall
}

func (p *repeatToolProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	for _, m := range req.Messages {
		if m.Role == ai.RoleTool {
			return ai.ChatResponse{}, errors.New("provider down")
		}
	}
	return ai.ChatResponse{FinishReason: "tool_calls", ToolCalls: []ai.ToolCall{p.call}, Model: "test"}, nil
}

// multiToolProvider emits several tool calls in the first completion.
type multiToolProvider struct {
	calls []ai.ToolCall
	text  string
}

func (p *multiToolProvider) Complete(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
	if len(p.calls) > 0 {
		out := p.calls
		p.calls = nil
		return ai.ChatResponse{FinishReason: "tool_calls", ToolCalls: out, Model: "test"}, nil
	}
	return ai.ChatResponse{Text: p.text, FinishReason: "stop", Model: "test"}, nil
}

type alwaysFailReply struct{}

func (alwaysFailReply) ReplyText(context.Context, string, string, string, string) error {
	return errors.New("send failed")
}
func (alwaysFailReply) React(context.Context, string, string, string) error { return nil }
func (alwaysFailReply) RevokeMessage(context.Context, string, string, string) error {
	return nil
}
func (alwaysFailReply) Send(context.Context, string, *waE2E.Message) error { return nil }

// useNativeChecklistCatalog swaps the live catalog for the non-bridge one that
// retains the native checklist tool. Live turns only expose the bridged action.
func useNativeChecklistCatalog(t *testing.T, a *App) {
	t.Helper()
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	deps.AI.Tools = tools.NewCatalog(nil, tools.CatalogOptions{DB: a.Store})
}

func checklistToolNames(a *App) []string {
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	var out []string
	for _, s := range deps.AI.Tools.AvailableTools(ai.ToolContext{ChatJID: personalChat, SenderJID: personalUser}) {
		if s.Name == "checklist" || s.Name == "action_checklist" {
			out = append(out, s.Name)
		}
	}
	return out
}

// TestAIPersonalConsentSingleChecklistExposure: the live catalog offers exactly
// one checklist mutation implementation (the bridged action).
func TestAIPersonalConsentSingleChecklistExposure(t *testing.T) {
	a, _ := e2eApp(t)
	got := checklistToolNames(a)
	if len(got) != 1 || got[0] != "action_checklist" {
		t.Fatalf("live catalog offers %v, want [action_checklist]", got)
	}
}

// TestAIPersonalConsentNegationZeroWrite: an explicit prohibition in the typed
// text drafts instead of persisting, for checklist and reminder alike.
func TestAIPersonalConsentNegationZeroWrite(t *testing.T) {
	cases := []struct {
		name, call, text, draft string
	}{
		{"checklist jangan disimpan", "action_checklist",
			".rhin bikin checklist belanja: beras, telur. jangan disimpan dulu", "draf checklist"},
		{"checklist jangan simpan", "action_checklist",
			".rhin bikin checklist belanja: beras. jangan simpan", "draf checklist"},
		{"remind jangan disimpan", "action_remind",
			".rhin ingetin minum obat 10 menit lagi, jangan disimpan", "draf reminder"},
		{"remind tidak disimpan", "action_remind",
			".rhin ingetin minum obat 10 menit lagi, tidak disimpan", "draf reminder"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, replies := e2eApp(t)
			args := `{"action":"add","title":"Belanja","items":["beras"]}`
			if strings.HasPrefix(tc.call, "action_remind") {
				args = `{"action":"add","duration":"10 menit","text":"minum obat"}`
			}
			bridgeWireAction(t, a, bridgeActionCall(t, tc.call, args))
			bridgeDispatch(t, a, dmEvent("consent-negation-"+tc.name, personalChat, personalUser, tc.text))

			if joined := strings.Join(replies.texts, "\n"); !strings.Contains(joined, tc.draft) {
				t.Fatalf("reply=%q, want %q", joined, tc.draft)
			}
			if lists, err := a.Store.ListChecklists(context.Background(), personalUser, 10); err != nil || len(lists) != 0 {
				t.Fatalf("negated checklist persisted lists=%+v err=%v", lists, err)
			}
			if rems, err := a.Store.ListReminders(context.Background(), personalUser, 10); err != nil || len(rems) != 0 {
				t.Fatalf("negated reminder persisted rems=%+v err=%v", rems, err)
			}
			rows := passiveLedger(t, a)
			if len(rows) != 1 || rows[0].Command != "rhin" || rows[0].Cost != 1 {
				t.Fatalf("ledger=%+v, want one outer AI row and no child lease", rows)
			}
		})
	}
}

// TestAIPersonalConsentBothToolsWriteOnce: a model that emits both the removed
// native tool and the bridged action cannot persist twice.
func TestAIPersonalConsentBothToolsWriteOnce(t *testing.T) {
	a, _ := e2eApp(t)
	wireProvider(t, a, &multiToolProvider{text: "oke", calls: []ai.ToolCall{
		*bridgeActionCall(t, "checklist", `{"title":"Belanja","items":["beras"]}`),
		*bridgeActionCall(t, "action_checklist", `{"action":"add","title":"Belanja","items":["beras"]}`),
	}})
	bridgeDispatch(t, a, dmEvent("consent-both-tools", personalChat, personalUser,
		".rhin simpan checklist belanja: beras"))

	lists, err := a.Store.ListChecklists(context.Background(), personalUser, 10)
	if err != nil || len(lists) != 1 {
		t.Fatalf("both-tool emission persisted lists=%+v err=%v, want exactly one", lists, err)
	}
	childLeases := 0
	for _, row := range passiveLedger(t, a) {
		if row.Command == "checklist" {
			childLeases++
		}
	}
	if childLeases != 1 {
		t.Fatalf("checklist child leases=%d, want exactly one", childLeases)
	}
}

// TestAIPersonalConsentRetainedNativeNoReplay: the retained (non-bridge) native
// write marks effect/no-retry, so a later provider failure cannot replay the
// turn into a second checklist.
func TestAIPersonalConsentRetainedNativeNoReplay(t *testing.T) {
	a, _ := e2eApp(t)
	useNativeChecklistCatalog(t, a)
	p := &repeatToolProvider{call: *bridgeActionCall(t, "checklist", `{"title":"Belanja","items":["beras"]}`)}
	wireProvider(t, a, p)

	evt := dmEvent("consent-native-retry", personalChat, personalUser, ".rhin simpan checklist belanja: beras")
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch=%v, want Failed", got)
	}
	if lists, err := a.Store.ListChecklists(context.Background(), personalUser, 10); err != nil || len(lists) != 1 {
		t.Fatalf("first attempt lists=%+v err=%v, want one", lists, err)
	}
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery=%v, want Duplicate (no replay after a completed write)", got)
	}
	if lists, err := a.Store.ListChecklists(context.Background(), personalUser, 10); err != nil || len(lists) != 1 {
		t.Fatalf("replayed lists=%+v err=%v, want one", lists, err)
	}
}

// TestAIPersonalConsentBridgedReceiptFailureNoReplay: a bridged checklist whose
// private receipt fails keeps the one row and journals no-retry.
func TestAIPersonalConsentBridgedReceiptFailureNoReplay(t *testing.T) {
	a, _ := e2eApp(t)
	a.Dispatcher.Reply = alwaysFailReply{}
	bridgeWireAction(t, a, bridgeActionCall(t, "action_checklist",
		`{"action":"add","title":"Belanja","items":["beras"]}`))
	evt := groupEvent("consent-bridged-receipt", passiveGroup, personalUser,
		".rhin simpan checklist belanja: beras")

	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch=%v, want Failed", got)
	}
	if lists, err := a.Store.ListChecklists(context.Background(), personalUser, 10); err != nil || len(lists) != 1 {
		t.Fatalf("first attempt lists=%+v err=%v, want one", lists, err)
	}
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery=%v, want Duplicate", got)
	}
	if lists, err := a.Store.ListChecklists(context.Background(), personalUser, 10); err != nil || len(lists) != 1 {
		t.Fatalf("replayed lists=%+v err=%v, want one", lists, err)
	}
}
