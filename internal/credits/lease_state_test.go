package credits

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// leaseStateOf reads the ledger row's status for a lease.
func leaseStateOf(t *testing.T, db *store.DB, txID string) string {
	t.Helper()
	tx, err := db.GetTransaction(context.Background(), txID)
	if err != nil {
		t.Fatalf("get tx %s: %v", txID, err)
	}
	return tx.Status
}

// TestLeaseFailedCommitDoesNotConsumeGuard proves a FAILED Commit leaves the
// lease retryable: a later Refund succeeds (the old shared sync.Once made it a
// silent no-op, stranding the reservation) and restores the balance.
func TestLeaseFailedCommitDoesNotConsumeGuard(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111201"
	if _, err := db.GetOrCreateProfile(ctx, CanonicalUserJID(jid), "T"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, CanonicalUserJID(jid), 100); err != nil {
		t.Fatal(err)
	}
	lease, err := svc.ReserveForCommand(ctx, jid, "paid", false) // cost 1
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	txID := lease.TxID

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if cerr := lease.Commit(canceled); cerr == nil {
		t.Fatal("Commit(canceled) = nil, want error")
	}
	if got := leaseStateOf(t, db, txID); got != "reserved" {
		t.Fatalf("status after failed commit = %s, want reserved", got)
	}

	// The guard must NOT be consumed: a healthy refund works.
	amount, rerr := lease.Refund(ctx, false, "recovered")
	if rerr != nil {
		t.Fatalf("refund after failed commit: %v", rerr)
	}
	if amount != 1 {
		t.Fatalf("refund amount = %d, want 1 (failed commit must not consume the guard)", amount)
	}
	if got := leaseStateOf(t, db, txID); got != "refunded" {
		t.Fatalf("status = %s, want refunded", got)
	}
	p, err := db.GetProfile(ctx, CanonicalUserJID(jid))
	if err != nil || p.DailyCredits != 40 || p.Credits != 100 {
		t.Fatalf("buckets after failed-commit recovery = %+v, %v; want 40/100", p, err)
	}
	ledger, err := db.GetTransaction(ctx, txID)
	if err != nil || ledger.Refunded != 1 || ledger.DailyUsed != 1 || ledger.BalanceUsed != 0 {
		t.Fatalf("ledger after failed-commit recovery = %+v, %v", ledger, err)
	}
}

// A failed refund preserves pending or committed state and remains retryable.
func TestLeaseFailedRefundRetryable(t *testing.T) {
	for _, committed := range []bool{false, true} {
		status := "reserved"
		if committed {
			status = "committed"
		}
		t.Run(status, func(t *testing.T) {
			db := newTestDB(t)
			ctx := context.Background()
			svc := NewService(db)
			jid := CanonicalUserJID("628111111202")
			if _, err := db.GetOrCreateProfile(ctx, jid, "T"); err != nil {
				t.Fatal(err)
			}
			if err := db.SetDailyCredits(ctx, jid, 10, WIBWindow(time.Now()).Key); err != nil {
				t.Fatal(err)
			}
			if err := db.AddCredits(ctx, jid, 100); err != nil {
				t.Fatal(err)
			}
			lease, err := svc.ReserveForCommandSpec(ctx, jid, "paid", false, CostSpec{Cost: 25})
			if err != nil {
				t.Fatalf("reserve: %v", err)
			}
			if committed {
				if err := lease.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			before, err := db.GetProfile(ctx, jid)
			if err != nil {
				t.Fatal(err)
			}
			ledger, err := db.GetTransaction(ctx, lease.TxID)
			if err != nil {
				t.Fatal(err)
			}
			priorState := lease.state
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			if amount, rerr := lease.Refund(canceled, false, "first"); rerr == nil || amount != 0 {
				t.Fatalf("Refund(canceled) = %d, %v; want 0, error", amount, rerr)
			}
			if lease.state != priorState || lease.Committed != committed {
				t.Fatalf("failed refund changed lease: state=%d committed=%v", lease.state, lease.Committed)
			}
			after, err := db.GetProfile(ctx, jid)
			if err != nil || *after != *before {
				t.Fatalf("failed refund changed profile: %+v, %v", after, err)
			}
			afterLedger, err := db.GetTransaction(ctx, lease.TxID)
			if err != nil || afterLedger != ledger {
				t.Fatalf("failed refund changed ledger: %+v, %v", afterLedger, err)
			}
			if amount, rerr := lease.Refund(ctx, false, "second"); rerr != nil || amount != 25 {
				t.Fatalf("retry refund = %d, %v; want 25, nil", amount, rerr)
			}
			after, err = db.GetProfile(ctx, jid)
			if err != nil || after.DailyCredits != 10 || after.Credits != 100 {
				t.Fatalf("retry buckets = %+v, %v; want 10/100", after, err)
			}
			afterLedger, err = db.GetTransaction(ctx, lease.TxID)
			if err != nil || afterLedger.Status != "refunded" || afterLedger.Refunded != 25 || afterLedger.Reason != "second" {
				t.Fatalf("retry ledger = %+v, %v", afterLedger, err)
			}
			if amount, rerr := lease.Refund(ctx, false, "third"); rerr != nil || amount != 0 {
				t.Fatalf("repeat retry refund = %d, %v; want 0, nil", amount, rerr)
			}
		})
	}
}

// A committed lease may refund once; a refunded lease cannot be committed.
func TestLeaseCommittedRefundAndRefundedCommit(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111203"
	if _, err := db.GetOrCreateProfile(ctx, CanonicalUserJID(jid), "T"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, CanonicalUserJID(jid), 100); err != nil {
		t.Fatal(err)
	}

	// Committed → refund restores the original buckets exactly once.
	w := WIBWindow(time.Now())
	if err := db.SetDailyCredits(ctx, CanonicalUserJID(jid), 10, w.Key); err != nil {
		t.Fatal(err)
	}
	l1, err := svc.ReserveForCommandSpec(ctx, jid, "paid", false, CostSpec{Cost: 25})
	if err != nil {
		t.Fatal(err)
	}
	if err := l1.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if amount, rerr := l1.Refund(ctx, false, "after commit"); rerr != nil || amount != 25 {
		t.Fatalf("Refund after commit = %d, %v; want 25, nil", amount, rerr)
	}
	if l1.Committed || l1.state != leaseRefunded {
		t.Fatalf("lease after refund = committed:%v state:%d", l1.Committed, l1.state)
	}
	ledger, err := db.GetTransaction(ctx, l1.TxID)
	if err != nil || ledger.Status != "refunded" || ledger.Refunded != 25 || ledger.DailyUsed != 10 || ledger.BalanceUsed != 15 {
		t.Fatalf("ledger after committed refund = %+v, %v", ledger, err)
	}
	p, err := db.GetProfile(ctx, CanonicalUserJID(jid))
	if err != nil || p.DailyCredits != 10 || p.Credits != 100 {
		t.Fatalf("buckets after committed refund = %+v, %v; want 10/100", p, err)
	}
	if amount, rerr := l1.Refund(ctx, false, "again"); rerr != nil || amount != 0 {
		t.Fatalf("repeated committed refund = %d, %v; want 0, nil", amount, rerr)
	}
	unchanged, err := db.GetTransaction(ctx, l1.TxID)
	if err != nil || unchanged != ledger {
		t.Fatalf("repeated refund changed ledger = %+v, %v", unchanged, err)
	}
	if err := l1.Commit(ctx); err != ErrLeaseFinalized {
		t.Fatalf("Commit after committed refund = %v, want ErrLeaseFinalized", err)
	}

	// Refunded → commit rejected.
	l2, err := svc.ReserveForCommand(ctx, jid, "paid", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, rerr := l2.Refund(ctx, false, "done"); rerr != nil {
		t.Fatalf("refund: %v", rerr)
	}
	if cerr := l2.Commit(ctx); cerr != ErrLeaseFinalized {
		t.Fatalf("Commit after refund = %v, want ErrLeaseFinalized", cerr)
	}
	if got := leaseStateOf(t, db, l2.TxID); got != "refunded" {
		t.Fatalf("status = %s, want refunded (commit must not mutate)", got)
	}
}

// TestLeaseRepeatedCompletedIsNoop proves the documented repeated-operation
// behavior: double Commit and double Refund keep succeeding without a second
// ledger mutation.
func TestLeaseRepeatedCompletedIsNoop(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111204"
	if _, err := db.GetOrCreateProfile(ctx, CanonicalUserJID(jid), "T"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, CanonicalUserJID(jid), 100); err != nil {
		t.Fatal(err)
	}

	lc, _ := svc.ReserveForCommand(ctx, jid, "paid", false)
	if err := lc.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lc.Commit(ctx); err != nil {
		t.Fatalf("double commit: %v", err)
	}

	lr, _ := svc.ReserveForCommand(ctx, jid, "paid", false)
	amt1, _ := lr.Refund(ctx, false, "one")
	amt2, err := lr.Refund(ctx, false, "two")
	if err != nil {
		t.Fatalf("double refund: %v", err)
	}
	if amt1 != 1 || amt2 != 0 {
		t.Fatalf("refunds = (%d, %d), want (1, 0)", amt1, amt2)
	}
}

// TestReserveForCommandSpecBillsPassedSpecKeepsTrigger proves the trust seam:
// the ledger Command is the ACTUAL trigger, while the charged cost comes from
// the caller-supplied CostSpec (the voice route's elevenlabs tier), and
// ReserveForCommand still equals CommandCost(cmd) for normal callers.
func TestReserveForCommandSpecBillsPassedSpecKeepsTrigger(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111210"
	if _, err := db.GetOrCreateProfile(ctx, CanonicalUserJID(jid), "T"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, CanonicalUserJID(jid), 100); err != nil {
		t.Fatal(err)
	}
	// Voice-catalog alias: trigger "prabowo1", billed the elevenlabs spec (8).
	lease, err := svc.ReserveForCommandSpec(ctx, jid, "prabowo1", false, CommandCost("elevenlabs"))
	if err != nil {
		t.Fatalf("reserve spec: %v", err)
	}
	if lease.Cost != 8 || lease.Command != "prabowo1" {
		t.Fatalf("lease = {cost:%d, cmd:%q}, want {8, prabowo1}", lease.Cost, lease.Command)
	}
	tx, err := db.GetTransaction(ctx, lease.TxID)
	if err != nil {
		t.Fatal(err)
	}
	if tx.Command != "prabowo1" || tx.Cost != 8 {
		t.Fatalf("ledger row = {cmd:%q, cost:%d}, want {prabowo1, 8}", tx.Command, tx.Cost)
	}
	// ReserveForCommand (the wrapper) still matches the static table.
	l2, err := svc.ReserveForCommand(ctx, jid, "rhin", false)
	if err != nil {
		t.Fatalf("reserve wrapper: %v", err)
	}
	if l2.Cost != CommandCost("rhin").Cost {
		t.Fatalf("wrapper cost = %d, want CommandCost(rhin)=%d", l2.Cost, CommandCost("rhin").Cost)
	}
}

// The mutex serializes racing Commit/Refund calls: Refund always completes,
// whether Commit wins first or rejects the already-refunded lease.
func TestLeaseConcurrentCommitRefund(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111205"
	if _, err := db.GetOrCreateProfile(ctx, CanonicalUserJID(jid), "T"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, CanonicalUserJID(jid), 100); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		lease, err := svc.ReserveForCommand(ctx, jid, "paid", false)
		if err != nil {
			t.Fatalf("reserve: %v", err)
		}
		var wg sync.WaitGroup
		var commitErr, refundErr error
		var amount int64
		wg.Add(2)
		go func() { defer wg.Done(); commitErr = lease.Commit(ctx) }()
		go func() { defer wg.Done(); amount, refundErr = lease.Refund(ctx, false, "race") }()
		wg.Wait()
		if commitErr != nil && commitErr != ErrLeaseFinalized {
			t.Fatalf("race %d: commit = %v", i, commitErr)
		}
		if refundErr != nil || amount != 1 {
			t.Fatalf("race %d: refund = %d, %v; want 1, nil", i, amount, refundErr)
		}
		ledger, err := db.GetTransaction(ctx, lease.TxID)
		if err != nil || ledger.Status != "refunded" || ledger.Refunded != 1 {
			t.Fatalf("race %d: ledger = %+v, %v; want refunded/1", i, ledger, err)
		}
	}
	p, err := db.GetProfile(ctx, CanonicalUserJID(jid))
	if err != nil || p.DailyCredits != 40 || p.Credits != 100 {
		t.Fatalf("racing refunds changed buckets = %+v, %v; want 40/100", p, err)
	}
}
