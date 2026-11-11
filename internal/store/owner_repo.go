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
	"strings"
)

// ErrInvalidAmount is returned when a credit adjustment is not a positive
// amount (v1 addTopupCredit refuses non-positive amounts).
var ErrInvalidAmount = errors.New("store: credit amount must be positive")

// ErrCreditOverflow is returned when adding credit would push the int64
// balance past its maximum; nothing is written.
var ErrCreditOverflow = errors.New("store: credit balance overflow")

// SetPlan sets one profile's plan, creating the row when absent (v1
// appData.setPlan upsert). Only plan + updated_at move.
func (db *DB) SetPlan(ctx context.Context, jid, plan string) error {
	now := nowMillis()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO user_profiles (jid, plan, created_at, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(jid) DO UPDATE SET plan = excluded.plan, updated_at = excluded.updated_at`,
			jid, plan, now, now); err != nil {
			return fmt.Errorf("store: set plan: %w", err)
		}
		return nil
	})
}

// SetAffinityOverride writes the explicit affinity tier (v1 setAffinity). Only
// affinity_override + updated_at move; XP and credits stay untouched.
func (db *DB) SetAffinityOverride(ctx context.Context, jid, tier string) error {
	now := nowMillis()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO user_profiles (jid, affinity_override, created_at, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(jid) DO UPDATE SET affinity_override = excluded.affinity_override,
				updated_at = excluded.updated_at`,
			jid, tier, now, now); err != nil {
			return fmt.Errorf("store: set affinity override: %w", err)
		}
		return nil
	})
}

// AddTopupCredit adds permanent credit and journals the adjustment as one
// committed credit_transactions row (reason manual_topup). Overflow-safe: a
// positive amount that would push the balance past int64 is rejected before
// any write. Returns the new balance.
func (db *DB) AddTopupCredit(ctx context.Context, jid string, amount int64, reason string) (int64, error) {
	if amount <= 0 {
		return 0, ErrInvalidAmount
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
			VALUES (?, ?, ?) ON CONFLICT(jid) DO NOTHING`, jid, now, now); err != nil {
			return fmt.Errorf("store: ensure profile: %w", err)
		}
		var current int64
		if err := tx.QueryRow(`SELECT credits FROM user_profiles WHERE jid = ?`, jid).Scan(&current); err != nil {
			return fmt.Errorf("store: load credits: %w", err)
		}
		if current > math.MaxInt64-amount {
			return ErrCreditOverflow
		}
		if _, err := tx.Exec(`UPDATE user_profiles SET credits = credits + ?, updated_at = ?
			WHERE jid = ?`, amount, now, jid); err != nil {
			return fmt.Errorf("store: add topup credit: %w", err)
		}
		if _, err := tx.Exec(`INSERT INTO credit_transactions
			(tx_id, jid, command, cost, daily_used, balance_used, status, reason, created_at, updated_at, expires_at)
			VALUES (?, ?, 'addcredit', ?, 0, 0, 'committed', ?, ?, ?, 0)`,
			txID, jid, amount, reason, now, now); err != nil {
			return fmt.Errorf("store: journal topup: %w", err)
		}
		balance = current + amount
		return nil
	})
	if err != nil {
		return 0, err
	}
	return balance, nil
}

// ResetDailyWindow resets the caller's 12h allowance to the plan limit and
// pins the current WIB window key. Permanent credits and open reservations
// are deliberately left alone.
func (db *DB) ResetDailyWindow(ctx context.Context, jid string) error {
	now := nowMillis()
	w := wibWindow(now)
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		var plan string
		err := tx.QueryRow(`SELECT plan FROM user_profiles WHERE jid = ?`, jid).Scan(&plan)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: load plan: %w", err)
		}
		if _, err := tx.Exec(`UPDATE user_profiles SET daily_credits = ?, daily_window_key = ?, updated_at = ?
			WHERE jid = ?`, planLimit(plan), w.Key, now, jid); err != nil {
			return fmt.Errorf("store: reset daily window: %w", err)
		}
		return nil
	})
}

// DeleteRateLimits clears the per-command rate-limit windows for one user
// (scope keys are "rl:<jid>:<command>"; the dispatcher keys them by canonical
// user JID).
func (db *DB) DeleteRateLimits(ctx context.Context, jid string) (int64, error) {
	var deleted int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM rate_limits WHERE scope_key LIKE ?`, "rl:"+jid+":%")
		if err != nil {
			return fmt.Errorf("store: delete rate limits: %w", err)
		}
		deleted, _ = res.RowsAffected()
		return nil
	})
	return deleted, err
}

// SetBanned marks a profile banned until untilMS and records that deadline in
// extra_json ("bannedUntil") so the bool never loses the v1 expiry. Every
// other extra_json key is preserved.
func (db *DB) SetBanned(ctx context.Context, jid string, untilMS int64) error {
	now := nowMillis()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO user_profiles (jid, created_at, updated_at)
			VALUES (?, ?, ?) ON CONFLICT(jid) DO NOTHING`, jid, now, now); err != nil {
			return fmt.Errorf("store: ensure profile: %w", err)
		}
		extra, err := readExtraJSON(tx, jid)
		if err != nil {
			return err
		}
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
	})
}

// ClearBanned lifts the ban and drops the stored deadline. Other extra_json
// keys survive.
func (db *DB) ClearBanned(ctx context.Context, jid string) error {
	now := nowMillis()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM user_profiles WHERE jid = ?`, jid).Scan(&n); err != nil {
			return fmt.Errorf("store: check profile: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		extra, err := readExtraJSON(tx, jid)
		if err != nil {
			return err
		}
		delete(extra, "bannedUntil")
		encoded, err := json.Marshal(extra)
		if err != nil {
			return fmt.Errorf("store: encode extra json: %w", err)
		}
		if _, err := tx.Exec(`UPDATE user_profiles SET banned = 0, extra_json = ?, updated_at = ?
			WHERE jid = ?`, string(encoded), now, jid); err != nil {
			return fmt.Errorf("store: clear banned: %w", err)
		}
		return nil
	})
}

// readExtraJSON loads one column's extra_json as a key→raw map. A corrupt
// value is an error, never a silent wipe of the operator's data.
func readExtraJSON(tx *sql.Tx, jid string) (map[string]json.RawMessage, error) {
	var raw string
	if err := tx.QueryRow(`SELECT extra_json FROM user_profiles WHERE jid = ?`, jid).Scan(&raw); err != nil {
		return nil, fmt.Errorf("store: load extra json: %w", err)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return map[string]json.RawMessage{}, nil
	}
	extra := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(trimmed), &extra); err != nil {
		return nil, fmt.Errorf("store: decode extra json for %s: %w", jid, err)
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
