package credits

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// TestStatusCanonicalUsageNeverReconstructs pins the billing truth: status
// projects period_credit_used directly, so a spent-55/limit-40 snapshot reports
// 55 used and 0 remaining instead of clamping the remainder and inventing a
// fresh allowance.
func TestStatusCanonicalUsageNeverReconstructs(t *testing.T) {
	p := &store.Profile{
		JID: "628123450020@s.whatsapp.net", Plan: "free",
		Credits: 100, DailyCredits: 5, PeriodCreditUsed: 55,
		DailyWindowKey: WIBWindow(time.Now()).Key,
	}
	status := StatusFromProfile(p, false, nil)
	if status.PeriodUsed != 55 || status.PlanRemaining != 0 || status.TotalRemaining != 100 {
		t.Fatalf("status = %+v, want used 55 / remaining 0 / total 100", status)
	}
}

// TestStatusStoredTierElseXP locks the shared tier rule: a valid stored tier is
// authoritative (soulbound never means owner), otherwise XP resolves through the
// same boot-static custom ladder status already receives.
func TestStatusStoredTierElseXP(t *testing.T) {
	currentKey := WIBWindow(time.Now()).Key
	cases := []struct {
		name      string
		profile   store.Profile
		custom    map[string]int
		wantTier  AffinityTier
		wantBonus int
		wantLimit int
		wantUnlim bool
	}{
		{
			name: "stored homie overrides zero XP",
			profile: store.Profile{Plan: "free", DailyCredits: 45, DailyWindowKey: currentKey,
				AffinityOverride: nullString("homie")},
			wantTier: TierHomie, wantBonus: 5, wantLimit: 45,
		},
		{
			name: "stored soulbound is not owner",
			profile: store.Profile{Plan: "free", DailyCredits: 40, DailyWindowKey: currentKey,
				AffinityOverride: nullString("soulbound")},
			wantTier: TierSoulbound, wantBonus: 0, wantLimit: 40, wantUnlim: false,
		},
		{
			name: "no stored tier falls back to XP",
			profile: store.Profile{Plan: "free", DailyCredits: 45, DailyWindowKey: currentKey,
				XP: 420},
			wantTier: TierHomie, wantBonus: 5, wantLimit: 45,
		},
		{
			name: "custom ladder decides the XP tier",
			profile: store.Profile{Plan: "free", DailyCredits: 45, DailyWindowKey: currentKey,
				XP: 120},
			custom:   map[string]int{"homie": 100},
			wantTier: TierHomie, wantBonus: 5, wantLimit: 45,
		},
		{
			name: "custom partial ladder: xp0 stays stranger, not the top rung",
			profile: store.Profile{Plan: "free", DailyCredits: 40, DailyWindowKey: currentKey,
				XP: 0},
			custom:   map[string]int{"homie": 100},
			wantTier: TierStranger, wantBonus: 0, wantLimit: 40,
		},
		{
			name: "custom partial ladder: xp99 is still stranger",
			profile: store.Profile{Plan: "free", DailyCredits: 40, DailyWindowKey: currentKey,
				XP: 99},
			custom:   map[string]int{"homie": 100},
			wantTier: TierStranger, wantBonus: 0, wantLimit: 40,
		},
		{
			name:     "stored owner plan is not unlimited for a non-owner",
			profile:  store.Profile{Plan: "owner", DailyCredits: 40, DailyWindowKey: currentKey},
			wantTier: TierStranger, wantBonus: 0, wantLimit: 40, wantUnlim: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.profile
			p.JID = "628123450021@s.whatsapp.net"
			status := StatusFromProfile(&p, false, tc.custom)
			if status.Affinity.Tier != tc.wantTier || status.Affinity.DailyCreditBonus != tc.wantBonus {
				t.Fatalf("tier/bonus = %s/%d, want %s/%d", status.Affinity.Tier, status.Affinity.DailyCreditBonus, tc.wantTier, tc.wantBonus)
			}
			if status.PlanLimit != tc.wantLimit || status.Unlimited != tc.wantUnlim {
				t.Fatalf("limit/unlimited = %d/%t, want %d/%t", status.PlanLimit, status.Unlimited, tc.wantLimit, tc.wantUnlim)
			}
		})
	}
}

// TestServiceReserveAfterRecordAITurn proves the promoted tier is real money:
// 420 XP promotes to homie, status and the actual reservation both see 45, and
// the ledger refuses the next credit once the exact daily portion is spent.
func TestServiceReserveAfterRecordAITurn(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	svc := NewService(db)
	jid := "628123450022@s.whatsapp.net"
	if err := db.RecordAITurn(ctx, CanonicalUserJID(jid), 420); err != nil {
		t.Fatalf("record ai turn: %v", err)
	}
	st, err := svc.PeekStatus(ctx, jid, "Homie", false, nil)
	if err != nil {
		t.Fatalf("peek: %v", err)
	}
	if st.Affinity.Tier != TierHomie || st.PlanLimit != 45 {
		t.Fatalf("status tier/limit = %s/%d, want homie/45", st.Affinity.Tier, st.PlanLimit)
	}
	if _, err := svc.ReserveForCommandSpec(ctx, jid, "t", false, CostSpec{Cost: 45}); err != nil {
		t.Fatalf("reserve full homie allowance: %v", err)
	}
	p, err := db.GetProfile(ctx, CanonicalUserJID(jid))
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	if p.PeriodCreditUsed != 45 || p.DailyCredits != 0 {
		t.Fatalf("after reserve used/daily = %d/%d, want 45/0", p.PeriodCreditUsed, p.DailyCredits)
	}
	if _, err := svc.ReserveForCommandSpec(ctx, jid, "t", false, CostSpec{Cost: 1}); !errors.Is(err, store.ErrInsufficientCredits) {
		t.Fatalf("over-budget reserve err = %v, want ErrInsufficientCredits", err)
	}
}

// TestServiceReserveHonorsStoredOverrideDebt walks the oracle counterexample
// through the service: override changes move the limit, never the spent amount.
func TestServiceReserveHonorsStoredOverrideDebt(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	svc := NewService(db)
	jid := "628123450023@s.whatsapp.net"
	if err := db.SetAffinityOverride(ctx, CanonicalUserJID(jid), "inseparable"); err != nil {
		t.Fatalf("override inseparable: %v", err)
	}
	if _, err := svc.ReserveForCommandSpec(ctx, jid, "t", false, CostSpec{Cost: 55}); err != nil {
		t.Fatalf("reserve 55: %v", err)
	}
	st, err := svc.PeekStatus(ctx, jid, "Inseparable", false, nil)
	if err != nil {
		t.Fatalf("peek: %v", err)
	}
	if st.PeriodUsed != 55 || st.PlanRemaining != 5 {
		t.Fatalf("after spend used/remaining = %d/%d, want 55/5", st.PeriodUsed, st.PlanRemaining)
	}
	if err := db.SetAffinityOverride(ctx, CanonicalUserJID(jid), "stranger"); err != nil {
		t.Fatalf("demote: %v", err)
	}
	st, err = svc.PeekStatus(ctx, jid, "Stranger", false, nil)
	if err != nil {
		t.Fatalf("peek demoted: %v", err)
	}
	if st.PeriodUsed != 55 || st.PlanRemaining != 0 {
		t.Fatalf("demoted used/remaining = %d/%d, want 55/0", st.PeriodUsed, st.PlanRemaining)
	}
	if _, err := svc.ReserveForCommandSpec(ctx, jid, "t", false, CostSpec{Cost: 1}); !errors.Is(err, store.ErrInsufficientCredits) {
		t.Fatalf("demoted reserve err = %v, want ErrInsufficientCredits (no mint)", err)
	}
	if err := db.SetAffinityOverride(ctx, CanonicalUserJID(jid), "inseparable"); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, err := svc.ReserveForCommandSpec(ctx, jid, "t", false, CostSpec{Cost: 5}); err != nil {
		t.Fatalf("reserve real remainder: %v", err)
	}
}

// TestCustomThresholdsMatchStatusAndReserve keeps the two consumers on the same
// boot-static ladder: the store allowance and the status projection agree.
func TestCustomThresholdsMatchStatusAndReserve(t *testing.T) {
	ctx := context.Background()
	ladder := map[string]int{"homie": 100}
	db, err := store.Open(ctx, store.Options{
		AppDataPath: filepath.Join(t.TempDir(), "app-data.sqlite"),
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetAffinityThresholds(ladder)
	svc := NewService(db)
	jid := "628123450024@s.whatsapp.net"
	if err := db.RecordAITurn(ctx, CanonicalUserJID(jid), 120); err != nil {
		t.Fatalf("record ai turn: %v", err)
	}
	st, err := svc.PeekStatus(ctx, jid, "Custom", false, ladder)
	if err != nil {
		t.Fatalf("peek: %v", err)
	}
	if st.Affinity.Tier != TierHomie || st.PlanLimit != 45 {
		t.Fatalf("status tier/limit = %s/%d, want homie/45", st.Affinity.Tier, st.PlanLimit)
	}
	if _, err := svc.ReserveForCommandSpec(ctx, jid, "t", false, CostSpec{Cost: 45}); err != nil {
		t.Fatalf("reserve custom allowance: %v", err)
	}
}

// TestAffinityForProfileStoredTierProjectionConsistent proves the projected
// status matches the STORED tier: a stored confidant at 0 XP must not advertise
// the stranger→acquaintance next rung (a tier lower than what is shown), and a
// non-owner soulbound stays maxed with no owner label.
func TestAffinityForProfileStoredTierProjectionConsistent(t *testing.T) {
	conf := AffinityForProfile("confidant", 0, false, nil)
	if conf.Tier != TierConfidant || conf.DailyCreditBonus != 10 {
		t.Fatalf("confidant tier/bonus = %s/%d, want confidant/10", conf.Tier, conf.DailyCreditBonus)
	}
	if conf.NextTier != TierInseparable || conf.XPToNext != 3000 || conf.ProgressPct != 0 {
		t.Fatalf("confidant@0xp next/xp/progress = %q/%d/%d, want inseparable/3000/0",
			conf.NextTier, conf.XPToNext, conf.ProgressPct)
	}

	soul := AffinityForProfile("soulbound", 0, false, nil)
	if soul.Tier != TierSoulbound || soul.IsOwner {
		t.Fatalf("soulbound tier/owner = %s/%t, want soulbound/non-owner", soul.Tier, soul.IsOwner)
	}
	if soul.TierLabel != "Soulbound" {
		t.Fatalf("soulbound label = %q, want Soulbound (never an Owner label)", soul.TierLabel)
	}
	if soul.NextTier != "" {
		t.Fatalf("soulbound next tier = %q, want none (max)", soul.NextTier)
	}
}

func nullString(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
