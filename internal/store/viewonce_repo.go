// viewonce_repo.go — bounded durable retention for inbound view-once media protos.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ViewOnceSchemaSQL is additive DDL for migration 11. IF NOT EXISTS keeps a
// simulated old-schema ledger rerun idempotent.
const ViewOnceSchemaSQL = `
CREATE TABLE IF NOT EXISTS viewonce_payloads (
	chat_jid   TEXT NOT NULL,
	message_id TEXT NOT NULL,
	payload    BLOB NOT NULL,
	size       INTEGER NOT NULL,
	stamped_at INTEGER NOT NULL,
	PRIMARY KEY (chat_jid, message_id)
);
CREATE INDEX IF NOT EXISTS idx_viewonce_chat
	ON viewonce_payloads(chat_jid, stamped_at DESC);
CREATE INDEX IF NOT EXISTS idx_viewonce_expiry ON viewonce_payloads(stamped_at);
`

const (
	ViewOnceTTL           = 15 * time.Minute
	ViewOnceMaxPerChat    = 50
	ViewOnceMaxChats      = 32
	ViewOnceMaxTotalBytes = 8 << 20
	ViewOnceMaxLeafBytes  = 512 << 10
	maxViewOnceKeyBytes   = 256
)

var ErrViewOnceInvalid = errors.New("store: view-once payload invalid")

// RememberViewOnce stores one marshaled leaf and enforces TTL/caps in one tx.
func (db *DB) RememberViewOnce(ctx context.Context, chatJID, messageID string, payload []byte, now time.Time) error {
	chatJID = strings.TrimSpace(chatJID)
	messageID = strings.TrimSpace(messageID)
	size := len(payload)
	if chatJID == "" || messageID == "" || size == 0 || size > ViewOnceMaxLeafBytes ||
		len(chatJID) > maxViewOnceKeyBytes || len(messageID) > maxViewOnceKeyBytes {
		return ErrViewOnceInvalid
	}
	stamped := now.UnixMilli()
	cutoff := stamped - ViewOnceTTL.Milliseconds()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM viewonce_payloads WHERE stamped_at < ?`, cutoff); err != nil {
			return fmt.Errorf("store: expire view-once payloads: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO viewonce_payloads
			(chat_jid, message_id, payload, size, stamped_at)
			VALUES (?,?,?,?,?)
			ON CONFLICT(chat_jid, message_id) DO UPDATE SET
				payload = excluded.payload, size = excluded.size, stamped_at = excluded.stamped_at`,
			chatJID, messageID, payload, size, stamped); err != nil {
			return fmt.Errorf("store: insert view-once payload: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM viewonce_payloads
			WHERE chat_jid = ? AND message_id NOT IN (
				SELECT message_id FROM viewonce_payloads
				WHERE chat_jid = ?
				ORDER BY stamped_at DESC, rowid DESC LIMIT ?)`,
			chatJID, chatJID, ViewOnceMaxPerChat); err != nil {
			return fmt.Errorf("store: prune view-once chat: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM viewonce_payloads
			WHERE chat_jid NOT IN (
				SELECT chat_jid FROM viewonce_payloads
				GROUP BY chat_jid ORDER BY MAX(stamped_at) DESC, chat_jid LIMIT ?)`,
			ViewOnceMaxChats); err != nil {
			return fmt.Errorf("store: prune view-once chats: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM viewonce_payloads
			WHERE rowid IN (
				SELECT rowid FROM (
					SELECT rowid, SUM(size) OVER (ORDER BY stamped_at DESC, rowid DESC) AS running
					FROM viewonce_payloads
				) WHERE running > ?)`, ViewOnceMaxTotalBytes); err != nil {
			return fmt.Errorf("store: prune view-once bytes: %w", err)
		}
		return nil
	})
}

// GetViewOnce returns one live leaf; the SQL bounds the blob before scanning.
func (db *DB) GetViewOnce(ctx context.Context, chatJID, messageID string, now time.Time) ([]byte, int64, bool, error) {
	chatJID = strings.TrimSpace(chatJID)
	messageID = strings.TrimSpace(messageID)
	var payload []byte
	var stamped int64
	cutoff := now.UnixMilli() - ViewOnceTTL.Milliseconds()
	err := db.QueryRowContext(ctx, `SELECT payload, stamped_at FROM viewonce_payloads
		WHERE chat_jid = ? AND message_id = ?
			AND size > 0 AND size <= ? AND length(payload) = size`,
		chatJID, messageID, ViewOnceMaxLeafBytes).Scan(&payload, &stamped)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("store: get view-once payload: %w", err)
	}
	if stamped < cutoff {
		if err := db.DeleteExpiredViewOnce(ctx, chatJID, messageID, cutoff); err != nil {
			return nil, 0, false, err
		}
		return nil, 0, false, nil
	}
	return payload, stamped, true, nil
}

// DeleteExpiredViewOnce removes only a row still older than cutoff, preserving
// a same-stanza replacement written after the read.
func (db *DB) DeleteExpiredViewOnce(ctx context.Context, chatJID, messageID string, cutoff int64) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM viewonce_payloads
			WHERE chat_jid = ? AND message_id = ? AND stamped_at < ?`,
			strings.TrimSpace(chatJID), strings.TrimSpace(messageID), cutoff); err != nil {
			return fmt.Errorf("store: delete expired view-once payload: %w", err)
		}
		return nil
	})
}

// DeleteViewOnceVersion removes a row only if it still matches the read version,
// so a concurrent same-stanza replacement is preserved.
func (db *DB) DeleteViewOnceVersion(ctx context.Context, chatJID, messageID string, stampedAt int64, payload []byte) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM viewonce_payloads
			WHERE chat_jid = ? AND message_id = ? AND stamped_at = ? AND payload = ?`,
			strings.TrimSpace(chatJID), strings.TrimSpace(messageID), stampedAt, payload); err != nil {
			return fmt.Errorf("store: delete view-once payload: %w", err)
		}
		return nil
	})
}

// PruneViewOnce removes every expired row; indexed by stamped_at.
func (db *DB) PruneViewOnce(ctx context.Context, now time.Time) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM viewonce_payloads WHERE stamped_at < ?`,
			now.UnixMilli()-ViewOnceTTL.Milliseconds()); err != nil {
			return fmt.Errorf("store: prune view-once payloads: %w", err)
		}
		return nil
	})
}
