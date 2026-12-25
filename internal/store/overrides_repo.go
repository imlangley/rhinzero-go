package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// CommandOverride switches one command off for every chat.
type CommandOverride struct {
	Command   string `json:"command"`
	Reason    string `json:"reason"`
	ExpiresAt int64  `json:"expiresAt"` // 0 = until switched on again
	CreatedAt int64  `json:"createdAt"`
	ForOwner  bool   `json:"forOwner"` // owners are stopped too
}

// ListCommandOverrides returns the overrides that still apply.
func (db *DB) ListCommandOverrides(ctx context.Context, now time.Time) ([]CommandOverride, error) {
	rows, err := db.QueryContext(ctx, `SELECT command, reason, expires_at, created_at, for_owner FROM command_overrides
		WHERE expires_at = 0 OR expires_at > ? ORDER BY command`, now.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("store: list command overrides: %w", err)
	}
	defer rows.Close()
	out := []CommandOverride{}
	for rows.Next() {
		var o CommandOverride
		if err := rows.Scan(&o.Command, &o.Reason, &o.ExpiresAt, &o.CreatedAt, &o.ForOwner); err != nil {
			return nil, fmt.Errorf("store: scan command override: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// SetCommandOverride switches a command off.
func (db *DB) SetCommandOverride(ctx context.Context, o CommandOverride) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO command_overrides (command, reason, expires_at, created_at, for_owner) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(command) DO UPDATE SET reason = excluded.reason, expires_at = excluded.expires_at, created_at = excluded.created_at, for_owner = excluded.for_owner`,
			o.Command, o.Reason, o.ExpiresAt, nowMillis(), o.ForOwner); err != nil {
			return fmt.Errorf("store: set command override: %w", err)
		}
		return auditTx(ctx, tx, "command.off", o.Command, "", o.Reason)
	})
}

// DeleteCommandOverride switches a command back on.
func (db *DB) DeleteCommandOverride(ctx context.Context, command string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM command_overrides WHERE command = ?`, command)
		if err != nil {
			return fmt.Errorf("store: delete command override: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return ErrNotFound
		}
		return auditTx(ctx, tx, "command.on", command, "", "")
	})
}

// AIChat is the size of one chat's AI memory, without its content.
type AIChat struct {
	JID        string
	Name       string
	Messages   int64
	Tokens     int64
	LastAt     int64
	Summarised bool
}

// ListAIChats returns chats with stored AI history, newest first.
func (db *DB) ListAIChats(ctx context.Context, groups bool, limit, offset int) ([]AIChat, int64, error) {
	const from = ` FROM ai_messages m WHERE (substr(m.chat_jid, -5) = '@g.us') = ?`
	var total int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT m.chat_jid)`+from, groups).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count ai chats: %w", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT m.chat_jid, COALESCE((SELECT push_name FROM user_profiles p WHERE p.jid = m.chat_jid), ''),
			COUNT(*), SUM(m.token_est), MAX(m.created_at) AS last,
			COALESCE((SELECT summary <> '' FROM ai_chat_state s WHERE s.chat_jid = m.chat_jid), 0)`+from+`
		GROUP BY m.chat_jid ORDER BY last DESC LIMIT ? OFFSET ?`, groups, clampLimit(limit), max(0, offset))
	if err != nil {
		return nil, 0, fmt.Errorf("store: list ai chats: %w", err)
	}
	defer rows.Close()
	var out []AIChat
	for rows.Next() {
		var c AIChat
		if err := rows.Scan(&c.JID, &c.Name, &c.Messages, &c.Tokens, &c.LastAt, &c.Summarised); err != nil {
			return nil, 0, fmt.Errorf("store: scan ai chat: %w", err)
		}
		out = append(out, c)
	}
	return out, total, rows.Err()
}
