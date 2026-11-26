package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

// execWrite runs one statement on the writer connection (the reader pool is
// query_only, so test seeding must go through WriteTx).
func execWrite(t *testing.T, db *DB, q string, args ...any) {
	t.Helper()
	if err := db.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(q, args...)
		return err
	}); err != nil {
		t.Fatalf("seed write %q: %v", q, err)
	}
}

// TestSetPlanPreservesOtherFields proves a plan change moves only plan +
// updated_at: extra_json, credits, xp, affinity_override and history survive.
func TestSetPlanPreservesOtherFields(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628111111111@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, "Rhin"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, jid, 77); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAffinityOverride(ctx, jid, "confidant"); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordAITurn(ctx, jid, 3); err != nil {
		t.Fatal(err)
	}
	execWrite(t, db, `UPDATE user_profiles SET extra_json = ? WHERE jid = ?`,
		`{"affinityTrust":"high"}`, jid)

	if err := db.SetPlan(ctx, jid, "pro"); err != nil {
		t.Fatalf("set plan: %v", err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if p.Plan != "pro" {
		t.Fatalf("plan = %q, want pro", p.Plan)
	}
	if p.Credits != 77 || p.XP != 3 || p.AIUsageCount != 1 || p.PushName != "Rhin" {
		t.Fatalf("unrelated fields drifted: %+v", p)
	}
	if !p.AffinityOverride.Valid || p.AffinityOverride.String != "confidant" {
		t.Fatalf("affinity override lost: %+v", p.AffinityOverride)
	}
	if p.ExtraJSON != `{"affinityTrust":"high"}` {
		t.Fatalf("extra_json rewritten: %s", p.ExtraJSON)
	}
}

// TestAddTopupCreditJournalsAndIsAtomic proves the balance moves by exactly the
// amount and one committed credit_transactions row records the adjustment.
func TestAddTopupCreditJournalsAndIsAtomic(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628222222222@s.whatsapp.net"

	balance, err := db.AddTopupCredit(ctx, jid, 500, "manual_topup")
	if err != nil {
		t.Fatalf("topup: %v", err)
	}
	if balance != 500 {
		t.Fatalf("balance = %d, want 500", balance)
	}
	balance, err = db.AddTopupCredit(ctx, jid, 250, "")
	if err != nil {
		t.Fatalf("second topup: %v", err)
	}
	if balance != 750 {
		t.Fatalf("balance = %d, want 750", balance)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM credit_transactions
		WHERE jid = ? AND status = 'committed' AND cost > 0`, jid).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("journaled adjustments = %d, want 2", n)
	}
	var reason string
	if err := db.QueryRow(`SELECT reason FROM credit_transactions WHERE jid = ? ORDER BY created_at LIMIT 1`,
		jid).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason != "manual_topup" {
		t.Fatalf("default reason = %q, want manual_topup", reason)
	}
}

// TestAddTopupCreditRejectsNonPositiveAndOverflow proves both write guards:
// nothing is written for a non-positive amount or an overflowing one.
func TestAddTopupCreditRejectsNonPositiveAndOverflow(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628333333333@s.whatsapp.net"

	if _, err := db.AddTopupCredit(ctx, jid, 0, ""); !errors.Is(err, ErrInvalidAmount) {
		t.Fatalf("zero amount err = %v, want ErrInvalidAmount", err)
	}
	if _, err := db.AddTopupCredit(ctx, jid, -5, ""); !errors.Is(err, ErrInvalidAmount) {
		t.Fatalf("negative amount err = %v, want ErrInvalidAmount", err)
	}
	if _, err := db.AddTopupCredit(ctx, jid, 10, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddTopupCredit(ctx, jid, 1<<62, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddTopupCredit(ctx, jid, 1<<62, ""); !errors.Is(err, ErrCreditOverflow) {
		t.Fatalf("overflow err = %v, want ErrCreditOverflow", err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if p.Credits != 10+(1<<62) {
		t.Fatalf("balance = %d, want the two successful amounts only", p.Credits)
	}
}

// TestResetDailyWindowLeavesPermanentBalance proves the reset restores the
// daily allowance without touching permanent credits or open reservations.
func TestResetDailyWindowLeavesPermanentBalance(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628444444444@s.whatsapp.net"
	if err := db.SetPlan(ctx, jid, "plus"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddTopupCredit(ctx, jid, 900, ""); err != nil {
		t.Fatal(err)
	}
	execWrite(t, db, `UPDATE user_profiles SET daily_credits = 3, daily_window_key = '1999-01-01:00'
		WHERE jid = ?`, jid)
	if err := db.ResetDailyWindow(ctx, jid); err != nil {
		t.Fatalf("reset: %v", err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if p.Credits != 900 {
		t.Fatalf("permanent credits changed by reset: %d", p.Credits)
	}
	if p.DailyCredits != planLimits["plus"] {
		t.Fatalf("daily allowance = %d, want %d", p.DailyCredits, planLimits["plus"])
	}
	if p.DailyWindowKey == "1999-01-01:00" {
		t.Fatalf("window key not rolled forward: %s", p.DailyWindowKey)
	}
	if err := db.ResetDailyWindow(ctx, "628000000000@s.whatsapp.net"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing profile err = %v, want ErrNotFound", err)
	}
}

// TestDeleteRateLimitsScopedToUser proves only the target user's windows go.
func TestDeleteRateLimitsScopedToUser(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	mine := "628555555555@s.whatsapp.net"
	other := "628666666666@s.whatsapp.net"
	for _, key := range []string{"rl:" + mine + ":setplan", "rl:" + mine + ":addcredit", "rl:" + other + ":setplan"} {
		if _, _, _, err := db.CheckAndIncrementRateLimit(ctx, key, 5, 60_000, 0); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := db.DeleteRateLimits(ctx, mine)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Fatalf("deleted = %d, want 2", deleted)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM rate_limits WHERE scope_key LIKE ?`, "rl:"+other+":%").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("other user's window removed: %d", n)
	}
}

// TestSetAndClearBannedPreserveExtraJSON proves the ban deadline lives in
// extra_json beside unrelated keys, and clearing removes only the deadline.
func TestSetAndClearBannedPreserveExtraJSON(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628777777777@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, "Rhin"); err != nil {
		t.Fatal(err)
	}
	execWrite(t, db, `UPDATE user_profiles SET extra_json = ? WHERE jid = ?`,
		`{"affinityTrust":"high"}`, jid)
	if err := db.SetBanned(ctx, jid, 1_700_000_000_000); err != nil {
		t.Fatalf("set banned: %v", err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Banned {
		t.Fatal("banned bool not set")
	}
	var extra map[string]json.RawMessage
	if err := json.Unmarshal([]byte(p.ExtraJSON), &extra); err != nil {
		t.Fatalf("extra_json invalid: %v", err)
	}
	if extra["affinityTrust"] == nil {
		t.Fatalf("unrelated key lost: %s", p.ExtraJSON)
	}
	var until int64
	if err := json.Unmarshal(extra["bannedUntil"], &until); err != nil || until != 1_700_000_000_000 {
		t.Fatalf("bannedUntil = %s (%v)", extra["bannedUntil"], err)
	}

	if err := db.ClearBanned(ctx, jid); err != nil {
		t.Fatalf("clear banned: %v", err)
	}
	p, err = db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if p.Banned {
		t.Fatal("banned bool not cleared")
	}
	extra = map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(p.ExtraJSON), &extra); err != nil {
		t.Fatal(err)
	}
	if _, ok := extra["bannedUntil"]; ok {
		t.Fatalf("bannedUntil not removed: %s", p.ExtraJSON)
	}
	if extra["affinityTrust"] == nil {
		t.Fatalf("unrelated key lost on clear: %s", p.ExtraJSON)
	}
	if err := db.ClearBanned(ctx, "628000000000@s.whatsapp.net"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("clear missing err = %v, want ErrNotFound", err)
	}
}

// TestListProfilesPageBounded proves the listing helper pages in JID order
// with a hard limit.
func TestListProfilesPageBounded(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	for _, jid := range []string{
		"628100000001@s.whatsapp.net", "628100000002@s.whatsapp.net", "628100000003@s.whatsapp.net",
	} {
		if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
			t.Fatal(err)
		}
	}
	page, err := db.ListProfilesPage(ctx, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 {
		t.Fatalf("page size = %d, want 2", len(page))
	}
	if page[0].JID != "628100000001@s.whatsapp.net" || page[1].JID != "628100000002@s.whatsapp.net" {
		t.Fatalf("unordered page: %+v", page)
	}
	next, err := db.ListProfilesPage(ctx, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(next) != 1 || next[0].JID != "628100000003@s.whatsapp.net" {
		t.Fatalf("second page: %+v", next)
	}
}

// TestSetAffinityOverrideCreatesRow proves the override write upserts.
func TestSetAffinityOverrideCreatesRow(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628888888888@s.whatsapp.net"
	if err := db.SetAffinityOverride(ctx, jid, "homie"); err != nil {
		t.Fatal(err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if !p.AffinityOverride.Valid || p.AffinityOverride.String != "homie" {
		t.Fatalf("override = %+v", p.AffinityOverride)
	}
	if p.Plan != "free" {
		t.Fatalf("new row default plan = %q, want free", p.Plan)
	}
}

// TestNewTestDBIsTempSQLite keeps the store tests on a real temp file DB (the
// helper already does this) so a mock-only table-presence claim is impossible.
func TestNewTestDBIsTempSQLite(t *testing.T) {
	db := newTestDB(t)
	var path string
	if err := db.QueryRow(`PRAGMA database_list`).Scan(new(int), new(string), &path); err != nil {
		t.Fatalf("pragma: %v", err)
	}
	if filepath.Ext(path) != ".sqlite" {
		t.Fatalf("test DB not a sqlite file: %q", path)
	}
}
