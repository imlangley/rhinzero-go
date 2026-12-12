package credits

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// TestLeaseEnsureCostRaisesSameReservation proves a pending 1-credit lease can
// be raised to 5 in place, reports the new cost, and refunds the full 5.
func TestLeaseEnsureCostRaisesSameReservation(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := CanonicalUserJID("628111120001")
	if _, err := db.GetOrCreateProfile(ctx, jid, "T"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDailyCredits(ctx, jid, 10, WIBWindow(time.Now()).Key); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, jid, 100); err != nil {
		t.Fatal(err)
	}
	lease, err := svc.ReserveForCommandSpec(ctx, jid, "rhin", false, CostSpec{Cost: 1, Category: "ai"})
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.EnsureCost(ctx, 5); err != nil {
		t.Fatalf("ensure cost: %v", err)
	}
	if lease.Cost != 5 || lease.CostSpec.Cost != 5 {
		t.Fatalf("lease cost = %d/%d, want 5/5", lease.Cost, lease.CostSpec.Cost)
	}
	row, err := db.GetTransaction(ctx, lease.TxID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Cost != 5 || row.DailyUsed != 5 || row.BalanceUsed != 0 {
		t.Fatalf("ledger = %+v, want cost 5 daily 5 balance 0", row)
	}
	amount, err := lease.Refund(ctx, false, "vision_failed")
	if err != nil || amount != 5 {
		t.Fatalf("refund = %d, %v; want 5, nil", amount, err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if p.PeriodCreditUsed != 30 || p.DailyCredits != 10 || p.Credits != 100 {
		t.Fatalf("profile = used:%d daily:%d credits:%d, want 30/10/100",
			p.PeriodCreditUsed, p.DailyCredits, p.Credits)
	}
}

// TestLeaseEnsureCostRepeatedAndLowerNoop proves repeated/current totals never
// charge again and a lower total never decreases the cost.
func TestLeaseEnsureCostRepeatedAndLowerNoop(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := CanonicalUserJID("628111120002")
	if _, err := db.GetOrCreateProfile(ctx, jid, "T"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDailyCredits(ctx, jid, 0, WIBWindow(time.Now()).Key); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, jid, 100); err != nil {
		t.Fatal(err)
	}
	lease, err := svc.ReserveForCommandSpec(ctx, jid, "rhin", false, CostSpec{Cost: 1, Category: "ai"})
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.EnsureCost(ctx, 5); err != nil {
		t.Fatal(err)
	}
	row, _ := db.GetTransaction(ctx, lease.TxID)
	for _, total := range []int{5, 3} {
		if err := lease.EnsureCost(ctx, total); err != nil {
			t.Fatalf("ensure %d: %v", total, err)
		}
		again, _ := db.GetTransaction(ctx, lease.TxID)
		if again != row || lease.Cost != 5 {
			t.Fatalf("ensure %d changed state: cost %d row %+v", total, lease.Cost, again)
		}
	}
}

// TestLeaseEnsureCostOwnerNoop proves the owner bypass never touches the ledger.
func TestLeaseEnsureCostOwnerNoop(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	lease, err := svc.ReserveForCommand(ctx, "628111120003", "rhin", true)
	if err != nil {
		t.Fatal(err)
	}
	if !lease.Noop {
		t.Fatal("owner lease is not Noop")
	}
	if err := lease.EnsureCost(ctx, 5); err != nil {
		t.Fatalf("owner ensure: %v", err)
	}
	if lease.Cost != CommandCost("rhin").Cost {
		t.Fatalf("owner cost = %d, want route cost", lease.Cost)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("owner ensure wrote %d ledger rows", n)
	}
}

// TestLeaseEnsureCostFinalizedRejected proves a committed or refunded lease can
// never be re-priced.
func TestLeaseEnsureCostFinalizedRejected(t *testing.T) {
	ctx := context.Background()
	for _, commit := range []bool{true, false} {
		db := newTestDB(t)
		svc := NewService(db)
		jid := CanonicalUserJID("628111120004")
		if _, err := db.GetOrCreateProfile(ctx, jid, "T"); err != nil {
			t.Fatal(err)
		}
		if err := db.AddCredits(ctx, jid, 100); err != nil {
			t.Fatal(err)
		}
		lease, err := svc.ReserveForCommand(ctx, jid, "rhin", false)
		if err != nil {
			t.Fatal(err)
		}
		if commit {
			if err := lease.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		} else if _, err := lease.Refund(ctx, false, "done"); err != nil {
			t.Fatal(err)
		}
		if err := lease.EnsureCost(ctx, 5); !errors.Is(err, ErrLeaseFinalized) {
			t.Fatalf("ensure after finalize = %v, want ErrLeaseFinalized", err)
		}
	}
}

// TestLeaseEnsureCostFailureKeepsOriginal proves a denied increase leaves the
// lease at 1 and the original reservation fully refundable.
func TestLeaseEnsureCostFailureKeepsOriginal(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := CanonicalUserJID("628111120005")
	if _, err := db.GetOrCreateProfile(ctx, jid, "T"); err != nil {
		t.Fatal(err)
	}
	// Daily mirror 1 → used 39; the reserve consumes the last credit.
	if err := db.SetDailyCredits(ctx, jid, 1, WIBWindow(time.Now()).Key); err != nil {
		t.Fatal(err)
	}
	lease, err := svc.ReserveForCommand(ctx, jid, "rhin", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.EnsureCost(ctx, 5); !errors.Is(err, store.ErrInsufficientCredits) {
		t.Fatalf("ensure err = %v, want ErrInsufficientCredits", err)
	}
	if lease.Cost != 1 || lease.CostSpec.Cost != 1 {
		t.Fatalf("lease cost after denial = %d/%d, want 1/1", lease.Cost, lease.CostSpec.Cost)
	}
	amount, err := lease.Refund(ctx, false, "no_vision")
	if err != nil || amount != 1 {
		t.Fatalf("refund = %d, %v; want 1, nil", amount, err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if p.PeriodCreditUsed != 39 || p.DailyCredits != 1 {
		t.Fatalf("profile = used:%d daily:%d, want 39/1", p.PeriodCreditUsed, p.DailyCredits)
	}
}
