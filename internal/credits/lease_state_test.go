package credits

import (
	"context"
	"sync"
	"testing"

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
	p, _ := db.GetProfile(ctx, CanonicalUserJID(jid))
	if p.Credits != 100 {
		t.Fatalf("balance = %d, want 100", p.Credits)
	}
}

// TestLeaseFailedRefundRetryable proves a FAILED Refund stays retryable and a
// later Refund succeeds exactly once.
func TestLeaseFailedRefundRetryable(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111202"
	if _, err := db.GetOrCreateProfile(ctx, CanonicalUserJID(jid), "T"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, CanonicalUserJID(jid), 100); err != nil {
		t.Fatal(err)
	}
	lease, err := svc.ReserveForCommand(ctx, jid, "paid", false)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	txID := lease.TxID

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, rerr := lease.Refund(canceled, false, "first"); rerr == nil {
		t.Fatal("Refund(canceled) = nil err, want error")
	}
	if got := leaseStateOf(t, db, txID); got != "reserved" {
		t.Fatalf("status after failed refund = %s, want reserved", got)
	}
	amount, rerr := lease.Refund(ctx, false, "second")
	if rerr != nil {
		t.Fatalf("retry refund: %v", rerr)
	}
	if amount != 1 {
		t.Fatalf("retry refund amount = %d, want 1", amount)
	}
	if got := leaseStateOf(t, db, txID); got != "refunded" {
		t.Fatalf("status = %s, want refunded", got)
	}
}

// TestLeaseOppositeFinalizationRejected proves the documented outcome: once a
// lease is committed, a Refund returns ErrLeaseFinalized and does not silently
// mutate the ledger; once refunded, a Commit returns ErrLeaseFinalized.
func TestLeaseOppositeFinalizationRejected(t *testing.T) {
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

	// Committed → refund rejected.
	l1, err := svc.ReserveForCommand(ctx, jid, "paid", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := l1.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if _, rerr := l1.Refund(ctx, false, "too late"); rerr != ErrLeaseFinalized {
		t.Fatalf("Refund after commit = %v, want ErrLeaseFinalized", rerr)
	}
	if got := leaseStateOf(t, db, l1.TxID); got != "committed" {
		t.Fatalf("status = %s, want committed (refund must not mutate)", got)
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

// TestLeaseConcurrentCommitRefund proves the mutex serializes racing
// finalizations: exactly one completes, the other is a no-op or
// ErrLeaseFinalized, and the ledger reflects a single outcome.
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
		wg.Add(2)
		go func() { defer wg.Done(); _ = lease.Commit(ctx) }()
		go func() { defer wg.Done(); _, _ = lease.Refund(ctx, false, "race") }()
		wg.Wait()
		status := leaseStateOf(t, db, lease.TxID)
		if status != "committed" && status != "refunded" {
			t.Fatalf("race %d: status = %s, want exactly one of committed/refunded", i, status)
		}
	}
}
