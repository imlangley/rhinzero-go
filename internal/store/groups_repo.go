// groups_repo.go — group settings, member stats, ForgetChat, rate limits.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// GroupSettings mirrors one group_settings row (booleans map 0/1).
type GroupSettings struct {
	GroupJID         string
	WelcomeEnabled   bool
	AntilinkMode     string
	AntibotEnabled   bool
	AntitoxicEnabled bool
	WelcomeText      string
	LeaveText        string
	BannedCmdsJSON   string
	EphemeralKnown   bool
	UpdatedAt        int64
}

const groupSettingsColumns = `group_jid, welcome_enabled, antilink_mode, antibot_enabled,
	antitoxic_enabled, welcome_text, leave_text, banned_cmds_json, ephemeral_known, updated_at`

func scanGroupSettings(row interface{ Scan(...any) error }) (GroupSettings, error) {
	var g GroupSettings
	var welcomeEnabled, antibot, antitoxic, ephemeral int
	err := row.Scan(&g.GroupJID, &welcomeEnabled, &g.AntilinkMode, &antibot, &antitoxic,
		&g.WelcomeText, &g.LeaveText, &g.BannedCmdsJSON, &ephemeral, &g.UpdatedAt)
	if err != nil {
		return g, err
	}
	g.WelcomeEnabled, g.AntibotEnabled, g.AntitoxicEnabled, g.EphemeralKnown =
		welcomeEnabled != 0, antibot != 0, antitoxic != 0, ephemeral != 0
	return g, nil
}

// GetGroupSettings returns settings, or ErrNotFound.
func (db *DB) GetGroupSettings(ctx context.Context, groupJID string) (GroupSettings, error) {
	row := db.QueryRowContext(ctx, `SELECT `+groupSettingsColumns+` FROM group_settings WHERE group_jid = ?`, groupJID)
	g, err := scanGroupSettings(row)
	if errors.Is(err, sql.ErrNoRows) {
		return g, ErrNotFound
	}
	if err != nil {
		return g, fmt.Errorf("store: get group settings: %w", err)
	}
	return g, nil
}

// UpsertGroupSettings writes the full settings row in one statement.
func (db *DB) UpsertGroupSettings(ctx context.Context, g GroupSettings) error {
	toInt := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		old, err := scanGroupSettings(tx.QueryRow(`SELECT `+groupSettingsColumns+` FROM group_settings WHERE group_jid = ?`, g.GroupJID))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: read group settings: %w", err)
		}
		_, err = tx.Exec(`INSERT INTO group_settings (group_jid, welcome_enabled, antilink_mode,
			antibot_enabled, antitoxic_enabled, welcome_text, leave_text, banned_cmds_json,
			ephemeral_known, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(group_jid) DO UPDATE SET
				welcome_enabled = excluded.welcome_enabled,
				antilink_mode = excluded.antilink_mode,
				antibot_enabled = excluded.antibot_enabled,
				antitoxic_enabled = excluded.antitoxic_enabled,
				welcome_text = excluded.welcome_text,
				leave_text = excluded.leave_text,
				banned_cmds_json = excluded.banned_cmds_json,
				ephemeral_known = excluded.ephemeral_known,
				updated_at = excluded.updated_at`,
			g.GroupJID, toInt(g.WelcomeEnabled), g.AntilinkMode, toInt(g.AntibotEnabled),
			toInt(g.AntitoxicEnabled), g.WelcomeText, g.LeaveText, g.BannedCmdsJSON,
			toInt(g.EphemeralKnown), nowMillis())
		if err != nil {
			return fmt.Errorf("store: upsert group settings: %w", err)
		}
		old.GroupJID, old.UpdatedAt = g.GroupJID, g.UpdatedAt
		was, err := json.Marshal(old)
		if err != nil {
			return fmt.Errorf("store: encode group settings: %w", err)
		}
		now, err := json.Marshal(g)
		if err != nil {
			return fmt.Errorf("store: encode group settings: %w", err)
		}
		if before, after := DiffJSON(was, now); before != after {
			return auditTx(ctx, tx, "group.settings", g.GroupJID, before, after)
		}
		return nil
	})
}

// GroupMemberStat is one (group, member) activity row.
type GroupMemberStat struct {
	GroupJID   string
	MemberJID  string
	MsgCount   int64
	Commands   int64
	Stickers   int64
	LastSeenAt int64
}

// FlushGroupMemberStats upserts a batch of counters in one transaction
// (fire-and-forget safe per v1, batching keeps the write lock hold time short).
func (db *DB) FlushGroupMemberStats(ctx context.Context, stats []GroupMemberStat) error {
	if len(stats) == 0 {
		return nil
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.Prepare(`INSERT INTO group_member_stats (group_jid, member_jid, msg_count, commands, stickers, last_seen_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(group_jid, member_jid) DO UPDATE SET
				msg_count = msg_count + excluded.msg_count,
				commands = commands + excluded.commands,
				stickers = stickers + excluded.stickers,
				last_seen_at = MAX(last_seen_at, excluded.last_seen_at)`)
		if err != nil {
			return fmt.Errorf("store: prepare stats flush: %w", err)
		}
		defer stmt.Close()
		for _, s := range stats {
			if _, err := stmt.Exec(s.GroupJID, s.MemberJID, s.MsgCount, s.Commands, s.Stickers, s.LastSeenAt); err != nil {
				return fmt.Errorf("store: flush stat %s/%s: %w", s.GroupJID, s.MemberJID, err)
			}
			if _, err := tx.Exec(`INSERT INTO group_daily_members (group_jid, day, member_jid, msg_count) VALUES (?, ?, ?, ?)
				ON CONFLICT(group_jid, day, member_jid) DO UPDATE SET msg_count = msg_count + excluded.msg_count`,
				s.GroupJID, WIBDay(time.UnixMilli(s.LastSeenAt)), s.MemberJID, s.MsgCount); err != nil {
				return fmt.Errorf("store: flush daily stat: %w", err)
			}
			seen := time.UnixMilli(s.LastSeenAt).In(WIB)
			if _, err := tx.Exec(`INSERT INTO group_hours (group_jid, day, hour, msg_count) VALUES (?, ?, ?, ?)
				ON CONFLICT(group_jid, day, hour) DO UPDATE SET msg_count = msg_count + excluded.msg_count`,
				s.GroupJID, WIBDay(seen), seen.Hour(), s.MsgCount); err != nil {
				return fmt.Errorf("store: flush hourly stat: %w", err)
			}
		}
		return nil
	})
}

// ForgetChat removes every trace of a chat: group settings, member stats, AI
// history and AI state (v1 chatArchive.js#forgetChat parity). User profiles
// are never touched.
func (db *DB) ForgetChat(ctx context.Context, jid string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM group_settings WHERE group_jid = ?`,
			`DELETE FROM group_member_stats WHERE group_jid = ?`,
			`DELETE FROM group_daily_members WHERE group_jid = ?`,
			`DELETE FROM group_hours WHERE group_jid = ?`,
			`DELETE FROM bot_labels WHERE scope = ?`,
			`DELETE FROM ai_messages WHERE chat_jid = ?`,
			`DELETE FROM ai_chat_state WHERE chat_jid = ?`,
		} {
			if _, err := tx.Exec(q, jid); err != nil {
				return fmt.Errorf("store: forget chat: %w", err)
			}
		}
		return nil
	})
}

// ListKnownGroupJIDs returns every group JID the local archive has a
// settings row for. These are the PruneStaleGroups candidates: a JID the
// server's membership list no longer carries is a prune candidate.
func (db *DB) ListKnownGroupJIDs(ctx context.Context) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT group_jid FROM group_settings`)
	if err != nil {
		return nil, fmt.Errorf("store: list known group jids: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var jid string
		if err := rows.Scan(&jid); err != nil {
			return nil, fmt.Errorf("store: scan group jid: %w", err)
		}
		out = append(out, jid)
	}
	return out, rows.Err()
}

// PruneExpiredRateLimits deletes rate-limit windows that have already ended.
// The dispatcher resets an expired window on next use, so an idle sender+route
// would otherwise keep its row forever. Returns the number of rows removed.
func (db *DB) PruneExpiredRateLimits(ctx context.Context, nowMS int64) (int64, error) {
	if nowMS == 0 {
		nowMS = nowMillis()
	}
	var deleted int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM rate_limits WHERE window_end_ms <= ?`, nowMS)
		if err != nil {
			return fmt.Errorf("store: prune rate limits: %w", err)
		}
		deleted, _ = res.RowsAffected()
		return nil
	})
	return deleted, err
}

// CheckAndIncrementRateLimit atomically increments the counter for scopeKey
// within a sliding fixed window (v1 rate-limit defaults: count + timestamp).
// When the window has ended the counter resets before incrementing.
// Returns whether the call is allowed, the remaining quota in the window, and
// how long until the window resets (0 when allowed).
func (db *DB) CheckAndIncrementRateLimit(ctx context.Context, scopeKey string, limit int, windowMS, nowMS int64) (allowed bool, remaining int, retryAfterMS int64, err error) {
	if nowMS == 0 {
		nowMS = nowMillis()
	}
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		var count int64
		var windowEnd int64
		row := tx.QueryRow(`SELECT count, window_end_ms FROM rate_limits WHERE scope_key = ?`, scopeKey)
		switch err := row.Scan(&count, &windowEnd); {
		case errors.Is(err, sql.ErrNoRows):
			// fresh window below
		case err != nil:
			return fmt.Errorf("store: load rate limit: %w", err)
		}

		if windowEnd > nowMS && count >= int64(limit) {
			allowed = false
			remaining = 0
			retryAfterMS = windowEnd - nowMS
			return nil
		}

		allowed = true
		newCount := count + 1
		newEnd := windowEnd
		if windowEnd <= nowMS {
			newCount = 1
			newEnd = nowMS + windowMS
		}
		if _, err := tx.Exec(`INSERT INTO rate_limits (scope_key, count, window_end_ms)
			VALUES (?, ?, ?)
			ON CONFLICT(scope_key) DO UPDATE SET count = excluded.count, window_end_ms = excluded.window_end_ms`,
			scopeKey, newCount, newEnd); err != nil {
			return fmt.Errorf("store: bump rate limit: %w", err)
		}
		remaining = int(int64(limit) - newCount)
		if remaining < 0 {
			remaining = 0
		}
		return nil
	})
	return allowed, remaining, retryAfterMS, err
}
