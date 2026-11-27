// group_features_repo_test.go — migration version, unknown-key preservation,
// warning window/kick, schedule due/advance, AFK round-trip.
package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(context.Background(), Options{AppDataPath: filepath.Join(t.TempDir(), "app.sqlite")})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// TestMigrationLedgerAppliesThroughLatest proves the additive ledger is
// contiguous: opening a fresh DB applies every migration exactly once and the
// recorded version set is exactly 1..latest. It derives "latest" from the
// migration list (not a hardcoded number) so the custom lane's later migration
// cannot silently break it, and it pins the version-3 group tables/columns and
// the AFK-tag table so later edits cannot quietly drop that coverage.
func TestMigrationLedgerAppliesThroughLatest(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	latest := migrations[len(migrations)-1].version
	var maxV int
	if err := db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&maxV); err != nil {
		t.Fatalf("read version: %v", err)
	}
	if maxV != latest {
		t.Fatalf("schema version = %d, want latest migration %d", maxV, latest)
	}

	// Contiguous ledger: every version from 1..latest is recorded exactly once.
	rows, err := db.QueryContext(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	defer rows.Close()
	var got []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("scan version: %v", err)
		}
		got = append(got, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ledger: %v", err)
	}
	if len(got) != latest {
		t.Fatalf("applied versions = %v, want 1..%d", got, latest)
	}
	for i, v := range got {
		if v != i+1 {
			t.Fatalf("applied versions = %v, want contiguous 1..%d", got, latest)
		}
	}

	// Every migration's table must exist (no version silently skipped its DDL).
	for _, tbl := range []string{
		"user_profiles", "credit_transactions",
		"group_warnings", "group_schedules", "group_afk", "group_afk_tags",
	} {
		var n int
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM `+tbl).Scan(&n); err != nil {
			t.Fatalf("table %s missing: %v", tbl, err)
		}
	}

	// Version-3 group tables keep their declared columns (v3 coverage, pinned).
	for _, tc := range []struct {
		table string
		cols  []string
	}{
		{"group_warnings", []string{"group_jid", "sender_jid", "warn_type", "count", "reset_at", "updated_at"}},
		{"group_schedules", []string{"schedule_id", "group_jid", "message", "action", "kind", "time_hhmm", "days_json", "time_zone", "next_run_at", "status", "attempts", "claimed_at", "last_error", "created_at", "updated_at"}},
		{"group_afk", []string{"sender_jid", "reason", "since_at"}},
		// v3 also ALTERed the v1 group_settings table.
		{"group_settings", []string{"group_jid", "welcome_enabled", "antilink_mode", "features_json", "updated_at"}},
	} {
		present := tableColumns(t, db, tc.table)
		for _, col := range tc.cols {
			if !present[col] {
				t.Fatalf("table %s missing column %q (has %v)", tc.table, col, present)
			}
		}
	}
}

// tableColumns returns the column-name set of a table via table_info.
func tableColumns(t *testing.T, db *DB, table string) map[string]bool {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `PRAGMA table_info(`+table+`)`)
	if err != nil {
		t.Fatalf("table_info %s: %v", table, err)
	}
	defer rows.Close()
	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid     int
			name    string
			ctype   string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info %s: %v", table, err)
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate table_info %s: %v", table, err)
	}
	return cols
}

// TestGroupFeaturesFlipPersists proves a typed feature flip round-trips.
func TestGroupFeaturesFlipPersists(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	gid := "120363000000000000@g.us"
	if err := db.SetGroupFeature(ctx, gid, func(f *GroupFeatures) { f.Antitoxic = true }); err != nil {
		t.Fatalf("set feature: %v", err)
	}
	if err := db.SetGroupFeature(ctx, gid, func(f *GroupFeatures) { f.Mute = true }); err != nil {
		t.Fatalf("second set: %v", err)
	}
	got, err := db.GetGroupFeatures(ctx, gid)
	if err != nil {
		t.Fatalf("get features: %v", err)
	}
	if !got.Antitoxic || !got.Mute {
		t.Fatalf("features = %+v, want both true", got)
	}
}

// TestGroupFeaturesUnknownKeySurvives plants an unknown key via raw SQL, flips a
// typed feature, and asserts the unknown key (and other typed keys) survive.
func TestGroupFeaturesUnknownKeySurvives(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	gid := "120363111111111111@g.us"
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO group_settings (group_jid, features_json, updated_at) VALUES (?, ?, 0)`,
			gid, `{"antitoxic":true,"future_flag":"keepme","nested":{"a":1}}`)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := db.SetGroupFeature(ctx, gid, func(f *GroupFeatures) { f.Mute = true }); err != nil {
		t.Fatalf("set feature: %v", err)
	}
	var raw string
	if err := db.QueryRowContext(ctx,
		`SELECT features_json FROM group_settings WHERE group_jid = ?`, gid).Scan(&raw); err != nil {
		t.Fatalf("read raw: %v", err)
	}
	for _, want := range []string{`"future_flag":"keepme"`, `"mute":true`, `"antitoxic":true`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("features_json lost %s: %s", want, raw)
		}
	}
}

func TestGroupFeaturesCorruptDocumentIsPreserved(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	const gid = "120363111111111112@g.us"
	for _, raw := range []string{`{"future_flag":`, `{"mute":"invalid","future_flag":"keep"}`, `[]`} {
		if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO group_settings (group_jid, features_json, updated_at)
				VALUES (?, ?, 0) ON CONFLICT(group_jid) DO UPDATE SET features_json = excluded.features_json`, gid, raw)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.GetGroupFeatures(ctx, gid); err == nil {
			t.Fatalf("corrupt document read as valid: %s", raw)
		}
		called := false
		if err := db.SetGroupFeature(ctx, gid, func(f *GroupFeatures) { called = true; f.Mute = true }); err == nil || called {
			t.Fatalf("corrupt document accepted for mutation: err=%v called=%v", err, called)
		}
		var got string
		if err := db.QueryRowContext(ctx, `SELECT features_json FROM group_settings WHERE group_jid = ?`, gid).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != raw {
			t.Fatalf("corrupt document overwritten: %s", got)
		}
	}
}

// TestSetGroupFeatureDoesNotWipeScalars proves the legacy scalar columns are
// untouched by a features write.
func TestSetGroupFeatureDoesNotWipeScalars(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	gid := "120363444444444444@g.us"
	if err := db.UpsertGroupSettings(ctx, GroupSettings{
		GroupJID: gid, AntilinkMode: "kick", WelcomeText: "hi",
	}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	if err := db.SetGroupFeature(ctx, gid, func(f *GroupFeatures) { f.Mute = true }); err != nil {
		t.Fatalf("set feature: %v", err)
	}
	g, err := db.GetGroupSettings(ctx, gid)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if g.AntilinkMode != "kick" || g.WelcomeText != "hi" {
		t.Fatalf("scalars wiped: %+v", g)
	}
}

// TestWarnUpsertWindowAndKick proves the 24h window and max→kick (v1 warnGc).
func TestWarnUpsertWindowAndKick(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	gid, uid := "120363222222222222@g.us", "628111111111@s.whatsapp.net"
	now := int64(1_000_000_000_000)
	for i := 1; i <= 3; i++ {
		v, err := db.WarnUpsert(ctx, gid, uid, "antibot", 3, now)
		if err != nil {
			t.Fatalf("warn %d: %v", i, err)
		}
		if v.Kick || v.Count != i {
			t.Fatalf("warn %d = %+v, want no kick count %d", i, v, i)
		}
	}
	v, err := db.WarnUpsert(ctx, gid, uid, "antibot", 3, now)
	if err != nil || !v.Kick {
		t.Fatalf("4th warn = %+v err=%v, want kick", v, err)
	}
	v, err = db.WarnUpsert(ctx, gid, uid, "antibot", 3, now)
	if err != nil || v.Kick || v.Count != 1 {
		t.Fatalf("post-kick warn = %+v err=%v, want count 1", v, err)
	}
	if v, err := db.WarnUpsert(ctx, gid, uid, "antibot", 3, now+WarnResetAfterMS+1); err != nil || v.Count != 1 {
		t.Fatalf("window reset = %+v err=%v, want count 1", v, err)
	}
}

// TestScheduleDueAdvanceDelete proves due pickup, advance, and delete-by-time.
func TestScheduleDueAdvanceDelete(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	gid := "120363333333333333@g.us"
	s := GroupSchedule{
		ScheduleID: "sch_1", GroupJID: gid, Message: "hai", Action: "close",
		Kind: "daily", TimeHHMM: "22:00", DaysJSON: "[]", TimeZone: "Asia/Jakarta",
		NextRunAt: 500, Status: "pending",
	}
	if err := db.UpsertGroupSchedule(ctx, s); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if due, err := db.DueGroupSchedules(ctx, 1000, 10); err != nil || len(due) != 1 {
		t.Fatalf("due = %d err=%v, want 1", len(due), err)
	}
	if err := db.AdvanceGroupSchedule(ctx, "sch_1", 9999, false); err != nil {
		t.Fatalf("advance: %v", err)
	}
	if due, _ := db.DueGroupSchedules(ctx, 1000, 10); len(due) != 0 {
		t.Fatalf("advanced schedule still due")
	}
	if n, err := db.DeleteGroupScheduleByTime(ctx, gid, "22:00"); err != nil || n != 1 {
		t.Fatalf("delete = %d err=%v, want 1", n, err)
	}
}

// TestAFKRoundTrip proves set → clear returns the elapsed duration.
func TestAFKRoundTrip(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	uid := "628111222333@s.whatsapp.net"
	if err := db.SetAFK(ctx, uid, "tidur", 1000); err != nil {
		t.Fatalf("set afk: %v", err)
	}
	if e, ok, err := db.GetAFK(ctx, uid); err != nil || !ok || e.Reason != "tidur" {
		t.Fatalf("get afk = %+v ok=%v err=%v", e, ok, err)
	}
	if elapsed, was, err := db.ClearAFK(ctx, uid, 6000); err != nil || !was || elapsed != 5000 {
		t.Fatalf("clear afk elapsed=%d was=%v err=%v, want 5000/true", elapsed, was, err)
	}
	if _, was, _ := db.ClearAFK(ctx, uid, 7000); was {
		t.Fatalf("second clear reported wasAFK")
	}
}

// TestAFKTagCounter proves the bounded (target,tagger) counter increments and
// resets (v1 interactive.js tagAfk.taggedBy).
func TestAFKTagCounter(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	target := "628222222222@s.whatsapp.net"
	tagger := "628111111111@s.whatsapp.net"
	for want := 1; want <= 3; want++ {
		got, err := db.IncrementAFKTag(ctx, target, tagger, int64(want)*1000)
		if err != nil || got != want {
			t.Fatalf("increment = %d err=%v, want %d", got, err, want)
		}
	}
	// A different tagger has an independent counter.
	if got, _ := db.IncrementAFKTag(ctx, target, "628333333333@s.whatsapp.net", 9000); got != 1 {
		t.Fatalf("independent tagger = %d, want 1", got)
	}
	if err := db.ClearAFKTag(ctx, target, tagger); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if got, _ := db.IncrementAFKTag(ctx, target, tagger, 10000); got != 1 {
		t.Fatalf("counter after clear = %d, want 1", got)
	}
}
