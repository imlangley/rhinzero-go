package commands

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// aiConfirmHarness rebuilds the router with the ai_confirm route and the same
// Confirms instance the reset handler uses.
func aiConfirmHarness(t *testing.T) *harness {
	t.Helper()
	h, _ := rhinHarness(t)
	confirms := NewConfirms(h.deps)
	h.deps.Confirms = confirms
	reg := dispatch.NewRegistry()
	if err := Register(reg, h.deps); err != nil {
		t.Fatal(err)
	}
	if err := registerAICommands(reg, h.deps); err != nil {
		t.Fatal(err)
	}
	if err := confirms.Register(reg); err != nil {
		t.Fatal(err)
	}
	h.reg = reg
	h.router = reg.Freeze()
	h.deps.Router = h.router
	return h
}

func confirmButtonIDs(t *testing.T, msg *waE2E.Message) (confirm, cancel string) {
	t.Helper()
	buttons := msg.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()
	if len(buttons) != 2 {
		t.Fatalf("buttons=%d, want confirm+batal", len(buttons))
	}
	for i, b := range buttons {
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &p); err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(p.ID)
		if len(fields) != 2 || fields[0] != ".ai_confirm" {
			t.Fatalf("button id=%q, want .ai_confirm <token>", p.ID)
		}
		if i == 0 {
			confirm = fields[1]
		} else {
			cancel = fields[1]
		}
	}
	return confirm, cancel
}

func clickConfirm(t *testing.T, h *harness, env ingest.Envelope, token string, owner bool) error {
	t.Helper()
	route, ok := h.router.Lookup("ai_confirm")
	if !ok {
		t.Fatal("ai_confirm route missing")
	}
	env.Command = "ai_confirm"
	env.RawArgs = token
	env.Args = []string{token}
	env.MessageID = "click-" + token
	cc := &dispatch.CommandContext{
		Envelope: env, IsOwner: owner, Reply: h.msgr,
		Timer: observability.StartTiming("ai_confirm", observability.ChatDM),
	}
	return route.Spec.Handler(context.Background(), cc)
}

func resetPickerButtonIDs(t *testing.T, msg *waE2E.Message) map[string]string {
	t.Helper()
	buttons := msg.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()
	out := make(map[string]string, len(buttons))
	for _, b := range buttons {
		var p struct {
			DisplayText string `json:"display_text"`
			ID          string `json:"id"`
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &p); err != nil {
			t.Fatal(err)
		}
		out[p.ID] = p.DisplayText
	}
	return out
}

// TestAIParityResetPickerOwnerScopes: the no-arg picker offers bulk resets only
// to the owner; non-owner keeps the safe current-chat choice. The actual bulk
// scopes still go through their existing owner guard and confirmation.
func TestAIParityResetPickerOwnerScopes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		owner bool
		want  []string
	}{
		{name: "owner", owner: true, want: []string{".resetaichat current", ".resetaichat private_all", ".resetaichat group_all"}},
		{name: "non-owner", owner: false, want: []string{".resetaichat current"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := aiConfirmHarness(t)
			var sent []*waE2E.Message
			h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
				sent = append(sent, msg)
				return nil
			})
			if err := callReset(t, h, resetEnv(userJID, userJID, "resetaichat", ""), tc.owner); err != nil {
				t.Fatal(err)
			}
			if len(sent) != 1 {
				t.Fatalf("picker sends=%d, want 1", len(sent))
			}
			ids := resetPickerButtonIDs(t, sent[0])
			if len(ids) != len(tc.want) {
				t.Fatalf("picker buttons=%v, want %v", ids, tc.want)
			}
			for _, id := range tc.want {
				if ids[id] == "" {
					t.Errorf("picker missing button %q in %v", id, ids)
				}
			}
		})
	}
}

// TestAIParityResetBulkOwnerBarrier: non-owner bulk reset is denied with the row
// untouched; owner gets one offer, the namespace delete happens only on Ya, and
// other chats are untouched.
func TestAIParityResetBulkOwnerBarrier(t *testing.T) {
	const group, private = "120363000000000001@g.us", "6281111111111@s.whatsapp.net"
	h := aiConfirmHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	h.deps.RunAIReset = func(ctx context.Context, chat string) error {
		return h.deps.DB.ResetAIChat(ctx, chat)
	}
	seedAIMessage(t, h.deps.DB, group)
	seedAIMessage(t, h.deps.DB, private)

	var usage *dispatch.UsageError
	if err := callReset(t, h, resetEnv(group, userJID, "resetaichat", "group_all", "group_all"), false); !errors.As(err, &usage) {
		t.Fatalf("non-owner bulk reset = %v, want UsageError", err)
	}
	if len(sent) != 0 || countAIMessages(t, h.deps.DB, group) != 1 {
		t.Fatal("non-owner bulk reset offered or mutated")
	}

	if err := callReset(t, h, resetEnv(group, userJID, "resetaichat", "group_all", "group_all"), true); err != nil {
		t.Fatalf("owner offer: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive=%d, want one offer", len(sent))
	}
	if countAIMessages(t, h.deps.DB, group) != 1 || countAIMessages(t, h.deps.DB, private) != 1 {
		t.Fatal("offer deleted rows")
	}
	confirm, _ := confirmButtonIDs(t, sent[0])

	clickEnv := resetEnv(group, userJID, "ai_confirm", confirm, confirm)
	if err := clickConfirm(t, h, clickEnv, confirm, true); err != nil {
		t.Fatalf("Ya click: %v", err)
	}
	if countAIMessages(t, h.deps.DB, group) != 0 {
		t.Fatal("group namespace survived Ya")
	}
	if countAIMessages(t, h.deps.DB, private) != 1 {
		t.Fatal("group_all touched a private chat")
	}
	if len(h.msgr.replies) == 0 || !strings.Contains(h.msgr.replies[len(h.msgr.replies)-1], "1 chat") {
		t.Fatalf("status reply=%v", h.msgr.replies)
	}

	// Replay of the consumed token is a usage error with no second effect.
	usage = nil
	if err := clickConfirm(t, h, clickEnv, confirm, true); !errors.As(err, &usage) {
		t.Fatalf("replay = %v, want UsageError", err)
	}
}

// TestAIParityConfirmPendingBounded: successful offers never grow the pending
// map without bound, capacity rejects cleanly (no half Ya/Batal pair), and
// expiry is pruned before the next append.
func TestAIParityConfirmPendingBounded(t *testing.T) {
	h := aiConfirmHarness(t)
	h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error { return nil })
	env := resetEnv(userJID, userJID, "resetaichat", "private_all", "private_all")
	payload := ConfirmPayload{Kind: "reset_bulk", Scope: "private_all"}
	accepted := 0
	for i := 0; i < aiConfirmMax; i++ {
		if err := h.deps.Confirms.Offer(context.Background(), h.msgr, env, "p", "f", "Ya", payload); err != nil {
			break
		}
		accepted++
	}
	c := h.deps.Confirms
	c.mu.Lock()
	if len(c.pending) > aiConfirmMax {
		t.Fatalf("pending=%d, want <=%d", len(c.pending), aiConfirmMax)
	}
	if accepted != aiConfirmMax/2 {
		t.Fatalf("accepted=%d offers, want %d full pairs", accepted, aiConfirmMax/2)
	}
	c.mu.Unlock()
	// The next offer is rejected whole: no orphan first token.
	if err := c.Offer(context.Background(), h.msgr, env, "p", "f", "Ya", payload); err == nil {
		t.Fatal("over-capacity offer accepted")
	}
	c.mu.Lock()
	if len(c.pending) != aiConfirmMax {
		t.Fatalf("rejected offer changed pending to %d", len(c.pending))
	}
	for _, e := range c.pending {
		e.exp = time.Now().Add(-time.Minute)
	}
	c.mu.Unlock()

	if err := c.Offer(context.Background(), h.msgr, env, "p", "f", "Ya", payload); err != nil {
		t.Fatalf("offer after expiry: %v", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) != 2 {
		t.Fatalf("after expiry pending=%d, want 2", len(c.pending))
	}
}

// TestAIParityBulkResetScopeValidated: an unknown stored scope never falls back
// to the private namespace.
func TestAIParityBulkResetScopeValidated(t *testing.T) {
	h := aiConfirmHarness(t)
	seedAIMessage(t, h.deps.DB, userJID)
	cc := &dispatch.CommandContext{
		Envelope: resetEnv(userJID, userJID, "ai_confirm", "bogus", "bogus"),
		IsOwner:  true, Reply: h.msgr,
		Timer: observability.StartTiming("ai_confirm", observability.ChatDM),
	}
	var usage *dispatch.UsageError
	if err := h.deps.Confirms.runBulkReset(context.Background(), cc, "bogus"); !errors.As(err, &usage) {
		t.Fatalf("unknown scope = %v, want UsageError", err)
	}
	if countAIMessages(t, h.deps.DB, userJID) != 1 {
		t.Fatal("unknown scope deleted rows")
	}
}

// sibling tokens are all UsageError with no submitted reset.
// TestAIParityBulkResetStopsOnCancel: caller cancellation stops the loop and
// reports actual partial effects, without touching the remaining chats.
func TestAIParityBulkResetStopsOnCancel(t *testing.T) {
	h := aiConfirmHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	chats := []string{"6281111111111@s.whatsapp.net", "6282222222222@s.whatsapp.net", "6283333333333@s.whatsapp.net"}
	for _, chat := range chats {
		seedAIMessage(t, h.deps.DB, chat)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls []string
	h.deps.RunAIReset = func(rctx context.Context, chat string) error {
		calls = append(calls, chat)
		if len(calls) == 1 {
			return nil
		}
		cancel()
		return rctx.Err()
	}
	if err := callReset(t, h, resetEnv(userJID, userJID, "resetaichat", "private_all", "private_all"), true); err != nil {
		t.Fatalf("offer: %v", err)
	}
	confirm, _ := confirmButtonIDs(t, sent[len(sent)-1])
	click := resetEnv(userJID, userJID, "ai_confirm", confirm, confirm)
	route, _ := h.router.Lookup("ai_confirm")
	cc := &dispatch.CommandContext{Envelope: click, IsOwner: true, Reply: h.msgr, Timer: observability.StartTiming("ai_confirm", observability.ChatDM)}
	if err := route.Spec.Handler(ctx, cc); err != nil {
		t.Fatalf("canceled bulk: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("calls=%v, want the loop to stop before the third chat", calls)
	}
	last := h.msgr.replies[len(h.msgr.replies)-1]
	if !strings.Contains(last, "1 dari 3") || !strings.Contains(last, "dibatalkan") {
		t.Fatalf("partial status=%q", last)
	}
}

func TestAIParityConfirmScope(t *testing.T) {
	const chat = "6281111111111@s.whatsapp.net"
	h := aiConfirmHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	var submitted []string
	h.deps.RunAIReset = func(_ context.Context, chatJID string) error {
		submitted = append(submitted, chatJID)
		return nil
	}
	seedAIMessage(t, h.deps.DB, chat)

	offer := func() (string, string) {
		t.Helper()
		if err := callReset(t, h, resetEnv(chat, userJID, "resetaichat", "private_all", "private_all"), true); err != nil {
			t.Fatal(err)
		}
		return confirmButtonIDs(t, sent[len(sent)-1])
	}
	assertUsage := func(name string, err error) {
		t.Helper()
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) {
			t.Fatalf("%s = %v, want UsageError", name, err)
		}
	}

	confirm, _ := offer()
	assertUsage("foreign sender", clickConfirm(t, h, resetEnv(chat, "6289999999999@s.whatsapp.net", "ai_confirm", confirm, confirm), confirm, true))
	assertUsage("foreign chat", clickConfirm(t, h, resetEnv("other@s.whatsapp.net", userJID, "ai_confirm", confirm, confirm), confirm, true))
	assertUsage("random token", clickConfirm(t, h, resetEnv(chat, userJID, "ai_confirm", "nope", "nope"), "nope", true))

	h.deps.Confirms.mu.Lock()
	h.deps.Confirms.pending[confirm].exp = time.Now().Add(-time.Minute)
	h.deps.Confirms.mu.Unlock()
	assertUsage("expired", clickConfirm(t, h, resetEnv(chat, userJID, "ai_confirm", confirm, confirm), confirm, true))
	if len(submitted) != 0 {
		t.Fatalf("denied clicks submitted %v", submitted)
	}

	confirm, _ = offer()
	if err := clickConfirm(t, h, resetEnv(chat, userJID, "ai_confirm", confirm, confirm), confirm, true); err != nil {
		t.Fatalf("valid click: %v", err)
	}
	if len(submitted) != 1 || submitted[0] != chat {
		t.Fatalf("submitted=%v, want one job for %s", submitted, chat)
	}
	assertUsage("replay", clickConfirm(t, h, resetEnv(chat, userJID, "ai_confirm", confirm, confirm), confirm, true))

	confirm, cancel := offer()
	if err := clickConfirm(t, h, resetEnv(chat, userJID, "ai_confirm", cancel, cancel), cancel, true); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	assertUsage("sibling after cancel", clickConfirm(t, h, resetEnv(chat, userJID, "ai_confirm", confirm, confirm), confirm, true))
	if len(submitted) != 1 {
		t.Fatalf("cancel/sibling submitted %v", submitted)
	}

	// A saturated/stopped barrier reports its real cause, never a claimed reset
	// that was actually dropped.
	h.deps.RunAIReset = func(context.Context, string) error { return ErrAIResetQueueFull }
	confirm, _ = offer()
	if err := clickConfirm(t, h, resetEnv(chat, userJID, "ai_confirm", confirm, confirm), confirm, true); !errors.Is(err, ErrAIResetQueueFull) {
		t.Fatalf("lane full = %v, want ErrAIResetQueueFull", err)
	}

	// No barrier runtime (headless) must refuse, not delete behind live work.
	h.deps.RunAIReset = nil
	confirm, _ = offer()
	assertUsage("no barrier runtime", clickConfirm(t, h, resetEnv(chat, userJID, "ai_confirm", confirm, confirm), confirm, true))
	if countAIMessages(t, h.deps.DB, chat) != 1 {
		t.Fatal("headless bulk reset deleted without a barrier")
	}

	// Partial completion is reported as partial, never as full success.
	const other = "6282222222222@s.whatsapp.net"
	seedAIMessage(t, h.deps.DB, other)
	h.deps.RunAIReset = func(ctx context.Context, chatJID string) error {
		if chatJID == other {
			return ErrAIResetQueueFull
		}
		return h.deps.DB.ResetAIChat(ctx, chatJID)
	}
	confirm, _ = offer()
	if err := clickConfirm(t, h, resetEnv(chat, userJID, "ai_confirm", confirm, confirm), confirm, true); err != nil {
		t.Fatalf("partial click: %v", err)
	}
	last := h.msgr.replies[len(h.msgr.replies)-1]
	if !strings.Contains(last, "1 dari 2") || !strings.Contains(last, "antrean AI penuh") {
		t.Fatalf("partial status=%q", last)
	}
}

// TestAIImageSearchConfirmTokens is source-only regression coverage for the new
// image_search kind: executor runs once, never for foreign/expired/cancelled
// tokens, and a failed prompt send drops both siblings before returning.
func TestAIImageSearchConfirmTokens(t *testing.T) {
	cases := []string{"confirm_once", "foreign", "expired", "cancel", "failed_offer"}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			h := aiConfirmHarness(t)
			c := h.deps.Confirms
			var sent []*waE2E.Message
			sendErr := errors.New("ambiguous send")
			h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
				sent = append(sent, msg)
				if name == "failed_offer" {
					return sendErr
				}
				return nil
			})
			runs := 0
			c.SetGroupExecutor(func(_ context.Context, inv dispatch.NestedInvocation) error {
				runs++
				if inv.Command != "danbooru" || inv.RawArgs != "--confirm --geser 10 sakura --nsfw" {
					t.Fatalf("trusted invocation=%+v", inv)
				}
				return nil
			})
			env := resetEnv(userJID, userJID, "rhin", "", "")
			err := c.Offer(context.Background(), h.msgr, env, "Danbooru NSFW/eksplisit?", "tap Ya", "Ya",
				ConfirmPayload{Kind: "image_search", Inv: dispatch.NestedInvocation{Command: "danbooru", RawArgs: "--confirm --geser 10 sakura --nsfw"}})
			if name == "failed_offer" {
				if !errors.Is(err, sendErr) {
					t.Fatalf("offer err=%v", err)
				}
				c.mu.Lock()
				left := len(c.pending)
				c.mu.Unlock()
				if left != 0 || runs != 0 {
					t.Fatalf("failed offer pending=%d runs=%d", left, runs)
				}
				return
			}
			if err != nil || len(sent) != 1 {
				t.Fatalf("offer err=%v sends=%d", err, len(sent))
			}
			confirm, cancel := confirmButtonIDs(t, sent[0])
			var usage *dispatch.UsageError
			switch name {
			case "foreign":
				foreign := env
				foreign.ChatJID = "another@g.us"
				if err := clickConfirm(t, h, foreign, confirm, false); !errors.As(err, &usage) {
					t.Fatalf("foreign click=%v", err)
				}
			case "expired":
				c.mu.Lock()
				c.pending[confirm].exp = time.Now().Add(-time.Minute)
				c.mu.Unlock()
				if err := clickConfirm(t, h, env, confirm, false); !errors.As(err, &usage) {
					t.Fatalf("expired click=%v", err)
				}
			case "cancel":
				if err := clickConfirm(t, h, env, cancel, false); err != nil {
					t.Fatalf("cancel click=%v", err)
				}
				if err := clickConfirm(t, h, env, confirm, false); !errors.As(err, &usage) {
					t.Fatalf("cancel sibling click=%v", err)
				}
			case "confirm_once":
				if err := clickConfirm(t, h, env, confirm, false); err != nil {
					t.Fatalf("confirm click=%v", err)
				}
				if err := clickConfirm(t, h, env, confirm, false); !errors.As(err, &usage) {
					t.Fatalf("replay click=%v", err)
				}
			}
			want := 0
			if name == "confirm_once" {
				want = 1
			}
			if runs != want {
				t.Fatalf("runs=%d, want %d", runs, want)
			}
		})
	}
}
