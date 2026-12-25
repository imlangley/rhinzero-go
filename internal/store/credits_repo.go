// credits_repo.go — atomic credit ledger (v1 creditCore/appDataStore parity).
//
// v1 stored credit_transactions as a JSON array inside the profile blob and
// guarded reserve/refund with optimistic CAS + 3 retries. v2 keeps one
// normalized ledger table; every operation runs in a single BEGIN IMMEDIATE
// transaction on the dedicated writer connection, so concurrency is decided by
// SQLite's lock instead of retry loops.
//
// Money model (v1 parity):
//   - daily_credits: per-12h-WIB-window allowance, deducted first, reset to the
//     plan limit when the window key rolls over.
//   - credits: permanent balance (top-ups), deducted after daily runs dry.
//   - reserve: deduct both buckets up front, insert a 'reserved' tx expiring in
//     30m. commit: finalize (no balance change). refund: restore buckets.
//     expire: restore buckets (daily part only if the tx was created inside the
//     still-current window, mirroring v1 expireStaleReservedTransactions).
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sync/atomic"
	"time"
)

// reservationTTL only frees credits held by a crashed process. It must stay
// longer than any command: one ffmpeg conversion alone may run 30 minutes, and
// an expired reservation cannot be charged any more.
const reservationTTL = 2 * time.Hour

// ErrInsufficientCredits is returned by ReserveCredits when the combined
// daily + permanent balance cannot cover the cost.
var ErrInsufficientCredits = errors.New("store: insufficient credits")

// ErrReservationFinalized is returned when committing a tx that was already
// refunded or expired (its credits were restored; re-charging would need a new
// reservation). Double-commit and double-refund are idempotent no-ops instead.
var ErrReservationFinalized = errors.New("store: reservation already finalized")

// planLimits — v1 CREDIT_PLANS.creditLimit. The "owner" plan is deliberately
// absent: unlimited owner treatment comes only from the verified-owner bypass
// in credits.Service (which owns isOwner). A persisted plan='owner' row from a
// migrated or tampered profile must never grant free credit at this layer —
// it is deliberately treated as free.
var planLimits = map[string]int64{
	"free": 40,
	"lite": 250,
	"plus": 700,
	"pro":  1800,
	"vip":  5000,
}

// ownPlanLimits holds the limits the owner changed.
var ownPlanLimits atomic.Pointer[map[string]int64]

// SetPlanLimits replaces the limits the owner changed; other plans keep theirs.
func SetPlanLimits(own map[string]int64) { ownPlanLimits.Store(&own) }

// PlanLimit is the credit a plan gives per window, without any bonus.
func PlanLimit(plan string) int64 { return effectivePlanLimit(plan) }

// effectivePlanLimit maps any stored plan onto its deductible daily limit.
func effectivePlanLimit(plan string) int64 {
	if _, ok := planLimits[plan]; !ok {
		plan = "free"
	}
	if own := ownPlanLimits.Load(); own != nil {
		if v, ok := (*own)[plan]; ok {
			return v
		}
	}
	return planLimits[plan]
}

// affinityCreditBonus/effectiveDailyAllowance live in affinity.go: one shared
// policy table backs both billing and the status projection.

// WIB is UTC+7. It has no daylight saving, so a fixed zone is exact.
var WIB = time.FixedZone("WIB", 7*60*60)

type creditWindow struct {
	Key     string // "2026-11-11:00" / "2026-11-11:12" — v1 getWibCreditWindow format
	StartMS int64  // window start in Unix millis
}

// wibWindow resolves the 12-hour WIB credit window covering nowMS (v1 parity).
func wibWindow(nowMS int64) creditWindow {
	wib := time.UnixMilli(nowMS).In(WIB)
	windowHour := 0
	if wib.Hour() >= 12 {
		windowHour = 12
	}
	startMS := time.Date(wib.Year(), wib.Month(), wib.Day(), windowHour, 0, 0, 0,
		WIB).UnixMilli()
	return creditWindow{
		Key:     fmt.Sprintf("%04d-%02d-%02d:%02d", wib.Year(), int(wib.Month()), wib.Day(), windowHour),
		StartMS: startMS,
	}
}

// CreditTransaction is one ledger row.
type CreditTransaction struct {
	TxID        string
	JID         string
	Command     string
	Cost        int64
	DailyUsed   int64
	BalanceUsed int64
	Refunded    int64
	Status      string
	Reason      string
	CreatedAt   int64
	UpdatedAt   int64
	ExpiresAt   int64
}

// Reservation is the result of a successful ReserveCredits.
type Reservation struct {
	TxID        string
	DailyUsed   int64
	BalanceUsed int64
	ExpiresAt   int64
}

// ReserveRequest describes one credit reservation.
type ReserveRequest struct {
	JID      string
	Command  string
	Cost     int64
	Reason   string
	PushName string // stored when the profile is auto-created
	NowMS    int64  // 0 = time.Now().UnixMilli() (overridable in tests)
}

// ErrInvalidCost is returned when a reservation cost is not positive.
var ErrInvalidCost = errors.New("store: cost must be positive")

// ReserveCredits atomically: sweeps the user's expired reservations, resets the
// daily window if the WIB window key rolled over, checks
// daily_credits + credits >= cost, deducts daily first then permanent credits,
// and inserts a reserved credit_transactions row expiring in 30 minutes.
//
// A persisted plan='owner' row is NOT a bypass here — verified owners take the
// credits.Service Noop path and never reach the store. Treating the stored
// plan as free stops a migrated/tampered owner row from minting free credit.
func (db *DB) ReserveCredits(ctx context.Context, req ReserveRequest) (Reservation, error) {
	if req.Cost <= 0 {
		return Reservation{}, ErrInvalidCost
	}
	now := req.NowMS
	if now == 0 {
		now = nowMillis()
	}
	w := wibWindow(now)
	expiresAt := now + reservationTTL.Milliseconds()
	txID, err := newTxID(now)
	if err != nil {
		return Reservation{}, err
	}

	var dailyUsed, balanceUsed int64
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		// Auto-create the profile (v1 getOrCreateUser semantics).
		if _, err := tx.Exec(`INSERT INTO user_profiles (jid, push_name, created_at, updated_at)
			VALUES (?, ?, ?, ?) ON CONFLICT(jid) DO NOTHING`, req.JID, req.PushName, now, now); err != nil {
			return fmt.Errorf("store: ensure profile: %w", err)
		}
		if err := resetDailyWindow(tx, req.JID, w, now, db.affinityThresholds()); err != nil {
			return err
		}
		if err := sweepExpiredForJID(tx, req.JID, w, now, db.affinityThresholds()); err != nil {
			return err
		}

		var credits, daily, used int64
		var plan string
		var override sql.NullString
		var xp int64
		if err := tx.QueryRow(`SELECT credits, daily_credits, period_credit_used, plan, affinity_override, xp
			FROM user_profiles WHERE jid = ?`, req.JID).
			Scan(&credits, &daily, &used, &plan, &override, &xp); err != nil {
			return fmt.Errorf("store: load profile for reserve: %w", err)
		}

		// A negative stored bucket or usage is corrupt state: fail closed before
		// any arithmetic that could wrap.
		if daily < 0 || credits < 0 || used < 0 {
			return ErrInsufficientCredits
		}
		allowance := effectiveDailyAllowance(plan, override.String, int(xp), db.affinityThresholds())
		remaining := allowance - used
		if remaining < 0 {
			remaining = 0
		}
		// Overflow-safe combined check: remaining is bounded by the plan limit,
		// so cost-remaining cannot wrap for a positive cost.
		if remaining < req.Cost && credits < req.Cost-remaining {
			return ErrInsufficientCredits
		}

		dailyUsed = min(remaining, req.Cost)
		balanceUsed = req.Cost - dailyUsed
		if used > math.MaxInt64-dailyUsed {
			return ErrInsufficientCredits
		}
		newUsed := used + dailyUsed
		mirror := allowance - newUsed
		if mirror < 0 {
			mirror = 0
		}
		// SQL-level guard: refuse to drive permanent credits negative even if
		// the Go check above ever races a bug. The daily mirror is rewritten from
		// the canonical used value, so a lagging mirror cannot block a reserve.
		res, err := tx.Exec(`UPDATE user_profiles
			SET credits = credits - ?, daily_credits = ?, period_credit_used = ?, updated_at = ?
			WHERE jid = ? AND credits >= ?`,
			balanceUsed, mirror, newUsed, now, req.JID, balanceUsed)
		if err != nil {
			return fmt.Errorf("store: deduct credits: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrInsufficientCredits
		}

		if _, err := tx.Exec(`INSERT INTO credit_transactions
			(tx_id, jid, command, cost, daily_used, balance_used, status, reason, created_at, updated_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, 'reserved', ?, ?, ?, ?)`,
			txID, req.JID, req.Command, req.Cost, dailyUsed, balanceUsed, req.Reason, now, now, expiresAt); err != nil {
			return fmt.Errorf("store: insert reservation: %w", err)
		}
		return nil
	})
	if err != nil {
		return Reservation{}, err
	}
	return Reservation{TxID: txID, DailyUsed: dailyUsed, BalanceUsed: balanceUsed, ExpiresAt: expiresAt}, nil
}

// resetDailyWindow rolls the 12h WIB window forward when the stored key is
// stale: canonical usage resets to 0 and the compatibility mirror to the
// effective plan limit (plan base + resolved stored/XP tier bonus). The shared
// ladder comes from the boot-static thresholds.
func resetDailyWindow(tx *sql.Tx, jid string, w creditWindow, now int64, thresholds map[string]int) error {
	var plan, windowKey string
	var override sql.NullString
	var xp int64
	if err := tx.QueryRow(`SELECT plan, daily_window_key, affinity_override, xp FROM user_profiles WHERE jid = ?`,
		jid).Scan(&plan, &windowKey, &override, &xp); err != nil {
		return fmt.Errorf("store: load window key: %w", err)
	}
	if windowKey == w.Key {
		return nil
	}
	allowance := effectiveDailyAllowance(plan, override.String, int(xp), thresholds)
	if _, err := tx.Exec(`UPDATE user_profiles SET daily_credits = ?, period_credit_used = 0,
		daily_window_key = ?, updated_at = ? WHERE jid = ?`, allowance, w.Key, now, jid); err != nil {
		return fmt.Errorf("store: reset daily window: %w", err)
	}
	return nil
}

// sweepExpiredForJID restores buckets from the user's expired reservations and
// marks them 'expired' (v1 cleanupStaleReservedCredits, now a single indexed
// pass instead of rewriting the profile blob). The daily share is restored only
// when the transaction was created inside the current window AND the profile's
// stored key already points at that window; canonical usage is reduced by the
// same exact amount (clamped at 0). The daily mirror is then recomputed from the
// allowance so a clamped/committed debt is never over-restored.
func sweepExpiredForJID(tx *sql.Tx, jid string, w creditWindow, now int64, thresholds map[string]int) error {
	res, err := tx.Exec(`UPDATE user_profiles SET
		period_credit_used = MAX(0, period_credit_used - CASE WHEN daily_window_key = ? THEN COALESCE((
			SELECT SUM(CASE WHEN t.created_at >= ? THEN t.daily_used ELSE 0 END)
			FROM credit_transactions t
			WHERE t.jid = user_profiles.jid AND t.status = 'reserved' AND t.expires_at <= ?
		), 0) ELSE 0 END),
		credits = credits + COALESCE((
			SELECT SUM(t.balance_used) FROM credit_transactions t
			WHERE t.jid = user_profiles.jid AND t.status = 'reserved' AND t.expires_at <= ?
		), 0),
		updated_at = ?
		WHERE jid = ? AND EXISTS (
			SELECT 1 FROM credit_transactions t
			WHERE t.jid = user_profiles.jid AND t.status = 'reserved' AND t.expires_at <= ?)`,
		w.Key, w.StartMS, now, now, now, jid, now)
	if err != nil {
		return fmt.Errorf("store: sweep expired (jid): %w", err)
	}
	if _, err := tx.Exec(`UPDATE credit_transactions SET status = 'expired',
		reason = 'reserved_transaction_ttl_expired', updated_at = ?
		WHERE jid = ? AND status = 'reserved' AND expires_at <= ?`, now, jid, now); err != nil {
		return fmt.Errorf("store: expire transactions: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return refreshDailyMirrorTx(tx, jid, now, thresholds)
	}
	return nil
}

// ExpireStaleReservations sweeps every expired reservation across the whole
// bot — one indexed UPDATE pair, not a scan of every profile (v1 did O(N)
// JSON rewrites per user). Returns the number of expired transactions. The
// daily mirror of each affected owner is recomputed from canonical usage (the
// expired share is never added onto the mirror), bounded by the expired rows
// rather than the whole profile table.
func (db *DB) ExpireStaleReservations(ctx context.Context, nowMS int64) (int64, error) {
	if nowMS == 0 {
		nowMS = nowMillis()
	}
	w := wibWindow(nowMS)
	var expired int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		// Collect the distinct owners BEFORE the reservations are marked, so the
		// post-sweep mirror refresh touches only them. Rows are drained and closed
		// before any UPDATE (single-connection SQLite).
		rows, err := tx.Query(`SELECT DISTINCT jid FROM credit_transactions
			WHERE status = 'reserved' AND expires_at <= ?`, nowMS)
		if err != nil {
			return fmt.Errorf("store: list expired owners: %w", err)
		}
		var owners []string
		for rows.Next() {
			var jid string
			if err := rows.Scan(&jid); err != nil {
				rows.Close()
				return fmt.Errorf("store: scan expired owner: %w", err)
			}
			owners = append(owners, jid)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("store: iterate expired owners: %w", err)
		}
		rows.Close()

		if _, err := tx.Exec(`UPDATE user_profiles SET
			period_credit_used = MAX(0, period_credit_used - CASE WHEN daily_window_key = ? THEN COALESCE((
				SELECT SUM(CASE WHEN t.created_at >= ? THEN t.daily_used ELSE 0 END)
				FROM credit_transactions t
				WHERE t.jid = user_profiles.jid AND t.status = 'reserved' AND t.expires_at <= ?
			), 0) ELSE 0 END),
			credits = credits + COALESCE((
				SELECT SUM(t.balance_used) FROM credit_transactions t
				WHERE t.jid = user_profiles.jid AND t.status = 'reserved' AND t.expires_at <= ?
			), 0),
			updated_at = ?
			WHERE EXISTS (
				SELECT 1 FROM credit_transactions t
				WHERE t.jid = user_profiles.jid AND t.status = 'reserved' AND t.expires_at <= ?)`,
			w.Key, w.StartMS, nowMS, nowMS, nowMS, nowMS); err != nil {
			return fmt.Errorf("store: sweep expired (global restore): %w", err)
		}
		res, err := tx.Exec(`UPDATE credit_transactions SET status = 'expired',
			reason = 'reserved_transaction_ttl_expired', updated_at = ?
			WHERE status = 'reserved' AND expires_at <= ?`, nowMS, nowMS)
		if err != nil {
			return fmt.Errorf("store: sweep expired (global mark): %w", err)
		}
		expired, _ = res.RowsAffected()
		for _, jid := range owners {
			if err := refreshDailyMirrorTx(tx, jid, nowMS, db.affinityThresholds()); err != nil {
				return err
			}
		}
		return nil
	})
	return expired, err
}

// CommitReservation finalizes a reservation. Idempotent: committing twice is a
// no-op; committing a refunded/expired tx returns ErrReservationFinalized.
func (db *DB) CommitReservation(ctx context.Context, txID string, nowMS int64) error {
	if nowMS == 0 {
		nowMS = nowMillis()
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE credit_transactions SET status = 'committed', updated_at = ?
			WHERE tx_id = ? AND status = 'reserved'`, nowMS, txID)
		if err != nil {
			return fmt.Errorf("store: commit reservation: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
		var status string
		err = tx.QueryRow(`SELECT status FROM credit_transactions WHERE tx_id = ?`, txID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == "committed" {
			return nil // idempotent double-commit
		}
		return ErrReservationFinalized
	})
}

// RefundReservation restores credits for a reserved (or committed) transaction.
// refundRatio clamps to [0,1]; NaN is rejected. The split follows v1's floor of
// daily_used*ratio and capped permanent remainder of ceil(cost*ratio). Daily
// credits restore only in the original WIB window; the result and ledger record
// the actual restored total. Any refund is terminal, including a partial or zero
// refund: repeated refunds (even with a higher ratio) and expired txs are no-ops.
func (db *DB) RefundReservation(ctx context.Context, txID string, refundRatio float64, reason string, nowMS int64) (int64, error) {
	if math.IsNaN(refundRatio) {
		return 0, fmt.Errorf("store: refund ratio must not be NaN")
	}
	if nowMS == 0 {
		nowMS = nowMillis()
	}
	ratio := math.Min(1, math.Max(0, refundRatio))
	var refundAmount int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		var jid, status, profileKey string
		var cost, dailyUsed, balanceUsed, createdAt int64
		err := tx.QueryRow(`SELECT jid, cost, daily_used, balance_used, status, created_at,
			(SELECT daily_window_key FROM user_profiles WHERE jid = credit_transactions.jid)
			FROM credit_transactions WHERE tx_id = ?`, txID).
			Scan(&jid, &cost, &dailyUsed, &balanceUsed, &status, &createdAt, &profileKey)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: load reservation: %w", err)
		}
		if status == "refunded" || status == "expired" {
			return nil // idempotent: already restored once
		}

		refundAmount = cost
		dailyRefund := dailyUsed
		if ratio < 1 {
			// Clamp before converting: float64(MaxInt64) rounds up past int64.
			if amount := math.Ceil(float64(cost) * ratio); amount < float64(cost) {
				refundAmount = int64(amount)
			}
			if amount := float64(dailyUsed) * ratio; amount < float64(dailyUsed) {
				dailyRefund = int64(amount)
			}
		}
		creditRefund := min(balanceUsed, refundAmount-dailyRefund)
		// Compute the permanent share before discarding stale daily credits;
		// a window rollover must not turn daily allowance into top-up credit. A
		// stale profile key is treated the same way: the charged daily share
		// belonged to a window the profile has already left.
		if wibWindow(createdAt).Key != wibWindow(nowMS).Key || profileKey != wibWindow(nowMS).Key {
			dailyRefund = 0
		}
		refundAmount = dailyRefund + creditRefund

		res, err := tx.Exec(`UPDATE credit_transactions SET status = 'refunded',
			refunded = ?, reason = ?, updated_at = ?
			WHERE tx_id = ? AND status IN ('reserved', 'committed')`,
			refundAmount, reason, nowMS, txID)
		if err != nil {
			return fmt.Errorf("store: mark refunded: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			refundAmount = 0 // concurrently finalized; restore nothing
			return nil
		}
		if _, err := tx.Exec(`UPDATE user_profiles SET
			period_credit_used = MAX(0, period_credit_used - ?),
			credits = credits + ?, updated_at = ?
			WHERE jid = ?`, dailyRefund, creditRefund, nowMS, jid); err != nil {
			return fmt.Errorf("store: restore buckets: %w", err)
		}
		// Recompute the compatibility mirror from the canonical usage; a stale
		// window is left alone (its mirror is replaced on the next rollover).
		return refreshDailyMirrorTx(tx, jid, nowMS, db.affinityThresholds())
	})
	if err != nil {
		return 0, err
	}
	return refundAmount, nil
}

// GetTransaction returns one ledger row, or ErrNotFound.
func (db *DB) GetTransaction(ctx context.Context, txID string) (CreditTransaction, error) {
	var t CreditTransaction
	err := db.QueryRowContext(ctx, `SELECT tx_id, jid, command, cost, daily_used, balance_used,
		refunded, status, reason, created_at, updated_at, expires_at
		FROM credit_transactions WHERE tx_id = ?`, txID).
		Scan(&t.TxID, &t.JID, &t.Command, &t.Cost, &t.DailyUsed, &t.BalanceUsed,
			&t.Refunded, &t.Status, &t.Reason, &t.CreatedAt, &t.UpdatedAt, &t.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, fmt.Errorf("store: get transaction: %w", err)
	}
	return t, nil
}

func newTxID(now int64) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("store: generate tx id: %w", err)
	}
	return fmt.Sprintf("tx_%d_%s", now, hex.EncodeToString(b[:])), nil
}
