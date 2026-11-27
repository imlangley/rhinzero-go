package commands

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// emptyProviderFunc adapts a closure to ai.Provider without any network.
type emptyProviderFunc func(context.Context, ai.ChatRequest) (ai.ChatResponse, error)

func (f emptyProviderFunc) Complete(ctx context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	return f(ctx, req)
}

// emptyAIEngine wires a real pel.Engine over the harness store and a fake
// provider. The persona cache is the tracked repo prompt; nothing touches the
// network. PELEnabled selects the tool loop for the synthesis case.
func emptyAIEngine(t *testing.T, h *harness, provider ai.Provider, pelEnabled bool) *pel.Engine {
	t.Helper()
	cache, err := composer.NewPersonaCache(filepath.Join("..", "..", "persona"))
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	return &pel.Engine{
		Provider: provider,
		Tools: tools.NewCatalog(nil, tools.CatalogOptions{
			SearchBackend: func(context.Context, string) (string, error) { return "synthetic result", nil },
		}),
		DB:     h.db,
		Config: config.Env{PELEnabled: pelEnabled, MaxTokens: 512, MaxToolRounds: 15, PELMaxSearch: 5, PELMaxFetch: 6},
		Prompt: composer.ComposeInput{Cache: cache},
	}
}

// freezeAIRouter registers the AI command family (only) into a fresh registry
// and freezes it onto the harness. newHarness runs Register, which excludes
// the AI family (that lives in RegisterAll), so this adds "rhin" once without
// colliding with the builtins registry.
func freezeAIRouter(t *testing.T, h *harness) {
	t.Helper()
	reg := dispatch.NewRegistry()
	if err := registerAICommands(reg, h.deps); err != nil {
		t.Fatalf("register AI: %v", err)
	}
	h.router = reg.Freeze()
	h.deps.Router = h.router
}

// newPaidDispatcher builds the real guard+credit pipeline over the harness
// router/store, mirroring the dispatch package's test fixture. A non-owner
// sender pays the "rhin" cost (1).
func newPaidDispatcher(t *testing.T, h *harness) *dispatch.Dispatcher {
	t.Helper()
	return &dispatch.Dispatcher{
		Router:  h.router,
		Credits: h.deps.Credits,
		DB:      h.db,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   h.msgr,
		Owner:   func(string, string) bool { return false },
		Config:  func() bool { return true },
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func syntheticBalance(t *testing.T, db *store.DB, jid string) int64 {
	t.Helper()
	p, err := db.GetProfile(context.Background(), credits.CanonicalUserJID(jid))
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	return p.Credits
}

func assertUserOnlyHistory(t *testing.T, db *store.DB, chat string, want int) {
	t.Helper()
	rows, err := db.ListAIMessages(context.Background(), chat, 0)
	if err != nil || len(rows) != want {
		t.Fatalf("history = %+v err=%v, want %d rows", rows, err, want)
	}
	for _, r := range rows {
		if r.Role != string(ai.RoleUser) {
			t.Fatalf("history role = %q, want only user rows", r.Role)
		}
	}
}

func assertNoAIAccounting(t *testing.T, db *store.DB, jid string) {
	t.Helper()
	p, err := db.GetProfile(context.Background(), credits.CanonicalUserJID(jid))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetProfile: %v", err)
	}
	if p != nil && (p.XP != 0 || p.AIUsageCount != 0 || p.CommandCount != 0) {
		t.Fatalf("accounting = xp:%d ai:%d cmd:%d, want 0/0/0", p.XP, p.AIUsageCount, p.CommandCount)
	}
}

func assertRefundedLedger(t *testing.T, db *store.DB, want int) {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&n); err != nil {
		t.Fatalf("ledger count: %v", err)
	}
	if n != want {
		t.Fatalf("ledger rows = %d, want %d", n, want)
	}
	rows, err := db.Query(`SELECT cost, status, refunded FROM credit_transactions`)
	if err != nil {
		t.Fatalf("ledger query: %v", err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var cost, refunded int64
		var status string
		if err := rows.Scan(&cost, &status, &refunded); err != nil {
			t.Fatalf("ledger scan: %v", err)
		}
		if cost != 1 || status != "refunded" || refunded != 1 {
			t.Fatalf("ledger row cost/status/refunded = %d/%s/%d, want 1/refunded/1", cost, status, refunded)
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen != want {
		t.Fatalf("ledger rows scanned = %d, want %d", seen, want)
	}
}

func assertEmptyDispatchState(t *testing.T, db *store.DB, chat string, before int64, wantHistory, wantLedger int) {
	t.Helper()
	if got := syntheticBalance(t, db, chat); got != before {
		t.Fatalf("balance = %d, want %d (full refund)", got, before)
	}
	assertNoAIAccounting(t, db, chat)
	assertUserOnlyHistory(t, db, chat, wantHistory)
	assertRefundedLedger(t, db, wantLedger)
}

// TestRhinEmptyCompletionHandlerIsUsageOutcome proves the .rhin handler turns
// an empty provider completion into the shared usage outcome carrying v1's
// retry hint (rhinService.js:482-499). The handler itself sends nothing: the
// dispatcher owns the single usage message. No assistant row is persisted.
// h.run aborts on error, so the handler is invoked directly.
func TestRhinEmptyCompletionHandlerIsUsageOutcome(t *testing.T) {
	h := newHarness(t)
	h.deps.AI = emptyAIEngine(t, h, emptyProviderFunc(func(context.Context, ai.ChatRequest) (ai.ChatResponse, error) {
		return ai.ChatResponse{Text: " \n\t"}, nil
	}), false)
	freezeAIRouter(t, h)
	const chat = "628120000010@s.whatsapp.net"
	env := ingest.Envelope{
		MessageID: "rhin-empty-handler", ChatJID: chat, SenderJID: chat,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: "rhin", RawArgs: "oi",
	}
	route, ok := h.router.Lookup("rhin")
	if !ok {
		t.Fatal("rhin not registered")
	}
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("rhin", observability.ChatDM), Reply: h.msgr}
	var usage *dispatch.UsageError
	if err := route.Spec.Handler(context.Background(), cc); !errors.As(err, &usage) {
		t.Fatalf("empty completion error = %v, want *dispatch.UsageError", err)
	}
	if usage.Message != "hm? coba ulang / sebut lebih jelas yang mau dicari." {
		t.Fatalf("usage message = %q, want v1's retry hint", usage.Message)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("handler replies = %q, want none (the dispatcher sends the single usage message)", h.msgr.replies)
	}
	assertUserOnlyHistory(t, h.db, chat, 1)
	assertNoAIAccounting(t, h.db, chat)
}

// TestRhinEmptyCompletionDispatcherRefundsOnce drives the real dispatcher for
// the text-only direct and tool-backed synthesis paths. An empty completion is
// a served usage outcome: ResultOK after a full refund, exactly one message
// (v1's retry hint, never a failure line on top), exactly one
// cost-1/refunded/refunded-1 ledger row, no XP/AIUsage/Command counters, and
// user-only history. The frame is journaled as served, so a redelivery of the
// same frame is a terminal duplicate (no second call, no second row).
func TestRhinEmptyCompletionDispatcherRefundsOnce(t *testing.T) {
	cases := []struct {
		name           string
		pel            bool
		text           string
		wantPerAttempt int
		provider       func(calls *int) ai.Provider
	}{
		{
			name: "text-only-direct", pel: false, text: "oi", wantPerAttempt: 1,
			provider: func(calls *int) ai.Provider {
				return emptyProviderFunc(func(context.Context, ai.ChatRequest) (ai.ChatResponse, error) {
					*calls++
					return ai.ChatResponse{Text: " \n\t"}, nil
				})
			},
		},
		{
			name: "tool-synthesis", pel: true, text: "Please research this synthetic subject in detail", wantPerAttempt: 3,
			provider: func(calls *int) ai.Provider {
				step := 0
				return emptyProviderFunc(func(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
					*calls++
					step++
					switch step % 3 {
					case 1:
						return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "s1", Name: "web_search", Arguments: json.RawMessage(`{"query":"x"}`)}}, FinishReason: "tool_calls"}, nil
					case 2:
						return ai.ChatResponse{Text: "done planning"}, nil
					default:
						return ai.ChatResponse{Text: " \n\t"}, nil
					}
				})
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			var calls int
			h.deps.AI = emptyAIEngine(t, h, tc.provider(&calls), tc.pel)
			freezeAIRouter(t, h)
			const chat = "628120000011@s.whatsapp.net"
			if _, err := h.db.GetOrCreateProfile(context.Background(), chat, "Synthetic"); err != nil {
				t.Fatalf("profile: %v", err)
			}
			if err := h.db.AddCredits(context.Background(), chat, 100); err != nil {
				t.Fatalf("fund: %v", err)
			}
			before := syntheticBalance(t, h.db, chat)
			d := newPaidDispatcher(t, h)
			env := ingest.Envelope{
				MessageID: "rhin-empty-" + tc.name, ChatJID: chat, SenderJID: chat,
				Timestamp: time.Now(), Kind: ingest.KindMessage,
				Prefix: ".", Command: "rhin", RawArgs: tc.text,
			}

			if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
				t.Fatalf("dispatch = %v, want OK (empty completion is a served usage outcome)", got)
			}
			assertEmptyDispatchState(t, h.db, chat, before, 1, 1)
			if calls != tc.wantPerAttempt {
				t.Fatalf("provider calls = %d, want %d", calls, tc.wantPerAttempt)
			}

			// Exactly one message: v1 retry hint, with no failure/refund line on top.
			if len(h.msgr.replies) != 1 {
				t.Fatalf("replies = %q, want exactly one", h.msgr.replies)
			}
			if msg := h.msgr.replies[0]; !strings.Contains(msg, "coba ulang") || strings.Contains(msg, "gagal") || strings.Contains(msg, "refund") || strings.Contains(msg, "jangan ulang") {
				t.Fatalf("reply = %q, want the retry hint without failure wording", msg)
			}

			// The frame is already answered: a redelivery is a terminal duplicate,
			// not a second provider call, ledger row or message.
			if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
				t.Fatalf("retry dispatch = %v, want Duplicate (frame already answered)", got)
			}
			assertEmptyDispatchState(t, h.db, chat, before, 1, 1)
			if calls != tc.wantPerAttempt {
				t.Fatalf("provider calls after retry = %d, want %d", calls, tc.wantPerAttempt)
			}

			// The third delivery is a terminal duplicate: no call, no new row.
			if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
				t.Fatalf("third delivery = %v, want Duplicate", got)
			}
			if calls != tc.wantPerAttempt {
				t.Fatalf("provider calls after duplicate = %d, want %d", calls, tc.wantPerAttempt)
			}
			if len(h.msgr.replies) != 1 {
				t.Fatalf("replies after redelivery = %q, want still exactly one", h.msgr.replies)
			}
			assertRefundedLedger(t, h.db, 1)
		})
	}
}
