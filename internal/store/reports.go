package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"
)

// HealthRetention is how long health samples are kept.
const HealthRetention = 30 * 24 * time.Hour

// HealthSample is the load at one moment.
type HealthSample struct {
	At       int64 `json:"at"`
	Memory   int64 `json:"memory"`
	DiskFree int64 `json:"diskFree"`
	Waiting  int64 `json:"waiting"`
	Online   bool  `json:"online"`
}

// AddHealthSample stores one sample.
func (db *DB) AddHealthSample(ctx context.Context, h HealthSample) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO health_samples (at, memory, disk_free, waiting, online) VALUES (?, ?, ?, ?, ?)`,
			h.At, h.Memory, h.DiskFree, h.Waiting, h.Online); err != nil {
			return fmt.Errorf("store: add health sample: %w", err)
		}
		return nil
	})
}

// ListHealthSamples returns one row per step: the highest load, the least free
// disk, and online only when every sample in the step was.
func (db *DB) ListHealthSamples(ctx context.Context, since, step int64) ([]HealthSample, error) {
	rows, err := db.QueryContext(ctx, `SELECT at / ? * ? AS slot, MAX(memory), MIN(disk_free), MAX(waiting), MIN(online)
		FROM health_samples WHERE at >= ? GROUP BY slot ORDER BY slot`, step, step, since)
	if err != nil {
		return nil, fmt.Errorf("store: list health samples: %w", err)
	}
	defer rows.Close()
	out := []HealthSample{}
	for rows.Next() {
		var h HealthSample
		if err := rows.Scan(&h.At, &h.Memory, &h.DiskFree, &h.Waiting, &h.Online); err != nil {
			return nil, fmt.Errorf("store: scan health sample: %w", err)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// Activity is what one user or group did over a period.
type Activity struct {
	JID           string
	Name          string
	Runs, Credits int64
}

// ListActiveUsers ranks users by paid commands since sinceMS.
func (db *DB) ListActiveUsers(ctx context.Context, sinceMS int64, limit int) ([]Activity, error) {
	return db.activity(ctx, `SELECT t.jid, COALESCE(p.push_name, ''), COUNT(*) AS runs, SUM(t.daily_used + t.balance_used)
		FROM credit_transactions t LEFT JOIN user_profiles p ON p.jid = t.jid
		WHERE t.created_at >= ? AND t.status = 'committed' AND t.command NOT IN ('addcredit', 'deductcredit')
		GROUP BY t.jid ORDER BY runs DESC, t.jid LIMIT ?`, sinceMS, limit)
}

// ListGroupChats sums the group chats since fromDay, per group (the busiest
// first) and per day. The hourly counters go back further; the member counters
// also know the days before those existed.
func (db *DB) ListGroupChats(ctx context.Context, fromDay string) ([]Activity, map[string]int64, error) {
	// "+day" keeps the table's own order: the day index is slower for long periods.
	rows, err := db.QueryContext(ctx, `SELECT group_jid, day, MAX(n) FROM (
		SELECT group_jid, day, SUM(msg_count) AS n FROM group_hours WHERE +day >= ? GROUP BY group_jid, day
		UNION ALL SELECT group_jid, day, SUM(msg_count) FROM group_daily_members WHERE day >= ? GROUP BY group_jid, day
	) GROUP BY group_jid, day ORDER BY group_jid`, fromDay, fromDay)
	if err != nil {
		return nil, nil, fmt.Errorf("store: list group chats: %w", err)
	}
	defer rows.Close()
	var groups []Activity
	days := map[string]int64{}
	for rows.Next() {
		var jid, day string
		var n int64
		if err := rows.Scan(&jid, &day, &n); err != nil {
			return nil, nil, fmt.Errorf("store: scan group chats: %w", err)
		}
		if len(groups) == 0 || groups[len(groups)-1].JID != jid {
			groups = append(groups, Activity{JID: jid})
		}
		groups[len(groups)-1].Runs += n
		days[day] += n
	}
	slices.SortStableFunc(groups, func(a, b Activity) int { return cmp.Compare(b.Runs, a.Runs) })
	return groups, days, rows.Err()
}

func (db *DB) activity(ctx context.Context, query string, args ...any) ([]Activity, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list activity: %w", err)
	}
	defer rows.Close()
	var out []Activity
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.JID, &a.Name, &a.Runs, &a.Credits); err != nil {
			return nil, fmt.Errorf("store: scan activity: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CountPlans counts the users of every plan.
func (db *DB) CountPlans(ctx context.Context) (map[string]int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT plan, COUNT(*) FROM user_profiles GROUP BY plan`)
	if err != nil {
		return nil, fmt.Errorf("store: count plans: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var plan string
		var n int64
		if err := rows.Scan(&plan, &n); err != nil {
			return nil, fmt.Errorf("store: scan plan count: %w", err)
		}
		out[plan] = n
	}
	return out, rows.Err()
}

// ListCreditDays returns spent credits per WIB day.
func (db *DB) ListCreditDays(ctx context.Context, sinceMS int64) (map[string]int64, error) {
	return db.perDay(ctx, `SELECT date(created_at / 1000 + 25200, 'unixepoch'), SUM(daily_used + balance_used)
		FROM credit_transactions WHERE created_at >= ? AND status = 'committed' AND command NOT IN ('addcredit', 'deductcredit') GROUP BY 1`, sinceMS)
}

func (db *DB) perDay(ctx context.Context, query string, args ...any) (map[string]int64, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list days: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var day string
		var n int64
		if err := rows.Scan(&day, &n); err != nil {
			return nil, fmt.Errorf("store: scan day: %w", err)
		}
		out[day] = n
	}
	return out, rows.Err()
}

// WaitingReminder is a reminder that is still to be sent, without its text.
type WaitingReminder struct {
	ID, Owner, Name, Chat, Series string
	DueAt                         int64
	Left                          int64 // sends left in the series, this one included
}

// ListWaitingReminders returns the next send of every reminder and series.
func (db *DB) ListWaitingReminders(ctx context.Context, limit int) ([]WaitingReminder, int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT r.reminder_id, r.owner_jid, COALESCE(p.push_name, ''), r.chat_jid, r.series_id, MIN(r.due_at), COUNT(*)
		FROM personal_reminders r LEFT JOIN user_profiles p ON p.jid = r.owner_jid
		WHERE r.status = 'pending' GROUP BY CASE r.series_id WHEN '' THEN r.reminder_id ELSE r.series_id END
		ORDER BY 6 LIMIT ?`, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list waiting reminders: %w", err)
	}
	defer rows.Close()
	var out []WaitingReminder
	for rows.Next() {
		var w WaitingReminder
		if err := rows.Scan(&w.ID, &w.Owner, &w.Name, &w.Chat, &w.Series, &w.DueAt, &w.Left); err != nil {
			return nil, 0, fmt.Errorf("store: scan waiting reminder: %w", err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store: list waiting reminders: %w", err)
	}
	var total int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT CASE series_id WHEN '' THEN reminder_id ELSE series_id END)
		FROM personal_reminders WHERE status = 'pending'`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count waiting reminders: %w", err)
	}
	return out, total, nil
}
