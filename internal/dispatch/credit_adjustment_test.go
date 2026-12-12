package dispatch

import (
	"context"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// passiveAdmission is the trusted 1-credit passive text admission that may be
// raised once real vision evidence arrives.
func passiveAdmission(allowIncrease bool) Admission {
	return Admission{
		CostSpec:          &credits.CostSpec{Cost: 1, Category: "ai", DefaultRefundRatio: 1},
		AllowCostIncrease: allowIncrease,
	}
}

// TestEnsureCreditCostRaisesAdmittedPassiveTurn proves a passive text turn
// (reserved 1) is charged 5 total — not 1+5 — when the handler raises the same
// pending lease after obtaining the vision input, and the frame commits once.
func TestEnsureCreditCostRaisesAdmittedPassiveTurn(t *testing.T) {
	p := newPipeline(t, RouteSpec{Name: "rhin", Category: "ai", Handler: func(ctx context.Context, cc *CommandContext) error {
		if err := EnsureCreditCost(ctx, 5); err != nil {
			return err
		}
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "vision")
	}})
	p.grantCredits(t, 100)
	p.drainDaily(t)

	env := dmEnv("credit-adjust-raise", "rhin")
	if got := p.d.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("pre-acquire = %v", got)
	}
	if got := p.d.DispatchAdmittedWith(context.Background(), env, time.Now(), passiveAdmission(true)); got != ResultOK {
		t.Fatalf("dispatch = %v", got)
	}
	if p.txCount(t) != 1 {
		t.Fatalf("ledger rows = %d, want 1 (increase must reuse the reservation)", p.txCount(t))
	}
	var cost int64
	var status string
	if err := p.db.QueryRow(`SELECT cost, status FROM credit_transactions`).Scan(&cost, &status); err != nil {
		t.Fatal(err)
	}
	if cost != 5 || status != "committed" {
		t.Fatalf("ledger = cost:%d status:%s, want 5/committed", cost, status)
	}
	if got := p.credits(t); got != 95 {
		t.Fatalf("balance = %d, want 95 (one 5-credit charge)", got)
	}
	prof, err := p.db.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatal(err)
	}
	if prof.CommandCount != 1 {
		t.Fatalf("command_count = %d, want 1 (no double count)", prof.CommandCount)
	}
}

// TestEnsureCreditCostFlagOffKeepsRouteCost proves explicit .rhin / ordinary
// admissions without the trusted flag keep their 1-credit cost.
func TestEnsureCreditCostFlagOffKeepsRouteCost(t *testing.T) {
	p := newPipeline(t, RouteSpec{Name: "rhin", Category: "ai", Handler: func(ctx context.Context, cc *CommandContext) error {
		if err := EnsureCreditCost(ctx, 5); err != nil {
			return err
		}
		cc.MarkEffect()
		return nil
	}})
	p.grantCredits(t, 100)
	p.drainDaily(t)

	env := dmEnv("credit-adjust-flagoff", "rhin")
	if got := p.d.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("pre-acquire = %v", got)
	}
	if got := p.d.DispatchAdmittedWith(context.Background(), env, time.Now(), passiveAdmission(false)); got != ResultOK {
		t.Fatalf("dispatch = %v", got)
	}
	var cost int64
	if err := p.db.QueryRow(`SELECT cost FROM credit_transactions`).Scan(&cost); err != nil {
		t.Fatal(err)
	}
	if cost != 1 {
		t.Fatalf("cost = %d, want 1 (no increase without the trusted flag)", cost)
	}
	if got := p.credits(t); got != 99 {
		t.Fatalf("balance = %d, want 99", got)
	}
}

// TestEnsureCreditCostAlreadyImageStaysFive proves an already-image turn
// reserved at 5 is never re-priced.
func TestEnsureCreditCostAlreadyImageStaysFive(t *testing.T) {
	p := newPipeline(t, RouteSpec{Name: "rhin", Category: "ai", Handler: func(ctx context.Context, cc *CommandContext) error {
		if err := EnsureCreditCost(ctx, 5); err != nil {
			return err
		}
		cc.MarkEffect()
		return nil
	}})
	p.grantCredits(t, 100)
	p.drainDaily(t)

	env := dmEnv("credit-adjust-five", "rhin")
	if got := p.d.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("pre-acquire = %v", got)
	}
	admission := Admission{CostSpec: &credits.CostSpec{Cost: 5, Category: "ai"}, AllowCostIncrease: true}
	if got := p.d.DispatchAdmittedWith(context.Background(), env, time.Now(), admission); got != ResultOK {
		t.Fatalf("dispatch = %v", got)
	}
	if p.txCount(t) != 1 || p.credits(t) != 95 {
		t.Fatalf("rows=%d balance=%d, want 1 row and 95", p.txCount(t), p.credits(t))
	}
}

// TestEnsureCreditCostOwnerNoLedger proves the owner bypass never writes.
func TestEnsureCreditCostOwnerNoLedger(t *testing.T) {
	p := newPipeline(t, RouteSpec{Name: "rhin", Category: "ai", Handler: func(ctx context.Context, cc *CommandContext) error {
		if err := EnsureCreditCost(ctx, 5); err != nil {
			return err
		}
		cc.MarkEffect()
		return nil
	}})
	env := dmEnv("credit-adjust-owner", "rhin")
	env.SenderJID = ownerJID
	if got := p.d.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("pre-acquire = %v", got)
	}
	if got := p.d.DispatchAdmittedWith(context.Background(), env, time.Now(), passiveAdmission(true)); got != ResultOK {
		t.Fatalf("dispatch = %v", got)
	}
	if p.txCount(t) != 0 {
		t.Fatalf("owner wrote %d ledger rows", p.txCount(t))
	}
}

// TestEnsureCreditCostOutsideAdmittedFrame proves the seam is inert for a bare
// caller with no admitted CommandContext.
func TestEnsureCreditCostOutsideAdmittedFrame(t *testing.T) {
	if err := EnsureCreditCost(context.Background(), 5); err != nil {
		t.Fatalf("bare EnsureCreditCost = %v, want nil", err)
	}
}

// TestEnsureCreditCostOutOfRange proves the seam refuses an unbounded total.
func TestEnsureCreditCostOutOfRange(t *testing.T) {
	var errs []error
	p := newPipeline(t, RouteSpec{Name: "rhin", Category: "ai", Handler: func(ctx context.Context, cc *CommandContext) error {
		errs = append(errs, EnsureCreditCost(ctx, 0), EnsureCreditCost(ctx, maxAdmissionCost+1))
		cc.MarkEffect()
		return nil
	}})
	p.grantCredits(t, 100)
	p.drainDaily(t)

	env := dmEnv("credit-adjust-range", "rhin")
	if got := p.d.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("pre-acquire = %v", got)
	}
	if got := p.d.DispatchAdmittedWith(context.Background(), env, time.Now(), passiveAdmission(true)); got != ResultOK {
		t.Fatalf("dispatch = %v", got)
	}
	for i, err := range errs {
		if err == nil {
			t.Fatalf("out-of-range call %d accepted", i)
		}
	}
	var cost int64
	if err := p.db.QueryRow(`SELECT cost FROM credit_transactions`).Scan(&cost); err != nil {
		t.Fatal(err)
	}
	if cost != 1 {
		t.Fatalf("cost = %d, want 1", cost)
	}
}

// TestEnsureCreditCostDenialRefundsOriginal proves an insufficient increase is
// a safe denial: the frame fails and the original 1-credit reservation returns.
func TestEnsureCreditCostDenialRefundsOriginal(t *testing.T) {
	p := newPipeline(t, RouteSpec{Name: "rhin", Category: "ai", Handler: func(ctx context.Context, cc *CommandContext) error {
		return EnsureCreditCost(ctx, 5)
	}})
	p.grantCredits(t, 1)
	p.drainDaily(t)

	env := dmEnv("credit-adjust-denied", "rhin")
	if got := p.d.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("pre-acquire = %v", got)
	}
	if got := p.d.DispatchAdmittedWith(context.Background(), env, time.Now(), passiveAdmission(true)); got != ResultFailed {
		t.Fatalf("dispatch = %v, want ResultFailed", got)
	}
	status, refunded := p.txStatusAndRefunded(t)
	if status != "refunded" || refunded != 1 {
		t.Fatalf("ledger = %s/%d, want refunded/1", status, refunded)
	}
	if got := p.credits(t); got != 1 {
		t.Fatalf("balance = %d, want 1 restored", got)
	}
}

// TestEnsureCreditCostFailureRefundsRaisedLease proves a handler failure AFTER
// a successful increase refunds the raised 5, not a stale 1.
func TestEnsureCreditCostFailureRefundsRaisedLease(t *testing.T) {
	p := newPipeline(t, RouteSpec{Name: "rhin", Category: "ai", Handler: func(ctx context.Context, cc *CommandContext) error {
		if err := EnsureCreditCost(ctx, 5); err != nil {
			return err
		}
		return context.Canceled
	}})
	p.grantCredits(t, 100)
	p.drainDaily(t)

	env := dmEnv("credit-adjust-fail", "rhin")
	if got := p.d.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("pre-acquire = %v", got)
	}
	if got := p.d.DispatchAdmittedWith(context.Background(), env, time.Now(), passiveAdmission(true)); got != ResultFailed {
		t.Fatalf("dispatch = %v, want ResultFailed", got)
	}
	status, refunded := p.txStatusAndRefunded(t)
	if status != "refunded" || refunded != 5 {
		t.Fatalf("ledger = %s/%d, want refunded/5", status, refunded)
	}
	if got := p.credits(t); got != 100 {
		t.Fatalf("balance = %d, want 100 fully restored", got)
	}
}
