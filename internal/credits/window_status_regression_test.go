package credits

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// TestCreditStatusWindowProjection pins the pure status projection to the
// stored 12h WIB window: a snapshot whose daily_window_key is not the current
// window is treated as a fresh allowance (full plan limit, 0 used) even though
// the row still holds the previous window's remaining count. Same-window
// snapshots keep the existing remaining-based arithmetic, and topup credits
// ride along untouched. Projection stays pure: the snapshot is never mutated.
func TestCreditStatusWindowProjection(t *testing.T) {
	currentKey := WIBWindow(time.Now()).Key
	cases := []struct {
		name          string
		windowKey     string
		dailyCredits  int64
		periodUsed    int64
		credits       int64
		wantUsed      int64
		wantRemaining int64
		wantTotal     int64
	}{
		{"current window keeps same-window arithmetic", currentKey, 25, 15, 100, 15, 25, 125},
		{"new profile empty key projects full allowance", "", 0, 0, 0, 0, 40, 40},
		{"stale window ignores stale remaining", "2000-01-01:00", 5, 35, 0, 0, 40, 40},
		{"stale window preserves topup", "2000-01-01:00", 0, 40, 100, 0, 40, 140},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &store.Profile{
				JID: "628123450004@s.whatsapp.net", Plan: "free",
				Credits: tc.credits, DailyCredits: tc.dailyCredits, PeriodCreditUsed: tc.periodUsed,
				DailyWindowKey: tc.windowKey,
			}
			before := *p
			status := StatusFromProfile(p, false, nil)
			// The current-window case resolves "now" twice (fixture key and
			// projection); a WIB boundary crossed in between would make the
			// snapshot legitimately stale, so skip instead of asserting.
			if tc.windowKey == currentKey && WIBWindow(time.Now()).Key != currentKey {
				t.Skip("crossed a WIB credit window boundary during the test")
			}
			if status.PeriodUsed != tc.wantUsed || status.PlanRemaining != tc.wantRemaining ||
				status.TopupBalance != tc.credits || status.TotalRemaining != tc.wantTotal {
				t.Fatalf("status = %+v, want used=%d remaining=%d topup=%d total=%d",
					status, tc.wantUsed, tc.wantRemaining, tc.credits, tc.wantTotal)
			}
			if *p != before {
				t.Fatalf("pure projection mutated profile: before %+v after %+v", before, *p)
			}
		})
	}
}

// TestPeekStatusNewWindowAllowance proves a brand-new user sees the free plan's
// full 40-credit allowance with 0 used, while PeekStatus only creates the
// default row (daily_credits 0, empty window key) and never resets it.
func TestPeekStatusNewWindowAllowance(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628123450005@s.whatsapp.net"

	status, err := NewService(db).PeekStatus(ctx, jid, "Budi", false, nil)
	if err != nil {
		t.Fatalf("peek: %v", err)
	}
	if status.PlanRemaining != 40 || status.PeriodUsed != 0 || status.TotalRemaining != 40 {
		t.Fatalf("new-user status = %+v, want 40 remaining / 0 used", status)
	}

	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatalf("profile after peek: %v", err)
	}
	if p.DailyCredits != 0 || p.DailyWindowKey != "" {
		t.Fatalf("peek persisted a window reset: daily=%d key=%q", p.DailyCredits, p.DailyWindowKey)
	}
}

// TestPeekStatusStaleWindowDoesNotPersist keeps the projection read-only for a
// stale row: PeekStatus reports the fresh allowance plus the topup balance, but
// the stored daily_credits/window key stay exactly as they were.
func TestPeekStatusStaleWindowDoesNotPersist(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628123450006@s.whatsapp.net"
	if _, err := db.AddTopupCredit(ctx, jid, 10, "test"); err != nil {
		t.Fatalf("topup: %v", err)
	}
	const staleKey = "2000-01-01:00"
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE user_profiles SET daily_credits = 0, daily_window_key = ? WHERE jid = ?`,
			staleKey, jid)
		return err
	}); err != nil {
		t.Fatalf("seed stale window: %v", err)
	}

	status, err := NewService(db).PeekStatus(ctx, jid, "Budi", false, nil)
	if err != nil {
		t.Fatalf("peek: %v", err)
	}
	if status.PlanRemaining != 40 || status.PeriodUsed != 0 ||
		status.TopupBalance != 10 || status.TotalRemaining != 50 {
		t.Fatalf("stale status = %+v, want 40 remaining / 0 used / 10 topup", status)
	}

	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatalf("profile after peek: %v", err)
	}
	if p.DailyCredits != 0 || p.DailyWindowKey != staleKey || p.Credits != 10 {
		t.Fatalf("peek mutated stale row: daily=%d key=%q credits=%d", p.DailyCredits, p.DailyWindowKey, p.Credits)
	}
}
