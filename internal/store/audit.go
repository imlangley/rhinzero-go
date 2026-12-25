package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// AuditRetention is how long the change log is kept.
const AuditRetention = 365 * 24 * time.Hour

const maxAuditValueBytes = 2048

// Audit origins.
const (
	OriginWhatsApp = "whatsapp"
	OriginPanel    = "panel"
	OriginSystem   = "system"
)

// Audit results.
const (
	AuditOK      = "ok"
	AuditFailed  = "failed"
	AuditUnknown = "unknown" // the effect may or may not have happened
)

// AuditEntry is one recorded change or one view of private content.
type AuditEntry struct {
	ID        int64
	CreatedAt int64
	Origin    string
	Action    string
	Target    string
	Before    string
	After     string
	Result    string
	RequestID string
}

type auditOriginKey struct{}

type auditOrigin struct{ origin, requestID string }

// WithAuditOrigin marks who is behind the store writes made with ctx. Without
// it a write counts as a WhatsApp command.
func WithAuditOrigin(ctx context.Context, origin, requestID string) context.Context {
	return context.WithValue(ctx, auditOriginKey{}, auditOrigin{origin, requestID})
}

func auditOriginOf(ctx context.Context) auditOrigin {
	if o, ok := ctx.Value(auditOriginKey{}).(auditOrigin); ok {
		return o
	}
	return auditOrigin{origin: OriginWhatsApp}
}

func clipAudit(s string) string {
	if len(s) <= maxAuditValueBytes {
		return s
	}
	cut := maxAuditValueBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

const insertAudit = `INSERT INTO audit_log
	(created_at, origin, action, target, before, after, result, request_id)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?)`

// auditTx records a change inside the transaction that makes it, so the log
// can never disagree with the data.
func auditTx(ctx context.Context, tx *sql.Tx, action, target, before, after string) error {
	o := auditOriginOf(ctx)
	if _, err := tx.Exec(insertAudit, nowMillis(), o.origin, action, target,
		clipAudit(before), clipAudit(after), AuditOK, o.requestID); err != nil {
		return fmt.Errorf("store: audit %s: %w", action, err)
	}
	return nil
}

// AppendAudit records something that has no store write of its own.
func (db *DB) AppendAudit(ctx context.Context, e AuditEntry) error {
	o := auditOriginOf(ctx)
	if e.Origin == "" {
		e.Origin = o.origin
	}
	if e.RequestID == "" {
		e.RequestID = o.requestID
	}
	if e.Result == "" {
		e.Result = AuditOK
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(insertAudit, nowMillis(), e.Origin, e.Action, e.Target,
			clipAudit(e.Before), clipAudit(e.After), e.Result, e.RequestID); err != nil {
			return fmt.Errorf("store: append audit: %w", err)
		}
		return nil
	})
}

// AuditQuery filters the change log; zero fields match everything.
type AuditQuery struct {
	Origin, Action, Target string
	BeforeID               int64
	Limit                  int
}

// ListAudit returns the newest matching entries first.
func (db *DB) ListAudit(ctx context.Context, q AuditQuery) ([]AuditEntry, error) {
	var where []string
	var args []any
	add := func(cond string, v any) { where, args = append(where, cond), append(args, v) }
	if q.Origin != "" {
		add("origin = ?", q.Origin)
	}
	if q.Action != "" {
		add("substr(action, 1, length(?)) = ?", q.Action)
		args = append(args, q.Action)
	}
	if q.Target != "" {
		add("target = ?", q.Target)
	}
	if q.BeforeID > 0 {
		add("id < ?", q.BeforeID)
	}
	cond := ""
	if len(where) > 0 {
		cond = " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := db.QueryContext(ctx, `SELECT id, created_at, origin, action, target, before, after, result, request_id
		FROM audit_log`+cond+` ORDER BY id DESC LIMIT ?`, append(args, clampLimit(q.Limit))...)
	if err != nil {
		return nil, fmt.Errorf("store: list audit: %w", err)
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.CreatedAt, &e.Origin, &e.Action, &e.Target, &e.Before, &e.After, &e.Result, &e.RequestID); err != nil {
			return nil, fmt.Errorf("store: scan audit: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// MaxPanelPage bounds one page of any panel list.
const MaxPanelPage = 200

func clampLimit(n int) int {
	if n <= 0 {
		return 50
	}
	return min(n, MaxPanelPage)
}

// PrunePanelData drops panel rows past their retention.
func (db *DB) PrunePanelData(ctx context.Context, now time.Time) error {
	year := now.Add(-AuditRetention).UnixMilli()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, q := range []struct {
			sql string
			arg any
		}{
			{`DELETE FROM audit_log WHERE created_at < ?`, year},
			{`DELETE FROM daily_metrics WHERE day < ?`, WIBDay(now.Add(-AuditRetention))},
			{`DELETE FROM panel_sessions WHERE last_seen_at < ?`, now.Add(-PanelSessionIdle).UnixMilli()},
			{`DELETE FROM panel_sessions WHERE created_at < ?`, now.Add(-PanelSessionMax).UnixMilli()},
			{`DELETE FROM broadcast_runs WHERE created_at < ?`, now.Add(-BroadcastRetention).UnixMilli()},
			{`DELETE FROM command_overrides WHERE expires_at > 0 AND expires_at <= ?`, now.UnixMilli()},
			{`DELETE FROM group_hours WHERE day < ?`, WIBDay(now.Add(-GroupHourRetention))},
			{`DELETE FROM health_samples WHERE at < ?`, now.Add(-HealthRetention).UnixMilli()},
			{`DELETE FROM broadcast_plans WHERE status IN ('sent', 'missed', 'failed') AND updated_at < ?`, now.Add(-SentPlanRetention).UnixMilli()},
			// Closed transactions only: an open reservation is never touched.
			{`DELETE FROM credit_transactions WHERE created_at < ? AND status <> 'reserved'`, year},
		} {
			if _, err := tx.Exec(q.sql, q.arg); err != nil {
				return fmt.Errorf("store: prune panel data: %w", err)
			}
		}
		return nil
	})
}
