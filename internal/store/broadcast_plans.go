package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Broadcast plan states. "sending" is claimed once and never sent again: a
// crash leaves it there and the next boot closes it.
const (
	PlanDraft     = "draft"
	PlanScheduled = "scheduled"
	PlanSending   = "sending"
	PlanSent      = "sent"
	PlanMissed    = "missed"
	PlanFailed    = "failed"

	// SentPlanRetention is how long a finished broadcast keeps its content.
	SentPlanRetention = 7 * 24 * time.Hour
	// MaxBroadcastPlans bounds the stored pictures and videos.
	MaxBroadcastPlans = 20
)

// ErrPlansFull is returned when MaxBroadcastPlans waiting plans exist.
var ErrPlansFull = errors.New("store: too many broadcast plans")

// BroadcastPlan is a broadcast that is saved before, or kept shortly after,
// it is sent. Lists leave Media out and only say whether there is one.
type BroadcastPlan struct {
	ID, Name, Mode, Text, Mime string
	Media                      []byte
	Targets                    []string
	Status                     string
	SendAt                     int64
	RunID, Problem             string
	UpdatedAt                  int64
}

const planColumns = `plan_id, name, mode, text, mime, targets, status, send_at, run_id, problem, updated_at`

func scanPlan(row interface{ Scan(...any) error }, extra ...any) (BroadcastPlan, error) {
	var p BroadcastPlan
	var targets string
	err := row.Scan(append([]any{&p.ID, &p.Name, &p.Mode, &p.Text, &p.Mime, &targets, &p.Status, &p.SendAt, &p.RunID, &p.Problem, &p.UpdatedAt}, extra...)...)
	if err == nil {
		err = json.Unmarshal([]byte(targets), &p.Targets)
	}
	return p, err
}

// SaveBroadcastPlan creates a plan, or replaces one that is still waiting. A
// finished broadcast may be stored too, with its run; the oldest one makes
// room.
func (db *DB) SaveBroadcastPlan(ctx context.Context, p BroadcastPlan) error {
	targets, err := json.Marshal(append([]string{}, p.Targets...))
	if err != nil {
		return fmt.Errorf("store: encode plan targets: %w", err)
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		var waiting, others int
		if err := tx.QueryRow(`SELECT COALESCE(SUM(status IN ('draft', 'scheduled')), 0), COUNT(*) FROM broadcast_plans WHERE plan_id <> ?`, p.ID).Scan(&waiting, &others); err != nil {
			return fmt.Errorf("store: count broadcast plans: %w", err)
		}
		if others >= MaxBroadcastPlans {
			if waiting == others {
				return ErrPlansFull
			}
			if _, err := tx.Exec(`DELETE FROM broadcast_plans WHERE plan_id = (SELECT plan_id FROM broadcast_plans
				WHERE status IN ('sent', 'missed', 'failed') ORDER BY updated_at LIMIT 1)`); err != nil {
				return fmt.Errorf("store: make room for plan: %w", err)
			}
		}
		res, err := tx.Exec(`INSERT INTO broadcast_plans (`+planColumns+`, media) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(plan_id) DO UPDATE SET name = excluded.name, mode = excluded.mode, text = excluded.text, mime = excluded.mime,
				targets = excluded.targets, status = excluded.status, send_at = excluded.send_at, run_id = excluded.run_id,
				problem = excluded.problem, updated_at = excluded.updated_at, media = excluded.media
			WHERE broadcast_plans.status <> 'sending'`,
			p.ID, p.Name, p.Mode, p.Text, p.Mime, string(targets), p.Status, p.SendAt, p.RunID, p.Problem, nowMillis(), p.Media)
		if err != nil {
			return fmt.Errorf("store: save broadcast plan: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// ListBroadcastPlans returns every plan without its media.
func (db *DB) ListBroadcastPlans(ctx context.Context) ([]BroadcastPlan, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+planColumns+` FROM broadcast_plans ORDER BY updated_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: list broadcast plans: %w", err)
	}
	defer rows.Close()
	var out []BroadcastPlan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan broadcast plan: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetBroadcastPlan returns one plan with its media.
func (db *DB) GetBroadcastPlan(ctx context.Context, id string) (BroadcastPlan, error) {
	var media []byte
	p, err := scanPlan(db.QueryRowContext(ctx, `SELECT `+planColumns+`, media FROM broadcast_plans WHERE plan_id = ?`, id), &media)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, fmt.Errorf("store: get broadcast plan: %w", err)
	}
	p.Media = media
	return p, nil
}

// ClaimBroadcastPlan takes a due plan for sending; false means it was changed
// or taken meanwhile.
func (db *DB) ClaimBroadcastPlan(ctx context.Context, id string, now int64) (bool, error) {
	n, err := db.movePlan(ctx, `UPDATE broadcast_plans SET status = 'sending', updated_at = ? WHERE plan_id = ? AND status = 'scheduled' AND send_at <= ?`, nowMillis(), id, now)
	return n > 0, err
}

// ClosePlan records how a plan ended.
func (db *DB) ClosePlan(ctx context.Context, id, status, runID, problem string) error {
	_, err := db.movePlan(ctx, `UPDATE broadcast_plans SET status = ?, run_id = ?, problem = ?, updated_at = ? WHERE plan_id = ?`, status, runID, problem, nowMillis(), id)
	return err
}

// InterruptPlans closes plans a previous process was sending.
func (db *DB) InterruptPlans(ctx context.Context, problem string) error {
	_, err := db.movePlan(ctx, `UPDATE broadcast_plans SET status = 'failed', problem = ?, updated_at = ? WHERE status = 'sending'`, problem, nowMillis())
	return err
}

// DeleteBroadcastPlan removes a plan that is not being sent.
func (db *DB) DeleteBroadcastPlan(ctx context.Context, id string) error {
	n, err := db.movePlan(ctx, `DELETE FROM broadcast_plans WHERE plan_id = ? AND status <> 'sending'`, id)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

func (db *DB) movePlan(ctx context.Context, query string, args ...any) (n int64, err error) {
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(query, args...)
		if err != nil {
			return fmt.Errorf("store: update broadcast plan: %w", err)
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

// TargetList is a saved set of groups for broadcasts.
type TargetList struct {
	ID, Name string
	Targets  []string
}

// ListTargetLists returns the saved sets by name.
func (db *DB) ListTargetLists(ctx context.Context) ([]TargetList, error) {
	rows, err := db.QueryContext(ctx, `SELECT list_id, name, targets FROM target_lists ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, fmt.Errorf("store: list target lists: %w", err)
	}
	defer rows.Close()
	var out []TargetList
	for rows.Next() {
		var l TargetList
		var targets string
		if err := rows.Scan(&l.ID, &l.Name, &targets); err != nil {
			return nil, fmt.Errorf("store: scan target list: %w", err)
		}
		if err := json.Unmarshal([]byte(targets), &l.Targets); err != nil {
			return nil, fmt.Errorf("store: decode target list: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// SaveTargetList stores a set; the same name is replaced.
func (db *DB) SaveTargetList(ctx context.Context, l TargetList) error {
	targets, err := json.Marshal(l.Targets)
	if err != nil {
		return fmt.Errorf("store: encode target list: %w", err)
	}
	_, err = db.movePlan(ctx, `INSERT INTO target_lists (list_id, name, targets) VALUES (?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET targets = excluded.targets`, l.ID, l.Name, string(targets))
	return err
}

// DeleteTargetList removes a set.
func (db *DB) DeleteTargetList(ctx context.Context, id string) error {
	n, err := db.movePlan(ctx, `DELETE FROM target_lists WHERE list_id = ?`, id)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}
