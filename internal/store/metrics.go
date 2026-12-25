package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Daily metric kinds.
const (
	MetricCommand  = "command"
	MetricAIModel  = "ai_model" // name = model, count = turns, total_ms = tokens
	MetricDownload = "download" // name = site
	MetricService  = "service"  // name = rhinai or rhinapi
)

// DailyMetric is one day's counters for one name.
type DailyMetric struct {
	Day     string `json:"day"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Count   int64  `json:"count"`
	Failed  int64  `json:"failed"`
	TotalMS int64  `json:"totalMs"`
}

// AddDailyMetrics adds the buffered counters in one transaction.
func (db *DB) AddDailyMetrics(ctx context.Context, batch []DailyMetric) error {
	if len(batch) == 0 {
		return nil
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, m := range batch {
			if _, err := tx.Exec(`INSERT INTO daily_metrics (day, kind, name, count, failed, total_ms)
				VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT(day, kind, name) DO UPDATE SET count = count + excluded.count,
					failed = failed + excluded.failed, total_ms = total_ms + excluded.total_ms`,
				m.Day, m.Kind, m.Name, m.Count, m.Failed, m.TotalMS); err != nil {
				return fmt.Errorf("store: add daily metric: %w", err)
			}
		}
		return nil
	})
}

// ListDailyMetrics returns the counters of one kind from fromDay on.
func (db *DB) ListDailyMetrics(ctx context.Context, kind, fromDay string) ([]DailyMetric, error) {
	rows, err := db.QueryContext(ctx, `SELECT day, kind, name, count, failed, total_ms FROM daily_metrics
		WHERE day >= ? AND kind = ? ORDER BY day, name`, fromDay, kind)
	if err != nil {
		return nil, fmt.Errorf("store: list daily metrics: %w", err)
	}
	defer rows.Close()
	var out []DailyMetric
	for rows.Next() {
		var m DailyMetric
		if err := rows.Scan(&m.Day, &m.Kind, &m.Name, &m.Count, &m.Failed, &m.TotalMS); err != nil {
			return nil, fmt.Errorf("store: scan daily metric: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DayTotal is one WIB day of group chats and spent credits.
type DayTotal struct {
	Day            string
	Chats, Credits int64
}

// ListDayTotals returns chats and spent credits per WIB day from fromDay on.
// Manual top-ups and deductions are not spending.
func (db *DB) ListDayTotals(ctx context.Context, fromDay string) ([]DayTotal, error) {
	from, err := time.ParseInLocation(time.DateOnly, fromDay, WIB)
	if err != nil {
		return nil, fmt.Errorf("store: day totals: %w", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT day, SUM(chats), SUM(credits) FROM (
			SELECT day, msg_count AS chats, 0 AS credits FROM group_daily_members WHERE day >= ?
			UNION ALL
			SELECT date(created_at / 1000 + 25200, 'unixepoch'), 0, daily_used + balance_used
			FROM credit_transactions
			WHERE created_at >= ? AND status = 'committed' AND command NOT IN ('addcredit', 'deductcredit')
		) GROUP BY day ORDER BY day`, fromDay, from.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("store: day totals: %w", err)
	}
	defer rows.Close()
	var out []DayTotal
	for rows.Next() {
		var t DayTotal
		if err := rows.Scan(&t.Day, &t.Chats, &t.Credits); err != nil {
			return nil, fmt.Errorf("store: scan day totals: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CountFailedDeliveries counts group schedules and reminders that gave up
// since sinceMS.
func (db *DB) CountFailedDeliveries(ctx context.Context, sinceMS int64) (schedules, reminders int64, err error) {
	err = db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM group_schedules WHERE status = 'failed' AND updated_at >= ?),
		(SELECT COUNT(*) FROM personal_reminders WHERE status = 'failed' AND updated_at >= ?)`,
		sinceMS, sinceMS).Scan(&schedules, &reminders)
	if err != nil {
		return 0, 0, fmt.Errorf("store: count failed deliveries: %w", err)
	}
	return schedules, reminders, nil
}

// SchemaVersion is the newest applied migration.
func (db *DB) SchemaVersion(ctx context.Context) (version int, err error) {
	if err = db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return 0, fmt.Errorf("store: schema version: %w", err)
	}
	return version, nil
}
