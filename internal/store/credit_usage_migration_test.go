package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// openV11Database builds a REAL v11 app-data DB by applying the shipped
// migrations up to version 11, then seeds rows with seed. It is deliberately
// not "open latest and stamp an old version": the upgrade path must run the
// actual v12 DDL/backfill against the real v11 shape.
func openV11Database(t *testing.T, seed func(*sql.DB)) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app-data.sqlite")
	raw, err := sql.Open("sqlite", path+"?"+dsnPragmas)
	if err != nil {
		t.Fatalf("open v11 raw: %v", err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)

	if _, err := raw.Exec(`CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, m := range migrations {
		if m.version > 11 {
			break
		}
		if _, err := raw.Exec(m.sql); err != nil {
			t.Fatalf("apply v%d sql: %v", m.version, err)
		}
		if _, err := raw.Exec(`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, 0)`,
			m.version, m.name); err != nil {
			t.Fatalf("record v%d: %v", m.version, err)
		}
	}
	if seed != nil {
		seed(raw)
	}
	return path
}

func countMigrationRows(t *testing.T, db *DB, version int) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version).Scan(&n); err != nil {
		t.Fatalf("count migration v%d: %v", version, err)
	}
	return n
}

// TestMigrationV12BackfillsPeriodCreditUsed proves the additive upgrade:
// current-window rows get the exact old-window debt (base + stored tier bonus −
// old mirror), stale/ambiguous rows get 0, the XP-derived bonus is NOT applied
// (the old allowance never used it), daily_credits and the ledger are untouched,
// and re-opening applies v12 exactly once.
func TestMigrationV12BackfillsPeriodCreditUsed(t *testing.T) {
	ctx := context.Background()
	currentKey := wibWindow(time.Now().UnixMilli()).Key
	const staleKey = "2000-01-01:00"

	path := openV11Database(t, func(raw *sql.DB) {
		insert := `INSERT INTO user_profiles
			(jid, plan, credits, daily_credits, daily_window_key, xp, affinity_override, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0)`
		rows := []struct {
			jid      string
			plan     string
			credits  int64
			daily    int64
			key      string
			xp       int64
			override any
		}{
			{"m-a@s.whatsapp.net", "free", 0, 25, currentKey, 0, nil},           // used 15
			{"m-b@s.whatsapp.net", "free", 0, 40, currentKey, 420, nil},         // used 0: no XP bonus at migration
			{"m-c@s.whatsapp.net", "plus", 0, 570, currentKey, 0, "homie"},      // 705-570 = 135
			{"m-d@s.whatsapp.net", "free", 0, 3, staleKey, 0, nil},              // stale → 0
			{"m-e@s.whatsapp.net", "free", 0, 45, currentKey, 0, nil},           // mirror > allowance → 0
			{"m-f@s.whatsapp.net", "free", 9, 25, currentKey, 0, "inseparable"}, // 60-25 = 35, topup kept
		}
		for _, r := range rows {
			if _, err := raw.Exec(insert, r.jid, r.plan, r.credits, r.daily, r.key, r.xp, r.override); err != nil {
				t.Fatalf("seed %s: %v", r.jid, err)
			}
		}
		if _, err := raw.Exec(`INSERT INTO credit_transactions
			(tx_id, jid, command, cost, daily_used, balance_used, status, reason, created_at, updated_at, expires_at)
			VALUES ('tx_seed', 'm-a@s.whatsapp.net', 't', 5, 5, 0, 'committed', '', 1, 1, 0)`); err != nil {
			t.Fatalf("seed ledger: %v", err)
		}
	})

	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("open v12: %v", err)
	}
	if wibWindow(nowMillis()).Key != currentKey {
		_ = db.Close()
		t.Skip("crossed a WIB credit window boundary during the migration test")
	}

	wantUsed := map[string]int64{
		"m-a@s.whatsapp.net": 15,
		"m-b@s.whatsapp.net": 0,
		"m-c@s.whatsapp.net": 135,
		"m-d@s.whatsapp.net": 0,
		"m-e@s.whatsapp.net": 0,
		"m-f@s.whatsapp.net": 35,
	}
	wantDaily := map[string]int64{
		"m-a@s.whatsapp.net": 25, "m-b@s.whatsapp.net": 40, "m-c@s.whatsapp.net": 570,
		"m-d@s.whatsapp.net": 3, "m-e@s.whatsapp.net": 45, "m-f@s.whatsapp.net": 25,
	}
	for jid, used := range wantUsed {
		p := mustProfile(t, db, jid)
		if p.PeriodCreditUsed != used {
			t.Errorf("%s used = %d, want %d", jid, p.PeriodCreditUsed, used)
		}
		if p.DailyCredits != wantDaily[jid] {
			t.Errorf("%s daily mirror = %d, want %d (migration must not rewrite it)", jid, p.DailyCredits, wantDaily[jid])
		}
	}
	if p := mustProfile(t, db, "m-f@s.whatsapp.net"); p.Credits != 9 {
		t.Errorf("topup = %d, want 9", p.Credits)
	}

	ledger, err := db.GetTransaction(ctx, "tx_seed")
	if err != nil || ledger.Cost != 5 || ledger.DailyUsed != 5 || ledger.Status != "committed" {
		t.Fatalf("ledger rewritten by migration: %+v, %v", ledger, err)
	}

	var version int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("schema version = %d, %v; want %d", version, err, len(migrations))
	}
	if n := countMigrationRows(t, db, 12); n != 1 {
		t.Fatalf("v12 rows = %d, want exactly 1", n)
	}

	// Negative usage is rejected by the column contract.
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE user_profiles SET period_credit_used = -1 WHERE jid = 'm-a@s.whatsapp.net'`)
		return err
	}); err == nil {
		t.Fatal("negative period_credit_used accepted, want constraint error")
	}

	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	db2, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	if n := countMigrationRows(t, db2, 12); n != 1 {
		t.Fatalf("v12 rows after reopen = %d, want 1 (idempotent)", n)
	}
	if p := mustProfile(t, db2, "m-a@s.whatsapp.net"); p.PeriodCreditUsed != 15 {
		t.Fatalf("reopen changed used: %d, want 15", p.PeriodCreditUsed)
	}
}

// TestMigrationV12RollbackLeavesV11 forces the backfill UPDATE to fail and
// proves the whole pending migration (DDL + bookkeeping + backfill) rolls back:
// the schema stays v11, no column appears, and every row/ledger entry is
// untouched. A clean reopen then applies v12 exactly once.
func TestMigrationV12RollbackLeavesV11(t *testing.T) {
	ctx := context.Background()
	currentKey := wibWindow(time.Now().UnixMilli()).Key
	path := openV11Database(t, func(raw *sql.DB) {
		if _, err := raw.Exec(`INSERT INTO user_profiles
			(jid, plan, credits, daily_credits, daily_window_key, xp, created_at, updated_at)
			VALUES ('rollback@s.whatsapp.net', 'free', 0, 25, ?, 0, 0, 0)`, currentKey); err != nil {
			t.Fatalf("seed: %v", err)
		}
		if _, err := raw.Exec(`INSERT INTO credit_transactions
			(tx_id, jid, command, cost, daily_used, balance_used, status, reason, created_at, updated_at, expires_at)
			VALUES ('tx_rollback', 'rollback@s.whatsapp.net', 't', 5, 5, 0, 'committed', '', 1, 1, 0)`); err != nil {
			t.Fatalf("seed ledger: %v", err)
		}
		if _, err := raw.Exec(`CREATE TRIGGER fail_backfill BEFORE UPDATE ON user_profiles
			BEGIN SELECT RAISE(ABORT, 'backfill fail'); END`); err != nil {
			t.Fatalf("seed trigger: %v", err)
		}
	})

	if db, err := Open(ctx, Options{AppDataPath: path}); err == nil {
		_ = db.Close()
		t.Fatal("migration succeeded despite failing backfill trigger")
	}

	raw, err := sql.Open("sqlite", path+"?"+dsnPragmas)
	if err != nil {
		t.Fatalf("reopen raw: %v", err)
	}
	defer raw.Close()
	var version int
	if err := raw.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil || version != 11 {
		t.Fatalf("version after failed migration = %d, %v; want 11", version, err)
	}
	var column int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('user_profiles') WHERE name = 'period_credit_used'`).Scan(&column); err != nil || column != 0 {
		t.Fatalf("column survived rollback: %d, %v", column, err)
	}
	var daily int64
	if err := raw.QueryRow(`SELECT daily_credits FROM user_profiles WHERE jid = 'rollback@s.whatsapp.net'`).Scan(&daily); err != nil || daily != 25 {
		t.Fatalf("row changed by failed migration: %d, %v", daily, err)
	}
	var ledger int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE tx_id = 'tx_rollback'`).Scan(&ledger); err != nil || ledger != 1 {
		t.Fatalf("ledger changed by failed migration: %d, %v", ledger, err)
	}
	if _, err := raw.Exec(`DROP TRIGGER fail_backfill`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	_ = raw.Close()

	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("clean reopen: %v", err)
	}
	defer db.Close()
	if wibWindow(nowMillis()).Key != currentKey {
		t.Skip("crossed a WIB credit window boundary during the rollback test")
	}
	if p := mustProfile(t, db, "rollback@s.whatsapp.net"); p.PeriodCreditUsed != 15 {
		t.Fatalf("clean migration used = %d, want 15", p.PeriodCreditUsed)
	}
	if n := countMigrationRows(t, db, 12); n != 1 {
		t.Fatalf("v12 rows after clean reopen = %d, want 1", n)
	}
}

// TestMigrationV12PartialColumnFailsClosed proves a column-without-ledger state
// (which atomic migrations cannot legitimately produce) is refused instead of
// re-backfilled: re-running the old-basis backfill would overwrite real
// canonical debt (55) with a smaller derived value (40). Open must fail closed
// and leave the row's real usage intact.
func TestMigrationV12PartialColumnFailsClosed(t *testing.T) {
	ctx := context.Background()
	currentKey := wibWindow(time.Now().UnixMilli()).Key
	path := openV11Database(t, func(raw *sql.DB) {
		if _, err := raw.Exec(`INSERT INTO user_profiles
			(jid, plan, credits, daily_credits, daily_window_key, xp, affinity_override, created_at, updated_at)
			VALUES ('partial@s.whatsapp.net', 'free', 0, 0, ?, 0, 'stranger', 0, 0)`, currentKey); err != nil {
			t.Fatalf("seed: %v", err)
		}
	})
	// Simulate a half-applied v12: the additive column exists, the ledger row does not.
	raw, err := sql.Open("sqlite", path+"?"+dsnPragmas)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	if _, err := raw.Exec(`ALTER TABLE user_profiles
		ADD COLUMN period_credit_used INTEGER NOT NULL DEFAULT 0 CHECK(period_credit_used >= 0)`); err != nil {
		t.Fatalf("add partial column: %v", err)
	}
	if _, err := raw.Exec(`UPDATE user_profiles SET period_credit_used = 55
		WHERE jid = 'partial@s.whatsapp.net'`); err != nil {
		t.Fatalf("seed canonical usage: %v", err)
	}
	_ = raw.Close()

	if db, err := Open(ctx, Options{AppDataPath: path}); err == nil {
		_ = db.Close()
		t.Fatal("Open accepted a partial v12 schema (period column without v12 ledger row)")
	}

	raw, err = sql.Open("sqlite", path+"?"+dsnPragmas)
	if err != nil {
		t.Fatalf("reopen raw: %v", err)
	}
	defer raw.Close()
	var version int
	if err := raw.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil || version != 11 {
		t.Fatalf("schema version after refused partial = %d, %v; want 11", version, err)
	}
	var used int64
	if err := raw.QueryRow(`SELECT period_credit_used FROM user_profiles WHERE jid = 'partial@s.whatsapp.net'`).Scan(&used); err != nil || used != 55 {
		t.Fatalf("partial usage = %d, %v; want 55 preserved (no re-backfill)", used, err)
	}
}
