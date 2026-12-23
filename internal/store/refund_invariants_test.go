package store

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

func TestRefundReservationRestoresActualBuckets(t *testing.T) {
	const jid = "refund@s.whatsapp.net"
	base := time.Date(2026, 11, 11, 4, 50, 0, 0, time.UTC).UnixMilli() // 11:50 WIB
	for _, tc := range []struct {
		name                                 string
		daily, permanent                     int64
		cost                                 int64
		ratio                                float64
		committed, nextWindow                bool
		wantDaily, wantPermanent, wantRefund int64
	}{
		{name: "daily35_half", daily: 40, permanent: 100, cost: 35, ratio: .5, wantDaily: 22, wantPermanent: 100, wantRefund: 17},
		{name: "mixed_half", daily: 10, permanent: 20, cost: 25, ratio: .5, wantDaily: 5, wantPermanent: 13, wantRefund: 13},
		{name: "mixed_capped_half", daily: 35, permanent: 1, cost: 36, ratio: .5, wantDaily: 17, wantPermanent: 1, wantRefund: 18},
		{name: "same_window_full", daily: 10, permanent: 20, cost: 25, ratio: 1, wantDaily: 10, wantPermanent: 20, wantRefund: 25},
		{name: "committed_half", daily: 40, permanent: 100, cost: 35, ratio: .5, committed: true, wantDaily: 22, wantPermanent: 100, wantRefund: 17},
		{name: "committed_full", daily: 10, permanent: 20, cost: 25, ratio: 1, committed: true, wantDaily: 10, wantPermanent: 20, wantRefund: 25},
		{name: "different_window_full", daily: 10, permanent: 20, cost: 25, ratio: 1, nextWindow: true, wantDaily: 7, wantPermanent: 20, wantRefund: 15},
		{name: "different_window_half", daily: 10, permanent: 20, cost: 25, ratio: .5, nextWindow: true, wantDaily: 7, wantPermanent: 13, wantRefund: 8},
		{name: "different_window_daily_only", daily: 40, permanent: 100, cost: 35, ratio: 1, nextWindow: true, wantDaily: 7, wantPermanent: 100},
		{name: "negative_ratio", daily: 10, permanent: 20, cost: 25, ratio: -1, wantPermanent: 5},
		{name: "zero_ratio", daily: 10, permanent: 20, cost: 25, ratio: 0, wantPermanent: 5},
		{name: "over_one_ratio", daily: 10, permanent: 20, cost: 25, ratio: 2, wantDaily: 10, wantPermanent: 20, wantRefund: 25},
		{name: "positive_infinity", daily: 10, permanent: 20, cost: 25, ratio: math.Inf(1), wantDaily: 10, wantPermanent: 20, wantRefund: 25},
		{name: "negative_infinity", daily: 10, permanent: 20, cost: 25, ratio: math.Inf(-1), wantPermanent: 5},
		{name: "maximum_full", daily: 0, permanent: math.MaxInt64, cost: math.MaxInt64, ratio: 1, wantPermanent: math.MaxInt64, wantRefund: math.MaxInt64},
		{name: "maximum_near_full", daily: 0, permanent: math.MaxInt64, cost: math.MaxInt64, ratio: math.Nextafter(1, 0), wantPermanent: math.MaxInt64 - 1023, wantRefund: math.MaxInt64 - 1023},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := newTestDB(t)
			if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
				t.Fatal(err)
			}
			if err := db.SetDailyCredits(ctx, jid, tc.daily, wibWindow(base).Key); err != nil {
				t.Fatal(err)
			}
			if err := db.AddCredits(ctx, jid, tc.permanent); err != nil {
				t.Fatal(err)
			}
			res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "test", Cost: tc.cost, NowMS: base})
			if err != nil {
				t.Fatal(err)
			}
			if tc.committed {
				if err := db.CommitReservation(ctx, res.TxID, base); err != nil {
					t.Fatal(err)
				}
			}
			now := base + time.Minute.Milliseconds()
			if tc.nextWindow {
				now = base + 20*time.Minute.Milliseconds()
				if err := db.SetDailyCredits(ctx, jid, 7, wibWindow(now).Key); err != nil {
					t.Fatal(err)
				}
			}
			before, err := db.GetProfile(ctx, jid)
			if err != nil {
				t.Fatal(err)
			}
			amount, err := db.RefundReservation(ctx, res.TxID, tc.ratio, "first", now)
			if err != nil || amount != tc.wantRefund {
				t.Fatalf("refund = %d, %v; want %d, nil", amount, err, tc.wantRefund)
			}
			after, err := db.GetProfile(ctx, jid)
			if err != nil {
				t.Fatal(err)
			}
			if after.DailyCredits != tc.wantDaily || after.Credits != tc.wantPermanent {
				t.Fatalf("buckets = %d/%d; want %d/%d", after.DailyCredits, after.Credits, tc.wantDaily, tc.wantPermanent)
			}
			if actual := (after.DailyCredits - before.DailyCredits) + (after.Credits - before.Credits); actual != amount {
				t.Fatalf("reported refund %d differs from bucket delta %d", amount, actual)
			}
			ledger, err := db.GetTransaction(ctx, res.TxID)
			if err != nil {
				t.Fatal(err)
			}
			if ledger.Status != "refunded" || ledger.Refunded != amount || ledger.Reason != "first" || ledger.DailyUsed != res.DailyUsed || ledger.BalanceUsed != res.BalanceUsed {
				t.Fatalf("ledger disagrees with restored buckets: %+v", ledger)
			}
			// A partial/zero refund is terminal, not an incremental refund target.
			if repeated, err := db.RefundReservation(ctx, res.TxID, 1, "second", now+1); err != nil || repeated != 0 {
				t.Fatalf("repeat refund = %d, %v; want 0, nil", repeated, err)
			}
			unchanged, err := db.GetProfile(ctx, jid)
			if err != nil || *unchanged != *after {
				t.Fatalf("repeat changed profile: %+v, %v", unchanged, err)
			}
			unchangedLedger, err := db.GetTransaction(ctx, res.TxID)
			if err != nil || unchangedLedger != ledger {
				t.Fatalf("repeat changed ledger: %+v, %v", unchangedLedger, err)
			}
			if err := db.CommitReservation(ctx, res.TxID, now); !errors.Is(err, ErrReservationFinalized) {
				t.Fatalf("commit after refund = %v; want ErrReservationFinalized", err)
			}
		})
	}
}

func TestRefundReservationFailureRetainsLedgerAndBuckets(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const jid = "refund-retry@s.whatsapp.net"
	now := time.Date(2026, 11, 11, 6, 0, 0, 0, time.UTC).UnixMilli()
	if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDailyCredits(ctx, jid, 10, wibWindow(now).Key); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, jid, 20); err != nil {
		t.Fatal(err)
	}
	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "test", Cost: 25, NowMS: now})
	if err != nil {
		t.Fatal(err)
	}
	before, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := db.GetTransaction(ctx, res.TxID)
	if err != nil {
		t.Fatal(err)
	}
	if amount, err := db.RefundReservation(ctx, res.TxID, math.NaN(), "invalid", now); err == nil || amount != 0 {
		t.Fatalf("NaN refund = %d, %v; want 0, error", amount, err)
	}
	// Fail the bucket write after the ledger update in the real migrated schema.
	execWrite(t, db, `CREATE TRIGGER fail_refund BEFORE UPDATE ON user_profiles
		BEGIN SELECT RAISE(ABORT, 'refund write failed'); END`)
	if amount, err := db.RefundReservation(ctx, res.TxID, 1, "failed", now); err == nil || amount != 0 {
		t.Fatalf("failed refund = %d, %v; want 0, error", amount, err)
	}
	after, err := db.GetProfile(ctx, jid)
	if err != nil || *after != *before {
		t.Fatalf("failed refund changed profile: %+v, %v", after, err)
	}
	afterLedger, err := db.GetTransaction(ctx, res.TxID)
	if err != nil || afterLedger != ledger {
		t.Fatalf("failed refund changed ledger: %+v, %v", afterLedger, err)
	}
	execWrite(t, db, `DROP TRIGGER fail_refund`)
	if amount, err := db.RefundReservation(ctx, res.TxID, 1, "retry", now); err != nil || amount != 25 {
		t.Fatalf("retry refund = %d, %v; want 25, nil", amount, err)
	}
	after, err = db.GetProfile(ctx, jid)
	if err != nil || after.DailyCredits != 10 || after.Credits != 20 {
		t.Fatalf("retry buckets = %+v, %v; want daily=10/permanent=20", after, err)
	}
	afterLedger, err = db.GetTransaction(ctx, res.TxID)
	if err != nil || afterLedger.Status != "refunded" || afterLedger.Refunded != 25 || afterLedger.Reason != "retry" {
		t.Fatalf("retry ledger = %+v, %v", afterLedger, err)
	}
}

func TestRefundReservationExpiredIsNoop(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	now := time.Date(2026, 11, 11, 6, 0, 0, 0, time.UTC).UnixMilli()
	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: "expired@s.whatsapp.net", Command: "test", Cost: 35, NowMS: now})
	if err != nil {
		t.Fatal(err)
	}
	now += expiredAfterMS
	if count, err := db.ExpireStaleReservations(ctx, now); err != nil || count != 1 {
		t.Fatalf("expiry = %d, %v; want 1, nil", count, err)
	}
	before, err := db.GetTransaction(ctx, res.TxID)
	if err != nil {
		t.Fatal(err)
	}
	if amount, err := db.RefundReservation(ctx, res.TxID, 1, "late", now); err != nil || amount != 0 {
		t.Fatalf("expired refund = %d, %v; want 0, nil", amount, err)
	}
	after, err := db.GetTransaction(ctx, res.TxID)
	if err != nil || after != before {
		t.Fatalf("expired refund changed ledger: %+v, %v", after, err)
	}
	p, err := db.GetProfile(ctx, before.JID)
	if err != nil || p.DailyCredits != 40 || p.Credits != 0 {
		t.Fatalf("expired buckets = %+v, %v; want 40/0", p, err)
	}
}

// expiredAfterMS is just past the reservation TTL.
const expiredAfterMS = int64((reservationTTL + time.Minute) / time.Millisecond)

// One ffmpeg conversion may run 30 minutes; its command must still be charged.
func TestReservationOutlivesTheLongestCommand(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	now := time.Date(2026, 11, 11, 6, 0, 0, 0, time.UTC).UnixMilli()
	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: "long@s.whatsapp.net", Command: "burik", Cost: 5, NowMS: now})
	if err != nil {
		t.Fatal(err)
	}
	now += 45 * time.Minute.Milliseconds()
	if count, err := db.ExpireStaleReservations(ctx, now); err != nil || count != 0 {
		t.Fatalf("expiry = %d, %v; want 0, nil", count, err)
	}
	if err := db.CommitReservation(ctx, res.TxID, now); err != nil {
		t.Fatalf("commit after 45 minutes: %v", err)
	}
}
