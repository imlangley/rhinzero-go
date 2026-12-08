package store

import (
	"context"
	"errors"
	"testing"
)

// TestResolveAffinityTierPartialLadderNeverInheritsTop pins that a custom ladder
// omitting stranger does NOT hand the top supplied tier to a 0-XP user: the
// ladder only ever climbs. The old code seeded the current tier with the highest
// entry, so {homie:100} resolved to homie at XP 0.
func TestResolveAffinityTierPartialLadderNeverInheritsTop(t *testing.T) {
	custom := map[string]int{"homie": 100}
	cases := []struct {
		xp   int
		want string
	}{
		{0, "stranger"},
		{99, "stranger"},
		{100, "homie"},
	}
	for _, tc := range cases {
		if got := ResolveAffinityTier(tc.xp, custom); got != tc.want {
			t.Errorf("ResolveAffinityTier(%d, %v) = %q, want %q", tc.xp, custom, got, tc.want)
		}
	}
	if bonus := AffinityBonus(ResolveAffinityTier(0, custom)); bonus != 0 {
		t.Fatalf("0-XP tier bonus = %d, want 0 under a partial ladder", bonus)
	}

	// Equal thresholds: the higher RANK wins (homie over acquaintance).
	if got := ResolveAffinityTier(50, map[string]int{"acquaintance": 50, "homie": 50}); got != "homie" {
		t.Fatalf("equal-threshold tier = %q, want homie", got)
	}
	// Non-monotonic: a higher rank whose threshold is already reached beats a
	// higher threshold at a lower rank (confidant:50 over homie:100).
	if got := ResolveAffinityTier(100, map[string]int{"homie": 100, "confidant": 50}); got != "confidant" {
		t.Fatalf("non-monotonic tier = %q, want confidant", got)
	}
}

// TestPartialLadderReserveAllowance proves the reserve path uses the same tier:
// a 0-XP stranger under {homie:100} is billed against 40, not the homie 45.
func TestPartialLadderReserveAllowance(t *testing.T) {
	ctx := context.Background()
	db := openUsageDB(t, map[string]int{"homie": 100})
	const jid = "628100000016@s.whatsapp.net"
	now := fixedUsageNow.UnixMilli()

	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 41, NowMS: now}); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("0-XP partial-ladder reserve 41 err = %v, want ErrInsufficientCredits", err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "t", Cost: 40, NowMS: now}); err != nil {
		t.Fatalf("0-XP partial-ladder reserve 40: %v", err)
	}
	if p := mustProfile(t, db, jid); p.PeriodCreditUsed != 40 || p.DailyCredits != 0 {
		t.Fatalf("used/daily = %d/%d, want 40/0", p.PeriodCreditUsed, p.DailyCredits)
	}
}
