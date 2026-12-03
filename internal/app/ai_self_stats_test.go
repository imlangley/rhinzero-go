package app

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func seedSelfStatsProfile(t *testing.T, db *store.DB, jid string, xp, aiCount, commandCount int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.GetOrCreateProfile(ctx, jid, "Budi"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if _, err := db.AddTopupCredit(ctx, jid, 100, "test"); err != nil {
		t.Fatalf("topup: %v", err)
	}
	if err := db.ResetDailyWindow(ctx, jid); err != nil {
		t.Fatalf("window: %v", err)
	}
	res, err := db.ReserveCredits(ctx, store.ReserveRequest{JID: jid, Command: "test", Cost: 15})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if err := db.CommitReservation(ctx, res.TxID, 0); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE user_profiles SET xp = ?, ai_usage_count = ?, command_count = ? WHERE jid = ?`,
			xp, aiCount, commandCount, jid)
		return err
	}); err != nil {
		t.Fatalf("seed counters: %v", err)
	}
}

func TestAISelfStatsBackendPrivateCurrentUser(t *testing.T) {
	ctx := context.Background()
	db := newBotActionStore(t)
	deps := &commands.Deps{DB: db}
	jid := "6281111111111@s.whatsapp.net"
	// XP stays in the stranger tier (bonus 0) so the seeded window arithmetic
	// is 40 − 25 = 15; the stored override is a separate, non-billing label.
	seedSelfStatsProfile(t, db, jid, 10, 9, 7)
	if err := db.SetAffinityOverride(ctx, jid, "confidant"); err != nil {
		t.Fatalf("override: %v", err)
	}
	before, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatalf("before: %v", err)
	}
	var ledgerBefore int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_transactions`).Scan(&ledgerBefore); err != nil {
		t.Fatalf("ledger before: %v", err)
	}

	stats, err := (&App{Store: db}).aiSelfStatsBackend(ctx, deps, jid, false)
	if err != nil {
		t.Fatalf("self stats: %v", err)
	}
	if !stats.HasProfile || stats.JID != jid || stats.Plan != "free" {
		t.Fatalf("identity/plan = %+v", stats)
	}
	if stats.Affinity != "stranger" || stats.StoredAffinity != "confidant" {
		t.Fatalf("affinity separation = %+v", stats)
	}
	if stats.XP != 10 || stats.AIUsageCount != 9 || stats.CommandCount != 7 {
		t.Fatalf("counters = %+v", stats)
	}
	if stats.MemberSince == "" || stats.ProfileUpdatedAt == "" {
		t.Fatalf("timestamps missing: %+v", stats)
	}
	if !stats.WindowCurrent || stats.WindowKey == "" {
		t.Fatalf("current window not labeled: %+v", stats)
	}
	if stats.Unlimited || stats.TopupCreditBalance != 100 ||
		stats.PeriodCreditUsed == nil || *stats.PeriodCreditUsed != 15 ||
		stats.PlanRemaining == nil || *stats.PlanRemaining != 25 ||
		stats.TotalRemaining == nil || *stats.TotalRemaining != 125 {
		t.Fatalf("credit projection = %+v", stats)
	}

	after, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatalf("after: %v", err)
	}
	var ledgerAfter int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_transactions`).Scan(&ledgerAfter); err != nil {
		t.Fatalf("ledger after: %v", err)
	}
	if after.Credits != before.Credits || after.DailyCredits != before.DailyCredits ||
		after.CommandCount != before.CommandCount || after.AIUsageCount != before.AIUsageCount ||
		after.UpdatedAt != before.UpdatedAt || ledgerAfter != ledgerBefore {
		t.Fatalf("self stats mutated state: before %+v after %+v ledger %d→%d",
			before, after, ledgerBefore, ledgerAfter)
	}
}

func TestAISelfStatsBackendNoProfileNoWrite(t *testing.T) {
	ctx := context.Background()
	db := newBotActionStore(t)
	deps := &commands.Deps{DB: db}
	jid := "6281111111112@s.whatsapp.net"
	stats, err := (&App{Store: db}).aiSelfStatsBackend(ctx, deps, jid, false)
	if err != nil {
		t.Fatalf("self stats: %v", err)
	}
	if stats.HasProfile {
		t.Fatalf("missing profile reported as present: %+v", stats)
	}
	if _, err := db.GetProfile(ctx, jid); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("self stats created a profile: %v", err)
	}
}

func TestAISelfStatsBackendOwnerUnlimitedTruthful(t *testing.T) {
	ctx := context.Background()
	db := newBotActionStore(t)
	deps := &commands.Deps{DB: db}
	jid := "6281111111113@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, "Owner"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if _, err := db.AddTopupCredit(ctx, jid, 50, "test"); err != nil {
		t.Fatalf("topup: %v", err)
	}
	stats, err := (&App{Store: db}).aiSelfStatsBackend(ctx, deps, jid, true)
	if err != nil {
		t.Fatalf("self stats: %v", err)
	}
	if !stats.Unlimited || stats.Plan != "owner" || stats.Affinity != "soulbound" || stats.TopupCreditBalance != 50 {
		t.Fatalf("owner stats = %+v", stats)
	}
	if stats.PeriodCreditUsed != nil || stats.PlanRemaining != nil || stats.TotalRemaining != nil {
		t.Fatalf("unlimited PeriodUsed anomaly leaked a number: %+v", stats)
	}
}

func TestAISelfStatsBackendStaleWindowUnavailable(t *testing.T) {
	ctx := context.Background()
	db := newBotActionStore(t)
	deps := &commands.Deps{DB: db}
	jid := "6281111111115@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, "Budi"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if _, err := db.AddTopupCredit(ctx, jid, 50, "test"); err != nil {
		t.Fatalf("topup: %v", err)
	}
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE user_profiles SET daily_credits = 0, daily_window_key = ? WHERE jid = ?`,
			"2000-01-01:00", jid)
		return err
	}); err != nil {
		t.Fatalf("seed stale window: %v", err)
	}
	stats, err := (&App{Store: db}).aiSelfStatsBackend(ctx, deps, jid, false)
	if err != nil {
		t.Fatalf("self stats: %v", err)
	}
	if !stats.HasProfile || stats.WindowCurrent || stats.WindowKey == "" {
		t.Fatalf("stale window not labeled: %+v", stats)
	}
	if stats.TopupCreditBalance != 50 {
		t.Fatalf("independent top-up lost: %+v", stats)
	}
	if stats.PeriodCreditUsed != nil || stats.PlanRemaining != nil || stats.TotalRemaining != nil {
		t.Fatalf("stale window claimed a current balance: %+v", stats)
	}
}

func TestAISelfStatsBackendCanceledContext(t *testing.T) {
	db := newBotActionStore(t)
	deps := &commands.Deps{DB: db}
	jid := "6281111111114@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(context.Background(), jid, "Budi"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (&App{Store: db}).aiSelfStatsBackend(ctx, deps, jid, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled self stats err = %v", err)
	}
}
