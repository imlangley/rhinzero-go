package store

import (
	"context"
	"errors"
	"math"
	"testing"
)

// TestReserveRejectsNonPositiveCost proves the trust boundary: a zero/negative
// cost is rejected before any write, never silently treated as free.
func TestReserveRejectsNonPositiveCost(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222000001@s.whatsapp.net"

	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 0}); !errors.Is(err, ErrInvalidCost) {
		t.Fatalf("zero cost err = %v, want ErrInvalidCost", err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: -3}); !errors.Is(err, ErrInvalidCost) {
		t.Fatalf("negative cost err = %v, want ErrInvalidCost", err)
	}
	if _, err := db.GetProfile(ctx, jid); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invalid cost created a row: %v", err)
	}
}

// TestReservePersistedOwnerPlanIsNotBypass proves the security fix: a migrated
// or tampered plan='owner' row is billed like a normal free plan (no unlimited
// bypass at the store). The verified-owner bypass lives only in credits.Service.
func TestReservePersistedOwnerPlanIsNotBypass(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222000002@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
		t.Fatal(err)
	}
	// A tampered/migrated owner row with a stale window and zero buckets.
	// A verified owner would take the Service Noop path and never reach here.
	execWrite(t, db, `UPDATE user_profiles SET plan = 'owner', credits = 0, daily_credits = 0,
		daily_window_key = '2026-11-10:00' WHERE jid = ?`, jid)

	// One credit over the FREE plan allowance (40) must be denied: the stored
	// owner plan grants no unlimited headroom.
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 41}); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("owner-plan over-free reserve err = %v, want ErrInsufficientCredits", err)
	}
	// A free-plan-sized cost is charged against the free allowance, not skipped.
	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 5})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if p.DailyCredits != 35 {
		t.Fatalf("daily after reserve = %d, want 35 (free 40 - 5)", p.DailyCredits)
	}
	if res.DailyUsed != 5 || res.BalanceUsed != 0 {
		t.Fatalf("reservation buckets = %d/%d, want 5/0", res.DailyUsed, res.BalanceUsed)
	}
}

// TestReserveReturnsActualBuckets proves Reservation reports which bucket paid:
// daily-first, then permanent, with the exact split.
func TestReserveReturnsActualBuckets(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222000003@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDailyCredits(ctx, jid, 10, wibWindow(nowMillis()).Key); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, jid, 20); err != nil {
		t.Fatal(err)
	}
	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 25})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if res.DailyUsed != 10 || res.BalanceUsed != 15 {
		t.Fatalf("buckets = %d/%d, want 10/15", res.DailyUsed, res.BalanceUsed)
	}
	// The ledger row must agree with the returned split.
	tx, err := db.GetTransaction(ctx, res.TxID)
	if err != nil {
		t.Fatal(err)
	}
	if tx.DailyUsed != 10 || tx.BalanceUsed != 15 {
		t.Fatalf("ledger buckets = %d/%d, want 10/15", tx.DailyUsed, tx.BalanceUsed)
	}
}

// TestReserveOverflowSafeAvailableBalance proves the combined-bucket check
// never wraps: remaining + permanent credits is one credit past MaxInt64 if
// summed naively, yet a MaxInt64 cost is affordable and one credit past the
// real total is denied.
func TestReserveOverflowSafeAvailableBalance(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222000004@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
		t.Fatal(err)
	}
	// remaining (40) + credits (MaxInt64-20) overflows a signed int64 if summed.
	const remaining = int64(40)
	if err := db.SetDailyCredits(ctx, jid, remaining, wibWindow(nowMillis()).Key); err != nil {
		t.Fatal(err)
	}
	creditBalance := int64(math.MaxInt64) - 20
	if err := db.AddCredits(ctx, jid, creditBalance); err != nil {
		t.Fatal(err)
	}

	// Cost MaxInt64 is affordable (daily pays 40, topup the rest). A naive sum
	// would have wrapped negative and wrongly denied this.
	cost := int64(math.MaxInt64)
	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: cost})
	if err != nil {
		t.Fatalf("affordable large reserve: %v", err)
	}
	if res.DailyUsed != remaining || res.BalanceUsed != cost-remaining {
		t.Fatalf("buckets = %d/%d, want daily-paid %d/%d", res.DailyUsed, res.BalanceUsed, remaining, cost-remaining)
	}
	// Now daily=0, credits=20. One credit past the real total must be denied;
	// the exact edge is payable from the permanent bucket.
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 21}); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("oversized reserve err = %v, want ErrInsufficientCredits", err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 20}); err != nil {
		t.Fatalf("exact-edge reserve: %v", err)
	}
}

// TestDailyAllowanceHonorsAffinityBonus proves the rollover reset adds the
// stored affinity override's bonus (v1 AFFINITY_CREDIT_BONUS).
func TestDailyAllowanceHonorsAffinityBonus(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222000005@s.whatsapp.net"
	if err := db.SetPlan(ctx, jid, "plus"); err != nil { // base 700
		t.Fatal(err)
	}
	if err := db.SetAffinityOverride(ctx, jid, "inseparable"); err != nil { // +20
		t.Fatal(err)
	}
	// Force a stale window and make the sweep reset the allowance.
	staleKey := "2026-11-10:00"
	execWrite(t, db, `UPDATE user_profiles SET daily_credits = 0, daily_window_key = ? WHERE jid = ?`, staleKey, jid)

	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1}); err != nil {
		t.Fatalf("reserve after rollover: %v", err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	// Rollover set daily to 700+20=720, then deducted 1 → 719.
	if p.DailyCredits != 719 {
		t.Fatalf("daily after rollover = %d, want 719 (700 base + 20 bonus - 1)", p.DailyCredits)
	}
}

// TestResetDailyWindowHonorsAffinityBonus proves the manual reset also uses the
// effective allowance.
func TestResetDailyWindowHonorsAffinityBonus(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222000006@s.whatsapp.net"
	if err := db.SetPlan(ctx, jid, "lite"); err != nil { // base 250
		t.Fatal(err)
	}
	if err := db.SetAffinityOverride(ctx, jid, "confidant"); err != nil { // +10
		t.Fatal(err)
	}
	if err := db.ResetDailyWindow(ctx, jid); err != nil {
		t.Fatalf("reset: %v", err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if p.DailyCredits != 260 {
		t.Fatalf("reset allowance = %d, want 260 (250 + 10)", p.DailyCredits)
	}
}
