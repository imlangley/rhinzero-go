package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PlanFree is the plan a user falls back to.
const PlanFree = "free"

// UserNote is the owner's private note about a user, "" when there is none.
func (db *DB) UserNote(ctx context.Context, jid string) (note string, err error) {
	err = db.QueryRowContext(ctx, `SELECT note FROM user_notes WHERE jid = ?`, jid).Scan(&note)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("store: user note: %w", err)
	}
	return note, nil
}

// SetUserNote replaces the note; "" removes it. The log keeps no note text.
func (db *DB) SetUserNote(ctx context.Context, jid, note string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		query, args := `DELETE FROM user_notes WHERE jid = ?`, []any{jid}
		after := "dihapus"
		if note != "" {
			query = `INSERT INTO user_notes (jid, note, updated_at) VALUES (?, ?, ?)
				ON CONFLICT(jid) DO UPDATE SET note = excluded.note, updated_at = excluded.updated_at`
			args, after = append(args, note, nowMillis()), "disimpan"
		}
		if _, err := tx.Exec(query, args...); err != nil {
			return fmt.Errorf("store: set user note: %w", err)
		}
		return auditTx(ctx, tx, "user.note", jid, "", after)
	})
}

// PlanEnd is when a user's plan falls back to free; 0 means never.
func (db *DB) PlanEnd(ctx context.Context, jid string) (at int64, err error) {
	err = db.QueryRowContext(ctx, `SELECT ends_at FROM plan_terms WHERE jid = ?`, jid).Scan(&at)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("store: plan end: %w", err)
	}
	return at, nil
}

// CountPlansEnding counts the plans that end before the given time.
func (db *DB) CountPlansEnding(ctx context.Context, before int64) (n int64, err error) {
	if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM plan_terms WHERE ends_at <= ?`, before).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count ending plans: %w", err)
	}
	return n, nil
}

// EndPlans returns every user whose paid time is over to the free plan.
func (db *DB) EndPlans(ctx context.Context, now time.Time) (int, error) {
	rows, err := db.QueryContext(ctx, `SELECT jid FROM plan_terms WHERE ends_at <= ? LIMIT 500`, now.UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("store: list ended plans: %w", err)
	}
	defer rows.Close()
	var due []string
	for rows.Next() {
		var jid string
		if err := rows.Scan(&jid); err != nil {
			return 0, fmt.Errorf("store: scan ended plan: %w", err)
		}
		due = append(due, jid)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("store: list ended plans: %w", err)
	}
	ctx = WithAuditOrigin(ctx, OriginSystem, "")
	ended := 0
	for _, jid := range due {
		done, err := db.endPlan(ctx, jid, now.UnixMilli())
		if err != nil {
			return ended, err
		}
		if done {
			ended++
		}
	}
	return ended, nil
}

// endPlan checks the date again inside its transaction, so a plan the owner
// extended a moment ago stays.
func (db *DB) endPlan(ctx context.Context, jid string, now int64) (done bool, err error) {
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM plan_terms WHERE jid = ? AND ends_at <= ?`, jid, now).Scan(&n); err != nil {
			return fmt.Errorf("store: read plan end: %w", err)
		}
		if done = n > 0; !done {
			return nil
		}
		return db.setPlanTx(ctx, tx, jid, PlanFree, 0)
	})
	return done, err
}
