package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// BroadcastRetention is how long finished broadcast runs are listed.
const BroadcastRetention = 90 * 24 * time.Hour

// Broadcast run and target states. A run left "running" by a crash is shown
// as interrupted at the next boot and never resumed.
const (
	BroadcastRunning     = "running"
	BroadcastDone        = "done"
	BroadcastStopped     = "stopped"
	BroadcastInterrupted = "interrupted"

	TargetPending = "pending"
	TargetSending = "sending"
	TargetSent    = "sent"
	TargetFailed  = "failed"
	TargetUnknown = "unknown"
)

// BroadcastRun is one broadcast without its content.
type BroadcastRun struct {
	ID, Origin, Mode, Kind, Status string
	Total                          int
	Sent, Failed, Unknown          int
	CreatedAt, FinishedAt          int64
}

// BroadcastTarget is one destination of a run.
type BroadcastTarget struct{ JID, Subject, Status string }

// CreateBroadcastRun stores a run with every target pending.
func (db *DB) CreateBroadcastRun(ctx context.Context, r BroadcastRun, targets []BroadcastTarget) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO broadcast_runs (run_id, origin, mode, kind, status, total, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, r.ID, r.Origin, r.Mode, r.Kind, BroadcastRunning, len(targets), nowMillis()); err != nil {
			return fmt.Errorf("store: create broadcast run: %w", err)
		}
		for _, t := range targets {
			if _, err := tx.Exec(`INSERT INTO broadcast_targets (run_id, jid, subject, status) VALUES (?, ?, ?, ?)`,
				r.ID, t.JID, t.Subject, TargetPending); err != nil {
				return fmt.Errorf("store: create broadcast target: %w", err)
			}
		}
		return nil
	})
}

// SetBroadcastTarget records one destination's outcome.
func (db *DB) SetBroadcastTarget(ctx context.Context, runID, jid, status string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE broadcast_targets SET status = ? WHERE run_id = ? AND jid = ?`, status, runID, jid); err != nil {
			return fmt.Errorf("store: set broadcast target: %w", err)
		}
		return nil
	})
}

// FinishBroadcastRun closes a run.
func (db *DB) FinishBroadcastRun(ctx context.Context, runID, status string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE broadcast_runs SET status = ?, finished_at = ? WHERE run_id = ?`, status, nowMillis(), runID); err != nil {
			return fmt.Errorf("store: finish broadcast run: %w", err)
		}
		return nil
	})
}

// InterruptBroadcastRuns closes runs a previous process left open. A target
// that was being sent has an unknown outcome and is never sent again.
func (db *DB) InterruptBroadcastRuns(ctx context.Context) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{
			`UPDATE broadcast_targets SET status = 'unknown' WHERE status = 'sending'`,
			`UPDATE broadcast_runs SET status = 'interrupted' WHERE status = 'running'`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return fmt.Errorf("store: interrupt broadcast runs: %w", err)
			}
		}
		return nil
	})
}

const broadcastRunQuery = `SELECT r.run_id, r.origin, r.mode, r.kind, r.status, r.total, r.created_at, r.finished_at,
	(SELECT COUNT(*) FROM broadcast_targets t WHERE t.run_id = r.run_id AND t.status = 'sent'),
	(SELECT COUNT(*) FROM broadcast_targets t WHERE t.run_id = r.run_id AND t.status = 'failed'),
	(SELECT COUNT(*) FROM broadcast_targets t WHERE t.run_id = r.run_id AND t.status IN ('unknown'))
	FROM broadcast_runs r`

func scanBroadcastRun(row interface{ Scan(...any) error }) (BroadcastRun, error) {
	var r BroadcastRun
	err := row.Scan(&r.ID, &r.Origin, &r.Mode, &r.Kind, &r.Status, &r.Total, &r.CreatedAt, &r.FinishedAt, &r.Sent, &r.Failed, &r.Unknown)
	return r, err
}

// ListBroadcastRuns returns the newest runs first.
func (db *DB) ListBroadcastRuns(ctx context.Context, limit int) ([]BroadcastRun, error) {
	rows, err := db.QueryContext(ctx, broadcastRunQuery+` ORDER BY r.created_at DESC LIMIT ?`, clampLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("store: list broadcast runs: %w", err)
	}
	defer rows.Close()
	var out []BroadcastRun
	for rows.Next() {
		r, err := scanBroadcastRun(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan broadcast run: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetBroadcastRun returns one run and its targets.
func (db *DB) GetBroadcastRun(ctx context.Context, runID string) (BroadcastRun, []BroadcastTarget, error) {
	r, err := scanBroadcastRun(db.QueryRowContext(ctx, broadcastRunQuery+` WHERE r.run_id = ?`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return r, nil, ErrNotFound
	}
	if err != nil {
		return r, nil, fmt.Errorf("store: get broadcast run: %w", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT jid, subject, status FROM broadcast_targets WHERE run_id = ? ORDER BY subject, jid`, runID)
	if err != nil {
		return r, nil, fmt.Errorf("store: list broadcast targets: %w", err)
	}
	defer rows.Close()
	var targets []BroadcastTarget
	for rows.Next() {
		var t BroadcastTarget
		if err := rows.Scan(&t.JID, &t.Subject, &t.Status); err != nil {
			return r, nil, fmt.Errorf("store: scan broadcast target: %w", err)
		}
		targets = append(targets, t)
	}
	return r, targets, rows.Err()
}
