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

// TestMigrationVersion3Applied proves migration 3 lands and the schema version
// is exactly 3 with v1/v2 untouched.
func TestMigrationVersion3Applied(t *testing.T) {
	db := openTestDB(t)
	var v int
	if err := db.QueryRowContext(context.Background(),
		`SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&v); err != nil {
		t.Fatalf("read version: %v", err)
	}
	if v != 3 {
		t.Fatalf("schema version = %d, want 3", v)
	}
	for _, tbl := range []string{"group_warnings", "group_schedules", "group_afk"} {
		var n int
		if err := db.QueryRowContext(context.Background(),
			`SELECT COUNT(*) FROM `+tbl).Scan(&n); err != nil {
			t.Fatalf("table %s missing: %v", tbl, err)
		}
	}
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
