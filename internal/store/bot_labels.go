package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Reserved BotLabel scopes; every other scope is a group JID.
const (
	BotLabelAbout     = "about"
	BotLabelAllGroups = "*"
)

// BotLabelSchemaSQL holds the bot's own About and per-group tag state, plus the
// per-day chat counters the tag recap reads (kept for a few days only).
const BotLabelSchemaSQL = `CREATE TABLE bot_labels (
	scope      TEXT PRIMARY KEY,
	mode       TEXT NOT NULL DEFAULT '',
	text       TEXT NOT NULL DEFAULT '',
	expires_at INTEGER NOT NULL DEFAULT 0,
	shown      TEXT NOT NULL DEFAULT '',
	auto_text  TEXT NOT NULL DEFAULT '',
	period     TEXT NOT NULL DEFAULT '',
	since      TEXT NOT NULL DEFAULT '',
	recent     TEXT NOT NULL DEFAULT '',
	next_at    INTEGER NOT NULL DEFAULT 0,
	retry_at   INTEGER NOT NULL DEFAULT 0,
	record     INTEGER NOT NULL DEFAULT 0,
	total      INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE group_daily_members (
	group_jid  TEXT NOT NULL,
	day        TEXT NOT NULL,
	member_jid TEXT NOT NULL,
	msg_count  INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (group_jid, day, member_jid)
) WITHOUT ROWID;
CREATE INDEX idx_group_daily_members_day ON group_daily_members(day);`

// BotLabel is the owner setting and automatic state of one label.
type BotLabel struct {
	Scope     string
	Mode      string // "" follows the default (a group follows all-groups), "on" is automatic, "off" is empty
	Text      string // owner text; wins until ExpiresAt
	ExpiresAt int64  // unix ms; 0 never expires
	Shown     string // last value WhatsApp accepted
	AutoText  string
	Period    string // tag: recap day already computed; About: build of the last text
	Since     string // tag: WIB day the automatic recap started
	Recent    string // About: previous texts, one per line
	NextAt    int64  // About: next automatic change, unix ms
	RetryAt   int64  // no send before this after a failure, unix ms
	Record    int64
	Total     int64
}

// WIBDay is the WIB calendar day used as the daily counter key.
func WIBDay(t time.Time) string { return t.In(WIB).Format(time.DateOnly) }

// GetBotLabel returns the stored label, or an empty one for a new scope.
func (db *DB) GetBotLabel(ctx context.Context, scope string) (BotLabel, error) {
	l := BotLabel{Scope: scope}
	err := db.QueryRowContext(ctx, `SELECT mode, text, expires_at, shown, auto_text, period, since, recent, next_at, retry_at, record, total
		FROM bot_labels WHERE scope = ?`, scope).Scan(&l.Mode, &l.Text, &l.ExpiresAt, &l.Shown, &l.AutoText, &l.Period, &l.Since, &l.Recent, &l.NextAt, &l.RetryAt, &l.Record, &l.Total)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return l, fmt.Errorf("store: get bot label: %w", err)
	}
	return l, nil
}

// SaveBotLabel writes the whole label row.
func (db *DB) SaveBotLabel(ctx context.Context, l BotLabel) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO bot_labels
			(scope, mode, text, expires_at, shown, auto_text, period, since, recent, next_at, retry_at, record, total)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			l.Scope, l.Mode, l.Text, l.ExpiresAt, l.Shown, l.AutoText, l.Period, l.Since, l.Recent, l.NextAt, l.RetryAt, l.Record, l.Total); err != nil {
			return fmt.Errorf("store: save bot label: %w", err)
		}
		return nil
	})
}

// BotLabelGroups lists groups with their own label row and, when active is set,
// every group that chatted in the retained days.
func (db *DB) BotLabelGroups(ctx context.Context, active bool) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT scope FROM bot_labels WHERE scope NOT IN (?, ?)
		UNION SELECT group_jid FROM group_daily_members WHERE ? ORDER BY 1`, BotLabelAbout, BotLabelAllGroups, active)
	if err != nil {
		return nil, fmt.Errorf("store: list bot label groups: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var jid string
		if err := rows.Scan(&jid); err != nil {
			return nil, fmt.Errorf("store: scan bot label group: %w", err)
		}
		out = append(out, jid)
	}
	return out, rows.Err()
}

// GroupDayActivity counts one group's chats and distinct members on a WIB day.
func (db *DB) GroupDayActivity(ctx context.Context, group, day string) (chats, members int64, err error) {
	err = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(msg_count), 0), COUNT(*) FROM group_daily_members WHERE group_jid = ? AND day = ?`, group, day).Scan(&chats, &members)
	if err != nil {
		return 0, 0, fmt.Errorf("store: group day activity: %w", err)
	}
	return chats, members, nil
}

// GroupChatTotal is the group's chat count since the bot started counting.
func (db *DB) GroupChatTotal(ctx context.Context, group string) (total int64, err error) {
	if err = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(msg_count), 0) FROM group_member_stats WHERE group_jid = ?`, group).Scan(&total); err != nil {
		return 0, fmt.Errorf("store: group chat total: %w", err)
	}
	return total, nil
}

// ChatsOnDay counts chats across all groups on a WIB day.
func (db *DB) ChatsOnDay(ctx context.Context, day string) (total int64, err error) {
	if err = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(msg_count), 0) FROM group_daily_members WHERE day = ?`, day).Scan(&total); err != nil {
		return 0, fmt.Errorf("store: chats on day: %w", err)
	}
	return total, nil
}

// PruneGroupDays drops daily counters older than the given WIB day.
func (db *DB) PruneGroupDays(ctx context.Context, before string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM group_daily_members WHERE day < ?`, before); err != nil {
			return fmt.Errorf("store: prune group days: %w", err)
		}
		return nil
	})
}
