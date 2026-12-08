package credits

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

func TestStatusFromProfileSnapshot(t *testing.T) {
	p := &store.Profile{
		JID: "628123450001@s.whatsapp.net", PushName: "Budi", Plan: "free",
		Credits: 100, DailyCredits: 25, PeriodCreditUsed: 15, DailyWindowKey: WIBWindow(time.Now()).Key,
		XP: 10, AIUsageCount: 9, CommandCount: 7, CreatedAt: 1000, UpdatedAt: 2000,
	}
	before := *p
	status := StatusFromProfile(p, false, nil)
	if status.PeriodUsed != 15 || status.PlanRemaining != 25 ||
		status.TopupBalance != 100 || status.TotalRemaining != 125 || status.Unlimited {
		t.Fatalf("status = %+v", status)
	}
	if *p != before {
		t.Fatalf("pure projection mutated profile: before %+v after %+v", before, *p)
	}
}

func TestStatusFromProfileOwnerUnlimited(t *testing.T) {
	p := &store.Profile{
		JID: "628123450002@s.whatsapp.net", Plan: "free", Credits: 50, DailyCredits: 40,
	}
	status := StatusFromProfile(p, true, nil)
	if !status.Unlimited || status.Plan != "owner" || status.Affinity.Tier != TierSoulbound ||
		status.TopupBalance != 50 {
		t.Fatalf("owner status = %+v", status)
	}
	// Existing statusFromProfile semantics leave the remaining allowance in
	// PeriodUsed for unlimited; projection callers must not present it as used.
	if status.PeriodUsed != p.DailyCredits {
		t.Fatalf("unlimited anomaly changed: %+v", status)
	}
}

func TestStatusFromProfileNil(t *testing.T) {
	if got := StatusFromProfile(nil, false, nil); got.JID != "" || got.Plan != "" {
		t.Fatalf("nil profile = %+v", got)
	}
}

// TestReserveCreditsResetsStaleWindow proves the normal runtime path repairs a
// stale window before the AI tool runs: the dispatcher reserves the trigger,
// ReserveCredits lazily resets the window, and only then is a profile snapshot
// current. Projection itself must not reset.
func TestReserveCreditsResetsStaleWindow(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628123450003@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, "Budi"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if _, err := db.AddTopupCredit(ctx, jid, 10, "test"); err != nil {
		t.Fatalf("topup: %v", err)
	}
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE user_profiles SET daily_credits = 0, daily_window_key = ? WHERE jid = ?`,
			"2000-01-01:00", jid)
		return err
	}); err != nil {
		t.Fatalf("seed stale window: %v", err)
	}
	now := time.Now()
	if _, err := db.ReserveCredits(ctx, store.ReserveRequest{
		JID: jid, Command: "test", Cost: 1, NowMS: now.UnixMilli(),
	}); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatalf("profile after reserve: %v", err)
	}
	if want := WIBWindow(now).Key; p.DailyWindowKey != want {
		t.Fatalf("window key = %q, want %q", p.DailyWindowKey, want)
	}
	if p.DailyCredits != 39 {
		t.Fatalf("daily after reset+reserve = %d, want 39", p.DailyCredits)
	}
}
