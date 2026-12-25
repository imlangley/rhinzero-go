package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

const panelJID = "6281200000001@s.whatsapp.net"

// The previous release must still run on a database this one has migrated.
func TestPanelMigrationKeepsDataAndAllowsRollback(t *testing.T) {
	all := migrations
	t.Cleanup(func() { migrations = all })
	dir := t.TempDir()
	open := func(list []migration) *DB {
		t.Helper()
		migrations = list
		db, err := Open(context.Background(), Options{AppDataPath: filepath.Join(dir, "app.sqlite"), WhatsmeowPath: filepath.Join(dir, "wa.sqlite")})
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	old := all[:17]
	db := open(old)
	if _, err := db.writer.Exec(`INSERT INTO user_profiles (jid, credits, created_at, updated_at) VALUES (?, 40, 1, 1)`, panelJID); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	db = open(all)
	if v, err := db.SchemaVersion(t.Context()); err != nil || v != len(all) {
		t.Fatalf("version = %d, %v", v, err)
	}
	if got, err := db.AddTopupCredit(t.Context(), panelJID, 10, "test"); err != nil || got != 50 {
		t.Fatalf("top up = %d, %v", got, err)
	}
	_ = db.Close()

	db = open(old)
	defer db.Close()
	if err := db.AddCredits(t.Context(), panelJID, 5); err != nil {
		t.Fatal(err)
	}
	if p, err := db.GetProfile(t.Context(), panelJID); err != nil || p.Credits != 55 {
		t.Fatalf("profile after rollback = %+v, %v", p, err)
	}
}

func TestOwnerChangesAreLoggedWithOldAndNewValues(t *testing.T) {
	db := openTestDB(t)
	ctx := WithAuditOrigin(t.Context(), OriginPanel, "req-1")
	if err := db.SetPlan(ctx, panelJID, "pro"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddTopupCredit(ctx, panelJID, 100, "gift"); err != nil {
		t.Fatal(err)
	}
	if got, err := db.DeductTopupCredit(ctx, panelJID, 30, "mistake"); err != nil || got != 70 {
		t.Fatalf("deduct = %d, %v", got, err)
	}
	if _, err := db.DeductTopupCredit(ctx, panelJID, 71, "too much"); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("overdraw: %v", err)
	}
	if err := db.SetGroupFeature(ctx, "1@g.us", func(f *GroupFeatures) { f.Antibot = true }); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupFeature(ctx, "1@g.us", func(f *GroupFeatures) { f.Antibot = true }); err != nil {
		t.Fatal(err)
	}
	list, err := db.ListAudit(ctx, AuditQuery{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"group.features", "user.credit_deduct", "user.credit_add", "user.plan"}
	if len(list) != len(want) {
		t.Fatalf("audit = %+v", list)
	}
	for i, e := range list {
		if e.Action != want[i] || e.Origin != OriginPanel || e.RequestID != "req-1" {
			t.Fatalf("entry %d = %+v", i, e)
		}
	}
	if d := list[1]; d.Before != "100" || d.After != "70 (mistake)" || d.Target != panelJID {
		t.Fatalf("deduction = %+v", d)
	}
}

func TestPrunePanelDataKeepsOpenReservations(t *testing.T) {
	db := openTestDB(t)
	now := time.Now()
	old := now.Add(-AuditRetention - time.Hour).UnixMilli()
	insert := `INSERT INTO credit_transactions (tx_id, jid, command, cost, daily_used, balance_used, status, reason, created_at, updated_at, expires_at)
		VALUES (?, ?, 'x', 1, 1, 0, ?, '', ?, ?, 0)`
	if _, err := db.writer.Exec(`INSERT INTO user_profiles (jid, created_at, updated_at) VALUES (?, 1, 1)`, panelJID); err != nil {
		t.Fatal(err)
	}
	for id, row := range map[string]struct {
		status string
		at     int64
	}{"old": {"committed", old}, "open": {"reserved", old}, "new": {"committed", now.UnixMilli()}} {
		if _, err := db.writer.Exec(insert, id, panelJID, row.status, row.at, row.at); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.PrunePanelData(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE tx_id IN ('open', 'new')`).Scan(&left); err != nil || left != 2 {
		t.Fatalf("kept = %d, %v", left, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&left); err != nil || left != 2 {
		t.Fatalf("total = %d, %v", left, err)
	}
	totals, err := db.ListDayTotals(t.Context(), WIBDay(now))
	if err != nil || len(totals) != 1 || totals[0].Day != WIBDay(now) || totals[0].Credits != 1 {
		t.Fatalf("totals = %+v, %v", totals, err)
	}
}

func TestDiffJSONNamesOnlyChangedLeaves(t *testing.T) {
	was, now := DiffJSON([]byte(`{"a":1,"b":{"c":true,"d":"x"}}`), []byte(`{"a":1,"b":{"c":false,"d":"x"},"e":[1]}`))
	if was != "b.c=true, e=null" || now != "b.c=false, e=[1]" {
		t.Fatalf("diff = %q -> %q", was, now)
	}
}
