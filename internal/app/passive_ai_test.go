package app

// passive_ai_test.go — the passive auto-AI path after coalescing was removed.
// Every passive bubble gets its OWN immediate AI job and its OWN lease; there is
// no debounce window, no burst registry and no merged turn. These tests pin the
// operator requirement: rapid bubbles are answered per bubble (V1-like) and each
// original frame is billed independently.

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// passiveProvider is a thread-safe hermetic provider for the scheduled path; it
// records only the call count, which is what the per-bubble contract checks.
type passiveProvider struct {
	mu    sync.Mutex
	calls int
	sig   chan struct{}
}

func (p *passiveProvider) Complete(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	if p.sig != nil {
		select {
		case p.sig <- struct{}{}:
		default:
		}
	}
	return ai.ChatResponse{Text: "oke"}, nil
}

func (p *passiveProvider) snapshot() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// wirePassiveScheduled enables private auto-AI, installs the provider and a
// thread-safe reply recorder, seeds credits and attaches a scheduler so
// HandleInboundMessage takes the live async lane.
func wirePassiveScheduled(t *testing.T, p *passiveProvider, media bool) (*App, *waitingReply) {
	t.Helper()
	a := scheduledApp(t)
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIInteractive.Private = true
		return nil
	}); err != nil {
		t.Fatalf("auto-AI config: %v", err)
	}
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	deps.AI.Provider = p
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	deps.AI.Prompt.Cache = cache
	if media {
		data := passivePNG(t)
		deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
			return data, "image/png", nil
		}
	}
	reply := &waitingReply{got: make(chan string, 16)}
	a.Dispatcher.Reply = reply
	if _, err := a.Store.GetOrCreateProfile(context.Background(), passiveUser, "tester"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := a.Store.AddCredits(context.Background(), passiveUser, 100); err != nil {
		t.Fatalf("credits: %v", err)
	}
	// Deterministic funding: the daily allowance must not mask the granted balance.
	if err := a.Store.SetDailyCredits(context.Background(), passiveUser, 0, credits.WIBWindow(time.Now()).Key); err != nil {
		t.Fatalf("daily credits: %v", err)
	}
	return a, reply
}

// waitSchedIdle waits until the AI lane has no running or queued job, so a
// ledger/call-count assertion is not a race against the worker.
func waitSchedIdle(t *testing.T, s *scheduler) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := s.status()
		if st.Busy == 0 && st.Queued == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("AI lane stayed busy: %+v", s.status())
}

// TestPassiveBubblesAreNotCoalesced is the core regression: two bubbles from one
// sender are TWO provider turns and TWO committed cost-1 leases. Under the old
// 800ms coalescing window this produced one call and one reply.
func TestPassiveBubblesAreNotCoalesced(t *testing.T) {
	p := &passiveProvider{sig: make(chan struct{}, 8)}
	a, reply := wirePassiveScheduled(t, p, false)
	for _, id := range []string{"NB1", "NB2"} {
		msg := &waE2E.Message{Conversation: proto.String("halo " + id)}
		if got := a.HandleInboundMessage(context.Background(), passiveEvent(id, passiveChat, passiveUser, msg)); got != dispatch.ResultOK {
			t.Fatalf("admission %s = %v, want OK", id, got)
		}
	}
	for i := 0; i < 2; i++ {
		select {
		case <-reply.got:
		case <-time.After(5 * time.Second):
			t.Fatalf("bubble %d produced no reply", i+1)
		}
	}
	waitSchedIdle(t, a.sched)
	if calls := p.snapshot(); calls != 2 {
		t.Fatalf("provider calls = %d, want 2 (one turn per bubble)", calls)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 2 {
		t.Fatalf("ledger = %+v, want one row per bubble", rows)
	}
	for i, r := range rows {
		if r.Command != "rhin" || r.Cost != 1 || r.Status != "committed" {
			t.Fatalf("row %d = %+v, want committed cost 1", i, r)
		}
	}
}

// TestPassiveImageBubblesBilledIndependently proves the 5-credit image price is
// committed per original image bubble, not once for a merged turn.
func TestPassiveImageBubblesBilledIndependently(t *testing.T) {
	p := &passiveProvider{sig: make(chan struct{}, 8)}
	a, reply := wirePassiveScheduled(t, p, true)
	for _, id := range []string{"IB1", "IB2"} {
		if got := a.HandleInboundMessage(context.Background(), passiveEvent(id, passiveChat, passiveUser, passiveImage("apa ini"))); got != dispatch.ResultOK {
			t.Fatalf("admission %s = %v, want OK", id, got)
		}
	}
	for i := 0; i < 2; i++ {
		select {
		case <-reply.got:
		case <-time.After(5 * time.Second):
			t.Fatalf("image bubble %d produced no reply", i+1)
		}
	}
	waitSchedIdle(t, a.sched)
	if calls := p.snapshot(); calls != 2 {
		t.Fatalf("provider calls = %d, want 2", calls)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 2 {
		t.Fatalf("ledger = %+v, want two rows", rows)
	}
	for i, r := range rows {
		if r.Cost != 5 || r.Status != "committed" {
			t.Fatalf("row %d = %+v, want committed cost 5", i, r)
		}
	}
}

// TestPassiveDuplicateDispatchedOnce proves the dedupe journal still admits a
// redelivered frame exactly once, so it is not billed or answered twice.
func TestPassiveDuplicateDispatchedOnce(t *testing.T) {
	p := &passiveProvider{sig: make(chan struct{}, 4)}
	a, reply := wirePassiveScheduled(t, p, false)
	msg := &waE2E.Message{Conversation: proto.String("halo sekali")}
	if got := a.HandleInboundMessage(context.Background(), passiveEvent("DUP-P1", passiveChat, passiveUser, msg)); got != dispatch.ResultOK {
		t.Fatalf("first admission = %v, want OK", got)
	}
	if got := a.HandleInboundMessage(context.Background(), passiveEvent("DUP-P1", passiveChat, passiveUser, msg)); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	select {
	case <-reply.got:
	case <-time.After(5 * time.Second):
		t.Fatal("passive frame produced no reply")
	}
	waitSchedIdle(t, a.sched)
	if calls := p.snapshot(); calls != 1 {
		t.Fatalf("provider calls = %d, want 1 (duplicate must not run)", calls)
	}
	if rows := passiveLedger(t, a); len(rows) != 1 || rows[0].Cost != 1 || rows[0].Status != "committed" {
		t.Fatalf("duplicate ledger = %+v, want one committed row", rows)
	}
}

// TestPassiveCommandKeepsOwnPath proves a command frame is still not passive:
// a passive bubble plus a .menu in one chat yields one provider turn and one
// committed passive lease, while the command replies through its own path.
func TestPassiveCommandKeepsOwnPath(t *testing.T) {
	p := &passiveProvider{sig: make(chan struct{}, 4)}
	a, reply := wirePassiveScheduled(t, p, false)
	if got := a.HandleInboundMessage(context.Background(), passiveEvent("CMD-P1", passiveChat, passiveUser, &waE2E.Message{Conversation: proto.String("halo bot")})); got != dispatch.ResultOK {
		t.Fatalf("passive admission = %v, want OK", got)
	}
	if got := a.HandleInboundMessage(context.Background(), passiveEvent("CMD-P2", passiveChat, passiveUser, &waE2E.Message{Conversation: proto.String(".menu")})); got != dispatch.ResultOK {
		t.Fatalf("command admission = %v, want OK", got)
	}
	// One reply for the passive turn and one for .menu.
	for i := 0; i < 2; i++ {
		select {
		case <-reply.got:
		case <-time.After(5 * time.Second):
			t.Fatalf("frame %d produced no reply", i+1)
		}
	}
	waitSchedIdle(t, a.sched)
	if calls := p.snapshot(); calls != 1 {
		t.Fatalf("provider calls = %d, want 1 (only the passive turn)", calls)
	}
	// .menu may write its own ledger row; only the passive rhin row is checked.
	passive := 0
	for _, r := range passiveLedger(t, a) {
		if r.Command == "rhin" {
			passive++
			if r.Cost != 1 || r.Status != "committed" {
				t.Fatalf("passive row = %+v, want committed cost 1", r)
			}
		}
	}
	if passive != 1 {
		t.Fatalf("passive rows = %d, want exactly 1", passive)
	}
}

// diagPassiveReply records the outbound through the real observer so the
// recorder can correlate it, like the live wa.Sender funnel does.
type diagPassiveReply struct {
	*waitingReply
	a *App
}

func (r *diagPassiveReply) ReplyText(ctx context.Context, chat, _, _, text string) error {
	jid, err := types.ParseJID(chat)
	if err != nil {
		return err
	}
	r.a.observeSend(wa.SendObservation{Context: ctx, To: jid, Phase: wa.SendPhaseSend,
		Message: &waE2E.Message{Conversation: proto.String(text)}, Result: wa.SendResult{ID: "PASSIVE-ACK"}})
	return r.waitingReply.ReplyText(ctx, chat, "", "", text)
}

// TestPassiveScheduledTraceCorrelation proves the normal single-frame scheduled
// path still re-attaches the inbound trace to the worker, so the outbound answer
// correlates to the original message id (withTraceCtx is kept for diagnostics).
func TestPassiveScheduledTraceCorrelation(t *testing.T) {
	a := diagApp(t)
	p := &passiveProvider{sig: make(chan struct{}, 4)}
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIInteractive.Private = true
		return nil
	}); err != nil {
		t.Fatalf("auto-AI config: %v", err)
	}
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	deps.AI.Provider = p
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	deps.AI.Prompt.Cache = cache
	reply := &diagPassiveReply{waitingReply: &waitingReply{got: make(chan string, 4)}, a: a}
	a.Dispatcher.Reply = reply
	if _, err := a.Store.GetOrCreateProfile(context.Background(), passiveUser, "tester"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := a.Store.AddCredits(context.Background(), passiveUser, 100); err != nil {
		t.Fatalf("credits: %v", err)
	}
	a.mu.Lock()
	a.sched = newScheduler(context.Background(), a.Logger)
	a.mu.Unlock()

	if got := a.HandleInboundMessage(context.Background(), passiveEvent("DIAG-P1", passiveChat, passiveUser, &waE2E.Message{Conversation: proto.String("halo diag")})); got != dispatch.ResultOK {
		t.Fatalf("admission = %v, want OK", got)
	}
	select {
	case <-reply.got:
	case <-time.After(5 * time.Second):
		t.Fatal("passive frame produced no reply")
	}
	waitSchedIdle(t, a.sched)

	events := readDiag(t, diagDir(a))
	if findEvent(events, "inbound", "DIAG-P1") == nil {
		t.Fatal("inbound frame was not recorded")
	}
	out := findEvent(events, "outbound", "DIAG-P1")
	if out == nil {
		t.Fatal("outbound answer was not correlated to the inbound id")
	}
	meta, _ := out["meta"].(map[string]any)
	// After burst removal a single frame has one trace id; correlation is via
	// the outbound req (== inbound message id), not orig_ids meta.
	if meta != nil && meta["orig_ids"] != nil {
		t.Fatalf("outbound orig_ids meta = %v, want absent", meta["orig_ids"])
	}
}
