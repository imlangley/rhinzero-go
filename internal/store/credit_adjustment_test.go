package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// setupIncrease creates a profile with a controlled daily mirror and topup so
// the exact daily/permanent split is predictable.
func setupIncrease(t *testing.T, db *DB, jid string, daily, topup int64) {
	t.Helper()
	if _, err := db.GetOrCreateProfile(context.Background(), jid, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDailyCredits(context.Background(), jid, daily, wibWindow(nowMillis()).Key); err != nil {
		t.Fatal(err)
	}
	if topup > 0 {
		if err := db.AddCredits(context.Background(), jid, topup); err != nil {
			t.Fatal(err)
		}
	}
}

// TestIncreaseReservationCostDailyFirst proves a 1→5 increase stays on ONE row,
// debits only the delta daily-first, and leaves the row's identity/timestamps
// intact.
func TestIncreaseReservationCostDailyFirst(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222100001@s.whatsapp.net"
	setupIncrease(t, db, jid, 10, 100)

	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1})
	if err != nil {
		t.Fatal(err)
	}
	before, err := db.GetTransaction(ctx, res.TxID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.IncreaseReservationCost(ctx, res.TxID, 5, 0); err != nil {
		t.Fatalf("increase: %v", err)
	}

	after, err := db.GetTransaction(ctx, res.TxID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Cost != 5 || after.DailyUsed != 5 || after.BalanceUsed != 0 {
		t.Fatalf("row = cost:%d daily:%d balance:%d, want 5/5/0", after.Cost, after.DailyUsed, after.BalanceUsed)
	}
	if after.TxID != before.TxID || after.JID != before.JID || after.Command != before.Command ||
		after.Reason != before.Reason || after.CreatedAt != before.CreatedAt || after.ExpiresAt != before.ExpiresAt {
		t.Fatalf("increase changed row identity: before=%+v after=%+v", before, after)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("ledger rows = %d, want 1 (increase must not insert)", count)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	// free allowance 40: used 30 (daily mirror 10) → reserve 1 → 31 → increase 4 → 35.
	if p.PeriodCreditUsed != 35 || p.DailyCredits != 5 || p.Credits != 100 {
		t.Fatalf("profile = used:%d daily:%d credits:%d, want 35/5/100",
			p.PeriodCreditUsed, p.DailyCredits, p.Credits)
	}
}

// TestIncreaseReservationCostRepeatedIsNoop proves a retry with the same total
// (or a lower one) never charges again and never decreases the cost.
func TestIncreaseReservationCostRepeatedIsNoop(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222100002@s.whatsapp.net"
	setupIncrease(t, db, jid, 10, 100)

	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.IncreaseReservationCost(ctx, res.TxID, 5, 0); err != nil {
		t.Fatal(err)
	}
	first, err := db.GetTransaction(ctx, res.TxID)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	for _, total := range []int64{5, 3} {
		if err := db.IncreaseReservationCost(ctx, res.TxID, total, 0); err != nil {
			t.Fatalf("repeat total %d: %v", total, err)
		}
		row, err := db.GetTransaction(ctx, res.TxID)
		if err != nil {
			t.Fatal(err)
		}
		if row != first {
			t.Fatalf("repeat total %d changed row: %+v", total, row)
		}
		again, err := db.GetProfile(ctx, jid)
		if err != nil {
			t.Fatal(err)
		}
		if *again != *profile {
			t.Fatalf("repeat total %d changed profile", total)
		}
	}
}

// TestIncreaseReservationCostAlreadyAtTotal proves a 5-credit reservation is
// never re-priced when the vision evidence arrives (already-image turn).
func TestIncreaseReservationCostAlreadyAtTotal(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222100003@s.whatsapp.net"
	setupIncrease(t, db, jid, 10, 100)

	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 5})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := db.GetTransaction(ctx, res.TxID)
	if err := db.IncreaseReservationCost(ctx, res.TxID, 5, 0); err != nil {
		t.Fatal(err)
	}
	after, _ := db.GetTransaction(ctx, res.TxID)
	if after != before {
		t.Fatalf("already-at-total row changed: %+v → %+v", before, after)
	}
}

// TestIncreaseReservationCostInsufficientNoMutation proves a denied increase
// leaves both the row and both buckets exactly as they were.
func TestIncreaseReservationCostInsufficientNoMutation(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222100004@s.whatsapp.net"
	setupIncrease(t, db, jid, 3, 0) // used 37, mirror 3, no topup

	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := db.GetTransaction(ctx, res.TxID)
	profileBefore, _ := db.GetProfile(ctx, jid)

	if err := db.IncreaseReservationCost(ctx, res.TxID, 5, 0); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("insufficient increase err = %v, want ErrInsufficientCredits", err)
	}
	after, _ := db.GetTransaction(ctx, res.TxID)
	profileAfter, _ := db.GetProfile(ctx, jid)
	if after != before {
		t.Fatalf("denied increase mutated row: %+v → %+v", before, after)
	}
	if *profileAfter != *profileBefore {
		t.Fatalf("denied increase mutated profile")
	}
}

// TestIncreaseReservationCostRejectsFinalized proves a committed, refunded or
// expired reservation is never re-priced, and a cross-window reservation is
// refused rather than debited into the wrong window.
func TestIncreaseReservationCostRejectsFinalized(t *testing.T) {
	ctx := context.Background()
	now := nowMillis()

	cases := []struct {
		name   string
		finish func(t *testing.T, db *DB, txID string)
		want   error
	}{
		{"committed", func(t *testing.T, db *DB, txID string) {
			if err := db.CommitReservation(ctx, txID, 0); err != nil {
				t.Fatal(err)
			}
		}, ErrReservationFinalized},
		{"refunded", func(t *testing.T, db *DB, txID string) {
			if _, err := db.RefundReservation(ctx, txID, 1, "cancel", 0); err != nil {
				t.Fatal(err)
			}
		}, ErrReservationFinalized},
		{"expired", func(t *testing.T, db *DB, txID string) {
			execWrite(t, db, `UPDATE credit_transactions SET expires_at = ? WHERE tx_id = ?`, now-1, txID)
		}, ErrReservationFinalized},
		{"cross-window", func(t *testing.T, db *DB, txID string) {
			execWrite(t, db, `UPDATE credit_transactions SET created_at = ? WHERE tx_id = ?`, now-13*60*60*1000, txID)
		}, ErrReservationStale},
		{"profile-rolled", func(t *testing.T, db *DB, txID string) {
			execWrite(t, db, `UPDATE user_profiles SET daily_window_key = '2020-01-01:00'
				WHERE jid = (SELECT jid FROM credit_transactions WHERE tx_id = ?)`, txID)
		}, ErrReservationStale},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newTestDB(t)
			jid := fmt.Sprintf("6282221001%02d@s.whatsapp.net", i)
			setupIncrease(t, db, jid, 10, 100)
			res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1})
			if err != nil {
				t.Fatal(err)
			}
			tc.finish(t, db, res.TxID)
			before, _ := db.GetTransaction(ctx, res.TxID)
			profileBefore, _ := db.GetProfile(ctx, jid)

			if err := db.IncreaseReservationCost(ctx, res.TxID, 5, 0); !errors.Is(err, tc.want) {
				t.Fatalf("increase err = %v, want %v", err, tc.want)
			}
			after, _ := db.GetTransaction(ctx, res.TxID)
			profileAfter, _ := db.GetProfile(ctx, jid)
			if after != before || *profileAfter != *profileBefore {
				t.Fatalf("refused increase mutated state: row %+v → %+v", before, after)
			}
		})
	}
}

// TestIncreaseReservationCostRefundRestoresDelta proves the raised amount is
// what a refund restores, exactly, in both buckets.
func TestIncreaseReservationCostRefundRestoresDelta(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222100005@s.whatsapp.net"
	setupIncrease(t, db, jid, 10, 100)

	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.IncreaseReservationCost(ctx, res.TxID, 5, 0); err != nil {
		t.Fatal(err)
	}
	amount, err := db.RefundReservation(ctx, res.TxID, 1, "vision_failed", 0)
	if err != nil {
		t.Fatal(err)
	}
	if amount != 5 {
		t.Fatalf("refund = %d, want 5", amount)
	}
	row, err := db.GetTransaction(ctx, res.TxID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "refunded" || row.Refunded != 5 || row.DailyUsed != 5 {
		t.Fatalf("ledger = %+v, want refunded/5/daily 5", row)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if p.PeriodCreditUsed != 30 || p.DailyCredits != 10 || p.Credits != 100 {
		t.Fatalf("profile after refund = used:%d daily:%d credits:%d, want 30/10/100",
			p.PeriodCreditUsed, p.DailyCredits, p.Credits)
	}
}

// TestIncreaseReservationCostRejectsNonPositive proves the trust boundary: a
// zero or negative total is rejected before any write.
func TestIncreaseReservationCostRejectsNonPositive(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222100007@s.whatsapp.net"
	setupIncrease(t, db, jid, 10, 100)
	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := db.GetTransaction(ctx, res.TxID)
	for _, total := range []int64{0, -5} {
		if err := db.IncreaseReservationCost(ctx, res.TxID, total, 0); !errors.Is(err, ErrInvalidCost) {
			t.Fatalf("total %d err = %v, want ErrInvalidCost", total, err)
		}
	}
	after, _ := db.GetTransaction(ctx, res.TxID)
	if after != before {
		t.Fatalf("invalid total mutated row: %+v → %+v", before, after)
	}
}

// TestIncreaseReservationCostPermanentShare proves the delta spills into the
// permanent bucket once the daily allowance is exhausted.
func TestIncreaseReservationCostPermanentShare(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222100006@s.whatsapp.net"
	setupIncrease(t, db, jid, 2, 100) // used 38, mirror 2

	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.IncreaseReservationCost(ctx, res.TxID, 5, 0); err != nil {
		t.Fatal(err)
	}
	row, err := db.GetTransaction(ctx, res.TxID)
	if err != nil {
		t.Fatal(err)
	}
	// remaining 1 after the reserve → +1 daily, +3 permanent.
	if row.Cost != 5 || row.DailyUsed != 2 || row.BalanceUsed != 3 {
		t.Fatalf("row = cost:%d daily:%d balance:%d, want 5/2/3", row.Cost, row.DailyUsed, row.BalanceUsed)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if p.PeriodCreditUsed != 40 || p.DailyCredits != 0 || p.Credits != 97 {
		t.Fatalf("profile = used:%d daily:%d credits:%d, want 40/0/97",
			p.PeriodCreditUsed, p.DailyCredits, p.Credits)
	}
}
