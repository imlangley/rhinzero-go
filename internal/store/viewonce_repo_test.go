package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func mustRememberViewOnce(t *testing.T, db *DB, chat, id string, payload []byte, now time.Time) {
	t.Helper()
	if err := db.RememberViewOnce(context.Background(), chat, id, payload, now); err != nil {
		t.Fatalf("remember %s/%s: %v", chat, id, err)
	}
}

func viewOnceRowCount(t *testing.T, db *DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM viewonce_payloads`).Scan(&n); err != nil {
		t.Fatalf("count view-once rows: %v", err)
	}
	return n
}

func TestViewOnceRepositoryReplacesSameStanza(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	now := time.Now()
	mustRememberViewOnce(t, db, "chat@g.us", "VO1", []byte("first"), now)
	mustRememberViewOnce(t, db, "chat@g.us", "VO1", []byte("second"), now.Add(time.Second))

	if n := viewOnceRowCount(t, db); n != 1 {
		t.Fatalf("rows = %d, want replacement to keep one", n)
	}
	got, _, ok, err := db.GetViewOnce(ctx, "chat@g.us", "VO1", now.Add(2*time.Second))
	if err != nil || !ok || string(got) != "second" {
		t.Fatalf("replacement payload = %q ok=%v err=%v, want second", got, ok, err)
	}
}

func TestViewOnceRepositoryExpiresOnReadAndWrite(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	now := time.Now()
	mustRememberViewOnce(t, db, "chat@g.us", "OLD", []byte("old"), now.Add(-ViewOnceTTL-time.Second))

	if _, _, ok, err := db.GetViewOnce(ctx, "chat@g.us", "OLD", now); err != nil || ok {
		t.Fatalf("expired row returned: ok=%v err=%v", ok, err)
	}
	if n := viewOnceRowCount(t, db); n != 0 {
		t.Fatalf("expired row not deleted on access: rows=%d", n)
	}
	mustRememberViewOnce(t, db, "chat@g.us", "NEW", []byte("new"), now)
	if n := viewOnceRowCount(t, db); n != 1 {
		t.Fatalf("rows after prune = %d, want 1", n)
	}
}

func TestViewOnceRepositoryChatIsolation(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	now := time.Now()
	mustRememberViewOnce(t, db, "a@g.us", "VO1", []byte("a"), now)
	mustRememberViewOnce(t, db, "b@g.us", "VO1", []byte("b"), now)

	gotA, _, ok, err := db.GetViewOnce(ctx, "a@g.us", "VO1", now)
	if err != nil || !ok || string(gotA) != "a" {
		t.Fatalf("chat a = %q ok=%v err=%v", gotA, ok, err)
	}
	gotB, _, ok, err := db.GetViewOnce(ctx, "b@g.us", "VO1", now)
	if err != nil || !ok || string(gotB) != "b" {
		t.Fatalf("chat b = %q ok=%v err=%v", gotB, ok, err)
	}
	if _, _, ok, err := db.GetViewOnce(ctx, "c@g.us", "VO1", now); err != nil || ok {
		t.Fatalf("unrelated chat read = ok=%v err=%v", ok, err)
	}
}

func TestViewOnceRepositoryPerChatCap(t *testing.T) {
	db := newTestDB(t)
	now := time.Now()
	for i := 0; i < ViewOnceMaxPerChat+5; i++ {
		mustRememberViewOnce(t, db, "chat@g.us", fmt.Sprintf("VO-%d", i),
			[]byte(fmt.Sprintf("payload-%d", i)), now.Add(time.Duration(i)*time.Millisecond))
	}
	if n := viewOnceRowCount(t, db); n != ViewOnceMaxPerChat {
		t.Fatalf("rows = %d, want %d", n, ViewOnceMaxPerChat)
	}
	if _, _, ok, err := db.GetViewOnce(context.Background(), "chat@g.us", "VO-0", now); err != nil || ok {
		t.Fatalf("oldest row survived cap: ok=%v err=%v", ok, err)
	}
	if _, _, ok, err := db.GetViewOnce(context.Background(), "chat@g.us",
		fmt.Sprintf("VO-%d", ViewOnceMaxPerChat+4), now); err != nil || !ok {
		t.Fatalf("newest row missing after cap: ok=%v err=%v", ok, err)
	}
}

func TestViewOnceRepositoryChatCap(t *testing.T) {
	db := newTestDB(t)
	now := time.Now()
	for i := 0; i < ViewOnceMaxChats+8; i++ {
		mustRememberViewOnce(t, db, fmt.Sprintf("chat-%d@g.us", i), "VO1",
			[]byte("x"), now.Add(time.Duration(i)*time.Millisecond))
	}
	if n := viewOnceRowCount(t, db); n != ViewOnceMaxChats {
		t.Fatalf("rows = %d, want %d", n, ViewOnceMaxChats)
	}
	if _, _, ok, err := db.GetViewOnce(context.Background(), "chat-0@g.us", "VO1", now); err != nil || ok {
		t.Fatalf("oldest chat survived cap: ok=%v err=%v", ok, err)
	}
	if _, _, ok, err := db.GetViewOnce(context.Background(),
		fmt.Sprintf("chat-%d@g.us", ViewOnceMaxChats+7), "VO1", now); err != nil || !ok {
		t.Fatalf("newest chat missing after cap: ok=%v err=%v", ok, err)
	}
}

func TestViewOnceRepositoryTotalBytesCap(t *testing.T) {
	db := newTestDB(t)
	now := time.Now()
	payload := make([]byte, ViewOnceMaxLeafBytes)
	for i := 0; i < 18; i++ {
		mustRememberViewOnce(t, db, fmt.Sprintf("chat-%d@g.us", i), "VO1",
			payload, now.Add(time.Duration(i)*time.Millisecond))
	}
	var total int
	if err := db.QueryRow(`SELECT COALESCE(SUM(size),0) FROM viewonce_payloads`).Scan(&total); err != nil {
		t.Fatalf("sum size: %v", err)
	}
	if total > ViewOnceMaxTotalBytes {
		t.Fatalf("total bytes = %d, want <= %d", total, ViewOnceMaxTotalBytes)
	}
	if _, _, ok, err := db.GetViewOnce(context.Background(), "chat-17@g.us", "VO1", now); err != nil || !ok {
		t.Fatalf("newest payload evicted: ok=%v err=%v", ok, err)
	}
}

func TestViewOnceRepositoryPruneRemovesExpired(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	now := time.Now()
	mustRememberViewOnce(t, db, "chat@g.us", "FRESH", []byte("fresh"), now)
	mustRememberViewOnce(t, db, "chat@g.us", "OLD", []byte("old"), now.Add(-ViewOnceTTL-time.Minute))

	if err := db.PruneViewOnce(ctx, now); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if n := viewOnceRowCount(t, db); n != 1 {
		t.Fatalf("rows after janitor prune = %d, want 1", n)
	}
	if _, _, ok, err := db.GetViewOnce(ctx, "chat@g.us", "OLD", now); err != nil || ok {
		t.Fatalf("expired row survived prune: ok=%v err=%v", ok, err)
	}
	if _, _, ok, err := db.GetViewOnce(ctx, "chat@g.us", "FRESH", now); err != nil || !ok {
		t.Fatalf("fresh row lost in prune: ok=%v err=%v", ok, err)
	}
}

func TestViewOnceConditionalDeletesPreserveReplacement(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	now := time.Now()
	mustRememberViewOnce(t, db, "chat@g.us", "VO1", []byte("fresh"), now)

	if err := db.DeleteExpiredViewOnce(ctx, "chat@g.us", "VO1",
		now.UnixMilli()-ViewOnceTTL.Milliseconds()); err != nil {
		t.Fatalf("delete expired: %v", err)
	}
	if _, _, ok, err := db.GetViewOnce(ctx, "chat@g.us", "VO1", now); err != nil || !ok {
		t.Fatalf("fresh row removed by expiry delete: ok=%v err=%v", ok, err)
	}
	if err := db.DeleteViewOnceVersion(ctx, "chat@g.us", "VO1",
		now.Add(-time.Minute).UnixMilli(), []byte("stale")); err != nil {
		t.Fatalf("delete stale version: %v", err)
	}
	if _, _, ok, err := db.GetViewOnce(ctx, "chat@g.us", "VO1", now); err != nil || !ok {
		t.Fatalf("fresh row removed by stale version delete: ok=%v err=%v", ok, err)
	}
}

func TestViewOnceRepositoryRejectsInvalidPayload(t *testing.T) {
	db := newTestDB(t)
	now := time.Now()
	for name, tc := range map[string]struct {
		chat, id string
		payload  []byte
	}{
		"empty chat":  {"", "VO1", []byte("x")},
		"empty id":    {"chat@g.us", "", []byte("x")},
		"empty bytes": {"chat@g.us", "VO1", nil},
		"oversized":   {"chat@g.us", "VO1", make([]byte, ViewOnceMaxLeafBytes+1)},
	} {
		if err := db.RememberViewOnce(context.Background(), tc.chat, tc.id, tc.payload, now); err != ErrViewOnceInvalid {
			t.Fatalf("%s: err = %v, want ErrViewOnceInvalid", name, err)
		}
	}
	if n := viewOnceRowCount(t, db); n != 0 {
		t.Fatalf("invalid writes stored %d rows", n)
	}
}

// seedSchema10Fixture applies the real migrations 1..10 and records their
// ledger rows, so the upgrade under test is a genuine schema-10 database.
func seedSchema10Fixture(t *testing.T, path string) {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open schema10 seed: %v", err)
	}
	defer raw.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := raw.Exec(q, args...); err != nil {
			t.Fatalf("seed exec %q: %v", q, err)
		}
	}
	exec(`CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`)
	for _, m := range migrations {
		if m.version > 10 {
			break
		}
		exec(m.sql)
		exec(`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?,?,?)`,
			m.version, m.name, upgradeTS)
	}
	exec(`INSERT INTO user_profiles (jid, plan, credits, created_at, updated_at)
		VALUES (?, 'pro', 77, ?, ?)`, upgradePNJID, upgradeTS, upgradeTS)
	exec(`INSERT INTO credit_transactions (tx_id, jid, command, cost, daily_used,
		balance_used, refunded, status, reason, created_at, updated_at, expires_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, "vo-upgrade-tx", upgradePNJID, "ai", 3, 3, 0, 0,
		"committed", "upgrade", upgradeTS, upgradeTS, upgradeTS+900000)
}

func TestViewOnceUpgradeFromSchema10PreservesRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app-data.sqlite")
	seedSchema10Fixture(t, path)

	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("open upgraded db: %v", err)
	}
	defer db.Close()

	var count, maxVersion int
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(version),0) FROM schema_migrations`).
		Scan(&count, &maxVersion); err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	if count != len(migrations) || maxVersion != len(migrations) {
		t.Fatalf("ledger = %d rows up to v%d, want %d up to v%d",
			count, maxVersion, len(migrations), len(migrations))
	}
	var plan string
	var credits int
	if err := db.QueryRow(`SELECT plan, credits FROM user_profiles WHERE jid = ?`, upgradePNJID).
		Scan(&plan, &credits); err != nil || plan != "pro" || credits != 77 {
		t.Fatalf("profile drifted: plan=%q credits=%d err=%v", plan, credits, err)
	}
	var txStatus string
	if err := db.QueryRow(`SELECT status FROM credit_transactions WHERE tx_id = ?`, "vo-upgrade-tx").
		Scan(&txStatus); err != nil || txStatus != "committed" {
		t.Fatalf("credit row drifted: status=%q err=%v", txStatus, err)
	}

	now := time.Now()
	if err := db.RememberViewOnce(ctx, "chat@g.us", "VO1", []byte("after-upgrade"), now); err != nil {
		t.Fatalf("remember after upgrade: %v", err)
	}
	got, _, ok, err := db.GetViewOnce(ctx, "chat@g.us", "VO1", now)
	if err != nil || !ok || string(got) != "after-upgrade" {
		t.Fatalf("view-once read after upgrade = %q ok=%v err=%v", got, ok, err)
	}
}
