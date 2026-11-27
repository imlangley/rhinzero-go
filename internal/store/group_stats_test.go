// group_stats_test.go — migration 7→8 and the group_member_stats counters.
package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMigrationEightAddsMemberCountersAndKeepsRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app-data.sqlite")

	// Build a version-7 database exactly as the previous binary left it.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open seed db: %v", err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := raw.Exec(q, args...); err != nil {
			t.Fatalf("seed exec %q: %v", q, err)
		}
	}
	exec(`CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`)
	for _, m := range migrations {
		if m.version > 7 {
			break
		}
		exec(m.sql)
		exec(`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
			m.version, m.name, upgradeTS)
	}
	exec(`INSERT INTO group_member_stats (group_jid, member_jid, msg_count, last_seen_at)
		VALUES (?, ?, ?, ?)`, upgradeGroup, upgradePNJID, 42, upgradeTS)
	if err := raw.Close(); err != nil {
		t.Fatalf("close seed db: %v", err)
	}

	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("open upgraded db: %v", err)
	}
	var msg int64
	var commands, stickers int64
	if err := db.QueryRowContext(ctx,
		`SELECT msg_count, commands, stickers FROM group_member_stats WHERE group_jid = ? AND member_jid = ?`,
		upgradeGroup, upgradePNJID).Scan(&msg, &commands, &stickers); err != nil {
		t.Fatalf("read upgraded row: %v", err)
	}
	if msg != 42 || commands != 0 || stickers != 0 {
		t.Fatalf("row after upgrade = msg %d commands %d stickers %d, want 42/0/0",
			msg, commands, stickers)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close upgraded db: %v", err)
	}

	// Reopen: migration 8 is recorded once and the counters are untouched.
	db, err = Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("reopen upgraded db: %v", err)
	}
	defer db.Close()
	var rows int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_migrations WHERE version = 8`).Scan(&rows); err != nil {
		t.Fatalf("read migration-8 ledger: %v", err)
	}
	if rows != 1 {
		t.Fatalf("migration-8 ledger rows after reopen = %d, want 1", rows)
	}
	if err := db.QueryRowContext(ctx,
		`SELECT msg_count, commands, stickers FROM group_member_stats WHERE group_jid = ? AND member_jid = ?`,
		upgradeGroup, upgradePNJID).Scan(&msg, &commands, &stickers); err != nil {
		t.Fatalf("re-read upgraded row: %v", err)
	}
	if msg != 42 || commands != 0 || stickers != 0 {
		t.Fatalf("row after reopen = msg %d commands %d stickers %d, want 42/0/0",
			msg, commands, stickers)
	}
}

func TestFlushGroupMemberStatsKeepsCommandsAndStickers(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app-data.sqlite")
	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	stat := GroupMemberStat{GroupJID: upgradeGroup, MemberJID: upgradePNJID,
		MsgCount: 3, Commands: 2, Stickers: 1, LastSeenAt: upgradeTS}
	if err := db.FlushGroupMemberStats(ctx, []GroupMemberStat{stat}); err != nil {
		t.Fatalf("first flush: %v", err)
	}
	stat.MsgCount, stat.Commands, stat.Stickers = 1, 4, 5
	if err := db.FlushGroupMemberStats(ctx, []GroupMemberStat{stat}); err != nil {
		t.Fatalf("second flush: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	db, err = Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db.Close()
	var msg, commands, stickers int64
	if err := db.QueryRowContext(ctx,
		`SELECT msg_count, commands, stickers FROM group_member_stats WHERE group_jid = ? AND member_jid = ?`,
		upgradeGroup, upgradePNJID).Scan(&msg, &commands, &stickers); err != nil {
		t.Fatalf("read counters: %v", err)
	}
	if msg != 4 || commands != 6 || stickers != 6 {
		t.Fatalf("counters = msg %d commands %d stickers %d, want 4/6/6",
			msg, commands, stickers)
	}
}
