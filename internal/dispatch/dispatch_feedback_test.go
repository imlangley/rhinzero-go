package dispatch

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// txCost returns the single ledger row's recorded cost.
func (p *pipeline) txCost(t *testing.T) int64 {
	t.Helper()
	var cost int64
	if err := p.db.QueryRow(`SELECT cost FROM credit_transactions`).Scan(&cost); err != nil {
		t.Fatalf("load tx cost: %v", err)
	}
	return cost
}

// txStatusAndRefunded reads the ledger row's final state: status plus the
// actual amount restored. This is the source of truth a balance can only
// approximate, so cancellation tests assert on it directly.
func (p *pipeline) txStatusAndRefunded(t *testing.T) (string, int64) {
	t.Helper()
	var status string
	var refunded int64
	if err := p.db.QueryRow(`SELECT status, refunded FROM credit_transactions`).Scan(&status, &refunded); err != nil {
		t.Fatalf("load tx status/refunded: %v", err)
	}
	return status, refunded
}

// credits returns the canonical user's permanent balance.
func (p *pipeline) credits(t *testing.T) int64 {
	t.Helper()
	prof, err := p.db.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatalf("get profile: %v", err)
	}
	return prof.Credits
}

// ---------- alias-specific cost ----------

// TestDispatchCostUsesTypedTrigger proves the reserve uses the ACTUAL trigger
// the user typed, not the canonical route name: .aipreset and its dynamic
// preset alias .naruto share one handler but differ in the v1 cost table
// (aipreset=20 in featureCosts.js; naruto is not listed → default 1).
func TestDispatchCostUsesTypedTrigger(t *testing.T) {
	// Semantic evidence from the (unmodified) cost table.
	if got := credits.CommandCost("aipreset").Cost; got != 20 {
		t.Fatalf("CommandCost(aipreset) = %d, want 20", got)
	}
	if got := credits.CommandCost("naruto").Cost; got != 1 {
		t.Fatalf("CommandCost(naruto) = %d, want the unlisted-command default 1", got)
	}

	route := RouteSpec{Name: "aipreset", Aliases: []string{"naruto"}, Category: "ai",
		Handler: func(_ context.Context, cc *CommandContext) error {
			cc.MarkEffect() // Simulate a delivered preset; this test isolates trigger pricing.
			return nil
		}}

	// .aipreset (canonical): cost 20.
	p1 := newPipeline(t, route)
	p1.drainDaily(t)
	p1.grantCredits(t, 100)
	if got := p1.d.Dispatch(context.Background(), dmEnv("alias-aipreset", "aipreset"), time.Now()); got != ResultOK {
		t.Fatalf("aipreset dispatch = %v, want OK", got)
	}
	if c := p1.txCost(t); c != 20 {
		t.Fatalf("aipreset ledger cost = %d, want 20", c)
	}

	// .naruto (alias, same handler): cost 1 — the trigger's cost wins over the
	// canonical name's.
	p2 := newPipeline(t, route)
	p2.drainDaily(t)
	p2.grantCredits(t, 100)
	if got := p2.d.Dispatch(context.Background(), dmEnv("alias-naruto", "naruto"), time.Now()); got != ResultOK {
		t.Fatalf("naruto dispatch = %v, want OK", got)
	}
	if c := p2.txCost(t); c != 1 {
		t.Fatalf("naruto ledger cost = %d, want 1 (alias trigger cost, not canonical 20)", c)
	}
	for _, p := range []*pipeline{p1, p2} {
		status, refunded := p.txStatusAndRefunded(t)
		if p.txCount(t) != 1 || status != "committed" || refunded != 0 || p.credits(t) != 100-p.txCost(t) || p.commandCount(t) != 1 {
			t.Fatal("simulated preset did not commit exactly one correctly priced reservation and count once")
		}
		if len(p.msgr.replies) != 0 {
			t.Fatalf("billing-only simulated delivery emitted feedback: %q", p.msgr.replies)
		}
	}
}

// TestDispatchUnknownTriggerCannotBypass proves an unknown command never
// reaches the reserve (the Router rejects it first), so it cannot pick a free
// cost. Belt-and-braces on the credit path.
func TestDispatchUnknownTriggerCannotBypass(t *testing.T) {
	p := newPipeline(t, RouteSpec{Name: "brat", Category: "maker",
		Handler: func(context.Context, *CommandContext) error { return nil }})
	p.grantCredits(t, 100)
	if got := p.d.Dispatch(context.Background(), dmEnv("alias-unknown", "notacmd"), time.Now()); got != ResultUnknownCommand {
		t.Fatalf("unknown dispatch = %v, want ResultUnknownCommand", got)
	}
	if n := p.txCount(t); n != 0 {
		t.Fatalf("unknown command wrote %d ledger rows, want 0", n)
	}
}

// ---------- refund truth ----------

// TestDispatchMediaFailureReportsFullRefund proves a non-owner media failure
// reports the actual full refund (amount == cost).
func TestDispatchMediaFailureReportsFullRefund(t *testing.T) {
	p := newPipeline(t, paidRoute(func(_ context.Context, cc *CommandContext) error {
		cc.MarkMediaFailed()
		return nil
	}))
	p.grantCredits(t, 100)
	if got := p.d.Dispatch(context.Background(), dmEnv("fb-full", "paid"), time.Now()); got != ResultFailed {
		t.Fatalf("dispatch = %v, want Failed", got)
	}
	if status := p.txStatus(t); status != "refunded" {
		t.Fatalf("tx status = %s, want refunded", status)
	}
	if len(p.msgr.replies) != 1 || !strings.Contains(p.msgr.replies[0], "penuh") {
		t.Fatalf("full-refund feedback = %q, want a full-refund claim", p.msgr.replies)
	}
}

func TestDispatchDownloadDoesNotReservePayloadBeforeQueue(t *testing.T) {
	spec := paidRoute(func(ctx context.Context, cc *CommandContext) error {
		owned, release, err := media.AcquirePayload(ctx)
		if err != nil {
			return err
		}
		defer release()
		if owned == ctx {
			return errors.New("queued command already owns payload slot")
		}
		cc.MarkEffect() // Simulate the worker's acknowledged send.
		return nil
	})
	spec.Category = "download"
	p := newPipeline(t, spec)
	p.grantCredits(t, 100)
	env := dmEnv("queue", "paid")
	env.Quoted = &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaVideo}}
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("download with quote: %v", got)
	}
}

func TestDispatchMediaSizeKeepsRefund(t *testing.T) {
	p := newPipeline(t, paidRoute(func(_ context.Context, cc *CommandContext) error {
		cc.MarkMediaFailed()
		return media.TooLarge(100000001, media.MaxInlineBytes)
	}))
	p.grantCredits(t, 100)
	if got := p.d.Dispatch(context.Background(), dmEnv("size", "paid"), time.Now()); got != ResultFailed || p.txStatus(t) != "refunded" {
		t.Fatalf("size failure: %v", got)
	}
	if len(p.msgr.replies) != 1 || !strings.Contains(p.msgr.replies[0], "100000001") || !strings.Contains(p.msgr.replies[0], "100 MB") || !strings.Contains(p.msgr.replies[0], "penuh") {
		t.Fatalf("feedback = %q", p.msgr.replies)
	}
}

// TestDispatchOwnerMediaFailureClaimsNoAmount proves the Noop path (owner /
// cost-0) never fakes a refunded amount: nothing was charged.
func TestDispatchOwnerMediaFailureClaimsNoAmount(t *testing.T) {
	p := newPipeline(t, paidRoute(func(_ context.Context, cc *CommandContext) error {
		cc.MarkMediaFailed()
		return nil
	}))
	env := dmEnv("fb-owner", "paid")
	env.SenderJID = ownerJID
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
		t.Fatalf("owner media dispatch = %v, want Failed", got)
	}
	if n := p.txCount(t); n != 0 {
		t.Fatalf("owner wrote %d ledger rows, want 0 (Noop)", n)
	}
	if len(p.msgr.replies) != 1 {
		t.Fatalf("replies = %q, want one media-failure line", p.msgr.replies)
	}
	reply := p.msgr.replies[0]
	for _, banned := range []string{"penuh", "refund", "credit lu"} {
		if strings.Contains(reply, banned) {
			t.Fatalf("owner media reply %q fakes a refunded amount (contains %q)", reply, banned)
		}
	}
}

// TestRefundFeedbackPartialAndError exercises the copy helper directly for the
// partial-amount and refund-error cases the current table cannot reach
// end-to-end (no cost carries a DefaultRefundRatio yet).
func TestRefundFeedbackPartialAndError(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error { return nil }))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	send := func(lease *credits.Lease, amount int64, refundErr error) string {
		before := len(p.msgr.replies)
		cc := &CommandContext{Envelope: dmEnv("fb-unit", "paid"), Reply: p.msgr}
		p.d.refundFeedback(context.Background(), logger, cc, cc.Envelope, "paid", lease.Cost, lease.Noop, amount, refundErr, nil)
		if len(p.msgr.replies) != before+1 {
			t.Fatalf("refundFeedback sent %d replies, want 1", len(p.msgr.replies)-before)
		}
		return p.msgr.replies[len(p.msgr.replies)-1]
	}

	// Partial: cost 35, only 18 came back — never claim "penuh", report N.
	partial := send(&credits.Lease{Cost: 35}, 18, nil)
	if strings.Contains(partial, "penuh") {
		t.Fatalf("partial refund claimed full: %q", partial)
	}
	if !strings.Contains(partial, "18") || !strings.Contains(partial, "35") {
		t.Fatalf("partial refund missing actual amounts: %q", partial)
	}

	// Error: never claim success, never promise an auto-return — point at owner.
	failed := send(&credits.Lease{Cost: 35}, 0, errors.New("db down"))
	if strings.Contains(failed, "penuh") || strings.Contains(failed, "✅") {
		t.Fatalf("errored refund claimed success: %q", failed)
	}
	if !strings.Contains(failed, "owner") || strings.Contains(failed, "sendiri") {
		t.Fatalf("errored refund must point at the owner, not promise auto-return: %q", failed)
	}
	if !strings.Contains(failed, "diterima 0") {
		t.Fatalf("errored refund must state the actual 0 received: %q", failed)
	}

	// Zero amount with no error: same factual branch — owner, actual 0, no
	// fabricated "processing" state.
	zero := send(&credits.Lease{Cost: 35}, 0, nil)
	if !strings.Contains(zero, "owner") || !strings.Contains(zero, "diterima 0") {
		t.Fatalf("zero refund must point at owner and state actual 0: %q", zero)
	}
	if strings.Contains(zero, "lagi diproses") {
		t.Fatalf("zero refund fabricated a processing state: %q", zero)
	}

	// Full: amount == cost, and the message states the real numbers.
	full := send(&credits.Lease{Cost: 35}, 35, nil)
	if !strings.Contains(full, "penuh") || !strings.Contains(full, "35 dari 35") {
		t.Fatalf("full refund must report full with actual N: %q", full)
	}
}

// TestDispatchHandlerErrorSendsOneMessage proves a handler error is no longer
// silent for the user: exactly one bounded generic failure+refund message, with
// no provider error, URL or key leaked into the text.
func TestDispatchHandlerErrorSendsOneMessage(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		return errors.New("upstream https://provider.example/secret?key=sk-LEAK")
	}))
	p.grantCredits(t, 100)
	if got := p.d.Dispatch(context.Background(), dmEnv("fb-err", "paid"), time.Now()); got != ResultFailed {
		t.Fatalf("dispatch = %v, want Failed", got)
	}
	if status := p.txStatus(t); status != "refunded" {
		t.Fatalf("tx status = %s, want refunded", status)
	}
	if len(p.msgr.replies) != 1 {
		t.Fatalf("replies = %q, want exactly one failure message", p.msgr.replies)
	}
	reply := p.msgr.replies[0]
	if !strings.Contains(reply, "`paid`") || !strings.Contains(reply, "kredit balik penuh") {
		t.Fatalf("failure reply missing command/refund: %q", reply)
	}
	for _, leak := range []string{"provider.example", "sk-LEAK", "https://"} {
		if strings.Contains(reply, leak) {
			t.Fatalf("failure reply leaked %q: %q", leak, reply)
		}
	}
}

// TestDispatchFailureNoteKeepsRefund proves a handler-authored note replaces
// the generic prefix while the refund sentence stays truthful and the wrapped
// provider cause never reaches the user.
func TestDispatchFailureNoteKeepsRefund(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		return &FailureNote{
			Note: "otak gua lagi ga nyambung ke provider, coba lagi bentar ya.",
			Err:  errors.New("dial tcp: dns leak https://provider.example/secret"),
		}
	}))
	p.grantCredits(t, 100)
	if got := p.d.Dispatch(context.Background(), dmEnv("note-err", "paid"), time.Now()); got != ResultFailed {
		t.Fatalf("dispatch = %v, want Failed", got)
	}
	if len(p.msgr.replies) != 1 {
		t.Fatalf("replies = %q, want exactly one failure message", p.msgr.replies)
	}
	reply := p.msgr.replies[0]
	if !strings.Contains(reply, "otak gua") || !strings.Contains(reply, "kredit balik penuh") {
		t.Fatalf("failure reply = %q, want note plus refund", reply)
	}
	for _, leak := range []string{"dial tcp", "provider.example", "https://"} {
		if strings.Contains(reply, leak) {
			t.Fatalf("failure reply leaked %q: %q", leak, reply)
		}
	}
}

// TestDispatchFailureNoteNoopStatusIsOptIn proves a handler note stays
// unchanged on a Noop lease unless FailureNote.ExplainNoop opts in; an opted-in
// .vhd note states explicitly that no credit was charged/refunded, while the
// wrapped provider cause stays out of the reply.
func TestDispatchFailureNoteNoopStatusIsOptIn(t *testing.T) {
	const note = "provider gagal memproses video (detail disembunyikan). coba video pendek / lagi nanti."
	const noopStatus = "kredit lu ga kepotong, jadi ga perlu refund."
	for _, tc := range []struct {
		name        string
		explainNoop bool
		wantStatus  bool
	}{
		{"default-note-unchanged", false, false},
		{"opt-in-vhd-status", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
				return &FailureNote{
					Note:        note,
					Err:         errors.New("upstream secret https://provider.example/key=sk-LEAK"),
					ExplainNoop: tc.explainNoop,
				}
			}))
			env := dmEnv("note-owner", "paid")
			env.SenderJID = ownerJID
			if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
				t.Fatalf("owner note dispatch = %v, want Failed", got)
			}
			if n := p.txCount(t); n != 0 {
				t.Fatalf("owner wrote %d ledger rows, want 0 (Noop)", n)
			}
			if len(p.msgr.replies) != 1 {
				t.Fatalf("replies = %q, want exactly one note", p.msgr.replies)
			}
			reply := p.msgr.replies[0]
			if !strings.Contains(reply, note) {
				t.Fatalf("owner reply = %q, want note %q", reply, note)
			}
			if got := strings.Contains(reply, noopStatus); got != tc.wantStatus {
				t.Fatalf("owner reply %q noop-status=%v, want %v", reply, got, tc.wantStatus)
			}
			for _, banned := range []string{"credit sudah direfund", "direfund penuh", "dari 1", "provider.example", "sk-LEAK", "https://"} {
				if strings.Contains(reply, banned) {
					t.Fatalf("owner reply %q contains banned %q", reply, banned)
				}
			}
		})
	}
}

// TestDispatchFailureNotePaidLedgerRefundedTruth proves an opted-in media note
// on a paid lease still refunds the real lease exactly once, reports the real
// refund sentence (never the Noop sentence), and the ledger records it.
func TestDispatchFailureNotePaidLedgerRefundedTruth(t *testing.T) {
	const note = "provider gagal memproses video (detail disembunyikan). coba video pendek / lagi nanti."
	p := newPipeline(t, paidRoute(func(_ context.Context, cc *CommandContext) error {
		cc.MarkMediaFailed()
		return &FailureNote{
			Note:        note,
			Err:         errors.New("cause https://provider.example/key=sk-LEAK"),
			ExplainNoop: true,
		}
	}))
	p.grantCredits(t, 100)
	if got := p.d.Dispatch(context.Background(), dmEnv("note-paid", "paid"), time.Now()); got != ResultFailed {
		t.Fatalf("paid note dispatch = %v, want Failed", got)
	}
	status, refunded := p.txStatusAndRefunded(t)
	cost := p.txCost(t)
	if status != "refunded" || refunded != cost {
		t.Fatalf("ledger = status %s refunded %d cost %d, want refunded in full", status, refunded, cost)
	}
	if got := p.credits(t); got != 100 {
		t.Fatalf("credits = %d, want restored 100", got)
	}
	if len(p.msgr.replies) != 1 {
		t.Fatalf("replies = %q, want exactly one outcome", p.msgr.replies)
	}
	reply := p.msgr.replies[0]
	if !strings.Contains(reply, note) || !strings.Contains(reply, "kredit balik penuh") {
		t.Fatalf("paid reply = %q, want note plus truthful refund", reply)
	}
	if strings.Contains(reply, "kredit lu ga kepotong") {
		t.Fatalf("paid reply %q must not use the Noop sentence", reply)
	}
	if strings.Contains(reply, "belum kelar nih") {
		t.Fatalf("paid reply kept the generic prefix: %q", reply)
	}
	for _, leak := range []string{"provider.example", "sk-LEAK", "https://"} {
		if strings.Contains(reply, leak) {
			t.Fatalf("paid reply leaked %q: %q", leak, reply)
		}
	}
}

// TestUserFacingFeedbackUsesTypedAlias proves refund, credit and rate-limit
// text names the command the user actually typed, not the canonical route.
func TestUserFacingFeedbackUsesTypedAlias(t *testing.T) {
	p := newPipeline(t, RouteSpec{Name: "instagram", Aliases: []string{"ig"}, Category: "download",
		RateLimitPerMin: 1,
		Handler: func(_ context.Context, cc *CommandContext) error {
			cc.MarkEffect()
			return nil
		}})
	p.grantCredits(t, 100)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	env := dmEnv("alias-fb", "ig")
	cc := &CommandContext{Envelope: env, Reply: p.msgr}
	p.d.refundFeedback(context.Background(), logger, cc, env, "instagram", 1, false, 1, nil, errors.New("boom"))
	if reply := p.msgr.replies[len(p.msgr.replies)-1]; !strings.Contains(reply, "`ig`") || strings.Contains(reply, "instagram") {
		t.Fatalf("refund feedback = %q, want typed trigger ig", reply)
	}

	p.d.creditReply(logger, context.Background(), cc, env, "instagram")
	if reply := p.msgr.replies[len(p.msgr.replies)-1]; !strings.Contains(reply, "`ig`") || strings.Contains(reply, "instagram") {
		t.Fatalf("credit feedback = %q, want typed trigger ig", reply)
	}

	if got := p.d.Dispatch(context.Background(), dmEnv("alias-rate-1", "ig"), time.Now()); got != ResultOK {
		t.Fatalf("first typed dispatch = %v, want OK", got)
	}
	if got := p.d.Dispatch(context.Background(), dmEnv("alias-rate-2", "ig"), time.Now()); got != ResultGuardRejected {
		t.Fatalf("second typed dispatch = %v, want rate-limited", got)
	}
	if reply := p.msgr.replies[len(p.msgr.replies)-1]; !strings.Contains(reply, "`ig`") || strings.Contains(reply, "instagram") {
		t.Fatalf("rate-limit feedback = %q, want typed trigger ig", reply)
	}
}

// ---------- canceled-request credit cleanup ----------

// TestDispatchCancelDuringHandlerRefundsOnce proves the financial cleanup of an
// already-admitted command survives request cancellation: using the canceled
// request ctx for the refund would leave the lease reserved. The reservation
// must be refunded exactly once and the balance restored.
func TestDispatchCancelDuringHandlerRefundsOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	p := newPipeline(t, paidRoute(func(hctx context.Context, _ *CommandContext) error {
		close(started)
		<-hctx.Done() // hold until the request is canceled
		return hctx.Err()
	}))
	p.grantCredits(t, 100)

	type outcome struct {
		res Result
	}
	done := make(chan outcome, 1)
	go func() {
		done <- outcome{p.d.Dispatch(ctx, dmEnv("fb-cancel", "paid"), time.Now())}
	}()

	<-started
	cancel()
	select {
	case got := <-done:
		if got.res != ResultFailed {
			t.Fatalf("canceled dispatch = %v, want Failed", got.res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("dispatch did not return after cancellation")
	}

	if status := p.txStatus(t); status != "refunded" {
		t.Fatalf("tx status = %s, want refunded (canceled refund must still commit)", status)
	}
	if n := p.txCount(t); n != 1 {
		t.Fatalf("%d ledger rows, want 1 (single reservation)", n)
	}
	// Ledger is the source of truth: exactly one row, refunded once, full
	// amount restored, and the balance matches.
	status, refunded := p.txStatusAndRefunded(t)
	if status != "refunded" || refunded != 1 {
		t.Fatalf("ledger = {%s, refunded:%d}, want {refunded, 1}", status, refunded)
	}
	if bal := p.credits(t); bal != 100 {
		t.Fatalf("balance = %d, want 100 (refunded exactly once)", bal)
	}
	// The one financial feedback message must survive the canceled request ctx
	// (it detaches its own short budget); silence here would hide the outcome.
	if len(p.msgr.replies) != 1 {
		t.Fatalf("replies = %q, want exactly one failure message despite cancellation", p.msgr.replies)
	}
	if !strings.Contains(p.msgr.replies[0], "paid") {
		t.Fatalf("canceled feedback missing command name: %q", p.msgr.replies[0])
	}
}

// TestDispatchCanceledRequestStillClearsTyping proves the presence cleanup runs
// on a detached budget: a canceled request still emits the final paused, and
// no composing ping lands after it.
func TestDispatchCanceledRequestStillClearsTyping(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	p := newPipeline(t, paidRoute(func(hctx context.Context, _ *CommandContext) error {
		close(started)
		<-hctx.Done()
		return hctx.Err()
	}))
	fp := newPresenceRecorder()
	p.d.Presence = fp
	p.d.AutoTyping = func() bool { return true }
	p.grantCredits(t, 100)

	done := make(chan Result, 1)
	go func() { done <- p.d.Dispatch(ctx, dmEnv("fb-cancel-presence", "paid"), time.Now()) }()
	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("dispatch did not return after cancellation")
	}

	calls := fp.snapshot()
	if len(calls) < 2 || !calls[0] || calls[len(calls)-1] {
		t.Fatalf("presence calls = %v, want composing… then exactly one trailing pause", calls)
	}
	for i, composing := range calls[:len(calls)-1] {
		if !composing {
			t.Fatalf("presence call %d = paused before the final pause: %v", i, calls)
		}
	}
}

// ---------- typing renewal helper ----------

// presenceRecorder is a mutex-guarded ChatPresence fake: the renewal goroutine
// appends while the handler goroutine may read, so it cannot share the plain
// slice fake from dispatch_test.go race-free.
type presenceRecorder struct {
	mu    sync.Mutex
	calls []bool
}

func newPresenceRecorder() *presenceRecorder { return &presenceRecorder{} }

func (r *presenceRecorder) SendChatState(_ context.Context, _ string, composing bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, composing)
	return nil
}

func (r *presenceRecorder) snapshot() []bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]bool(nil), r.calls...)
}

// TestTypingSessionRenewsThenSinglePause proves the renewal loop with an
// injected short interval: composing repeats, and the join guarantees exactly
// one trailing pause with nothing after it.
func TestTypingSessionRenewsThenSinglePause(t *testing.T) {
	rec := newPresenceRecorder()
	session := startTypingSession(context.Background(), rec, "chat@x", 5*time.Millisecond, time.Second, 50*time.Millisecond)
	time.Sleep(40 * time.Millisecond) // let several renewals fire
	session.Stop(context.Background())

	calls := rec.snapshot()
	if len(calls) < 3 {
		t.Fatalf("presence calls = %v, want the first ping plus renewals", calls)
	}
	if !calls[0] {
		t.Fatalf("first call = paused, want composing: %v", calls)
	}
	if calls[len(calls)-1] {
		t.Fatalf("last call = composing, want the single trailing pause: %v", calls)
	}
	pauses := 0
	for _, composing := range calls {
		if !composing {
			pauses++
		}
	}
	if pauses != 1 {
		t.Fatalf("pauses = %d, want exactly 1: %v", pauses, calls)
	}
	// Stop is idempotent; a second call must not add another pause.
	session.Stop(context.Background())
	if got := rec.snapshot(); len(got) != len(calls) {
		t.Fatalf("second Stop changed calls: %d -> %d", len(calls), len(got))
	}
}

// TestTypingSessionNilPresenceIsNoop proves the helper degrades to a nil session
// when presence/chat is absent, so callers never branch on chatstate support.
func TestTypingSessionNilPresenceIsNoop(t *testing.T) {
	if s := startTypingSession(context.Background(), nil, "chat@x", 0, 0, 0); s != nil {
		t.Fatal("nil presence must yield a nil session")
	}
	var s *typingSession
	s.Stop(context.Background()) // nil-receiver Stop must not panic
}

// ---------- failure-feedback delivery does not undo a refund ----------

// errorMessenger fails text/proto sends, standing in for a dead socket.
// Failed feedback must not undo financial cleanup or become effect evidence.
type errorMessenger struct {
	replyAttempts int
	sendAttempts  int
}

func (m *errorMessenger) ReplyText(context.Context, string, string, string, string) error {
	m.replyAttempts++
	return errors.New("socket: not connected")
}
func (m *errorMessenger) Send(context.Context, string, *waE2E.Message) error {
	m.sendAttempts++
	return errors.New("socket: not connected")
}
func (m *errorMessenger) React(context.Context, string, string, string) error { return nil }
func (m *errorMessenger) RevokeMessage(context.Context, string, string, string) error {
	return nil
}

// TestDispatchSendErrorDoesNotChangeVerdict proves a failing send API is a
// proper, non-fatal error: the failure feedback is attempted once, the verdict
// stays ResultFailed, and the lease is still refunded exactly once (the send
// error never turns into a false success or a lost refund).
func TestDispatchSendErrorDoesNotChangeVerdict(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		return errors.New("handler boom")
	}))
	p.grantCredits(t, 100)
	failing := &errorMessenger{}
	p.d.Reply = failing

	if got := p.d.Dispatch(context.Background(), dmEnv("fb-senderr", "paid"), time.Now()); got != ResultFailed {
		t.Fatalf("dispatch = %v, want Failed (send error must not alter the verdict)", got)
	}
	if failing.replyAttempts != 1 {
		t.Fatalf("reply attempts = %d, want 1 (one bounded failure message)", failing.replyAttempts)
	}
	status, refunded := p.txStatusAndRefunded(t)
	if status != "refunded" || refunded != 1 {
		t.Fatalf("ledger = {%s, refunded:%d}, want {refunded, 1} despite the send error", status, refunded)
	}
}
