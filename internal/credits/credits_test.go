package credits

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// ── helper ─────────────────────────────────────────────────────────────────

func newTestDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath: t.TempDir() + `\app-data.sqlite`,
	})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// ── JID ────────────────────────────────────────────────────────────────────

func TestNormalizePhoneDigits(t *testing.T) {
	t.Parallel()
	tests := []struct {
		v    string
		want string
	}{
		{"+62 812-3456-7890", "6281234567890"},
		{"628123456789:14@s.whatsapp.net", "628123456789"},
		{"62123456789", "62123456789"},
		{"no-digits@s.whatsapp.net", ""},
		{"", ""},
	}
	for _, tt := range tests {
		got := NormalizePhoneDigits(tt.v)
		if got != tt.want {
			t.Errorf("NormalizePhoneDigits(%q) = %q, want %q", tt.v, got, tt.want)
		}
	}
}

func TestOwnerMatcher(t *testing.T) {
	m := NewOwnerMatcher([]string{"628123456789", "081234567890"}, []string{"+62 811111111"})

	// Device suffixes and phone formatting must not defeat the match.
	if !m.IsOwner("628123456789:14@s.whatsapp.net", "") {
		t.Error("expected owner JID with device suffix to match")
	}
	if !m.IsOwner("081234567890", "") {
		t.Error("expected owner JID with leading zero to match")
	}
	if !m.IsOwner("+62-811-111-111", "") {
		t.Error("expected owner with +62-... format to match")
	}
	if m.IsOwner("notanowner:14@s.whatsapp.net", "") {
		t.Error("non-owner matched unexpectedly")
	}
	// A bare legacy alternate is a configured phone value, not an opaque @lid.
	if !m.IsOwner("notanowner", "628123456789") {
		t.Error("owner LID did not match")
	}
	// Neither side matches for a random sender.
	if m.IsOwner("445566", "44778899") {
		t.Error("random sender matched as owner")
	}
}

func TestOwnerMatcherReload(t *testing.T) {
	m := NewOwnerMatcher([]string{"111"}, nil)
	if !m.IsOwner("111", "") {
		t.Fatal("initial set failed")
	}
	m.Reload([]string{"222"}, nil)
	if m.IsOwner("111", "") {
		t.Error("old number still matches after reload")
	}
	if !m.IsOwner("222", "") {
		t.Error("new number does not match after reload")
	}
}

func TestOwnerMatcherTable(t *testing.T) {
	// Owner configured as a phone number and as a raw LID form.
	m := NewOwnerMatcher([]string{"628123456789", "30168034869324@lid"}, nil)
	cases := []struct {
		name      string
		senderJID string
		senderLID string
		want      bool
	}{
		{"phone jid match", "628123456789@s.whatsapp.net", "", true},
		{"lid jid match when owner list has the lid", "", "30168034869324@lid", true},
		{"phone jid with device suffix", "628123456789:14@s.whatsapp.net", "", true},
		{"lid match with device suffix", "30168034869324:0@lid", "30168034869324:0@lid", true},
		{"unrelated sender", "445566777@s.whatsapp.net", "987654321@lid", false},
		{"empty everything", "", "", false},
	}
	for _, tc := range cases {
		if got := m.IsOwner(tc.senderJID, tc.senderLID); got != tc.want {
			t.Errorf("%s: IsOwner(%q, %q) = %v, want %v", tc.name, tc.senderJID, tc.senderLID, got, tc.want)
		}
	}
}

// ── affinity ───────────────────────────────────────────────────────────────

func TestSoulboundOwnerOnlyInvariant(t *testing.T) {
	// Even 10,000,000 XP on a non-owner stays inseparable, never soulbound.
	st := ResolveAffinity(10_000_000, false, nil)
	if st.Tier == TierSoulbound {
		t.Fatalf("10M XP non-owner → %q; must NOT be soulbound (owner-only)", st.Tier)
	}
	// An owner is soulbound regardless of XP.
	st2 := ResolveAffinity(0, true, nil)
	if st2.Tier != TierSoulbound {
		t.Errorf("owner → %q, want soulbound", st2.Tier)
	}
}

func TestAffinityTierClimb(t *testing.T) {
	tiers := []struct {
		xp   int
		tier AffinityTier
	}{
		// "acquaintance 50" means 50 XP unlocks acquaintance (v1 semantics).
		{0, TierStranger},
		{1, TierStranger},
		{49, TierStranger},
		{50, TierAcquaintance},
		{399, TierAcquaintance},
		{400, TierHomie},
		{1199, TierHomie},
		{1200, TierConfidant},
		{2999, TierConfidant},
		{3000, TierInseparable},
	}
	for _, tt := range tiers {
		st := ResolveAffinity(tt.xp, false, nil)
		if st.Tier != tt.tier {
			t.Errorf("xp=%d → %q, want %q", tt.xp, st.Tier, tt.tier)
		}
	}
}

func TestAffinityBonusParity(t *testing.T) {
	t.Parallel()
	// v1 AFFINITY_CREDIT_BONUS parity, probed at each tier's threshold.
	probes := map[AffinityTier]int{
		TierStranger: 0, TierAcquaintance: 50, TierHomie: 400,
		TierConfidant: 1200, TierInseparable: 3000,
	}
	wantBonus := map[AffinityTier]int{
		TierStranger: 0, TierAcquaintance: 2, TierHomie: 5,
		TierConfidant: 10, TierInseparable: 20, TierSoulbound: 0,
	}
	for tier, want := range wantBonus {
		if tier == TierSoulbound {
			st := ResolveAffinity(0, true, nil)
			if st.DailyCreditBonus != want {
				t.Errorf("bonus for %q = %d, want %d", tier, st.DailyCreditBonus, want)
			}
			continue
		}
		st := ResolveAffinity(probes[tier], false, nil)
		if st.Tier != tier {
			t.Fatalf("probe xp for %q resolved to %q", tier, st.Tier)
		}
		if st.DailyCreditBonus != want {
			t.Errorf("bonus for %q = %d, want %d", tier, st.DailyCreditBonus, want)
		}
	}
}

// ── WIB window ─────────────────────────────────────────────────────────────

func TestWIBWindowBoundaryRollover(t *testing.T) {
	// WIB midnight (00:00 WIB = UTC 17:00 previous day): window key ends with :00.
	// WIB noon  (12:00 WIB = UTC 05:00): window key ends with :12.
	tests := []struct {
		local     time.Time
		wantKey   string // WIB calendar date, not UTC
		wantLabel string
	}{
		// 2026-11-10 17:00 UTC = 2026-11-11 00:00 WIB → day's 00 window
		{
			time.Date(2026, 11, 10, 17, 0, 0, 0, time.UTC),
			"2026-11-11:00", "12:00 WIB",
		},
		// 2026-11-11 00:00 UTC = 07:00 WIB → 00 window, next reset 12:00 WIB
		{
			time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC),
			"2026-11-11:00", "12:00 WIB",
		},
		// 2026-11-11 05:00 UTC = 12:00 WIB → :12 window, next reset 00:00 WIB
		{
			time.Date(2026, 11, 11, 5, 0, 0, 0, time.UTC),
			"2026-11-11:12", "00:00 WIB",
		},
		// 04:59 UTC = 11:59 WIB → still in :00 window
		{
			time.Date(2026, 11, 11, 4, 59, 0, 0, time.UTC),
			"2026-11-11:00", "12:00 WIB",
		},
		// 17:00 UTC = 2026-11-12 00:00 WIB → next day's :00 window
		{
			time.Date(2026, 11, 11, 17, 0, 0, 0, time.UTC),
			"2026-11-12:00", "12:00 WIB",
		},
	}
	for i, tt := range tests {
		wi := WIBWindow(tt.local)
		if wi.Key != tt.wantKey {
			t.Errorf("[%d] WIBWindow(%v).Key = %q, want %q", i, tt.local.Format(time.RFC3339), wi.Key, tt.wantKey)
		}
		if wi.NextResetLabel != tt.wantLabel {
			t.Errorf("[%d] WIBWindow(%v).NextResetLabel = %q, want %q", i, tt.local.Format(time.RFC3339), wi.NextResetLabel, tt.wantLabel)
		}
		// Remaining must be positive.
		if wi.Remaining <= 0 {
			t.Errorf("[%d] Remaining = %v, must be > 0", i, wi.Remaining)
		}
	}
}

// ── command costs ───────────────────────────────────────────────────────────

func TestZeroCostCommands(t *testing.T) {
	t.Parallel()
	free := []string{"menu", "profile", "pricing", "affinity", "s", "ai_choice"}
	for _, cmd := range free {
		spec := CommandCost(cmd)
		if spec.Cost != 0 {
			t.Errorf("CommandCost(%q) = %d, want 0", cmd, spec.Cost)
		}
		if !spec.ExemptReadOnly {
			t.Errorf("CommandCost(%q).ExemptReadOnly = false, want true", cmd)
		}
	}
}

func TestCostTablePreservesV1Values(t *testing.T) {
	t.Parallel()
	// Spot-check a representative slice; the rest follow the same rule.
	tests := []struct {
		cmd  string
		want int
	}{
		{"rhin", 1}, {"txt2img", 35}, {"ytmp3", 4},
		{"instagramdl", 3}, {"pinterestdl", 2}, {"pdftext", 1},
		{"voice", 8}, {"gtts", 2}, {"emojimix", 1}, {"neko", 1},
	}
	for _, tt := range tests {
		got := CommandCost(tt.cmd)
		if got.Cost != tt.want {
			t.Errorf("CommandCost(%q) = %d, want %d", tt.cmd, got.Cost, tt.want)
		}
	}
}

func TestUnknownCommandDefaultsToOne(t *testing.T) {
	t.Parallel()
	spec := CommandCost("notacommand")
	if spec.Cost != 1 {
		t.Errorf("unknown command cost = %d, want 1", spec.Cost)
	}
}

// ── Service integration ──────────────────────────────────────────────────

func TestOwnerBypassDoesZeroDeductions(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111111"

	lease, err := svc.ReserveForCommand(ctx, jid, "rhin", true) // owner + non-zero-cost cmd
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if !lease.Noop {
		t.Error("owner bypass should produce a Noop lease")
	}
	if err := lease.Commit(ctx); err != nil {
		t.Fatalf("commit noop: %v", err)
	}
	if _, err := lease.Refund(ctx, true, "test"); err != nil {
		t.Fatalf("refund noop: %v", err)
	}
	// Zero DB writes: the profile row was never even created.
	if _, err := db.GetProfile(ctx, CanonicalUserJID(jid)); err != store.ErrNotFound {
		t.Errorf("GetProfile after owner bypass = %v, want ErrNotFound (no DB write)", err)
	}
}

func TestReserveAndCommitFlow(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111112"

	// First reserve (cost 1 for "rhin").
	lease, err := svc.ReserveForCommand(ctx, jid, "rhin", false)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if lease.Noop {
		t.Fatal("non-owner, non-zero-cost cmd produced Noop lease")
	}

	// Verify deduction happened before commit.
	p, _ := db.GetProfile(ctx, CanonicalUserJID(jid))
	if p.DailyCredits != 39 {
		t.Fatalf("daily credits after reserve: %d, want 39", p.DailyCredits)
	}

	// Commit should be a no-op for the balance.
	if err := lease.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	p2, _ := db.GetProfile(ctx, CanonicalUserJID(jid))
	if p2.DailyCredits != 39 {
		t.Errorf("daily credits after commit: %d, want 39 (no change)", p2.DailyCredits)
	}

	// Committing again must be idempotent (no error).
	if err := lease.Commit(ctx); err != nil {
		t.Errorf("double commit: %v", err)
	}
}

func TestReserveAndRefundFlow(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111113"

	// txt2img costs 35.
	lease, err := svc.ReserveForCommand(ctx, jid, "txt2img", false)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	p, _ := db.GetProfile(ctx, CanonicalUserJID(jid))
	wantDaily := int64(40 - 35)
	if p.DailyCredits != wantDaily {
		t.Fatalf("after reserve: daily=%d, want %d", p.DailyCredits, wantDaily)
	}

	// Refund restores credits.
	amount, err := lease.Refund(ctx, false, "test_reason")
	if err != nil {
		t.Fatalf("refund: %v", err)
	}
	if amount != 35 {
		t.Errorf("refund amount=%d, want 35", amount)
	}
	p2, _ := db.GetProfile(ctx, CanonicalUserJID(jid))
	if p2.DailyCredits != 40 {
		t.Errorf("after refund: daily=%d, want 40", p2.DailyCredits)
	}

	// Refund again must be idempotent (0 amount, no error).
	amount2, err := lease.Refund(ctx, false, "dup")
	if err != nil {
		t.Fatalf("double refund: %v", err)
	}
	if amount2 != 0 {
		t.Errorf("double refund amount=%d, want 0", amount2)
	}
}

func TestPublicGroupSummaryStripsCredits(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111114"

	st, err := svc.PeekStatus(ctx, jid, "TestUser", false, nil)
	if err != nil {
		t.Fatalf("peek: %v", err)
	}

	pub := st.PublicGroupSummary()

	// Zero/empty values for everything that must not leak into a group.
	checks := [...]struct {
		got  interface{}
		name string
	}{
		{pub.Plan, "Plan"},
		{pub.PlanName, "PlanName"},
		{pub.Unlimited, "Unlimited"},
		{pub.PlanLimit, "PlanLimit"},
		{pub.BasePlanLimit, "BasePlanLimit"},
		{pub.AffinityBonus, "AffinityBonus"},
		{pub.PeriodUsed, "PeriodUsed"},
		{pub.PlanRemaining, "PlanRemaining"},
		{pub.TopupBalance, "TopupBalance"},
		{pub.TotalRemaining, "TotalRemaining"},
	}
	for _, c := range checks {
		switch v := c.got.(type) {
		case string:
			if v != "" {
				t.Errorf("PublicGroupSummary.%s = %q, want empty string", c.name, v)
			}
		case bool:
			if v {
				t.Errorf("PublicGroupSummary.%s = true, want false", c.name)
			}
		case int:
			if v != 0 {
				t.Errorf("PublicGroupSummary.%s = %d, want 0", c.name, v)
			}
		case int64:
			if v != 0 {
				t.Errorf("PublicGroupSummary.%s = %d, want 0", c.name, v)
			}
		}
	}
	// JID, affinity, and window must be preserved.
	if pub.JID == "" {
		t.Error("PublicGroupSummary.JID was cleared")
	}
	if pub.Window.Key == "" {
		t.Error("PublicGroupSummary.Window was cleared")
	}
}

// ── PeekStatus ─────────────────────────────────────────────────────────────

func TestPeekStatusFreePlanDefaults(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111115"

	st, err := svc.PeekStatus(ctx, jid, "TestUser", false, nil)
	if err != nil {
		t.Fatalf("peek: %v", err)
	}
	if st.Plan != "free" {
		t.Errorf("plan = %q, want free", st.Plan)
	}
	if st.PlanLimit != 40 {
		t.Errorf("PlanLimit = %d, want 40", st.PlanLimit)
	}
}

func TestPeekStatusOwnerPlan(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111116"

	st, err := svc.PeekStatus(ctx, jid, "OwnerUser", true, nil)
	if err != nil {
		t.Fatalf("peek: %v", err)
	}
	if st.Plan != "owner" {
		t.Errorf("plan = %q, want owner", st.Plan)
	}
	if !st.Unlimited {
		t.Error("Unlimited = false, want true for owner")
	}
}

func TestPeekStatusAffinityBonus(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111117"

	if _, err := db.GetOrCreateProfile(ctx, CanonicalUserJID(jid), "HomieUser"); err != nil {
		t.Fatalf("get-or-create: %v", err)
	}
	// 5 homies' worth of XP lands the profile in the homie tier (400+).
	for i := 0; i < 140; i++ {
		if err := db.RecordAITurn(ctx, CanonicalUserJID(jid), 3); err != nil {
			t.Fatalf("record ai turn: %v", err)
		}
	}
	st, err := svc.PeekStatus(ctx, jid, "HomieUser", false, nil)
	if err != nil {
		t.Fatalf("peek: %v", err)
	}
	if st.Affinity.Tier != TierHomie {
		t.Errorf("tier = %q, want homie (420 XP)", st.Affinity.Tier)
	}
	if st.PlanLimit != 45 { // free 40 + homie bonus 5
		t.Errorf("PlanLimit = %d, want 45", st.PlanLimit)
	}
}

func TestNormalizePlan(t *testing.T) {
	t.Parallel()
	tests := []struct {
		plan  string
		owner bool
		want  string
	}{
		{"free", false, "free"},
		{"Free", false, "free"},
		{"PLUS", false, "plus"},
		{"owner", false, "free"}, // owner requires explicit allow
		{"owner", true, "owner"},
		{"unknown", false, "free"}, // falls back to free
	}
	for _, tt := range tests {
		got := NormalizePlan(tt.plan, tt.owner)
		if got != tt.want {
			t.Errorf("NormalizePlan(%q, owner=%v) = %q, want %q",
				tt.plan, tt.owner, got, tt.want)
		}
	}
}

// ── plans / topup packages ─────────────────────────────────────────────────

func TestPlansExist(t *testing.T) {
	t.Parallel()
	for key, p := range Plans {
		if p.Key != key {
			t.Errorf("Plans[%q].Key = %q, want %q", key, p.Key, key)
		}
		if p.Name == "" {
			t.Errorf("Plans[%q].Name is empty", key)
		}
	}
}

func TestTopupPackagesExist(t *testing.T) {
	t.Parallel()
	for key, pkg := range TopupPackages {
		if pkg.Key != key {
			t.Errorf("TopupPackages[%q].Key = %q, want %q", key, pkg.Key, key)
		}
		if pkg.Credit <= 0 || pkg.Price <= 0 {
			t.Errorf("TopupPackages[%q] invalid: price=%d credit=%d", key, pkg.Price, pkg.Credit)
		}
	}
}

// ── Lease idempotency ──────────────────────────────────────────────────────

func TestLeaseCommitIdempotent(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := fmt.Sprintf("lease-idempotent-%d", time.Now().UnixNano())

	lease, err := svc.ReserveForCommand(ctx, jid, "rhin", false)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if err := lease.Commit(ctx); err != nil {
		t.Fatalf("first commit: %v", err)
	}
	if err := lease.Commit(ctx); err != nil {
		t.Errorf("second commit (idempotent): %v", err)
	}
	if !lease.Committed {
		t.Error("Committed flag not set after commit")
	}
}

func TestLeaseRefundIdempotent(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := fmt.Sprintf("refund-idempotent-%d", time.Now().UnixNano())

	lease, err := svc.ReserveForCommand(ctx, jid, "voice", false) // cost 8
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	amt1, err := lease.Refund(ctx, false, "first")
	if err != nil {
		t.Fatalf("first refund: %v", err)
	}
	amt2, err := lease.Refund(ctx, false, "second") // second should be zero
	if err != nil {
		t.Errorf("second refund (idempotent): %v", err)
	}
	if amt1 != 8 {
		t.Errorf("first refund = %d, want 8", amt1)
	}
	if amt2 != 0 {
		t.Errorf("second refund = %d, want 0 (idempotent)", amt2)
	}
}

// TestRefundMediaFailedUsesSpecRatio proves the mediaFailed param selects the
// CostSpec refund ratio: a lease whose spec carries DefaultRefundRatio refunds
// only that fraction on MarkMediaFailed, and in full on a plain error.
func TestRefundMediaFailedUsesSpecRatio(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	jid := "628111111115"
	if _, err := db.GetOrCreateProfile(ctx, CanonicalUserJID(jid), "Media"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := db.AddCredits(ctx, CanonicalUserJID(jid), 100); err != nil {
		t.Fatalf("fund: %v", err)
	}

	lease, err := svc.ReserveForCommand(ctx, jid, "txt2img", false) // cost 35
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	// Simulate a spec with a media refund ratio (test-only injection; the
	// lease carries the ratio it got from the CostSpec).
	lease.refundRatio = 0.5

	if _, err := lease.Refund(ctx, false, "plain_error"); err != nil {
		t.Fatalf("plain refund: %v", err)
	}
	p, _ := db.GetProfile(ctx, CanonicalUserJID(jid))
	if p.DailyCredits != 40 {
		t.Fatalf("plain error refund restored %d, want full 40", p.DailyCredits)
	}
	// Re-reserve and refund as a media failure: the 0.5 ratio applies.
	lease2, err := svc.ReserveForCommand(ctx, jid, "txt2img", false)
	if err != nil {
		t.Fatalf("re-reserve: %v", err)
	}
	lease2.refundRatio = 0.5
	amount, err := lease2.Refund(ctx, true, "media_failed")
	if err != nil {
		t.Fatalf("media refund: %v", err)
	}
	if amount != 17 {
		t.Fatalf("media refund amount = %d, want the actual restored daily bucket 17", amount)
	}
	p, err = db.GetProfile(ctx, CanonicalUserJID(jid))
	if err != nil || p.DailyCredits != 22 || p.Credits != 100 {
		t.Fatalf("partial refund buckets = %+v, %v; want daily22/permanent100", p, err)
	}
	tx, err := db.GetTransaction(ctx, lease2.TxID)
	if err != nil || tx.Refunded != amount || tx.Status != "refunded" {
		t.Fatalf("partial refund ledger = %+v, %v", tx, err)
	}
}

// ReserveForCommand resolves the cost for cmd and reserves credits unless the
// caller is an owner or the command is free. A denied reservation returns
// ErrInsufficientCredits (from the store). The static CommandCost table is the
// only source for this convenience wrapper.
func (s *Service) ReserveForCommand(ctx context.Context, jid, cmd string, isOwner bool) (*Lease, error) {
	return s.ReserveForCommandSpec(ctx, jid, cmd, isOwner, CommandCost(cmd))
}
