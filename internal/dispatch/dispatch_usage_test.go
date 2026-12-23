package dispatch

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// commandCount reads the per-user command usage counter (recordUsage target).
func (p *pipeline) commandCount(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := p.db.QueryRow(`SELECT command_count FROM user_profiles WHERE jid = ?`,
		credits.CanonicalUserJID(userJID)).Scan(&n); err != nil {
		t.Fatalf("load command_count: %v", err)
	}
	return n
}

// ---------- UsageError ----------

// TestUsageErrorFullRefundOneMessageNoCounterNoRetry proves the whole usage
// contract on a real ledger: a paid command returning *UsageError refunds in
// FULL once (not the media ratio), sends exactly ONE usage message, does not
// bump the command counter, journals the frame as served (a redelivery is a
// duplicate, never a retry), and never emits a generic failure reply.
func TestUsageErrorFullRefundOneMessageNoCounterNoRetry(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		return &UsageError{Message: "kasih link dulu ya"}
	}))
	p.grantCredits(t, 100)
	env := dmEnv("usage-paid", "paid")

	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("usage dispatch = %v, want OK (usage is a served outcome)", got)
	}
	// One usage message, no generic failure text.
	if len(p.msgr.replies) != 1 {
		t.Fatalf("replies = %q, want exactly one usage message", p.msgr.replies)
	}
	msg := p.msgr.replies[0]
	if msg != "kasih link dulu ya" {
		t.Fatalf("usage reply = %q, want the UsageError message verbatim", msg)
	}
	if strings.Contains(msg, "gagal") || strings.Contains(msg, "refund") {
		t.Fatalf("usage reply leaked failure/refund wording: %q", msg)
	}
	// Full refund once (cost 1, not a ratio), one ledger row.
	status, refunded := p.txStatusAndRefunded(t)
	if status != "refunded" || refunded != 1 {
		t.Fatalf("ledger = {%s, refunded:%d}, want {refunded, 1}", status, refunded)
	}
	if bal := p.credits(t); bal != 100 {
		t.Fatalf("balance = %d, want 100 (full refund)", bal)
	}
	// Usage is not a command execution.
	if n := p.commandCount(t); n != 0 {
		t.Fatalf("command counter = %d, want 0 (usage must not count)", n)
	}
	// Terminal journal: redelivery is a duplicate, never a retry.
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultDuplicate {
		t.Fatalf("usage redelivery = %v, want Duplicate (journaled terminal, not retry)", got)
	}
	if n := p.txCount(t); n != 1 {
		t.Fatalf("%d ledger rows, want 1 (refunded once)", n)
	}
}

// TestUsageErrorEmptyMessageSendsNothing proves an empty UsageError message is
// silent (no reply) while still refunding and not counting usage.
func TestUsageErrorEmptyMessageSendsNothing(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		return &UsageError{}
	}))
	p.grantCredits(t, 100)
	if got := p.d.Dispatch(context.Background(), dmEnv("usage-silent", "paid"), time.Now()); got != ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if len(p.msgr.replies) != 0 {
		t.Fatalf("replies = %q, want none for an empty usage message", p.msgr.replies)
	}
	if status, refunded := p.txStatusAndRefunded(t); status != "refunded" || refunded != 1 {
		t.Fatalf("ledger = {%s, refunded:%d}, want {refunded, 1}", status, refunded)
	}
	if n := p.commandCount(t); n != 0 {
		t.Fatalf("command counter = %d, want 0", n)
	}
}

// TestUsageErrorWrappedIsRecognized proves errors.As unwrapping: a wrapped
// *UsageError still takes the usage path.
func TestUsageErrorWrappedIsRecognized(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		return fmt.Errorf("validate: %w", &UsageError{Message: "butuh argumen"})
	}))
	p.grantCredits(t, 100)
	if got := p.d.Dispatch(context.Background(), dmEnv("usage-wrap", "paid"), time.Now()); got != ResultOK {
		t.Fatalf("wrapped usage dispatch = %v, want OK", got)
	}
	if len(p.msgr.replies) != 1 || p.msgr.replies[0] != "butuh argumen" {
		t.Fatalf("replies = %q, want the wrapped usage message", p.msgr.replies)
	}
	if n := p.commandCount(t); n != 0 {
		t.Fatalf("command counter = %d, want 0", n)
	}
}

// TestUsageErrorOwnerCost0NoFakeAmount proves the Noop path (owner) refunds
// nothing (nothing was charged), sends only the usage line, and reports no
// amount.
func TestUsageErrorOwnerCost0NoFakeAmount(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		return &UsageError{Message: "cara pakai: .paid <x>"}
	}))
	env := dmEnv("usage-owner", "paid")
	env.SenderJID = ownerJID
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("owner usage dispatch = %v, want OK", got)
	}
	if n := p.txCount(t); n != 0 {
		t.Fatalf("owner wrote %d ledger rows, want 0 (Noop)", n)
	}
	if len(p.msgr.replies) != 1 || p.msgr.replies[0] != "cara pakai: .paid <x>" {
		t.Fatalf("replies = %q, want only the usage hint", p.msgr.replies)
	}
}

// TestUsageErrorCancellationStillRefundsOnce proves cancellation mid-handler
// before a usage return still refunds exactly once on the detached budget.
func TestUsageErrorCancellationStillRefundsOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	p := newPipeline(t, paidRoute(func(hctx context.Context, _ *CommandContext) error {
		close(started)
		<-hctx.Done()
		return &UsageError{Message: "dibatalkan"}
	}))
	p.grantCredits(t, 100)
	done := make(chan Result, 1)
	go func() { done <- p.d.Dispatch(ctx, dmEnv("usage-cancel", "paid"), time.Now()) }()
	<-started
	cancel()
	select {
	case got := <-done:
		if got != ResultOK {
			t.Fatalf("canceled usage dispatch = %v, want OK", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("dispatch did not return after cancellation")
	}
	if status, refunded := p.txStatusAndRefunded(t); status != "refunded" || refunded != 1 {
		t.Fatalf("ledger = {%s, refunded:%d}, want {refunded, 1}", status, refunded)
	}
	if bal := p.credits(t); bal != 100 {
		t.Fatalf("balance = %d, want 100", bal)
	}
	if len(p.msgr.replies) != 1 {
		t.Fatalf("replies = %q, want the one usage message despite cancellation", p.msgr.replies)
	}
}

// TestUsageErrorReplySendFailureStillRefunds proves a failing send API on the
// usage message does not change the financial outcome: full refund once, no
// counter bump, failed delivery verdict with one bounded redelivery retry.
func TestUsageErrorReplySendFailureStillRefunds(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		return &UsageError{Message: "kirim gagal?"}
	}))
	p.grantCredits(t, 100)
	failing := &errorMessenger{}
	p.d.Reply = failing
	env := dmEnv("usage-senderr", "paid")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
		t.Fatalf("dispatch = %v, want Failed for undelivered usage", got)
	}
	if status, refunded := p.txStatusAndRefunded(t); status != "refunded" || refunded != 1 {
		t.Fatalf("ledger = {%s, refunded:%d}, want {refunded, 1}", status, refunded)
	}
	if n := p.commandCount(t); n != 0 {
		t.Fatalf("command counter = %d, want 0", n)
	}
	p.d.Reply = p.msgr
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("redelivery = %v, want delivered usage", got)
	}
	if failing.replyAttempts != 1 || len(p.msgr.replies) != 1 || p.msgr.replies[0] != "kirim gagal?" || p.credits(t) != 100 || p.commandCount(t) != 0 {
		t.Fatal("redelivery did not deliver one hint without a net charge or usage count")
	}
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultDuplicate {
		t.Fatalf("third delivery = %v, want Duplicate", got)
	}
	var fullyRefunded int
	if err := p.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'refunded' AND refunded = 1`).Scan(&fullyRefunded); err != nil {
		t.Fatal(err)
	}
	if p.txCount(t) != 2 || fullyRefunded != 2 || len(p.msgr.replies) != 1 {
		t.Fatal("usage retry was not fully refunded once per attempt or duplicated its hint")
	}
}

// ---------- DispatchAdmitted (scheduler already admitted) ----------

// TestDispatchAdmittedSkipsSecondAcquire proves the scheduler path does not
// consume the dedupe journal twice: Dispatch admits once, DispatchAdmitted
// runs the SAME env without a second Acquire, and neither is self-blocked as a
// duplicate.
func TestDispatchAdmittedSkipsSecondAcquire(t *testing.T) {
	ran := 0
	p := newPipeline(t, paidRoute(func(_ context.Context, cc *CommandContext) error {
		ran++
		cc.MarkEffect() // Simulate completed work on the scheduler-admitted frame.
		return nil
	}))
	p.grantCredits(t, 100)
	env := dmEnv("admit-once", "paid")

	// Simulate the scheduler: it already Acquired the frame.
	if got := p.d.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("pre-acquire = %v, want AcquireProcess", got)
	}
	if got := p.d.DispatchAdmitted(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("DispatchAdmitted = %v, want OK (must not self-block on dedupe)", got)
	}
	if ran != 1 {
		t.Fatalf("handler ran %d times, want 1", ran)
	}
	if n := p.txCount(t); n != 1 {
		t.Fatalf("%d ledger rows, want 1 (single reservation)", n)
	}
	if status, refunded := p.txStatusAndRefunded(t); status != "committed" || refunded != 0 || p.commandCount(t) != 1 {
		t.Fatalf("admitted ledger/count = %s/%d/%d, want committed/0/1", status, refunded, p.commandCount(t))
	}
	if len(p.msgr.replies) != 0 {
		t.Fatalf("simulated admitted mutation emitted feedback: %q", p.msgr.replies)
	}
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultDuplicate {
		t.Fatalf("admitted redelivery = %v, want Duplicate", got)
	}
}

// TestDispatchAdmittedUnknownJournalsServed proves an unknown route on the
// admitted path is journaled served, so it cannot be stuck in-flight forever:
// a redelivery is a duplicate, not a permanent lock.
func TestDispatchAdmittedUnknownJournalsServed(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error { return nil }))
	env := dmEnv("admit-unknown", "nosuchcmd")
	// Scheduler admits first (entry becomes InFlight), then hands it over.
	if got := p.d.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("pre-acquire = %v, want AcquireProcess", got)
	}
	if got := p.d.DispatchAdmitted(context.Background(), env, time.Now()); got != ResultUnknownCommand {
		t.Fatalf("DispatchAdmitted unknown = %v, want ResultUnknownCommand", got)
	}
	// Journaled served → redelivery is a duplicate, never stuck in-flight.
	if got := p.d.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireDuplicate {
		t.Fatalf("post-unknown acquire = %v, want AcquireDuplicate (journaled served, not stuck in-flight)", got)
	}
	if n := p.txCount(t); n != 0 {
		t.Fatalf("unknown command wrote %d ledger rows, want 0", n)
	}
}

// TestDispatchAdmittedConcurrentSingleHandler proves two admitted calls for the
// SAME env are both processed (no self-duplicate gate) — the scheduler owns
// serialization; DispatchAdmitted must not silently drop the second.
func TestDispatchAdmittedConcurrentSingleHandler(t *testing.T) {
	var ran, successes atomic.Int32
	p := newPipeline(t, paidRoute(func(_ context.Context, cc *CommandContext) error {
		ran.Add(1)
		cc.MarkEffect() // Simulate independent completed work for each admitted frame.
		return nil
	}))
	p.grantCredits(t, 100)
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if p.d.DispatchAdmitted(context.Background(), dmEnv(fmt.Sprintf("admit-conc-%d", i), "paid"), time.Now()) == ResultOK {
				successes.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if got := ran.Load(); got != 5 {
		t.Fatalf("handler ran %d times, want 5 (admitted path has no dedupe gate)", got)
	}
	var committed int
	if err := p.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'committed' AND refunded = 0`).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	if successes.Load() != 5 || p.txCount(t) != 5 || committed != 5 || p.commandCount(t) != 5 || len(p.msgr.replies) != 0 {
		t.Fatal("admitted frames did not independently succeed, commit and count once without failure feedback")
	}
}

// ---------- quote seam ----------

// TestReplyEnvelopeCarriesOriginalCommandLeaf proves the seam exposes the
// ORIGINAL normalized envelope (the command leaf), never the swapped-in quoted
// message the user replied to.
func TestReplyEnvelopeCarriesOriginalCommandLeaf(t *testing.T) {
	var gotEnv ingest.Envelope
	var gotOK bool
	p := newPipeline(t, paidRoute(func(hctx context.Context, cc *CommandContext) error {
		gotEnv, gotOK = ReplyEnvelope(hctx)
		cc.MarkEffect() // Simulate completed work; this test only inspects the quote seam.
		return nil
	}))
	p.grantCredits(t, 100)
	env := dmEnv("quote-seam", "paid")
	// The user replied to a DIFFERENT message; the seam must still carry env.
	env.Quoted = &ingest.QuotedMessage{StanzaID: "quoted-other", Text: "pesan lama"}
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if !gotOK {
		t.Fatal("ReplyEnvelope returned ok=false inside a handler")
	}
	if gotEnv.MessageID != "quote-seam" || gotEnv.Command != "paid" {
		t.Fatalf("ReplyEnvelope env = {%s, %s}, want the original command leaf {quote-seam, paid}",
			gotEnv.MessageID, gotEnv.Command)
	}
	if gotEnv.Quoted == nil || gotEnv.Quoted.StanzaID != "quoted-other" {
		t.Fatalf("ReplyEnvelope lost the quoted metadata: %+v", gotEnv.Quoted)
	}
}

// TestReplyEnvelopeAbsent proves the getter is safe (false) on a plain ctx.
func TestReplyEnvelopeAbsent(t *testing.T) {
	if _, ok := ReplyEnvelope(context.Background()); ok {
		t.Fatal("ReplyEnvelope on a bare ctx = true, want false")
	}
}

// ---------- commit-failure recovery ----------

// TestRouteCostVoiceCatalogAliasBillsElevenLabs proves the v1 isVoiceAlias
// exception (featureCosts.js:191-201): a catalog alias of the voice route is
// billed the elevenlabs tier (8) even though it is not a cost-table key, as are
// the meta aliases tts/vn under the approved price correction. The ledger Command
// stays the ACTUAL trigger the user typed.
func TestRouteCostVoiceCatalogAliasBillsElevenLabs(t *testing.T) {
	spec := &RouteSpec{Name: "voice", Aliases: []string{"tts", "vn", "prabowo1"}, Category: "media",
		Handler: func(_ context.Context, cc *CommandContext) error {
			cc.MarkEffect() // Simulate delivered synthesis; only alias billing is under test.
			return nil
		}}

	// .prabowo1 (catalog alias): 8, ledger command = "prabowo1".
	p1 := newPipeline(t, *spec)
	p1.drainDaily(t)
	p1.grantCredits(t, 100)
	if got := p1.d.Dispatch(context.Background(), dmEnv("voice-alias", "prabowo1"), time.Now()); got != ResultOK {
		t.Fatalf("prabowo1 dispatch = %v, want OK", got)
	}
	if c := p1.txCost(t); c != 8 {
		t.Fatalf("prabowo1 ledger cost = %d, want 8 (isVoiceAlias → elevenlabs tier)", c)
	}
	var ledgerCmd string
	if err := p1.db.QueryRow(`SELECT command FROM credit_transactions`).Scan(&ledgerCmd); err != nil {
		t.Fatal(err)
	}
	if ledgerCmd != "prabowo1" {
		t.Fatalf("ledger command = %q, want the actual trigger %q", ledgerCmd, "prabowo1")
	}

	// .tts (meta alias): one synthesis reservation at the same price.
	p2 := newPipeline(t, *spec)
	p2.drainDaily(t)
	p2.grantCredits(t, 100)
	if got := p2.d.Dispatch(context.Background(), dmEnv("voice-tts", "tts"), time.Now()); got != ResultOK {
		t.Fatalf("tts dispatch = %v, want OK", got)
	}
	if c := p2.txCost(t); c != 8 {
		t.Fatalf("tts ledger cost = %d, want 8 (one voice synthesis)", c)
	}
	for _, p := range []*pipeline{p1, p2} {
		status, refunded := p.txStatusAndRefunded(t)
		if p.txCount(t) != 1 || status != "committed" || refunded != 0 || p.credits(t) != 92 || p.commandCount(t) != 1 {
			t.Fatal("simulated synthesis did not commit exactly one eight-credit reservation and count once")
		}
		if len(p.msgr.replies) != 0 {
			t.Fatalf("billing-only simulated synthesis emitted feedback: %q", p.msgr.replies)
		}
	}
}

// TestDispatchCommitFailureUsesFreshRefundBudget proves the recovery refund
// runs on a FRESH budget, not the already-consumed commit ctx: reserve, fail a
// commit on a canceled ctx, then refund on a new detached budget must restore.
func TestDispatchCommitFailureUsesFreshRefundBudget(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error { return nil }))
	p.grantCredits(t, 100)
	ctx := context.Background()
	lease, err := p.d.Credits.ReserveForCommandSpec(ctx, userJID, "paid", false, credits.CommandCost("paid"))
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	// Commit on a canceled ctx fails and, crucially, leaves the lease pending.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if cerr := lease.Commit(canceled); cerr == nil {
		t.Fatal("Commit(canceled) = nil, want error")
	}
	// A FRESH budget (not the spent commit ctx) must restore the balance.
	fresh, cancelFresh := context.WithTimeout(context.WithoutCancel(canceled), 5*time.Second)
	amount, rerr := lease.Refund(fresh, false, "commit_recovered")
	cancelFresh()
	if rerr != nil {
		t.Fatalf("fresh-budget refund: %v", rerr)
	}
	if amount != 1 {
		t.Fatalf("recovery refund = %d, want 1", amount)
	}
	if bal := p.credits(t); bal != 100 {
		t.Fatalf("balance = %d, want 100", bal)
	}
}

// TestUsageErrorRefundFailureIsTruthfulAndFailed proves a failed refund on the
// usage path does NOT claim a help-only success: it sends exactly one truthful
// failure/refund message and returns ResultFailed so the frame can retry. The
// handler deletes its own ledger row, so RefundReservation returns an error
// after a successful reserve — the exact "reserve worked, refund did not" case.
func TestUsageErrorRefundFailureIsTruthfulAndFailed(t *testing.T) {
	var p *pipeline
	p = newPipeline(t, paidRoute(func(ctx context.Context, cc *CommandContext) error {
		if err := p.db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec(`DELETE FROM credit_transactions WHERE tx_id = ?`, cc.CreditLease.TxID)
			return err
		}); err != nil {
			t.Fatalf("delete ledger row: %v", err)
		}
		return &UsageError{Message: "kasih link dulu ya"}
	}))
	p.grantCredits(t, 100)

	got := p.d.Dispatch(context.Background(), dmEnv("usage-refundfail", "paid"), time.Now())
	if got != ResultFailed {
		t.Fatalf("usage with failed refund = %v, want ResultFailed (never a fake OK)", got)
	}
	if len(p.msgr.replies) != 1 {
		t.Fatalf("replies = %q, want exactly one truthful message", p.msgr.replies)
	}
	msg := p.msgr.replies[0]
	if strings.Contains(msg, "penuh") || strings.Contains(msg, "✅") {
		t.Fatalf("failed refund faked a full promise: %q", msg)
	}
	if !strings.Contains(msg, "pemilik bot") {
		t.Fatalf("failed refund must point at the owner: %q", msg)
	}
	if strings.Contains(msg, "kasih link dulu ya") {
		t.Fatalf("failed refund sent the usage hint instead of the failure: %q", msg)
	}
}

// ---------- journal ----------

// TestDispatchJournalUsageIsTerminalNoRetry proves the usage path journals the
// frame served (not retryable): a redelivery is a duplicate, and the ledger
// shows a single refunded row.
func TestDispatchJournalUsageIsTerminalNoRetry(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		return &UsageError{Message: "butuh argumen"}
	}))
	p.grantCredits(t, 100)
	env := dmEnv("journal-usage", "paid")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("usage dispatch = %v, want OK", got)
	}
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultDuplicate {
		t.Fatalf("usage redelivery = %v, want Duplicate (terminal journal)", got)
	}
	if n := p.txCount(t); n != 1 {
		t.Fatalf("%d ledger rows, want 1", n)
	}
}

// TestDispatchCommitFailureRecoversRefundOnce drives the Lease exactly the way
// the dispatcher does: a canceled finalize ctx makes Commit fail, then a
// recovery Refund on a detached ctx must succeed (the failed commit did not
// consume the guard) and restore the balance with one refunded ledger row.
func TestDispatchCommitFailureRecoversRefundOnce(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error { return nil }))
	p.grantCredits(t, 100)
	ctx := context.Background()
	lease, err := p.d.Credits.ReserveForCommand(ctx, userJID, "paid", false)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	// Failed commit: canceled ctx, exactly the case the dispatcher guards on.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if cerr := lease.Commit(canceled); cerr == nil {
		t.Fatal("Commit(canceled) succeeded, want error")
	}
	// Recovery refund on a healthy ctx must succeed and restore the balance.
	amount, rerr := lease.Refund(ctx, false, "commit_recovered")
	if rerr != nil {
		t.Fatalf("recovery refund: %v", rerr)
	}
	if amount != 1 {
		t.Fatalf("recovery refund amount = %d, want 1", amount)
	}
	if bal := p.credits(t); bal != 100 {
		t.Fatalf("balance = %d, want 100 (recovered)", bal)
	}
	if status, refunded := p.txStatusAndRefunded(t); status != "refunded" || refunded != 1 {
		t.Fatalf("ledger = {%s, refunded:%d}, want {refunded, 1}", status, refunded)
	}
}
