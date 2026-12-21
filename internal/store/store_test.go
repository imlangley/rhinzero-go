package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func newTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(context.Background(), Options{
		AppDataPath:   filepath.Join(t.TempDir(), "app-data.sqlite"),
		WhatsmeowPath: "",
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestOpenTwiceMigrationIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.sqlite")
	ctx := context.Background()
	db1, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if err := db1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	db2, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("second open (migration idempotency): %v", err)
	}
	defer db2.Close()
	var versions int
	if err := db2.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&versions); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if versions != len(migrations) {
		t.Fatalf("got %d migration rows, want %d", versions, len(migrations))
	}
	if err := db2.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
}

func TestWriteTxPreservesOriginalAndRollbackErrors(t *testing.T) {
	db := newTestDB(t)
	origErr := errors.New("synthetic tx failure")
	got := db.WriteTx(context.Background(), func(tx *sql.Tx) error {
		// End the transaction early so the rollback fails too.
		if err := tx.Rollback(); err != nil {
			return err
		}
		return origErr
	})
	if !errors.Is(got, origErr) {
		t.Fatalf("WriteTx error %v does not wrap the original failure", got)
	}
	if !errors.Is(got, sql.ErrTxDone) {
		t.Fatalf("WriteTx error %v does not wrap the rollback failure", got)
	}
}

func TestLaterMigrationsApplyOnceToExistingVersionSixDB(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app.sqlite")

	// Build a genuine version-6 database by applying the shipped migrations 1..6
	// to a raw scratch SQLite file (a real old deployment shape). Starting from
	// the latest schema and dropping artifacts does NOT simulate this: it leaves
	// the v12 period_credit_used column without its bookkeeping row, which v12
	// must (and does) fail closed on.
	writer, err := openSQLite(path, true)
	if err != nil {
		t.Fatal(err)
	}
	writer.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = writer.Close() })
	old := &DB{writer: writer, reader: writer}
	if err := old.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE schema_migrations (
			version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`); err != nil {
			return err
		}
		for i := 0; i < 6; i++ {
			m := migrations[i]
			if m.sql != "" {
				if _, err := tx.Exec(m.sql); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, 0)`,
				m.version, m.name); err != nil {
				return err
			}
		}
		// Old profile + ledger row the upgrade must preserve untouched.
		if _, err := tx.Exec(`INSERT INTO user_profiles (jid, credits, daily_credits, created_at, updated_at)
			VALUES (?, 0, 39, 1, 1)`, "6281@s.whatsapp.net"); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO credit_transactions
			(tx_id, jid, command, cost, daily_used, balance_used, status, created_at, updated_at, expires_at)
			VALUES ('tx_v6', '6281@s.whatsapp.net', 'rhin', 1, 1, 0, 'reserved', 1, 1, 9000)`)
		return err
	}); err != nil {
		t.Fatalf("build version-6 fixture: %v", err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	versions := len(migrations) // v7..v12 must be applied exactly once on top of v6
	for run := 1; run <= 2; run++ {
		db, err := Open(ctx, Options{AppDataPath: path})
		if err != nil {
			t.Fatalf("open run %d: %v", run, err)
		}
		var got, rows int
		if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&got); err != nil {
			db.Close()
			t.Fatalf("read version run %d: %v", run, err)
		}
		if got != versions {
			db.Close()
			t.Fatalf("schema version after run %d = %d, want %d", run, got, versions)
		}
		if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&rows); err != nil {
			db.Close()
			t.Fatalf("count migrations run %d: %v", run, err)
		}
		if rows != versions {
			db.Close()
			t.Fatalf("migration rows after run %d = %d, want %d", run, rows, versions)
		}
		var table int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'global_badwords'`).Scan(&table); err != nil {
			db.Close()
			t.Fatalf("read v7 table run %d: %v", run, err)
		}
		if table != 1 {
			db.Close()
			t.Fatalf("global_badwords after run %d = %d, want 1", run, table)
		}
		var col int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('user_profiles') WHERE name = 'period_credit_used'`).Scan(&col); err != nil {
			db.Close()
			t.Fatalf("read v12 column run %d: %v", run, err)
		}
		if col != 1 {
			db.Close()
			t.Fatalf("period_credit_used column after run %d = %d, want 1", run, col)
		}
		var credits, daily int64
		if err := db.QueryRow(`SELECT credits, daily_credits FROM user_profiles WHERE jid = ?`, "6281@s.whatsapp.net").
			Scan(&credits, &daily); err != nil {
			db.Close()
			t.Fatalf("old profile run %d: %v", run, err)
		}
		if credits != 0 || daily != 39 {
			db.Close()
			t.Fatalf("old profile run %d credits=%d daily=%d, want 0/39", run, credits, daily)
		}
		var ledger int
		if err := db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE tx_id = 'tx_v6'`).Scan(&ledger); err != nil {
			db.Close()
			t.Fatalf("old ledger run %d: %v", run, err)
		}
		if ledger != 1 {
			db.Close()
			t.Fatalf("old ledger row run %d = %d, want 1", run, ledger)
		}
		if err := db.Close(); err != nil {
			t.Fatalf("close run %d: %v", run, err)
		}
	}
}

func TestGetOrCreateProfileAndPointLookup(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)

	p, err := db.GetOrCreateProfile(ctx, "6281234567890@s.whatsapp.net", "Rhin")
	if err != nil {
		t.Fatalf("get-or-create: %v", err)
	}
	if p.Plan != "free" || p.JID != "6281234567890@s.whatsapp.net" || p.PushName != "Rhin" {
		t.Fatalf("unexpected new profile: %+v", p)
	}
	// Second call must not clobber the push name nor fork a row.
	p2, err := db.GetOrCreateProfile(ctx, "6281234567890@s.whatsapp.net", "")
	if err != nil {
		t.Fatalf("second get-or-create: %v", err)
	}
	if p2.PushName != "Rhin" || p2.CreatedAt != p.CreatedAt {
		t.Fatalf("push name clobbered or row forked: %+v vs %+v", p2, p)
	}

	if _, err := db.GetProfile(ctx, "missing@s.whatsapp.net"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestRecordAITurnAccuracy(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628111000222@s.whatsapp.net"

	if err := db.RecordAITurn(ctx, jid, 3); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	// Auto-created row must exist now.
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatalf("profile after turn: %v", err)
	}
	if p.AIUsageCount != 1 || p.XP != 3 {
		t.Fatalf("after 1 turn: usage=%d xp=%d, want 1/3", p.AIUsageCount, p.XP)
	}
	for i := 0; i < 4; i++ {
		if err := db.RecordAITurn(ctx, jid, 3); err != nil {
			t.Fatalf("turn %d: %v", i+2, err)
		}
	}
	p, _ = db.GetProfile(ctx, jid)
	if p.AIUsageCount != 5 || p.XP != 15 {
		t.Fatalf("after 5 turns: usage=%d xp=%d, want 5/15", p.AIUsageCount, p.XP)
	}
}

func TestAIInteractiveOverridePreservesProfileExtra(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628111000333@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
		t.Fatal(err)
	}
	execWrite(t, db, `UPDATE user_profiles SET extra_json = ?, credits = ? WHERE jid = ?`, `{"keep":"value"}`, 17, jid)
	if _, set, err := db.GetAIInteractiveOverride(ctx, jid); err != nil || set {
		t.Fatalf("unset preference = set:%v err:%v", set, err)
	}
	if err := db.SetAIInteractiveOverride(ctx, jid, false); err != nil {
		t.Fatal(err)
	}
	value, set, err := db.GetAIInteractiveOverride(ctx, jid)
	if err != nil || !set || value {
		t.Fatalf("off override = value:%v set:%v err:%v", value, set, err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	var extra map[string]json.RawMessage
	if err := json.Unmarshal([]byte(p.ExtraJSON), &extra); err != nil {
		t.Fatal(err)
	}
	if string(extra["keep"]) != `"value"` || p.Credits != 17 {
		t.Fatalf("unrelated profile data changed: extra=%s credits=%d", p.ExtraJSON, p.Credits)
	}

	execWrite(t, db, `UPDATE user_profiles SET extra_json = ? WHERE jid = ?`, `{broken`, jid)
	if err := db.SetAIInteractiveOverride(ctx, jid, true); err == nil {
		t.Fatal("corrupt extra_json must refuse preference write")
	}
	if _, _, err := db.GetAIInteractiveOverride(ctx, jid); err == nil {
		t.Fatal("corrupt extra_json must fail closed on read")
	}
}

func TestCreditReserveCommitFlow(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "user1@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDailyCredits(ctx, jid, 30, wibWindow(nowMillis()).Key); err != nil {
		t.Fatal(err)
	}

	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Command: "ai", Cost: 12})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	p, _ := db.GetProfile(ctx, jid)
	if p.DailyCredits != 18 || p.Credits != 0 {
		t.Fatalf("after reserve: daily=%d credits=%d, want 18/0", p.DailyCredits, p.Credits)
	}
	tx, err := db.GetTransaction(ctx, res.TxID)
	if err != nil || tx.Status != "reserved" || tx.DailyUsed != 12 {
		t.Fatalf("tx: %+v err=%v", tx, err)
	}

	if err := db.CommitReservation(ctx, res.TxID, 0); err != nil {
		t.Fatalf("commit: %v", err)
	}
	// Idempotent double-commit.
	if err := db.CommitReservation(ctx, res.TxID, 0); err != nil {
		t.Fatalf("double commit must be a no-op, got %v", err)
	}
	tx, _ = db.GetTransaction(ctx, res.TxID)
	if tx.Status != "committed" {
		t.Fatalf("status after double commit: %s", tx.Status)
	}
	p, _ = db.GetProfile(ctx, jid)
	if p.DailyCredits != 18 {
		t.Fatalf("balance changed on commit: daily=%d", p.DailyCredits)
	}
}

func TestCreditRefundPartialAndFullIdempotent(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "user2@s.whatsapp.net"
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
	// daily=10 first, permanent=15 → both buckets drained.
	p, _ := db.GetProfile(ctx, jid)
	if p.DailyCredits != 0 || p.Credits != 5 {
		t.Fatalf("after reserve: daily=%d credits=%d, want 0/5", p.DailyCredits, p.Credits)
	}

	// Partial refund (0.5 → ceil(12.5)=13: daily part floor(10*.5)=5, permanent min(15, 13-5)=8).
	refunded, err := db.RefundReservation(ctx, res.TxID, 0.5, "partial", 0)
	if err != nil || refunded != 13 {
		t.Fatalf("partial refund: refunded=%d err=%v", refunded, err)
	}
	p, _ = db.GetProfile(ctx, jid)
	if p.DailyCredits != 5 || p.Credits != 13 {
		t.Fatalf("after partial refund: daily=%d credits=%d, want 5/13", p.DailyCredits, p.Credits)
	}

	// Double refund must not credit again.
	refunded2, err := db.RefundReservation(ctx, res.TxID, 0.5, "again", 0)
	if err != nil || refunded2 != 0 {
		t.Fatalf("double refund must be a no-op: refunded=%d err=%v", refunded2, err)
	}
	p, _ = db.GetProfile(ctx, jid)
	if p.DailyCredits != 5 || p.Credits != 13 {
		t.Fatalf("double refund changed balances: daily=%d credits=%d", p.DailyCredits, p.Credits)
	}

	// Full refund of a fresh reservation restores exactly.
	// Buckets before reserve2: daily=5 credits=13; reserve2 cost 5 drains
	// daily to 0; full refund restores its 5 daily → 5/13 again.
	res2, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 5})
	if err != nil {
		t.Fatalf("reserve2: %v", err)
	}
	if _, err := db.RefundReservation(ctx, res2.TxID, 1, "full", 0); err != nil {
		t.Fatalf("full refund: %v", err)
	}
	p, _ = db.GetProfile(ctx, jid)
	if p.DailyCredits != 5 || p.Credits != 13 {
		t.Fatalf("after full refund: daily=%d credits=%d, want 5/13", p.DailyCredits, p.Credits)
	}
	if err := db.CommitReservation(ctx, res2.TxID, 0); !errors.Is(err, ErrReservationFinalized) {
		t.Fatalf("commit after refund: want ErrReservationFinalized, got %v", err)
	}
}

func TestInsufficientCreditsRejected(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "poor@s.whatsapp.net"
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 100}); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("want ErrInsufficientCredits, got %v", err)
	}
	// The denied reserve must leave zero side effects: no profile row, no tx.
	if _, err := db.GetProfile(ctx, jid); !errors.Is(err, ErrNotFound) {
		t.Fatalf("denied reserve created a profile row: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("denied reserve wrote ledger rows: %d err=%v", n, err)
	}
	// A real profile with exact balance can still afford cost 1 on the edge.
	if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDailyCredits(ctx, jid, 1, wibWindow(nowMillis()).Key); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1}); err != nil {
		t.Fatalf("edge reserve should pass: %v", err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1}); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("second edge reserve must be denied, got %v", err)
	}
}

func TestDailyWindowRolloverResets(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "window@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
		t.Fatal(err)
	}
	// Pretend the last reserve happened in yesterday's morning window.
	staleKey := "2026-11-10:00"
	if err := db.SetDailyCredits(ctx, jid, 0, staleKey); err != nil {
		t.Fatal(err)
	}

	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 3, NowMS: time.Now().UnixMilli()})
	if err != nil {
		t.Fatalf("reserve after rollover: %v", err)
	}
	p, _ := db.GetProfile(ctx, jid)
	want := planLimits["free"] - 3
	if p.DailyCredits != want {
		t.Fatalf("daily=%d, want %d (reset to plan limit then deducted)", p.DailyCredits, want)
	}
	if p.DailyWindowKey == staleKey {
		t.Fatalf("window key not rolled over: %s", p.DailyWindowKey)
	}
	_ = res
}

func TestStaleReservationExpiryRestoresBuckets(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "expiry@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
		t.Fatal(err)
	}
	// Fully virtual timeline anchored to the current 12h WIB window so the
	// test is independent of wall-clock time of day.
	w := wibWindow(nowMillis())
	base := w.StartMS + time.Hour.Milliseconds()          // 1h into the window
	far := w.StartMS + int64(11*time.Hour.Milliseconds()) // same window, past the 30m TTL
	if err := db.SetDailyCredits(ctx, jid, 20, w.Key); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, jid, 7); err != nil {
		t.Fatal(err)
	}

	res, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 11, NowMS: base})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	p, _ := db.GetProfile(ctx, jid)
	if p.DailyCredits != 9 || p.Credits != 7 {
		t.Fatalf("after reserve: daily=%d credits=%d, want 9/7", p.DailyCredits, p.Credits)
	}
	// A second reservation, also destined to expire.
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1, NowMS: base}); err != nil {
		t.Fatalf("second reserve: %v", err)
	}
	// Far into the same window: both reservations are stale; the sweep inside
	// ReserveCredits must restore daily_used (created in this window) and
	// balance_used, then deduct the new cost.
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1, NowMS: far}); err != nil {
		t.Fatalf("reserve after expiry: %v", err)
	}
	p, _ = db.GetProfile(ctx, jid)
	// daily: 20 -11 -1 → 8; sweep restores 11+1 → 20; new reserve -1 → 19.
	if p.DailyCredits != 19 {
		t.Fatalf("daily after expiry sweep: %d, want 19", p.DailyCredits)
	}
	if p.Credits != 7 {
		t.Fatalf("permanent bucket must be untouched by same-window expiry: %d", p.Credits)
	}
	tx, _ := db.GetTransaction(ctx, res.TxID)
	if tx.Status != "expired" {
		t.Fatalf("tx status: %s, want expired", tx.Status)
	}

	// Global sweep returns a count and is idempotent.
	n, err := db.ExpireStaleReservations(ctx, far+1)
	if err != nil {
		t.Fatalf("global sweep: %v", err)
	}
	if n != 0 {
		t.Fatalf("second sweep expired %d rows, want 0 (idempotent)", n)
	}
}

func TestExpireStaleReservationsGlobal(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	// Anchor deterministically inside a single 12h WIB window (13:00 WIB -> 13:31 WIB)
	// so real wall-clock crossings near 00:00/12:00 WIB never make this test time-of-day flaky.
	baseNow := time.Date(2026, 11, 11, 6, 0, 0, 0, time.UTC).UnixMilli() // 13:00 WIB
	futureSameWindow := baseNow + 31*60*1000                             // 13:31 WIB
	for _, jid := range []string{"a@s.whatsapp.net", "b@s.whatsapp.net"} {
		if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 2, NowMS: baseNow}); err != nil {
			t.Fatalf("reserve %s: %v", jid, err)
		}
	}
	n, err := db.ExpireStaleReservations(ctx, futureSameWindow)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if n != 2 {
		t.Fatalf("expired %d, want 2", n)
	}
	for _, jid := range []string{"a@s.whatsapp.net", "b@s.whatsapp.net"} {
		p, _ := db.GetProfile(ctx, jid)
		if p.DailyCredits != planLimits["free"] {
			t.Fatalf("%s daily=%d, want full reset restore", jid, p.DailyCredits)
		}
	}

	// Cross-window case (11:40 WIB -> 12:11 WIB): stale daily_used from the prior
	// window must NOT inflate the new window, while permanent balance_used IS restored.
	crossStart := time.Date(2026, 11, 11, 4, 40, 0, 0, time.UTC).UnixMilli() // 11:40 WIB
	crossSweep := crossStart + 31*60*1000                                    // 12:11 WIB
	if _, err := db.GetOrCreateProfile(ctx, "c@s.whatsapp.net", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, "c@s.whatsapp.net", 10); err != nil {
		t.Fatalf("seed permanent credits: %v", err)
	}
	if _, err := db.ReserveCredits(ctx, ReserveRequest{JID: "c@s.whatsapp.net", Cost: 45, NowMS: crossStart}); err != nil {
		t.Fatalf("reserve cross-window: %v", err)
	}
	if n, err := db.ExpireStaleReservations(ctx, crossSweep); err != nil || n != 1 {
		t.Fatalf("cross-window sweep n=%d err=%v", n, err)
	}
	pc, _ := db.GetProfile(ctx, "c@s.whatsapp.net")
	if pc.DailyCredits != 0 || pc.Credits != 10 {
		t.Fatalf("cross-window restore got daily=%d credits=%d, want daily=0 credits=10", pc.DailyCredits, pc.Credits)
	}
}

func TestConcurrentReservesExactlyTenSucceed(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "race@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
		t.Fatal(err)
	}
	// Exact balance for exactly 10 reservations of cost 1.
	if err := db.SetDailyCredits(ctx, jid, 10, wibWindow(nowMillis()).Key); err != nil {
		t.Fatal(err)
	}

	const goroutines = 20
	var wg sync.WaitGroup
	type result struct {
		allowed bool
		err     error
	}
	results := make(chan result, goroutines)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := db.ReserveCredits(ctx, ReserveRequest{JID: jid, Cost: 1})
			results <- result{allowed: err == nil, err: err}
		}()
	}
	wg.Wait()
	close(results)

	allowed, denied := 0, 0
	for r := range results {
		if r.allowed {
			allowed++
			continue
		}
		if !errors.Is(r.err, ErrInsufficientCredits) {
			t.Fatalf("unexpected error: %v", r.err)
		}
		denied++
	}
	if allowed != 10 || denied != 10 {
		t.Fatalf("allowed=%d denied=%d, want 10/10", allowed, denied)
	}
	p, _ := db.GetProfile(ctx, jid)
	if p.DailyCredits != 0 || p.Credits != 0 {
		t.Fatalf("final balances: daily=%d credits=%d, want 0/0", p.DailyCredits, p.Credits)
	}
}

func TestForgetChatKeepsProfiles(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	gjid := "12345-67890@g.us"
	member := "6281234567890@s.whatsapp.net"

	if _, err := db.GetOrCreateProfile(ctx, member, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertGroupSettings(ctx, GroupSettings{GroupJID: gjid, WelcomeEnabled: true, AntilinkMode: "delete"}); err != nil {
		t.Fatal(err)
	}
	if err := db.FlushGroupMemberStats(ctx, []GroupMemberStat{{GroupJID: gjid, MemberJID: member, MsgCount: 3, LastSeenAt: nowMillis()}}); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendAIMessage(ctx, gjid, member, "user", "hello", 5); err != nil {
		t.Fatal(err)
	}

	if err := db.ForgetChat(ctx, gjid); err != nil {
		t.Fatalf("forget chat: %v", err)
	}
	if _, err := db.GetGroupSettings(ctx, gjid); !errors.Is(err, ErrNotFound) {
		t.Fatalf("settings should be gone, got %v", err)
	}
	msgs, err := db.ListAIMessages(ctx, gjid, 0)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("ai messages should be gone: %v %d", err, len(msgs))
	}
	var stats int
	if err := db.QueryRow(`SELECT COUNT(*) FROM group_member_stats WHERE group_jid = ?`, gjid).Scan(&stats); err != nil || stats != 0 {
		t.Fatalf("member stats should be gone: %v %d", err, stats)
	}
	// Profile untouched.
	if _, err := db.GetProfile(ctx, member); err != nil {
		t.Fatalf("profile must survive ForgetChat: %v", err)
	}
}

func TestRateLimitWindow(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	key := "cmd:sticker:628999@s.whatsapp.net"
	now := time.Now().UnixMilli()

	for i := 0; i < 3; i++ {
		allowed, remaining, retry, err := db.CheckAndIncrementRateLimit(ctx, key, 3, 60_000, now)
		if err != nil || !allowed || remaining != 2-i || retry != 0 {
			t.Fatalf("call %d: allowed=%v remaining=%d retry=%d err=%v", i, allowed, remaining, retry, err)
		}
	}
	allowed, remaining, retryAfter, err := db.CheckAndIncrementRateLimit(ctx, key, 3, 60_000, now)
	if err != nil {
		t.Fatal(err)
	}
	if allowed || remaining != 0 || retryAfter <= 0 || retryAfter > 60_000 {
		t.Fatalf("4th call: allowed=%v remaining=%d retryAfter=%d", allowed, remaining, retryAfter)
	}

	// Window rollover resets.
	allowed, _, _, err = db.CheckAndIncrementRateLimit(ctx, key, 3, 60_000, now+61_000)
	if err != nil || !allowed {
		t.Fatalf("after rollover: allowed=%v err=%v", allowed, err)
	}
}

func TestAIConversationsAndCompaction(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	chat := "ai_628123@s.whatsapp.net"
	for i := 0; i < 3; i++ {
		if err := db.AppendAIMessage(ctx, chat, "628123@s.whatsapp.net", "user", fmt.Sprintf("msg %d", i), 10); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	msgs, err := db.ListAIMessages(ctx, chat, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].Content != "msg 1" || msgs[1].Content != "msg 2" {
		t.Fatalf("latest-2 window wrong: %+v", msgs)
	}
	_, tokens, err := db.GetAIChatState(ctx, chat)
	if err != nil || tokens != 30 {
		t.Fatalf("state tokens: %d err=%v", tokens, err)
	}

	retained := []AIMessage{{Role: "user", Content: "kept", TokenEst: 4}}
	if err := db.ReplaceCompactedHistory(ctx, chat, "summary of 3 msgs", retained); err != nil {
		t.Fatalf("compaction: %v", err)
	}
	msgs, _ = db.ListAIMessages(ctx, chat, 0)
	if len(msgs) != 1 || msgs[0].Content != "kept" {
		t.Fatalf("after compaction: %+v", msgs)
	}
	summary, tokens, _ := db.GetAIChatState(ctx, chat)
	if summary != "summary of 3 msgs" || tokens != 4 {
		t.Fatalf("state after compaction: %q %d", summary, tokens)
	}

	if err := db.ResetAIChat(ctx, chat); err != nil {
		t.Fatal(err)
	}
	msgs, _ = db.ListAIMessages(ctx, chat, 0)
	summary, tokens, _ = db.GetAIChatState(ctx, chat)
	if len(msgs) != 0 || summary != "" || tokens != 0 {
		t.Fatalf("reset left rows behind")
	}
}

func TestGroupSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	gjid := "98765-12345@g.us"
	if _, err := db.GetGroupSettings(ctx, gjid); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	want := GroupSettings{
		GroupJID: gjid, WelcomeEnabled: true, AntilinkMode: "kick",
		AntibotEnabled: true, AntitoxicEnabled: true,
		WelcomeText: "hi", LeaveText: "bye", BannedCmdsJSON: `["x"]`, EphemeralKnown: true,
	}
	if err := db.UpsertGroupSettings(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetGroupSettings(ctx, gjid)
	if err != nil {
		t.Fatal(err)
	}
	got.UpdatedAt = 0 // store-stamped
	want.UpdatedAt = 0
	if got != want {
		t.Fatalf("round trip: %+v vs %+v", got, want)
	}
	// Upsert overwrites, no second row.
	want.WelcomeEnabled = false
	if err := db.UpsertGroupSettings(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, _ = db.GetGroupSettings(ctx, gjid)
	if got.WelcomeEnabled {
		t.Fatal("update did not persist")
	}
	var rows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM group_settings`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("rows=%d err=%v", rows, err)
	}
}

func TestWhatsmeowContainerSmoke(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	container, err := OpenWhatsmeowContainer(ctx, filepath.Join(dir, "wa.sqlite"), nil)
	if err != nil {
		t.Fatalf("open whatsmeow container: %v", err)
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		t.Fatalf("GetFirstDevice: %v", err)
	}
	if device == nil {
		t.Fatal("GetFirstDevice returned nil device")
	}
	if err := container.Close(); err != nil {
		t.Fatalf("container close: %v", err)
	}

	// The split topology end to end: app data + whatsmeow in one Open call.
	db, err := Open(ctx, Options{
		AppDataPath:   filepath.Join(dir, "app-data.sqlite"),
		WhatsmeowPath: filepath.Join(dir, "wa2.sqlite"),
	})
	if err != nil {
		t.Fatalf("split-topology open: %v", err)
	}
	defer db.Close()
	if db.Whatsmeow() == nil {
		t.Fatal("whatsmeow container not exposed")
	}
	if _, err := db.Whatsmeow().GetFirstDevice(ctx); err != nil {
		t.Fatalf("GetFirstDevice on split topology: %v", err)
	}
	if err := db.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
}
