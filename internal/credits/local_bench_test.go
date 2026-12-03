package credits

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	localCreditsJID       = "100000000001@s.whatsapp.net"
	localCreditsCompanion = "100000000001:14@s.whatsapp.net"
	localCreditsAlias     = "100000000002@lid"
)

func localCreditsDB(tb testing.TB) *store.DB {
	tb.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(tb.TempDir(), "synthetic-credits.sqlite")})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := db.Close(); err != nil {
			tb.Error(err)
		}
	})
	return db
}

func BenchmarkLocalCreditsCommandCost(b *testing.B) {
	cases := []struct {
		name     string
		cmd      string
		wantCost int
	}{
		{"explicit_ai", "rhin", 1},
		{"voice_alias", "voice", 8},
		{"sound_alias", "ss", 1},
		{"unknown_default", "not-a-real-command", 1},
		{"zero_readonly", "menu", 0},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				spec := CommandCost(tc.cmd)
				if spec.Cost != tc.wantCost || spec.Category == "" || spec.ExemptReadOnly != (tc.wantCost == 0) {
					b.Fatalf("CommandCost(%q): %+v", tc.cmd, spec)
				}
			}
		})
	}
}

func BenchmarkLocalCreditsResolveAffinity(b *testing.B) {
	cases := []struct {
		name         string
		xp           int
		owner        bool
		wantTier     AffinityTier
		wantBonus    int
		wantNextTier AffinityTier
	}{
		{"stranger", 0, false, TierStranger, 0, TierAcquaintance},
		{"acquaintance", 50, false, TierAcquaintance, 2, TierHomie},
		{"homie", 400, false, TierHomie, 5, TierConfidant},
		{"inseparable", 3000, false, TierInseparable, 20, ""},
		{"owner_is_soulbound", 10_000_000, true, TierSoulbound, 0, ""},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				got := ResolveAffinity(tc.xp, tc.owner, nil)
				if got.Tier != tc.wantTier || got.DailyCreditBonus != tc.wantBonus || got.NextTier != tc.wantNextTier || got.IsOwner != tc.owner {
					b.Fatalf("affinity xp=%d owner=%v: %+v", tc.xp, tc.owner, got)
				}
			}
		})
	}
}

func BenchmarkLocalCreditsOwnerMatcher(b *testing.B) {
	m := NewOwnerMatcher([]string{localCreditsJID}, []string{localCreditsAlias})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !m.IsOwner(localCreditsCompanion, "") || !m.IsOwner("", localCreditsAlias) {
			b.Fatal("configured synthetic identity did not match")
		}
		if m.IsOwner("100000000099@s.whatsapp.net", "100000000001@lid") {
			b.Fatal("different phone namespace or opaque LID matched owner")
		}
	}
}

func localCreditsExec(tb testing.TB, db *store.DB, query string, args ...any) {
	tb.Helper()
	ctx := context.Background()
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	}); err != nil {
		tb.Fatal(err)
	}
}

func localCreditsSeedBalance(tb testing.TB, db *store.DB, jid string, amount int64) {
	tb.Helper()
	ctx := context.Background()
	if _, err := db.GetOrCreateProfile(ctx, jid, "Synthetic"); err != nil {
		tb.Fatal(err)
	}
	if err := db.AddCredits(ctx, jid, amount); err != nil {
		tb.Fatal(err)
	}
	// Pin the synthetic daily window current with a zero allowance so the
	// benchmark measures permanent-credit accounting exactly.
	if err := db.SetDailyCredits(ctx, jid, 0, WIBWindow(time.Now()).Key); err != nil {
		tb.Fatal(err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil || p.Credits != amount || p.DailyCredits != 0 {
		tb.Fatalf("credit seed: %+v, %v", p, err)
	}
}

func BenchmarkLocalCreditsLeaseReserveCommit(b *testing.B) {
	db := localCreditsDB(b)
	ctx := context.Background()
	localCreditsSeedBalance(b, db, localCreditsJID, 1<<40)
	svc := NewService(db)
	spec := CostSpec{Cost: 35, Category: "media"}
	b.ReportAllocs()
	b.ResetTimer()
	var last string
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		localCreditsExec(b, db, `DELETE FROM credit_transactions WHERE jid = ?`, localCreditsJID)
		b.StartTimer()
		lease, err := svc.ReserveForCommandSpec(ctx, localCreditsJID, "txt2img", false, spec)
		if err != nil || lease.Noop || lease.Cost != 35 || lease.TxID == "" {
			b.Fatalf("reserve: %+v, %v", lease, err)
		}
		if err := lease.Commit(ctx); err != nil {
			b.Fatal(err)
		}
		last = lease.TxID
	}
	b.StopTimer()
	tx, err := db.GetTransaction(ctx, last)
	if err != nil || tx.Status != "committed" || tx.Cost != 35 || tx.Command != "txt2img" {
		b.Fatalf("committed ledger: %+v, %v", tx, err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_transactions WHERE jid = ?`, localCreditsJID).Scan(&count); err != nil || count != 1 {
		b.Fatalf("bounded ledger rows: %d, %v", count, err)
	}
	p, err := db.GetProfile(ctx, localCreditsJID)
	if err != nil || p.Credits != (1<<40)-35*int64(b.N) || p.DailyCredits != 0 {
		b.Fatalf("final balance: %+v, %v", p, err)
	}
}

func BenchmarkLocalCreditsLeaseReserveRefund(b *testing.B) {
	db := localCreditsDB(b)
	ctx := context.Background()
	localCreditsSeedBalance(b, db, localCreditsJID, 1<<40)
	svc := NewService(db)
	spec := CostSpec{Cost: 8, Category: "media", DefaultRefundRatio: 0.5}
	b.ReportAllocs()
	b.ResetTimer()
	var last string
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		localCreditsExec(b, db, `DELETE FROM credit_transactions WHERE jid = ?`, localCreditsJID)
		b.StartTimer()
		lease, err := svc.ReserveForCommandSpec(ctx, localCreditsJID, "hd", false, spec)
		if err != nil || lease.Noop || lease.TxID == "" || lease.Cost != 8 {
			b.Fatalf("reserve: %+v, %v", lease, err)
		}
		amount, err := lease.Refund(ctx, true, "synthetic media failure")
		if err != nil || amount != 4 {
			b.Fatalf("partial refund: %d, %v", amount, err)
		}
		last = lease.TxID
	}
	b.StopTimer()
	tx, err := db.GetTransaction(ctx, last)
	if err != nil || tx.Status != "refunded" || tx.Refunded != 4 || tx.Command != "hd" {
		b.Fatalf("refunded ledger: %+v, %v", tx, err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_transactions WHERE jid = ?`, localCreditsJID).Scan(&count); err != nil || count != 1 {
		b.Fatalf("bounded ledger rows: %d, %v", count, err)
	}
	p, err := db.GetProfile(ctx, localCreditsJID)
	if err != nil || p.Credits != (1<<40)-4*int64(b.N) || p.DailyCredits != 0 {
		b.Fatalf("final balance: %+v, %v", p, err)
	}
}

func BenchmarkLocalCreditsOwnerLeaseNoop(b *testing.B) {
	svc := NewService(nil)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lease, err := svc.ReserveForCommandSpec(context.Background(), localCreditsJID, "txt2img", true, CostSpec{Cost: 35, Category: "media"})
		if err != nil || !lease.Noop || lease.TxID != "" {
			b.Fatalf("owner lease: %+v, %v", lease, err)
		}
		if err := lease.Commit(context.Background()); err != nil {
			b.Fatal(err)
		}
		amount, err := lease.Refund(context.Background(), false, "synthetic")
		if err != nil || amount != 0 {
			b.Fatalf("owner refund: %d, %v", amount, err)
		}
	}
}

func BenchmarkLocalCreditsPeekStatusProjection(b *testing.B) {
	db := localCreditsDB(b)
	ctx := context.Background()
	localCreditsSeedBalance(b, db, localCreditsJID, 10)
	svc := NewService(db)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		status, err := svc.PeekStatus(ctx, localCreditsCompanion, "Synthetic", false, nil)
		if err != nil || status.JID != localCreditsJID || status.TopupBalance != 10 || status.Plan != "free" || status.Affinity.Tier != TierStranger {
			b.Fatalf("status: %+v, %v", status, err)
		}
	}
}

func BenchmarkLocalCreditsPublicGroupSummary(b *testing.B) {
	status := UserCreditStatus{
		JID: localCreditsJID, Plan: "vip", PlanName: "VIP", PlanLimit: 5000,
		TopupBalance: 99, TotalRemaining: 4099, PeriodUsed: 901, Affinity: ResolveAffinity(400, false, nil),
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		public := status.PublicGroupSummary()
		if public.Plan != "" || public.PlanName != "" || public.TopupBalance != 0 || public.TotalRemaining != 0 || public.PeriodUsed != 0 || public.Affinity.Tier != TierHomie {
			b.Fatalf("group summary leaked or lost public fields: %+v", public)
		}
	}
}

func TestLocalCreditsFixtureBalance(t *testing.T) {
	db := localCreditsDB(t)
	localCreditsSeedBalance(t, db, localCreditsJID, 100)
	svc := NewService(db)
	ctx := context.Background()
	for cycle := 0; cycle < 3; cycle++ {
		localCreditsExec(t, db, `DELETE FROM credit_transactions WHERE jid = ?`, localCreditsJID)
		lease, err := svc.ReserveForCommand(ctx, localCreditsCompanion, "txt2img", false)
		if err != nil || lease.Cost != 35 || lease.TxID == "" {
			t.Fatalf("fixture reserve: %+v, %v", lease, err)
		}
		amount, err := lease.Refund(ctx, false, "synthetic")
		if err != nil || amount != 35 {
			t.Fatalf("fixture refund: %d, %v", amount, err)
		}
		tx, err := db.GetTransaction(ctx, lease.TxID)
		if err != nil || tx.Status != "refunded" || tx.Cost != 35 || tx.Command != "txt2img" {
			t.Fatalf("fixture ledger: %+v, %v", tx, err)
		}
		var count int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_transactions WHERE jid = ?`, localCreditsJID).Scan(&count); err != nil || count != 1 {
			t.Fatalf("fixture ledger rows: %d, %v", count, err)
		}
		p, err := db.GetProfile(ctx, localCreditsJID)
		if err != nil || p.Credits != 100 || p.DailyCredits != 0 {
			t.Fatalf("fixture balance: %+v, %v", p, err)
		}
		if lease.Command != "txt2img" || !strings.HasPrefix(lease.TxID, "tx_") {
			t.Fatalf("fixture command: %q/%q", lease.Command, lease.TxID)
		}
	}
}
