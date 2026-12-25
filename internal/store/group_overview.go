package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// GroupOverview is the stored part of one row in the panel's group list.
type GroupOverview struct {
	Features     GroupFeatures
	AntilinkMode string
	Messages     int64 // counted since the given day
}

// ListGroupOverviews reads every stored group at once.
func (db *DB) ListGroupOverviews(ctx context.Context, sinceDay string) (map[string]GroupOverview, error) {
	rows, err := db.QueryContext(ctx, `SELECT jid, COALESCE(MAX(features), ''), COALESCE(MAX(mode), ''), SUM(n) FROM (
			SELECT group_jid AS jid, features_json AS features, antilink_mode AS mode, 0 AS n FROM group_settings
			UNION ALL SELECT group_jid, NULL, NULL, SUM(msg_count) FROM group_daily_members WHERE day >= ? GROUP BY group_jid
		) GROUP BY jid`, sinceDay)
	if err != nil {
		return nil, fmt.Errorf("store: list group overviews: %w", err)
	}
	defer rows.Close()
	out := map[string]GroupOverview{}
	for rows.Next() {
		var jid, features string
		var o GroupOverview
		if err := rows.Scan(&jid, &features, &o.AntilinkMode, &o.Messages); err != nil {
			return nil, fmt.Errorf("store: scan group overview: %w", err)
		}
		if features != "" {
			// A damaged document shows as "nothing on", like the bot treats it.
			_ = json.Unmarshal([]byte(features), &o.Features)
		}
		out[jid] = o
	}
	return out, rows.Err()
}

// GroupDay is one group's activity on one WIB day.
type GroupDay struct {
	Day      string `json:"day"`
	Messages int64  `json:"messages"`
	Members  int64  `json:"members"`
}

// ListGroupDays returns the kept days of one group, oldest first.
func (db *DB) ListGroupDays(ctx context.Context, groupJID string) ([]GroupDay, error) {
	rows, err := db.QueryContext(ctx, `SELECT day, SUM(msg_count), COUNT(*) FROM group_daily_members WHERE group_jid = ? GROUP BY day ORDER BY day`, groupJID)
	if err != nil {
		return nil, fmt.Errorf("store: list group days: %w", err)
	}
	defer rows.Close()
	out := []GroupDay{}
	for rows.Next() {
		var d GroupDay
		if err := rows.Scan(&d.Day, &d.Messages, &d.Members); err != nil {
			return nil, fmt.Errorf("store: scan group day: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListGroupMemberStats returns the counters of one group, most active first.
func (db *DB) ListGroupMemberStats(ctx context.Context, groupJID string, limit int) ([]GroupMemberStat, error) {
	rows, err := db.QueryContext(ctx, `SELECT group_jid, member_jid, msg_count, commands, stickers, last_seen_at
		FROM group_member_stats WHERE group_jid = ? ORDER BY msg_count DESC LIMIT ?`, groupJID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list group member stats: %w", err)
	}
	defer rows.Close()
	var out []GroupMemberStat
	for rows.Next() {
		var s GroupMemberStat
		if err := rows.Scan(&s.GroupJID, &s.MemberJID, &s.MsgCount, &s.Commands, &s.Stickers, &s.LastSeenAt); err != nil {
			return nil, fmt.Errorf("store: scan group member stat: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// DeleteGroupSchedule removes one schedule of one group.
func (db *DB) DeleteGroupSchedule(ctx context.Context, groupJID, id string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM group_schedules WHERE group_jid = ? AND schedule_id = ?`, groupJID, id)
		if err != nil {
			return fmt.Errorf("store: delete group schedule: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// WeekStart is the first WIB day of the seven days that end now.
func WeekStart(now time.Time) string { return WIBDay(now.AddDate(0, 0, -6)) }
