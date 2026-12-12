// credit_adjustment.go — raise ONE pending reservation's cost in place.
//
// A trusted caller sometimes learns the real price after the reservation was
// made (a passive text turn that turns out to carry a vision image). The price
// must stay on the SAME ledger row: a second reservation would double-charge
// the trigger, and re-reserving history is never allowed. This is a one-way
// increase only; it never decreases, never creates a row and never touches a
// finalized, expired or cross-window reservation. The trusted caller bounds the
// total (dispatch.maxAdmissionCost); the store only rejects a non-positive one.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
)

// ErrReservationStale is returned when a pending reservation can no longer be
// adjusted safely: its daily share belongs to a previous WIB window, or the
// profile already rolled to another window. The caller must not debit in the
// wrong window; the original reservation can still be committed or refunded.
var ErrReservationStale = errors.New("store: reservation window changed")

// IncreaseReservationCost atomically raises ONE pending reservation from its
// current cost to totalCost, debiting only the DELTA daily-first from the same
// canonical buckets ReserveCredits uses (period_credit_used + credits, with the
// daily mirror recomputed). It preserves the row's identity, timestamps and
// reason, and updates cost/daily_used/balance_used in place.
//
// Idempotent for retries: a total at or below the current cost is a no-op, so
// an ambiguous caller cannot be charged twice. A finalized or expired row, or
// one whose daily share belongs to a previous window, is refused before any
// debit. Every failure rolls back both buckets and the row together.
func (db *DB) IncreaseReservationCost(ctx context.Context, txID string, totalCost, nowMS int64) error {
	if totalCost <= 0 {
		return ErrInvalidCost
	}
	if nowMS == 0 {
		nowMS = nowMillis()
	}
	w := wibWindow(nowMS)
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		var jid, status string
		var cost, dailyUsed, balanceUsed, createdAt, expiresAt int64
		err := tx.QueryRow(`SELECT jid, cost, daily_used, balance_used, status, created_at, expires_at
			FROM credit_transactions WHERE tx_id = ?`, txID).
			Scan(&jid, &cost, &dailyUsed, &balanceUsed, &status, &createdAt, &expiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: load reservation for increase: %w", err)
		}
		if status != "reserved" || expiresAt <= nowMS {
			return ErrReservationFinalized
		}
		if totalCost <= cost {
			return nil // never decrease; a repeated increase is a no-op
		}
		if dailyUsed < 0 || balanceUsed < 0 || dailyUsed+balanceUsed != cost {
			return fmt.Errorf("store: reservation split corrupt")
		}
		// The daily share can only grow inside the window that owns it. A stale
		// row is refused instead of resetting the profile's window here.
		if wibWindow(createdAt).Key != w.Key {
			return ErrReservationStale
		}

		var credits, used int64
		var plan, profileKey string
		var override sql.NullString
		var xp int64
		if err := tx.QueryRow(`SELECT credits, period_credit_used, plan, affinity_override, xp, daily_window_key
			FROM user_profiles WHERE jid = ?`, jid).
			Scan(&credits, &used, &plan, &override, &xp, &profileKey); err != nil {
			return fmt.Errorf("store: load profile for increase: %w", err)
		}
		if profileKey != w.Key {
			return ErrReservationStale
		}
		if credits < 0 || used < 0 {
			return ErrInsufficientCredits
		}
		allowance := effectiveDailyAllowance(plan, override.String, int(xp), db.affinityThresholds())
		remaining := allowance - used
		if remaining < 0 {
			remaining = 0
		}
		delta := totalCost - cost
		dailyAdd := min(remaining, delta)
		balanceAdd := delta - dailyAdd
		if credits < balanceAdd {
			return ErrInsufficientCredits
		}
		if used > math.MaxInt64-dailyAdd {
			return ErrInsufficientCredits
		}
		newUsed := used + dailyAdd
		mirror := allowance - newUsed
		if mirror < 0 {
			mirror = 0
		}
		// Exact-once: the row still being at the observed cost is the CAS guard,
		// so two concurrent increases can never both debit the same delta.
		res, err := tx.Exec(`UPDATE credit_transactions
			SET cost = ?, daily_used = ?, balance_used = ?, updated_at = ?
			WHERE tx_id = ? AND status = 'reserved' AND cost = ?`,
			totalCost, dailyUsed+dailyAdd, balanceUsed+balanceAdd, nowMS, txID, cost)
		if err != nil {
			return fmt.Errorf("store: increase reservation: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrReservationFinalized
		}
		res, err = tx.Exec(`UPDATE user_profiles
			SET credits = credits - ?, period_credit_used = ?, daily_credits = ?, updated_at = ?
			WHERE jid = ? AND credits >= ?`,
			balanceAdd, newUsed, mirror, nowMS, jid, balanceAdd)
		if err != nil {
			return fmt.Errorf("store: debit increase: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrInsufficientCredits
		}
		return nil
	})
}
