// conversations.go — AI conversation history (v1 ai_conversations parity).
//
// v1 kept the message list as a JSON array rewritten on every turn; v2 appends
// one row per turn (O(log N) insert) and reads only the targeted chat slice.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// AIMessage is one conversation turn.
type AIMessage struct {
	ID        int64
	ChatJID   string
	SenderJID string
	Role      string
	Content   string
	TokenEst  int64
	CreatedAt int64
}

// AppendAIMessage adds one turn to a chat's history.
func (db *DB) AppendAIMessage(ctx context.Context, chatJID, senderJID, role, content string, tokenEst int64) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO ai_messages (chat_jid, sender_jid, role, content, token_est, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, chatJID, senderJID, role, content, tokenEst, nowMillis()); err != nil {
			return fmt.Errorf("store: append ai message: %w", err)
		}
		if _, err := tx.Exec(`INSERT INTO ai_chat_state (chat_jid, total_tokens, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(chat_jid) DO UPDATE SET total_tokens = total_tokens + excluded.total_tokens,
				updated_at = excluded.updated_at`, chatJID, tokenEst, nowMillis()); err != nil {
			return fmt.Errorf("store: bump ai chat state: %w", err)
		}
		return nil
	})
}

// ListAIMessages returns the chat's messages oldest-first, capped at limit
// (most recent N). limit <= 0 means all.
func (db *DB) ListAIMessages(ctx context.Context, chatJID string, limit int) ([]AIMessage, error) {
	q := `SELECT id, chat_jid, sender_jid, role, content, token_est, created_at
		FROM ai_messages WHERE chat_jid = ? ORDER BY id ASC`
	if limit > 0 {
		// inner DESC + outer ASC keeps "latest N in chronological order" on an
		// index-backed scan.
		q = `SELECT * FROM (
			SELECT id, chat_jid, sender_jid, role, content, token_est, created_at
			FROM ai_messages WHERE chat_jid = ? ORDER BY id DESC LIMIT ?)
			ORDER BY id ASC`
	}
	rows, err := db.QueryContext(ctx, q, args(chatJID, limit)...)
	if err != nil {
		return nil, fmt.Errorf("store: list ai messages: %w", err)
	}
	defer rows.Close()
	var out []AIMessage
	for rows.Next() {
		var m AIMessage
		if err := rows.Scan(&m.ID, &m.ChatJID, &m.SenderJID, &m.Role, &m.Content, &m.TokenEst, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func args(vs ...any) []any { return vs }

// ReplaceCompactedHistory swaps the full history for the compacted summary +
// retained tail in one transaction (v1 compaction rewrote the doc in place).
// summary goes to ai_chat_state; retained messages are re-inserted fresh.
func (db *DB) ReplaceCompactedHistory(ctx context.Context, chatJID, summary string, retained []AIMessage) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM ai_messages WHERE chat_jid = ?`, chatJID); err != nil {
			return fmt.Errorf("store: clear history: %w", err)
		}
		now := nowMillis()
		total := int64(0)
		for _, m := range retained {
			if _, err := tx.Exec(`INSERT INTO ai_messages (chat_jid, sender_jid, role, content, token_est, created_at)
				VALUES (?, ?, ?, ?, ?, ?)`, chatJID, m.SenderJID, m.Role, m.Content, m.TokenEst, m.CreatedAt); err != nil {
				return fmt.Errorf("store: re-insert retained: %w", err)
			}
			total += m.TokenEst
		}
		if _, err := tx.Exec(`INSERT INTO ai_chat_state (chat_jid, summary, total_tokens, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(chat_jid) DO UPDATE SET summary = excluded.summary,
				total_tokens = excluded.total_tokens, updated_at = excluded.updated_at`,
			chatJID, summary, total, now); err != nil {
			return fmt.Errorf("store: upsert ai chat state: %w", err)
		}
		return nil
	})
}

// ResetAIChat drops a chat's history and state.
func (db *DB) ResetAIChat(ctx context.Context, chatJID string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM ai_messages WHERE chat_jid = ?`, chatJID); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM ai_chat_state WHERE chat_jid = ?`, chatJID)
		return err
	})
}

// GetAIChatState returns (summary, totalTokens) for a chat; zero values with
// no error when the chat has no state yet.
func (db *DB) GetAIChatState(ctx context.Context, chatJID string) (string, int64, error) {
	var summary string
	var total int64
	err := db.QueryRowContext(ctx, `SELECT summary, total_tokens FROM ai_chat_state WHERE chat_jid = ?`,
		chatJID).Scan(&summary, &total)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, fmt.Errorf("store: get ai chat state: %w", err)
	}
	return summary, total, nil
}
