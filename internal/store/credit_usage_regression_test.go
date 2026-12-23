package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// openUsageDB opens an isolated app-data store and installs the boot-static
// affinity ladder the production wiring passes after config load. nil = v1
// default ladder.
func openUsageDB(t *testing.T, thresholds map[string]int) *DB {
	t.Helper()
	db, err := Open(context.Background(), Options{
		AppDataPath: filepath.Join(t.TempDir(), "app-data.sqlite"),
	})
	if err != nil {
		t.Fatalf("open usage db: %v", err)
	}
	if thresholds != nil {
		db.SetAffinityThresholds(thresholds)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// fixedUsageNow is 11:00 WIB (window 00); expiry tests start two hours earlier so
// the reservation TTL ends inside the same window. No test races a real clock.
var fixedUsageNow = time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)

func ledgerCount(t *testing.T, db *DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&n); err != nil {
		t.Fatalf("ledger count: %v", err)
	}
	return n
}

// TestPeriodCreditUsedReserveRefundExpiry pins the canonical accounting: reserve
// records the exact daily portion consumed, partial refund subtracts the same
// exact portion, and an expiry restores it only inside the creating window.
// daily_credits stays the compatibility mirror (allowance - used).
func TestPeriodCreditUsedReserveRefundExpiry(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, nil)
	const jid = "628100000001@s.whatsapp.net"
	now := fixedUsageNow.Add(-2 * time.Hour).UnixMilli()

	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 10, NowMS: now})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	p := mustProfile(t, db, jid)
	if p.PeriodCreditUsed != 10 || p.DailyCredits != 30 {
		t.Fatalf("after reserve used/daily = %d/%d, want 10/30", p.PeriodCreditUsed, p.DailyCredits)
	}
	if amount, err := db.RefundReservation(ctx, res.TxID, 0.5, "half", now+1); err != nil || amount != 5 {
		t.Fatalf("half refund = %d, %v; want 5", amount, err)
	}
	p = mustProfile(t, db, jid)
	if p.PeriodCreditUsed != 5 || p.DailyCredits != 35 {
		t.Fatalf("after half refund used/daily = %d/%d, want 5/35", p.PeriodCreditUsed, p.DailyCredits)
	}

	// Expiry of a second reservation created inside the same window restores
	// its exact daily portion; the first refund is already terminal.
	res2, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 7, NowMS: now})
	if err != nil {
		t.Fatalf("reserve 2: %v", err)
	}
	if count, err := db.ExpireStaleReservations(ctx, now+expiredAfterMS); err != nil || count != 1 {
		t.Fatalf("expiry = %d, %v; want 1", count, err)
	}
	p = mustProfile(t, db, jid)
	if p.PeriodCreditUsed != 5 || p.DailyCredits != 35 {
		t.Fatalf("after expiry used/daily = %d/%d, want 5/35", p.PeriodCreditUsed, p.DailyCredits)
	}
	tx, err := db.GetTransaction(ctx, res2.TxID)
	if err != nil || tx.Status != "expired" {
		t.Fatalf("expired ledger = %+v, %v", tx, err)
	}

	// A full refund subtracts exactly the charged daily portion again.
	res3, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 5, NowMS: now})
	if err != nil {
		t.Fatalf("reserve 3: %v", err)
	}
	if amount, err := db.RefundReservation(ctx, res3.TxID, 1, "full", now+1); err != nil || amount != 5 {
		t.Fatalf("full refund = %d, %v; want 5", amount, err)
	}
	if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 5 || p.DailyCredits != 35 {
		t.Fatalf("after full refund used/daily = %d/%d, want 5/35", p.PeriodCreditUsed, p.DailyCredits)
	}
}

// TestPeriodCreditUsedRolloverAndOldWindowRefund proves a window rollover
// zeroes the debt, and refunding an old-window reservation must not resurrect
// that window's daily portion — only the exact topup share returns.
func TestPeriodCreditUsedRolloverAndOldWindowRefund(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, nil)
	const jid = "628100000002@s.whatsapp.net"
	nowA := fixedUsageNow.UnixMilli()
	nowB := fixedUsageNow.Add(2 * time.Hour).UnixMilli() // 13:00 WIB, next window
	if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := db.AddCredits(ctx, jid, 5); err != nil {
		t.Fatalf("topup: %v", err)
	}

	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 45, NowMS: nowA})
	if err != nil {
		t.Fatalf("reserve A: %v", err)
	}
	if res.DailyUsed != 40 || res.BalanceUsed != 5 {
		t.Fatalf("reserve A buckets = %d/%d, want 40/5", res.DailyUsed, res.BalanceUsed)
	}
	// Commit A inside its window so the +2h reserve's per-JID sweep cannot
	// pre-expire it; the refund path under test is the COMMITTED old-window one.
	if err := db.CommitReservation(ctx, res.TxID, nowA); err != nil {
		t.Fatalf("commit A: %v", err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 3, NowMS: nowB}); err != nil {
		t.Fatalf("reserve B: %v", err)
	}
	p := mustProfile(t, db, jid)
	if p.PeriodCreditUsed != 3 || p.DailyCredits != 37 {
		t.Fatalf("after rollover used/daily = %d/%d, want 3/37", p.PeriodCreditUsed, p.DailyCredits)
	}

	if amount, err := db.RefundReservation(ctx, res.TxID, 1, "old-window", nowB); err != nil || amount != 5 {
		t.Fatalf("old-window refund = %d, %v; want exact topup 5", amount, err)
	}
	p = mustProfile(t, db, jid)
	if p.PeriodCreditUsed != 3 || p.DailyCredits != 37 || p.Credits != 5 {
		t.Fatalf("after old-window refund used/daily/topup = %d/%d/%d, want 3/37/5",
			p.PeriodCreditUsed, p.DailyCredits, p.Credits)
	}

	// The owner reset API clears the canonical debt too, not just the mirror.
	if err := db.ResetDailyWindow(ctx, jid); err != nil {
		t.Fatalf("reset: %v", err)
	}
	p = mustProfile(t, db, jid)
	if p.PeriodCreditUsed != 0 || p.DailyCredits != 40 {
		t.Fatalf("after reset used/daily = %d/%d, want 0/40", p.PeriodCreditUsed, p.DailyCredits)
	}
}

// TestPeriodCreditUsedInsufficientNoMutation proves a denied reservation writes
// nothing: usage, mirror and ledger stay exactly as before.
func TestPeriodCreditUsedInsufficientNoMutation(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, nil)
	const jid = "628100000003@s.whatsapp.net"
	now := fixedUsageNow.UnixMilli()
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 40, NowMS: now}); err != nil {
		t.Fatalf("exhaust allowance: %v", err)
	}
	before := mustProfile(t, db, jid)
	if before.PeriodCreditUsed != 40 || before.DailyCredits != 0 {
		t.Fatalf("seed used/daily = %d/%d, want 40/0", before.PeriodCreditUsed, before.DailyCredits)
	}
	ledger := ledgerCount(t, db)

	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 1, NowMS: now}); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("over-budget reserve err = %v, want ErrInsufficientCredits", err)
	}
	after := mustProfile(t, db, jid)
	if *after != *before || ledgerCount(t, db) != ledger {
		t.Fatalf("denied reserve mutated state: before %+v after %+v ledger %d/%d", before, *after, ledger, ledgerCount(t, db))
	}
}

// TestPeriodCreditUsedTierAndPlanChangesPreserveSpent is the oracle
// counterexample: limit60/used55 must not mint credits when the limit drops to
// 40 and must restore only the real 5 remaining when it climbs back to 60.
func TestPeriodCreditUsedTierAndPlanChangesPreserveSpent(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, nil)
	const jid = "628100000004@s.whatsapp.net"
	now := fixedUsageNow.UnixMilli()

	if err := db.SetAffinityOverride(ctx, jid, "inseparable"); err != nil { // +20 → limit 60
		t.Fatalf("override inseparable: %v", err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 55, NowMS: now}); err != nil {
		t.Fatalf("reserve 55: %v", err)
	}
	if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 55 || p.DailyCredits != 5 {
		t.Fatalf("after spend used/daily = %d/%d, want 55/5", p.PeriodCreditUsed, p.DailyCredits)
	}

	if err := db.SetAffinityOverride(ctx, jid, "stranger"); err != nil { // limit 40, debt 55
		t.Fatalf("demote: %v", err)
	}
	if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 55 {
		t.Fatalf("demotion changed spent: %d, want 55", p.PeriodCreditUsed)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 1, NowMS: now}); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("demoted over-debt reserve err = %v, want ErrInsufficientCredits (no mint)", err)
	}

	if err := db.SetAffinityOverride(ctx, jid, "inseparable"); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 5, NowMS: now}); err != nil {
		t.Fatalf("reserve restored remainder: %v", err)
	}
	if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 60 || p.DailyCredits != 0 {
		t.Fatalf("after restore spend used/daily = %d/%d, want 60/0", p.PeriodCreditUsed, p.DailyCredits)
	}

	if err := db.SetPlan(ctx, jid, "lite"); err != nil { // base 250, keeps spent
		t.Fatalf("set plan: %v", err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 10, NowMS: now}); err != nil {
		t.Fatalf("reserve after plan change: %v", err)
	}
	if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 70 {
		t.Fatalf("plan change altered spent: %d, want 70", p.PeriodCreditUsed)
	}
}

// TestPeriodCreditUsedStoredOwnerPlanNotBypass keeps the security boundary:
// a persisted plan='owner' row is billed against the free allowance.
func TestPeriodCreditUsedStoredOwnerPlanNotBypass(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, nil)
	const jid = "628100000005@s.whatsapp.net"
	now := fixedUsageNow.UnixMilli()
	if err := db.SetPlan(ctx, jid, "owner"); err != nil {
		t.Fatalf("set plan: %v", err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 41, NowMS: now}); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("owner-plan reserve 41 err = %v, want ErrInsufficientCredits", err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 40, NowMS: now}); err != nil {
		t.Fatalf("owner-plan reserve 40: %v", err)
	}
	if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 40 || p.DailyCredits != 0 {
		t.Fatalf("owner-plan used/daily = %d/%d, want 40/0", p.PeriodCreditUsed, p.DailyCredits)
	}
}

// TestRecordAITurnPromotesTierOnly mirrors v1 recordAiTurn: XP only ever
// promotes the persisted tier, never demotes it, and never touches spent/topup.
func TestRecordAITurnPromotesTierOnly(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, nil)
	const jid = "628100000006@s.whatsapp.net"
	now := fixedUsageNow.UnixMilli()

	if err := db.RecordAITurn(ctx, jid, 420); err != nil {
		t.Fatalf("record ai turn: %v", err)
	}
	p := mustProfile(t, db, jid)
	if p.XP != 420 || p.AffinityOverride.String != "homie" {
		t.Fatalf("promotion = xp %d tier %q, want 420/homie", p.XP, p.AffinityOverride.String)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 45, NowMS: now}); err != nil {
		t.Fatalf("reserve homie allowance: %v", err)
	}

	if err := db.SetAffinityOverride(ctx, jid, "confidant"); err != nil {
		t.Fatalf("explicit higher tier: %v", err)
	}
	if err := db.RecordAITurn(ctx, jid, 3); err != nil {
		t.Fatalf("record after explicit: %v", err)
	}
	if p := mustProfile(t, db, jid); p.AffinityOverride.String != "confidant" {
		t.Fatalf("record demoted stored tier to %q, want confidant", p.AffinityOverride.String)
	}
	if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 45 {
		t.Fatalf("record changed spent: %d, want 45", p.PeriodCreditUsed)
	}

	if err := db.SetAffinityOverride(ctx, jid, "stranger"); err != nil {
		t.Fatalf("explicit demotion: %v", err)
	}
	if err := db.RecordAITurn(ctx, jid, 3); err != nil {
		t.Fatalf("record after demotion: %v", err)
	}
	if p := mustProfile(t, db, jid); p.AffinityOverride.String != "homie" {
		t.Fatalf("next record did not promote back to XP tier: %q", p.AffinityOverride.String)
	}
}

// TestCustomAffinityThresholdsDriveReserve proves the boot-static custom ladder
// (same map status receives) also decides the reserve allowance.
func TestCustomAffinityThresholdsDriveReserve(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, map[string]int{"homie": 100})
	const jid = "628100000007@s.whatsapp.net"
	now := fixedUsageNow.UnixMilli()

	if err := db.RecordAITurn(ctx, jid, 120); err != nil {
		t.Fatalf("record ai turn: %v", err)
	}
	if p := mustProfile(t, db, jid); p.AffinityOverride.String != "homie" {
		t.Fatalf("custom ladder tier = %q, want homie at 120 XP", p.AffinityOverride.String)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 45, NowMS: now}); err != nil {
		t.Fatalf("reserve custom homie allowance: %v", err)
	}
}

// TestPeriodCreditUsedExpiryWindowGuards proves the janitor restores usage only
// when the profile's stored window is the current one; a stale row keeps its
// old debt until the next reserve rolls the window and zeroes it.
func TestPeriodCreditUsedExpiryWindowGuards(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, nil)
	now := fixedUsageNow.Add(-2 * time.Hour).UnixMilli()
	expireAt := now + expiredAfterMS

	current := "628100000009@s.whatsapp.net"
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: current, Command: "t", Cost: 7, NowMS: now}); err != nil {
		t.Fatalf("reserve current: %v", err)
	}
	if count, err := db.ExpireStaleReservations(ctx, expireAt); err != nil || count != 1 {
		t.Fatalf("global expiry current = %d, %v; want 1", count, err)
	}
	if p := mustProfile(t, db, current); p.PeriodCreditUsed != 0 || p.DailyCredits != 40 {
		t.Fatalf("current expiry used/daily = %d/%d, want 0/40", p.PeriodCreditUsed, p.DailyCredits)
	}

	stale := "628100000010@s.whatsapp.net"
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: stale, Command: "t", Cost: 7, NowMS: now}); err != nil {
		t.Fatalf("reserve stale: %v", err)
	}
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE user_profiles SET daily_window_key = '2000-01-01:00' WHERE jid = ?`, stale)
		return err
	}); err != nil {
		t.Fatalf("force stale key: %v", err)
	}
	if count, err := db.ExpireStaleReservations(ctx, expireAt); err != nil || count != 1 {
		t.Fatalf("global expiry stale = %d, %v; want 1", count, err)
	}
	if p := mustProfile(t, db, stale); p.PeriodCreditUsed != 7 || p.DailyCredits != 33 {
		t.Fatalf("stale expiry touched used/daily = %d/%d, want 7/33", p.PeriodCreditUsed, p.DailyCredits)
	}
	// The next-window reserve rolls the stale row and zeroes the debt.
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: stale, Command: "t", Cost: 1,
		NowMS: fixedUsageNow.Add(2 * time.Hour).UnixMilli()}); err != nil {
		t.Fatalf("reserve after stale expiry: %v", err)
	}
	if p := mustProfile(t, db, stale); p.PeriodCreditUsed != 1 || p.DailyCredits != 39 {
		t.Fatalf("after rollover used/daily = %d/%d, want 1/39", p.PeriodCreditUsed, p.DailyCredits)
	}

	// The per-JID sweep runs inside the next reserve and restores a same-window
	// expired reservation before the new charge.
	perJID := "628100000012@s.whatsapp.net"
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: perJID, Command: "t", Cost: 5, NowMS: now}); err != nil {
		t.Fatalf("reserve per-jid: %v", err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: perJID, Command: "t", Cost: 1, NowMS: expireAt}); err != nil {
		t.Fatalf("reserve after per-jid expiry: %v", err)
	}
	if p := mustProfile(t, db, perJID); p.PeriodCreditUsed != 1 || p.DailyCredits != 39 {
		t.Fatalf("per-jid sweep used/daily = %d/%d, want 1/39", p.PeriodCreditUsed, p.DailyCredits)
	}
}

// TestPeriodCreditUsedRefundWhileDemotedAndCycles proves a refund after a tier
// demotion subtracts the exact charged share (no minted daily), and repeated
// demote/promote cycles never move the spent amount.
func TestPeriodCreditUsedRefundWhileDemotedAndCycles(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, nil)
	const jid = "628100000011@s.whatsapp.net"
	now := fixedUsageNow.UnixMilli()

	if err := db.SetAffinityOverride(ctx, jid, "inseparable"); err != nil { // limit 60
		t.Fatalf("promote: %v", err)
	}
	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 55, NowMS: now})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if err := db.SetAffinityOverride(ctx, jid, "stranger"); err != nil { // limit 40, used 55
		t.Fatalf("demote: %v", err)
	}
	if amount, err := db.RefundReservation(ctx, res.TxID, 1, "refund-demoted", now+1); err != nil || amount != 55 {
		t.Fatalf("demoted refund = %d, %v; want 55", amount, err)
	}
	if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 0 || p.DailyCredits != 40 {
		t.Fatalf("after demoted refund used/daily = %d/%d, want 0/40", p.PeriodCreditUsed, p.DailyCredits)
	}

	for i := 0; i < 10; i++ {
		if err := db.SetAffinityOverride(ctx, jid, "stranger"); err != nil {
			t.Fatalf("cycle demote %d: %v", i, err)
		}
		if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 0 {
			t.Fatalf("cycle %d demote changed used: %d", i, p.PeriodCreditUsed)
		}
		if err := db.SetAffinityOverride(ctx, jid, "inseparable"); err != nil {
			t.Fatalf("cycle promote %d: %v", i, err)
		}
		if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 0 {
			t.Fatalf("cycle %d promote changed used: %d", i, p.PeriodCreditUsed)
		}
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 60, NowMS: now}); err != nil {
		t.Fatalf("reserve full restored allowance: %v", err)
	}
	if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 60 || p.DailyCredits != 0 {
		t.Fatalf("after final spend used/daily = %d/%d, want 60/0", p.PeriodCreditUsed, p.DailyCredits)
	}
}

// TestSetDailyCreditsSyncsCanonicalUsage keeps the legacy fixture writer
// (used by dispatch/owner reset callers) consistent: writing the remaining
// mirror also records the matching consumed amount.
func TestSetDailyCreditsSyncsCanonicalUsage(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, nil)
	const jid = "628100000008@s.whatsapp.net"
	now := fixedUsageNow.UnixMilli()
	if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := db.SetDailyCredits(ctx, jid, 10, wibWindow(now).Key); err != nil {
		t.Fatalf("set daily: %v", err)
	}
	if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 30 || p.DailyCredits != 10 {
		t.Fatalf("set daily used/daily = %d/%d, want 30/10", p.PeriodCreditUsed, p.DailyCredits)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 5, NowMS: now}); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 35 || p.DailyCredits != 5 {
		t.Fatalf("after reserve used/daily = %d/%d, want 35/5", p.PeriodCreditUsed, p.DailyCredits)
	}
	// The mirror write must not mint a fresh allowance: only the real 5 remain.
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 6, NowMS: now}); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("over-mirror reserve err = %v, want ErrInsufficientCredits", err)
	}
}

// TestSetDailyCreditsRejectsOverAllowance proves the legacy mirror writer
// refuses a remaining value above the billable allowance instead of clamping
// usage to 0 and persisting an oversize mirror. A rejected write leaves the row
// byte-identical.
func TestSetDailyCreditsRejectsOverAllowance(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, nil)
	const jid = "628100000013@s.whatsapp.net"
	now := fixedUsageNow.UnixMilli()

	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 10, NowMS: now}); err != nil {
		t.Fatalf("seed reserve: %v", err)
	}
	before := mustProfile(t, db, jid)
	if before.PeriodCreditUsed != 10 || before.DailyCredits != 30 {
		t.Fatalf("seed used/daily = %d/%d, want 10/30", before.PeriodCreditUsed, before.DailyCredits)
	}
	if err := db.SetDailyCredits(ctx, jid, 41, wibWindow(now).Key); !errors.Is(err, ErrInvalidAmount) {
		t.Fatalf("over-allowance mirror err = %v, want ErrInvalidAmount", err)
	}
	if after := mustProfile(t, db, jid); *after != *before {
		t.Fatalf("rejected mirror mutated row: before %+v after %+v", before, *after)
	}
}

// TestGlobalExpiryRecomputesMirror proves the janitor recomputes the daily
// mirror from canonical usage after restoring an expired reservation. The old
// sweep added the expired daily share onto the mirror, which over-restores after
// a tier demotion clamped it to 0 and strands committed debt.
func TestGlobalExpiryRecomputesMirror(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, nil)
	now := fixedUsageNow.Add(-2 * time.Hour).UnixMilli()
	expireAt := now + expiredAfterMS

	// (a) Demoted tier: 55 spent stays debt against the stranger's 40 allowance.
	demoted := "628100000014@s.whatsapp.net"
	if err := db.SetAffinityOverride(ctx, demoted, "inseparable"); err != nil { // limit 60
		t.Fatalf("promote: %v", err)
	}
	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: demoted, Command: "t", Cost: 55, NowMS: now})
	if err != nil {
		t.Fatalf("reserve 55: %v", err)
	}
	if err := db.SetAffinityOverride(ctx, demoted, "stranger"); err != nil { // limit 40, debt 55
		t.Fatalf("demote: %v", err)
	}
	if p := mustProfile(t, db, demoted); p.PeriodCreditUsed != 55 {
		t.Fatalf("demotion changed spent: %d, want 55", p.PeriodCreditUsed)
	}
	if count, err := db.ExpireStaleReservations(ctx, expireAt); err != nil || count != 1 {
		t.Fatalf("demoted global expiry = %d, %v; want 1", count, err)
	}
	p := mustProfile(t, db, demoted)
	if p.PeriodCreditUsed != 0 || p.DailyCredits != 40 || p.Credits != 0 {
		t.Fatalf("demoted expiry used/daily/topup = %d/%d/%d, want 0/40/0",
			p.PeriodCreditUsed, p.DailyCredits, p.Credits)
	}
	if tx, err := db.GetTransaction(ctx, res.TxID); err != nil || tx.Status != "expired" {
		t.Fatalf("expired ledger = %+v, %v", tx, err)
	}

	// (b) Committed daily debt stays; only the expired 5 is restored.
	committed := "628100000015@s.whatsapp.net"
	if err := db.SetAffinityOverride(ctx, committed, "inseparable"); err != nil { // limit 60
		t.Fatalf("promote committed: %v", err)
	}
	expiring, err := db.ReserveCredits(ctx, ReserveRequest{JID: committed, Command: "t", Cost: 5, NowMS: now})
	if err != nil {
		t.Fatalf("reserve 5: %v", err)
	}
	keep, err := db.ReserveCredits(ctx, ReserveRequest{JID: committed, Command: "t", Cost: 50, NowMS: now})
	if err != nil {
		t.Fatalf("reserve 50: %v", err)
	}
	if err := db.CommitReservation(ctx, keep.TxID, now); err != nil {
		t.Fatalf("commit 50: %v", err)
	}
	if err := db.SetAffinityOverride(ctx, committed, "stranger"); err != nil { // limit 40, debt 55
		t.Fatalf("demote committed: %v", err)
	}
	if p := mustProfile(t, db, committed); p.PeriodCreditUsed != 55 {
		t.Fatalf("committed seed spent = %d, want 55", p.PeriodCreditUsed)
	}
	if count, err := db.ExpireStaleReservations(ctx, expireAt); err != nil || count != 1 {
		t.Fatalf("committed global expiry = %d, %v; want 1", count, err)
	}
	p = mustProfile(t, db, committed)
	if p.PeriodCreditUsed != 50 || p.DailyCredits != 0 || p.Credits != 0 {
		t.Fatalf("committed expiry used/daily/topup = %d/%d/%d, want 50/0/0",
			p.PeriodCreditUsed, p.DailyCredits, p.Credits)
	}
	if tx, err := db.GetTransaction(ctx, expiring.TxID); err != nil || tx.Status != "expired" {
		t.Fatalf("expiring ledger = %+v, %v", tx, err)
	}
	if tx, err := db.GetTransaction(ctx, keep.TxID); err != nil || tx.Status != "committed" {
		t.Fatalf("kept ledger = %+v, %v", tx, err)
	}
}

// TestRecordAITurnPromotionRefreshesMirror proves an actual XP promotion keeps
// the compatibility mirror consistent with canonical usage (the raised billable
// allowance), without touching usage/topup/ledger or resetting a stale window.
// Uses the real current window because RecordAITurn stamps its own now.
func TestRecordAITurnPromotionRefreshesMirror(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, nil)
	now := nowMillis()

	current := "628100000018@s.whatsapp.net"
	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: current, Command: "t", Cost: 20, NowMS: now})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if err := db.CommitReservation(ctx, res.TxID, now); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if p := mustProfile(t, db, current); p.PeriodCreditUsed != 20 || p.DailyCredits != 20 {
		t.Fatalf("seed used/daily = %d/%d, want 20/20", p.PeriodCreditUsed, p.DailyCredits)
	}
	ledger := ledgerCount(t, db)

	if err := db.RecordAITurn(ctx, current, 400); err != nil { // free 40 → homie 45
		t.Fatalf("record ai turn: %v", err)
	}
	p := mustProfile(t, db, current)
	if p.AffinityOverride.String != "homie" {
		t.Fatalf("promoted tier = %q, want homie", p.AffinityOverride.String)
	}
	if p.PeriodCreditUsed != 20 || p.DailyCredits != 25 {
		t.Fatalf("after promotion used/daily = %d/%d, want 20/25", p.PeriodCreditUsed, p.DailyCredits)
	}
	if p.Credits != 0 || ledgerCount(t, db) != ledger {
		t.Fatalf("promotion changed topup/ledger: credits=%d ledger=%d/%d", p.Credits, ledgerCount(t, db), ledger)
	}

	// A stale window is left alone: promotion must not reset it or rewrite the mirror.
	stale := "628100000019@s.whatsapp.net"
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: stale, Command: "t", Cost: 20, NowMS: now}); err != nil {
		t.Fatalf("reserve stale: %v", err)
	}
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE user_profiles SET daily_window_key = '2000-01-01:00' WHERE jid = ?`, stale)
		return err
	}); err != nil {
		t.Fatalf("force stale key: %v", err)
	}
	if err := db.RecordAITurn(ctx, stale, 400); err != nil {
		t.Fatalf("record ai turn stale: %v", err)
	}
	p = mustProfile(t, db, stale)
	if p.AffinityOverride.String != "homie" {
		t.Fatalf("stale promoted tier = %q, want homie", p.AffinityOverride.String)
	}
	if p.DailyWindowKey != "2000-01-01:00" {
		t.Fatalf("stale window key reset to %q", p.DailyWindowKey)
	}
	if p.PeriodCreditUsed != 20 || p.DailyCredits != 20 {
		t.Fatalf("stale refresh used/daily = %d/%d, want 20/20", p.PeriodCreditUsed, p.DailyCredits)
	}
}

func mustProfile(t *testing.T, db *DB, jid string) *Profile {
	t.Helper()
	p, err := db.GetProfile(context.Background(), jid)
	if err != nil {
		t.Fatalf("get profile: %v", err)
	}
	return p
}
