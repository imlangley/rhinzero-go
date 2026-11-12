package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// TestUserBannedActiveAndNoRow covers the two no-write paths: an active ban
// reports true, and an unknown user reports false without creating a row.
func TestUserBannedActiveAndNoRow(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628111000001@s.whatsapp.net"

	if banned, err := db.UserBanned(ctx, jid, 0); err != nil || banned {
		t.Fatalf("unknown user = %v,%v want false,nil", banned, err)
	}
	if _, err := db.GetProfile(ctx, jid); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UserBanned created a row: %v", err)
	}

	now := time.Now().UnixMilli()
	if _, err := db.ExtendBan(ctx, jid, time.Hour, now); err != nil {
		t.Fatalf("extend: %v", err)
	}
	if banned, err := db.UserBanned(ctx, jid, now+time.Minute.Milliseconds()); err != nil || !banned {
		t.Fatalf("active ban = %v,%v want true,nil", banned, err)
	}
}

// TestUserBannedExpiredClearsOnlyBanFields proves an expired ban reads false,
// is cleared, and every unrelated extra_json key / credit survives.
func TestUserBannedExpiredClearsOnlyBanFields(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628111000002@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, jid, "Rhin"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(ctx, jid, 321); err != nil {
		t.Fatal(err)
	}
	execWrite(t, db, `UPDATE user_profiles SET extra_json = ? WHERE jid = ?`,
		`{"affinityTrust":"high","note":"keep"}`, jid)

	now := time.Now().UnixMilli()
	if _, err := db.ExtendBan(ctx, jid, time.Minute, now); err != nil {
		t.Fatal(err)
	}
	expiredAt := now + 2*time.Minute.Milliseconds()
	banned, err := db.UserBanned(ctx, jid, expiredAt)
	if err != nil || banned {
		t.Fatalf("expired = %v,%v want false,nil", banned, err)
	}
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	if p.Banned {
		t.Fatal("expired ban not cleared")
	}
	if p.Credits != 321 {
		t.Fatalf("credit touched by clear: %d", p.Credits)
	}
	var extra map[string]json.RawMessage
	if err := json.Unmarshal([]byte(p.ExtraJSON), &extra); err != nil {
		t.Fatal(err)
	}
	if extra["affinityTrust"] == nil || extra["note"] == nil {
		t.Fatalf("unrelated extra_json lost: %s", p.ExtraJSON)
	}
	if _, ok := extra["bannedUntil"]; ok {
		t.Fatalf("bannedUntil survived the clear: %s", p.ExtraJSON)
	}
	// Idempotent: a second read is a clean false.
	if banned, err := db.UserBanned(ctx, jid, expiredAt); err != nil || banned {
		t.Fatalf("second read = %v,%v want false,nil", banned, err)
	}
}

// TestUserBannedExpiredDoesNotEraseConcurrentExtension is the race the atomic
// clear exists for: between the reader's decision and the clear, a ban is
// extended; UserBanned must re-check and leave the ban standing.
func TestUserBannedExpiredDoesNotEraseConcurrentExtension(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628111000003@s.whatsapp.net"
	now := time.Now().UnixMilli()
	expiredAt := now + 2*time.Minute.Milliseconds()

	// Seed a ban that has an expired-looking deadline at the read time.
	if _, err := db.ExtendBan(ctx, jid, time.Minute, now); err != nil {
		t.Fatal(err)
	}
	// Simulate the concurrent extension landing before the clear transaction.
	if _, err := db.ExtendBan(ctx, jid, time.Hour, expiredAt); err != nil {
		t.Fatal(err)
	}
	banned, err := db.UserBanned(ctx, jid, expiredAt)
	if err != nil {
		t.Fatalf("user banned: %v", err)
	}
	if !banned {
		t.Fatal("concurrently extended ban was erased by the expired-clear")
	}
	// And the clear path re-checking must be safe to call explicitly.
	stillActive, err := db.clearExpiredBan(ctx, jid, expiredAt)
	if err != nil {
		t.Fatalf("clearExpiredBan: %v", err)
	}
	if !stillActive {
		t.Fatal("clearExpiredBan should report the ban still active")
	}
}

// TestUserBannedCorruptFailsClosed proves a malformed extra_json or deadline
// yields (true, error) and never wipes the row.
func TestUserBannedCorruptFailsClosed(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)

	badJSON := "628111000004@s.whatsapp.net"
	execWrite(t, db, `INSERT INTO user_profiles (jid, banned, extra_json, created_at, updated_at)
		VALUES (?, 1, ?, 1, 1)`, badJSON, `{not json`)
	if banned, err := db.UserBanned(ctx, badJSON, 0); err == nil || !banned {
		t.Fatalf("corrupt extra_json = %v,%v want true,error", banned, err)
	}
	if _, err := db.GetProfile(ctx, badJSON); err != nil {
		t.Fatalf("corrupt row was destroyed: %v", err)
	}

	badDeadline := "628111000005@s.whatsapp.net"
	execWrite(t, db, `INSERT INTO user_profiles (jid, banned, extra_json, created_at, updated_at)
		VALUES (?, 1, ?, 1, 1)`, badDeadline, `{"bannedUntil":"soon"}`)
	if banned, err := db.UserBanned(ctx, badDeadline, 0); err == nil || !banned {
		t.Fatalf("non-numeric deadline = %v,%v want true,error", banned, err)
	}

	// banned=1 with no recoverable deadline: stay denied (fail closed), no write.
	noDeadline := "628111000006@s.whatsapp.net"
	execWrite(t, db, `INSERT INTO user_profiles (jid, banned, extra_json, created_at, updated_at)
		VALUES (?, 1, '{}', 1, 1)`, noDeadline)
	if banned, err := db.UserBanned(ctx, noDeadline, 0); err != nil || !banned {
		t.Fatalf("missing deadline = %v,%v want true,nil", banned, err)
	}
}

// TestUserBannedMigratedNumericTimestamp proves a v1 numeric "banned" extra_json
// deadline is honored (active) without a bannedUntil key.
func TestUserBannedMigratedNumericTimestamp(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628111000007@s.whatsapp.net"
	future := time.Now().Add(time.Hour).UnixMilli()
	execWrite(t, db, `INSERT INTO user_profiles (jid, banned, extra_json, created_at, updated_at)
		VALUES (?, 1, ?, 1, 1)`, jid, `{"banned":`+itoa(future)+`}`)
	if banned, err := db.UserBanned(ctx, jid, 0); err != nil || !banned {
		t.Fatalf("migrated numeric deadline = %v,%v want true,nil", banned, err)
	}

	past := time.Now().Add(-time.Hour).UnixMilli()
	expired := "628111000008@s.whatsapp.net"
	execWrite(t, db, `INSERT INTO user_profiles (jid, banned, extra_json, created_at, updated_at)
		VALUES (?, 1, ?, 1, 1)`, expired, `{"banned":`+itoa(past)+`}`)
	if banned, err := db.UserBanned(ctx, expired, 0); err != nil || banned {
		t.Fatalf("expired migrated deadline = %v,%v want false,nil", banned, err)
	}
}

// TestExtendBanStacks proves a second ExtendBan extends from the active
// deadline (v1 max(activeUntil, now) + duration).
func TestExtendBanStacks(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628111000009@s.whatsapp.net"
	now := time.Now().UnixMilli()

	first, err := db.ExtendBan(ctx, jid, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if first != now+time.Hour.Milliseconds() {
		t.Fatalf("first deadline = %d, want now+1h", first)
	}
	second, err := db.ExtendBan(ctx, jid, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if second != first+time.Hour.Milliseconds() {
		t.Fatalf("stacked deadline = %d, want first+1h (%d)", second, first+time.Hour.Milliseconds())
	}
	// Extending after expiry restarts from now, not from the stale deadline.
	afterExpiry := second + time.Minute.Milliseconds()
	third, err := db.ExtendBan(ctx, jid, time.Hour, afterExpiry)
	if err != nil {
		t.Fatal(err)
	}
	if third != afterExpiry+time.Hour.Milliseconds() {
		t.Fatalf("restart-after-expiry = %d, want base+1h", third)
	}
}

// TestExtendBanOverflowRejected proves a deadline that would exceed int64 is
// rejected with ErrBanOverflow and the stored row is left untouched. The
// overflow source is a tampered/legacy stored deadline already near MaxInt64,
// not the duration (a time.Duration tops out well under int64 milliseconds).
func TestExtendBanOverflowRejected(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628111000010@s.whatsapp.net"
	now := time.Now().UnixMilli()
	nearMax := int64(1<<63 - 1000)
	execWrite(t, db, `INSERT INTO user_profiles (jid, banned, extra_json, created_at, updated_at)
		VALUES (?, 1, ?, 1, 1)`, jid, `{"bannedUntil":`+itoa(nearMax)+`}`)

	if _, err := db.ExtendBan(ctx, jid, time.Hour, now); !errors.Is(err, ErrBanOverflow) {
		t.Fatalf("overflow err = %v, want ErrBanOverflow", err)
	}
	// The stored deadline must be unchanged (nothing written on the reject).
	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatal(err)
	}
	var extra map[string]json.RawMessage
	if err := json.Unmarshal([]byte(p.ExtraJSON), &extra); err != nil {
		t.Fatal(err)
	}
	var got int64
	if err := json.Unmarshal(extra["bannedUntil"], &got); err != nil || got != nearMax {
		t.Fatalf("deadline changed on overflow reject: %d (%v)", got, err)
	}
}

// TestMutationsRejectInvalidTarget proves an empty/blank key is refused before
// any write.
func TestMutationsRejectInvalidTarget(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	for _, jid := range []string{"", "   ", "@s.whatsapp.net"} {
		if err := db.SetPlan(ctx, jid, "free"); !errors.Is(err, ErrInvalidTarget) {
			t.Fatalf("SetPlan(%q) err = %v, want ErrInvalidTarget", jid, err)
		}
		if _, err := db.AddTopupCredit(ctx, jid, 5, ""); !errors.Is(err, ErrInvalidTarget) {
			t.Fatalf("AddTopupCredit(%q) err = %v, want ErrInvalidTarget", jid, err)
		}
		if _, err := db.UserBanned(ctx, jid, 0); !errors.Is(err, ErrInvalidTarget) {
			t.Fatalf("UserBanned(%q) err = %v, want ErrInvalidTarget", jid, err)
		}
	}
	if err := db.SetPlan(ctx, "628111111111@s.whatsapp.net", "platinum"); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("unknown plan err = %v, want ErrInvalidPlan", err)
	}
	if err := db.SetAffinityOverride(ctx, "628111111111@s.whatsapp.net", "bestie"); !errors.Is(err, ErrInvalidTier) {
		t.Fatalf("unknown tier err = %v, want ErrInvalidTier", err)
	}
}

// TestDeleteRateLimitsIgnoresWildcards proves a key carrying SQL wildcards
// clears only its own literal-prefix windows, never another user's.
func TestDeleteRateLimitsIgnoresWildcards(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	// A victim scope that a LIKE-based '%'/'_' match would wrongly delete.
	victim := "rl:628AAA:setplan"
	if _, _, _, err := db.CheckAndIncrementRateLimit(ctx, victim, 5, 60_000, 0); err != nil {
		t.Fatal(err)
	}
	// The attacker key literally contains a '%' wildcard.
	attacker := "628%:setplan"
	deleted, err := db.DeleteRateLimits(ctx, attacker)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 0 {
		t.Fatalf("wildcard key deleted %d windows, want 0", deleted)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM rate_limits WHERE scope_key = ?`, victim).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("victim window deleted by wildcard key: %d", n)
	}
}

// itoa is a tiny local int64→decimal helper for embedded JSON in tests.
func itoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
