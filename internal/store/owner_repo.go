// owner_repo.go — owner credit/profile mutations on top of user_profiles.
//
// Every method here is a point write inside one BEGIN IMMEDIATE transaction
// (the single-writer invariant): it touches only its own columns and never
// rewrites the whole row, so extra_json, credit history and rate state
// unrelated to the change always survive. The top-up path journals one
// credit_transactions row so a manual credit adjustment is never a silent
// balance change.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// ErrInvalidAmount is returned when a credit adjustment is not a positive
// amount (v1 addTopupCredit refuses non-positive amounts).
var ErrInvalidAmount = errors.New("store: credit amount must be positive")

// ErrCreditOverflow is returned when adding credit would push the int64
// balance past its maximum; nothing is written.
var ErrCreditOverflow = errors.New("store: credit balance overflow")

// ErrBanOverflow is returned when a ban deadline would exceed the int64
// millisecond range; nothing is written.
var ErrBanOverflow = errors.New("store: ban deadline overflow")

// ErrInvalidTarget is returned when a mutation is handed an empty or
// malformed user key. Mutations never write a blank/arbitrary key.
var ErrInvalidTarget = errors.New("store: invalid target jid")

// ErrInvalidPlan / ErrInvalidTier reject out-of-range enum values at the store
// boundary so a bad caller can never persist an unknown plan/tier.
var (
	ErrInvalidPlan = errors.New("store: invalid plan")
	ErrInvalidTier = errors.New("store: invalid affinity tier")
)

// validateUserJID trims and rejects an empty key or one whose user part is
// empty ("@server"). Both the bare form and `<user>@<server>` are allowed so
// this stays consistent with the rest of the store's untyped jid columns.
func validateUserJID(jid string) (string, error) {
	key := strings.TrimSpace(jid)
	if key == "" {
		return "", ErrInvalidTarget
	}
	if at := strings.Index(key, "@"); at == 0 {
		return "", ErrInvalidTarget
	}
	return key, nil
}

// knownPlan reports whether plan is a stored plan key (owner is inert here —
// the verified-owner bypass lives in credits.Service).
func knownPlan(plan string) bool {
	if plan == "owner" {
		return true
	}
	_, ok := planLimits[plan]
	return ok
}

// knownTier reports whether tier is one of the canonical affinity keys.
func knownTier(tier string) bool { return AffinityTierValid(tier) }

// SetPlan sets one profile's plan, creating the row when absent (v1
// appData.setPlan upsert). Only plan + updated_at move.
func (db *DB) SetPlan(ctx context.Context, jid, plan string) error {
	return db.SetPlanUntil(ctx, jid, plan, 0)
}

// SetPlanUntil sets a plan that falls back to free at endsAt; 0 never ends.
func (db *DB) SetPlanUntil(ctx context.Context, jid, plan string, endsAt int64) error {
	key, err := validateUserJID(jid)
	if err != nil {
		return err
	}
	if !knownPlan(plan) {
		return ErrInvalidPlan
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error { return db.setPlanTx(ctx, tx, key, plan, endsAt) })
}

func (db *DB) setPlanTx(ctx context.Context, tx *sql.Tx, key, plan string, endsAt int64) error {
	now := nowMillis()
	before, err := profileField(tx, key, "plan")
	if err != nil {
		return err
	}
	after := plan
	if endsAt > 0 {
		after += " sampai " + auditTime(endsAt)
	}
	if err := auditTx(ctx, tx, "user.plan", key, before, after); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO user_profiles (jid, plan, created_at, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(jid) DO UPDATE SET plan = excluded.plan, updated_at = excluded.updated_at`,
		key, plan, now, now); err != nil {
		return fmt.Errorf("store: set plan: %w", err)
	}
	// A plan set without an end replaces the old end date too.
	term, args := `DELETE FROM plan_terms WHERE jid = ?`, []any{key}
	if endsAt > 0 {
		term, args = `INSERT INTO plan_terms (jid, ends_at) VALUES (?, ?) ON CONFLICT(jid) DO UPDATE SET ends_at = excluded.ends_at`, []any{key, endsAt}
	}
	if _, err := tx.Exec(term, args...); err != nil {
		return fmt.Errorf("store: set plan end: %w", err)
	}
	// Plan changes move the limit, never the spent amount; the mirror is
	// refreshed in the same transaction when the row is in the current window.
	return refreshDailyMirrorTx(tx, key, now, db.affinityThresholds())
}

// SetAffinityOverride writes the explicit affinity tier (v1 setAffinity). Only
// affinity_override + updated_at move; XP and credits stay untouched.
func (db *DB) SetAffinityOverride(ctx context.Context, jid, tier string) error {
	key, err := validateUserJID(jid)
	if err != nil {
		return err
	}
	normalized := strings.ToLower(strings.TrimSpace(tier))
	if !knownTier(normalized) {
		return ErrInvalidTier
	}
	now := nowMillis()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		before, err := profileField(tx, key, "affinity_override")
		if err != nil {
			return err
		}
		if err := auditTx(ctx, tx, "user.affinity", key, before, normalized); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO user_profiles (jid, affinity_override, created_at, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(jid) DO UPDATE SET affinity_override = excluded.affinity_override,
				updated_at = excluded.updated_at`,
			key, normalized, now, now); err != nil {
			return fmt.Errorf("store: set affinity override: %w", err)
		}
		// The explicit tier moves the limit only; usage/topup stay untouched.
		return refreshDailyMirrorTx(tx, key, now, db.affinityThresholds())
	})
}

// refreshDailyMirrorTx rewrites daily_credits from the canonical usage when the
// profile is in the current window. It never resets usage, topup or the window.
func refreshDailyMirrorTx(tx *sql.Tx, jid string, now int64, thresholds map[string]int) error {
	var plan, override, windowKey string
	var xp, used int64
	if err := tx.QueryRow(`SELECT plan, COALESCE(affinity_override, ''), xp,
		period_credit_used, daily_window_key FROM user_profiles WHERE jid = ?`, jid).
		Scan(&plan, &override, &xp, &used, &windowKey); err != nil {
		return fmt.Errorf("store: load profile for mirror: %w", err)
	}
	if windowKey != wibWindow(now).Key {
		return nil
	}
	mirror := effectiveDailyAllowance(plan, override, int(xp), thresholds) - used
	if mirror < 0 {
		mirror = 0
	}
	if _, err := tx.Exec(`UPDATE user_profiles SET daily_credits = ?, updated_at = ? WHERE jid = ?`,
		mirror, now, jid); err != nil {
		return fmt.Errorf("store: refresh daily mirror: %w", err)
	}
	return nil
}

// AddTopupCredit adds permanent credit and journals the adjustment as one
// committed credit_transactions row (reason manual_topup). Overflow-safe: a
// positive amount that would push the balance past int64 is rejected before
// any write. Returns the new balance.
func (db *DB) AddTopupCredit(ctx context.Context, jid string, amount int64, reason string) (int64, error) {
	if amount <= 0 {
		return 0, ErrInvalidAmount
	}
	key, err := validateUserJID(jid)
	if err != nil {
		return 0, err
	}
	if reason == "" {
		reason = "manual_topup"
	}
	now := nowMillis()
	txID, err := newTxID(now)
	if err != nil {
		return 0, err
	}
	var balance int64
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO user_profiles (jid, created_at, updated_at)
			VALUES (?, ?, ?) ON CONFLICT(jid) DO NOTHING`, key, now, now); err != nil {
			return fmt.Errorf("store: ensure profile: %w", err)
		}
		var current int64
		if err := tx.QueryRow(`SELECT credits FROM user_profiles WHERE jid = ?`, key).Scan(&current); err != nil {
			return fmt.Errorf("store: load credits: %w", err)
		}
		if current > math.MaxInt64-amount {
			return ErrCreditOverflow
		}
		if _, err := tx.Exec(`UPDATE user_profiles SET credits = credits + ?, updated_at = ?
			WHERE jid = ?`, amount, now, key); err != nil {
			return fmt.Errorf("store: add topup credit: %w", err)
		}
		if _, err := tx.Exec(`INSERT INTO credit_transactions
			(tx_id, jid, command, cost, daily_used, balance_used, status, reason, created_at, updated_at, expires_at)
			VALUES (?, ?, 'addcredit', ?, 0, 0, 'committed', ?, ?, ?, 0)`,
			txID, key, amount, reason, now, now); err != nil {
			return fmt.Errorf("store: journal topup: %w", err)
		}
		balance = current + amount
		return auditTx(ctx, tx, "user.credit_add", key, strconv.FormatInt(current, 10),
			strconv.FormatInt(balance, 10)+" ("+reason+")")
	})
	if err != nil {
		return 0, err
	}
	return balance, nil
}

// DeductTopupCredit takes permanent credit away and journals it like a top-up.
// It refuses to go below zero, so the log always states what really left.
func (db *DB) DeductTopupCredit(ctx context.Context, jid string, amount int64, reason string) (int64, error) {
	if amount <= 0 {
		return 0, ErrInvalidAmount
	}
	key, err := validateUserJID(jid)
	if err != nil {
		return 0, err
	}
	now := nowMillis()
	txID, err := newTxID(now)
	if err != nil {
		return 0, err
	}
	var balance int64
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		var current int64
		err := tx.QueryRow(`SELECT credits FROM user_profiles WHERE jid = ?`, key).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: load credits: %w", err)
		}
		if current < amount {
			return ErrInsufficientCredits
		}
		balance = current - amount
		if _, err := tx.Exec(`UPDATE user_profiles SET credits = ?, updated_at = ? WHERE jid = ?`, balance, now, key); err != nil {
			return fmt.Errorf("store: deduct credit: %w", err)
		}
		if _, err := tx.Exec(`INSERT INTO credit_transactions
			(tx_id, jid, command, cost, daily_used, balance_used, status, reason, created_at, updated_at, expires_at)
			VALUES (?, ?, 'deductcredit', ?, 0, ?, 'committed', ?, ?, ?, 0)`,
			txID, key, amount, amount, "manual_deduct: "+reason, now, now); err != nil {
			return fmt.Errorf("store: journal deduction: %w", err)
		}
		return auditTx(ctx, tx, "user.credit_deduct", key, strconv.FormatInt(current, 10),
			strconv.FormatInt(balance, 10)+" ("+reason+")")
	})
	return balance, err
}

// profileField reads one text column for the change log; a new profile is "".
func profileField(tx *sql.Tx, jid, column string) (string, error) {
	var v sql.NullString
	err := tx.QueryRow(`SELECT `+column+` FROM user_profiles WHERE jid = ?`, jid).Scan(&v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("store: read %s: %w", column, err)
	}
	return v.String, nil
}

func auditTime(ms int64) string { return time.UnixMilli(ms).In(WIB).Format("02/01/2006 15.04 WIB") }

// ResetDailyWindow resets the caller's 12h allowance to the effective plan
// limit (plan + resolved stored/XP tier bonus), pins the current WIB window key
// and clears canonical usage. Permanent credits and open reservations are
// deliberately left alone.
func (db *DB) ResetDailyWindow(ctx context.Context, jid string) error {
	key, err := validateUserJID(jid)
	if err != nil {
		return err
	}
	now := nowMillis()
	w := wibWindow(now)
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		var plan string
		var override sql.NullString
		var xp int64
		err := tx.QueryRow(`SELECT plan, affinity_override, xp FROM user_profiles WHERE jid = ?`,
			key).Scan(&plan, &override, &xp)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: load plan: %w", err)
		}
		allowance := effectiveDailyAllowance(plan, override.String, int(xp), db.affinityThresholds())
		if _, err := tx.Exec(`UPDATE user_profiles SET daily_credits = ?, period_credit_used = 0,
			daily_window_key = ?, updated_at = ? WHERE jid = ?`, allowance, w.Key, now, key); err != nil {
			return fmt.Errorf("store: reset daily window: %w", err)
		}
		return auditTx(ctx, tx, "user.window_reset", key, "", strconv.FormatInt(allowance, 10))
	})
}

// DeleteRateLimits clears the per-command rate-limit windows for one user
// (scope keys are "rl:<jid>:<command>"; the dispatcher keys them by canonical
// user JID). Matching uses the literal prefix through substr(), never LIKE:
// a user key containing SQL wildcards ('_' / '%') must not reach another user.
func (db *DB) DeleteRateLimits(ctx context.Context, jid string) (int64, error) {
	key, err := validateUserJID(jid)
	if err != nil {
		return 0, err
	}
	prefix := "rl:" + key + ":"
	var deleted int64
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM rate_limits WHERE substr(scope_key, 1, ?) = ?`,
			len(prefix), prefix)
		if err != nil {
			return fmt.Errorf("store: delete rate limits: %w", err)
		}
		deleted, _ = res.RowsAffected()
		return nil
	})
	return deleted, err
}

// ── ban r/w ────────────────────────────────────────────────────────────────

// SetBanned marks a profile banned until untilMS and records that deadline in
// extra_json ("bannedUntil") so the bool never loses the v1 expiry. Every
// other extra_json key is preserved. This is the absolute writer; the command
// path uses ExtendBan to match v1's extend-from-active-expiry rule.
func (db *DB) SetBanned(ctx context.Context, jid string, untilMS int64) error {
	key, err := validateUserJID(jid)
	if err != nil {
		return err
	}
	now := nowMillis()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := auditTx(ctx, tx, "user.ban", key, "", auditTime(untilMS)); err != nil {
			return err
		}
		return writeBanTx(tx, key, untilMS, now)
	})
}

// ExtendBan bans one profile for duration, extending from an already-active
// ban's expiry when present (v1 owner.js:1501: the new deadline is
// max(activeUntil, now) + duration). Read and write happen in one transaction,
// so a concurrent extension cannot be lost. Returns the new absolute deadline.
func (db *DB) ExtendBan(ctx context.Context, jid string, duration time.Duration, nowMS int64) (int64, error) {
	key, err := validateUserJID(jid)
	if err != nil {
		return 0, err
	}
	if duration <= 0 {
		return 0, ErrInvalidAmount
	}
	if nowMS == 0 {
		nowMS = nowMillis()
	}
	durMS := duration.Milliseconds()
	var until int64
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO user_profiles (jid, created_at, updated_at)
			VALUES (?, ?, ?) ON CONFLICT(jid) DO NOTHING`, key, nowMS, nowMS); err != nil {
			return fmt.Errorf("store: ensure profile: %w", err)
		}
		extra, err := readExtraJSON(tx, key)
		if err != nil {
			return err
		}
		active, ok, err := banDeadline(extra)
		if err != nil {
			return err
		}
		base := nowMS
		if ok && active > base {
			base = active
		}
		if base > math.MaxInt64-durMS {
			return ErrBanOverflow
		}
		until = base + durMS
		before := ""
		if ok {
			before = auditTime(active)
		}
		if err := auditTx(ctx, tx, "user.ban", key, before, auditTime(until)); err != nil {
			return err
		}
		return writeBanExtra(tx, key, extra, until, nowMS)
	})
	if err != nil {
		return 0, err
	}
	return until, nil
}

// writeBanTx ensures the row exists then stores banned=1 + the deadline.
func writeBanTx(tx *sql.Tx, jid string, untilMS, now int64) error {
	if _, err := tx.Exec(`INSERT INTO user_profiles (jid, created_at, updated_at)
		VALUES (?, ?, ?) ON CONFLICT(jid) DO NOTHING`, jid, now, now); err != nil {
		return fmt.Errorf("store: ensure profile: %w", err)
	}
	extra, err := readExtraJSON(tx, jid)
	if err != nil {
		return err
	}
	return writeBanExtra(tx, jid, extra, untilMS, now)
}

// writeBanExtra records the deadline in extra_json and flips banned on.
func writeBanExtra(tx *sql.Tx, jid string, extra map[string]json.RawMessage, untilMS, now int64) error {
	raw, _ := json.Marshal(untilMS)
	extra["bannedUntil"] = raw
	encoded, err := json.Marshal(extra)
	if err != nil {
		return fmt.Errorf("store: encode extra json: %w", err)
	}
	if _, err := tx.Exec(`UPDATE user_profiles SET banned = 1, extra_json = ?, updated_at = ?
		WHERE jid = ?`, string(encoded), now, jid); err != nil {
		return fmt.Errorf("store: set banned: %w", err)
	}
	return nil
}

// clearBanFieldsTx drops the ban deadline keys and flips banned off, leaving
// every other extra_json key intact.
func clearBanFieldsTx(tx *sql.Tx, jid string, extra map[string]json.RawMessage, now int64) error {
	delete(extra, "bannedUntil")
	delete(extra, "banned")
	encoded, err := json.Marshal(extra)
	if err != nil {
		return fmt.Errorf("store: encode extra json: %w", err)
	}
	if _, err := tx.Exec(`UPDATE user_profiles SET banned = 0, extra_json = ?, updated_at = ?
		WHERE jid = ?`, string(encoded), now, jid); err != nil {
		return fmt.Errorf("store: clear banned: %w", err)
	}
	return nil
}

// ClearBanned lifts the ban and drops the stored deadline. Other extra_json
// keys survive.
func (db *DB) ClearBanned(ctx context.Context, jid string) error {
	key, err := validateUserJID(jid)
	if err != nil {
		return err
	}
	now := nowMillis()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM user_profiles WHERE jid = ?`, key).Scan(&n); err != nil {
			return fmt.Errorf("store: check profile: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		extra, err := readExtraJSON(tx, key)
		if err != nil {
			return err
		}
		if err := auditTx(ctx, tx, "user.unban", key, "", ""); err != nil {
			return err
		}
		return clearBanFieldsTx(tx, key, extra, now)
	})
}

// UserBanned reports whether jid is under an active ban at nowMS. It is the
// minimal guard reader for the parent's dispatch wiring:
//
//   - no profile row, or banned=0 → (false, nil), no write.
//   - active ban (deadline in the future) → (true, nil), no write.
//   - expired ban → (false, nil) and ONLY the ban fields are cleared
//     (every other extra_json key, credit and history column survive).
//   - malformed ban state (corrupt extra_json or a non-numeric deadline, or a
//     banned flag with no recoverable deadline) → (true, err): FAIL CLOSED,
//     the row is left untouched so nothing is silently wiped.
//
// The expired-clear re-reads and re-checks inside one write transaction, so a
// ban extended concurrently between the read and the clear is never erased.
func (db *DB) UserBanned(ctx context.Context, jid string, nowMS int64) (bool, error) {
	key, err := validateUserJID(jid)
	if err != nil {
		return false, err
	}
	if nowMS == 0 {
		nowMS = nowMillis()
	}
	var banned int
	var raw string
	err = db.QueryRowContext(ctx, `SELECT banned, extra_json FROM user_profiles WHERE jid = ?`, key).
		Scan(&banned, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: load ban state: %w", err)
	}
	if banned == 0 {
		return false, nil
	}
	extra, err := decodeExtraJSON(raw)
	if err != nil {
		return true, err // corrupt extra_json → fail closed
	}
	until, ok, err := banDeadline(extra)
	if err != nil {
		return true, err // malformed deadline → fail closed
	}
	if !ok {
		// banned flag with no recoverable deadline (e.g. a migrated row whose
		// timestamp collapsed to the bool): stay denied.
		return true, nil
	}
	if until > nowMS {
		return true, nil
	}
	return db.clearExpiredBan(ctx, key, nowMS)
}

// clearExpiredBan clears an expired ban under the write lock, re-checking the
// deadline first. It returns true when the ban turned out to be active again
// (extended between the caller's read and this transaction) and was left as-is.
func (db *DB) clearExpiredBan(ctx context.Context, key string, nowMS int64) (bool, error) {
	stillActive := false
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		var banned int
		var raw string
		err := tx.QueryRow(`SELECT banned, extra_json FROM user_profiles WHERE jid = ?`, key).
			Scan(&banned, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: load ban state: %w", err)
		}
		if banned == 0 {
			return nil
		}
		extra, err := decodeExtraJSON(raw)
		if err != nil {
			return err
		}
		until, ok, err := banDeadline(extra)
		if err != nil {
			return err
		}
		if !ok || until > nowMS {
			// Extended (or malformed) since the read: keep the ban.
			stillActive = true
			return nil
		}
		return clearBanFieldsTx(tx, key, extra, nowMS)
	})
	if err != nil {
		return false, err
	}
	return stillActive, nil
}

// banDeadline extracts the ban deadline (unix ms) from a parsed extra_json map.
// It reads "bannedUntil" (v2) then a legacy numeric "banned" timestamp. A
// present-but-non-numeric deadline is malformed and returns an error so the
// caller can fail closed instead of guessing.
func banDeadline(extra map[string]json.RawMessage) (int64, bool, error) {
	for _, key := range []string{"bannedUntil", "banned"} {
		raw, ok := extra[key]
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "" || trimmed == "null" {
			continue
		}
		var n int64
		if err := json.Unmarshal(raw, &n); err == nil {
			return n, true, nil
		}
		var f float64
		if err := json.Unmarshal(raw, &f); err == nil {
			return int64(f), true, nil
		}
		return 0, false, fmt.Errorf("store: malformed ban deadline %s=%s", key, trimmed)
	}
	return 0, false, nil
}

// readExtraJSON loads one column's extra_json as a key→raw map. A corrupt
// value is an error, never a silent wipe of the operator's data.
func readExtraJSON(tx *sql.Tx, jid string) (map[string]json.RawMessage, error) {
	var raw string
	if err := tx.QueryRow(`SELECT extra_json FROM user_profiles WHERE jid = ?`, jid).Scan(&raw); err != nil {
		return nil, fmt.Errorf("store: load extra json: %w", err)
	}
	return decodeExtraJSON(raw)
}

// decodeExtraJSON parses an extra_json column value. A corrupt value is an
// error so callers fail closed instead of overwriting the operator's data.
func decodeExtraJSON(raw string) (map[string]json.RawMessage, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return map[string]json.RawMessage{}, nil
	}
	extra := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(trimmed), &extra); err != nil {
		return nil, fmt.Errorf("store: decode extra json: %w", err)
	}
	return extra, nil
}

// ListProfilesPage returns a bounded, JID-ordered slice of profiles; the
// owner listing commands page through it instead of loading every row.
func (db *DB) ListProfilesPage(ctx context.Context, limit, offset int) ([]Profile, error) {
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := db.QueryContext(ctx, `SELECT `+profileColumns+` FROM user_profiles
		ORDER BY jid LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("store: list profiles: %w", err)
	}
	defer rows.Close()
	out := make([]Profile, 0, limit)
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan profile: %w", err)
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// CountProfiles returns the total user_profiles row count (listuser paging
// header). One COUNT(*) — never a full table read.
func (db *DB) CountProfiles(ctx context.Context) (int64, error) {
	var n int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_profiles`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count profiles: %w", err)
	}
	return n, nil
}

// ListProfilesByAffinity returns up to limit profiles whose stored affinity
// override matches tier (v1 getUsersByAffinity).
func (db *DB) ListProfilesByAffinity(ctx context.Context, tier string, limit int) ([]Profile, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := db.QueryContext(ctx, `SELECT `+profileColumns+` FROM user_profiles
		WHERE affinity_override = ? ORDER BY jid LIMIT ?`, tier, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list profiles by affinity: %w", err)
	}
	defer rows.Close()
	out := make([]Profile, 0, limit)
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan profile: %w", err)
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}
