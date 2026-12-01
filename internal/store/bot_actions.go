// bot_actions.go — durable metadata about bot-produced sends.
//
// v1 kept an action memory in toolkit/ai/actionMemory.js: a per requester,
// one-hour ring of the last eight successful actions. Its writes were flushed
// to disk by toolkit/detector saveData, so it was not process-local. It gave the
// AI "what did I just send" context in a group without letting another member's
// request bleed in. v2 keeps the same bounded metadata in SQL so it survives a
// restart and can be looked up by the exact outbound message id a user quotes.
//
// Only normalized identifiers are stored: Detail is forced empty, so no payload
// bytes, URLs, prompt, command arguments, captions or message bodies persist.
// Rows expire (derived TTL) and every chat+requester keeps at most eight newest.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// BotActionSchemaSQL is the exact additive DDL appended as migration 9.
const BotActionSchemaSQL = `
CREATE TABLE bot_actions (
	chat_jid      TEXT NOT NULL,
	message_id    TEXT NOT NULL,
	requester_jid TEXT NOT NULL,
	command       TEXT NOT NULL,
	kind          TEXT NOT NULL,
	detail        TEXT NOT NULL DEFAULT '',
	created_at    INTEGER NOT NULL,
	PRIMARY KEY (chat_jid, message_id)
);
CREATE INDEX idx_bot_actions_recent
	ON bot_actions(chat_jid, requester_jid, created_at DESC);
CREATE INDEX idx_bot_actions_expiry ON bot_actions(created_at);
`

// BotActionsClearSQL is the bound delete a caller can run inside its own reset
// transaction; ClearBotActions wraps it in a standalone write transaction.
const BotActionsClearSQL = `DELETE FROM bot_actions WHERE chat_jid = ?`

const (
	// BotActionTTL matches v1 actionMemory's one-hour retention.
	BotActionTTL = time.Hour
	// MaxBotActionsPerRequester matches v1's eight-entry ring.
	MaxBotActionsPerRequester = 8
	// maxBotActionFieldBytes bounds every identifier stored in one row.
	maxBotActionFieldBytes = 256
)

// ErrBotActionInvalid rejects a record missing its normalized identity fields.
var ErrBotActionInvalid = errors.New("store: bot action invalid")

// BotAction is one successful bot-produced send. CreatedAt is server-owned and
// set by AppendBotAction; callers never supply it. Detail is always empty: the
// store drops it so no body, caption, URL or prompt can persist.
type BotAction struct {
	ChatJID      string
	MessageID    string
	RequesterJID string
	Command      string
	Kind         string
	Detail       string
	CreatedAt    int64
}

// AppendBotAction stores one successful send result, expires old rows and keeps
// only the newest MaxBotActionsPerRequester rows for this chat+requester.
func (db *DB) AppendBotAction(ctx context.Context, rec BotAction) error {
	rec.ChatJID = strings.TrimSpace(rec.ChatJID)
	rec.MessageID = strings.TrimSpace(rec.MessageID)
	rec.RequesterJID = strings.TrimSpace(rec.RequesterJID)
	rec.Command = strings.TrimSpace(rec.Command)
	rec.Kind = strings.TrimSpace(rec.Kind)
	rec.Detail = "" // metadata-only: never persist caller-supplied content
	if rec.ChatJID == "" || rec.MessageID == "" || rec.RequesterJID == "" ||
		rec.Command == "" || rec.Kind == "" ||
		len(rec.ChatJID) > maxBotActionFieldBytes || len(rec.MessageID) > maxBotActionFieldBytes ||
		len(rec.RequesterJID) > maxBotActionFieldBytes || len(rec.Command) > maxBotActionFieldBytes ||
		len(rec.Kind) > maxBotActionFieldBytes {
		return ErrBotActionInvalid
	}
	now := nowMillis()
	cutoff := now - BotActionTTL.Milliseconds()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM bot_actions WHERE created_at < ?`, cutoff); err != nil {
			return fmt.Errorf("store: expire bot actions: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO bot_actions
			(chat_jid, message_id, requester_jid, command, kind, detail, created_at)
			VALUES (?,?,?,?,?,?,?)
			ON CONFLICT(chat_jid, message_id) DO NOTHING`,
			rec.ChatJID, rec.MessageID, rec.RequesterJID, rec.Command, rec.Kind, rec.Detail, now); err != nil {
			return fmt.Errorf("store: insert bot action: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM bot_actions
			WHERE chat_jid = ? AND requester_jid = ? AND message_id NOT IN (
				SELECT message_id FROM bot_actions
				WHERE chat_jid = ? AND requester_jid = ?
				ORDER BY created_at DESC, rowid DESC LIMIT ?)`,
			rec.ChatJID, rec.RequesterJID,
			rec.ChatJID, rec.RequesterJID, MaxBotActionsPerRequester); err != nil {
			return fmt.Errorf("store: prune bot actions: %w", err)
		}
		return nil
	})
}

// GetBotAction returns the live record for one exact chat+message id. Only a
// chat-exact id is considered; no sender/LID inference happens here.
func (db *DB) GetBotAction(ctx context.Context, chatJID, messageID string) (BotAction, bool, error) {
	var rec BotAction
	err := db.QueryRowContext(ctx, `SELECT chat_jid, message_id, requester_jid,
		command, kind, detail, created_at FROM bot_actions
		WHERE chat_jid = ? AND message_id = ? AND created_at >= ?`,
		strings.TrimSpace(chatJID), strings.TrimSpace(messageID),
		nowMillis()-BotActionTTL.Milliseconds()).
		Scan(&rec.ChatJID, &rec.MessageID, &rec.RequesterJID, &rec.Command,
			&rec.Kind, &rec.Detail, &rec.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return BotAction{}, false, nil
	}
	if err != nil {
		return BotAction{}, false, fmt.Errorf("store: get bot action: %w", err)
	}
	return rec, true, nil
}

// ListBotActions returns the newest live records for one chat+requester pair.
func (db *DB) ListBotActions(ctx context.Context, chatJID, requesterJID string) ([]BotAction, error) {
	rows, err := db.QueryContext(ctx, `SELECT chat_jid, message_id, requester_jid,
		command, kind, detail, created_at FROM bot_actions
		WHERE chat_jid = ? AND requester_jid = ? AND created_at >= ?
		ORDER BY created_at DESC, rowid DESC LIMIT ?`,
		strings.TrimSpace(chatJID), strings.TrimSpace(requesterJID),
		nowMillis()-BotActionTTL.Milliseconds(), MaxBotActionsPerRequester)
	if err != nil {
		return nil, fmt.Errorf("store: list bot actions: %w", err)
	}
	defer rows.Close()
	out := make([]BotAction, 0, MaxBotActionsPerRequester)
	for rows.Next() {
		var rec BotAction
		if err := rows.Scan(&rec.ChatJID, &rec.MessageID, &rec.RequesterJID, &rec.Command,
			&rec.Kind, &rec.Detail, &rec.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan bot action: %w", err)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// ClearBotActions removes every bot-action row for one chat. The parent may call
// it inside its own reset transaction if a reset should drop AI action memory.
func (db *DB) ClearBotActions(ctx context.Context, chatJID string) (int64, error) {
	var removed int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, BotActionsClearSQL, strings.TrimSpace(chatJID))
		if err != nil {
			return fmt.Errorf("store: clear bot actions: %w", err)
		}
		removed, err = res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: clear bot action count: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}
