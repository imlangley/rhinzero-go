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
	"strings"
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

// ErrAIPrefixConflict means the chat summary or the exact oldest prefix changed
// since the caller captured it. Nothing was deleted or rewritten.
var ErrAIPrefixConflict = errors.New("store: ai prefix conflict")

// ListAIPrefix returns the oldest rows for one chat, oldest-first, capped at
// limit. A non-positive limit returns no rows (never an accidental full scan).
func (db *DB) ListAIPrefix(ctx context.Context, chatJID string, limit int) ([]AIMessage, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id, chat_jid, sender_jid, role, content, token_est, created_at
		FROM ai_messages WHERE chat_jid = ? ORDER BY id ASC LIMIT ?`, chatJID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list ai prefix: %w", err)
	}
	defer rows.Close()
	out := make([]AIMessage, 0, limit)
	for rows.Next() {
		var m AIMessage
		if err := rows.Scan(&m.ID, &m.ChatJID, &m.SenderJID, &m.Role, &m.Content, &m.TokenEst, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CountAIMessages is the cheap row count used to keep the newest recent
// messages outside an oldest-prefix compaction.
func (db *DB) CountAIMessages(ctx context.Context, chatJID string) (int64, error) {
	var count int64
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM ai_messages WHERE chat_jid = ?`, chatJID).Scan(&count); err != nil {
		return 0, fmt.Errorf("store: count ai messages: %w", err)
	}
	return count, nil
}

// CompactAIPrefix atomically deletes one exact oldest prefix and replaces the
// durable summary. The caller must pass the snapshot it captured: current
// summary, oldest id, cutoff id and count. A changed summary or prefix returns
// ErrAIPrefixConflict before any delete. Rows after throughID keep their ids,
// sender, content and timestamps; total_tokens is recomputed from the survivors.
func (db *DB) CompactAIPrefix(ctx context.Context, chatJID, expectedSummary string,
	oldestID, throughID int64, expectedCount int, newSummary string) (int64, error) {
	chatJID = strings.TrimSpace(chatJID)
	if chatJID == "" || oldestID <= 0 || throughID < oldestID || expectedCount <= 0 ||
		strings.TrimSpace(newSummary) == "" {
		return 0, errors.New("store: compact ai prefix: invalid argument")
	}
	var removed int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		var summary string
		err := tx.QueryRowContext(ctx,
			`SELECT summary FROM ai_chat_state WHERE chat_jid = ?`, chatJID).Scan(&summary)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: read ai prefix summary: %w", err)
		}
		if summary != expectedSummary {
			return ErrAIPrefixConflict
		}

		var count int
		var minID, maxID sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), MIN(id), MAX(id)
			FROM ai_messages WHERE chat_jid = ? AND id <= ?`, chatJID, throughID).
			Scan(&count, &minID, &maxID); err != nil {
			return fmt.Errorf("store: verify ai prefix: %w", err)
		}
		if count != expectedCount || !minID.Valid || minID.Int64 != oldestID ||
			!maxID.Valid || maxID.Int64 != throughID {
			return ErrAIPrefixConflict
		}

		result, err := tx.ExecContext(ctx,
			`DELETE FROM ai_messages WHERE chat_jid = ? AND id <= ?`, chatJID, throughID)
		if err != nil {
			return fmt.Errorf("store: delete ai prefix: %w", err)
		}
		removed, err = result.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: count deleted ai prefix: %w", err)
		}
		if removed != int64(expectedCount) {
			return ErrAIPrefixConflict
		}

		var total int64
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(SUM(token_est), 0) FROM ai_messages WHERE chat_jid = ?`, chatJID).
			Scan(&total); err != nil {
			return fmt.Errorf("store: recompute ai prefix total: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO ai_chat_state
			(chat_jid, summary, total_tokens, updated_at) VALUES (?,?,?,?)
			ON CONFLICT(chat_jid) DO UPDATE SET summary = excluded.summary,
				total_tokens = excluded.total_tokens, updated_at = excluded.updated_at`,
			chatJID, newSummary, total, nowMillis()); err != nil {
			return fmt.Errorf("store: write ai prefix summary: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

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

// AIChatIDs lists every chat that holds AI history or state, ascending.
// groupOnly selects @g.us chats; otherwise only verified 1:1 JIDs
// (@s.whatsapp.net / @lid) — status, broadcast, newsletter and other opaque
// chats are never bulk-reset targets.
func (db *DB) AIChatIDs(ctx context.Context, groupOnly bool) ([]string, error) {
	q := `SELECT chat_jid FROM ai_messages WHERE ` + aiNamespaceCond(groupOnly) + `
		UNION SELECT chat_jid FROM ai_chat_state WHERE ` + aiNamespaceCond(groupOnly) + ` ORDER BY chat_jid`
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("store: list ai chat ids: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var chat string
		if err := rows.Scan(&chat); err != nil {
			return nil, fmt.Errorf("store: list ai chat ids: %w", err)
		}
		out = append(out, chat)
	}
	return out, rows.Err()
}

// aiNamespaceCond is the exact bulk-reset namespace filter.
func aiNamespaceCond(groupOnly bool) string {
	if groupOnly {
		return `chat_jid LIKE '%@g.us'`
	}
	return `(chat_jid LIKE '%@s.whatsapp.net' OR chat_jid LIKE '%@lid')`
}

// ResetAIAllChats atomically drops history and state for one namespace
// (groups or verified private chats only) and returns the number of message
// rows deleted. No other table is touched.
func (db *DB) ResetAIAllChats(ctx context.Context, groupOnly bool) (int64, error) {
	cond := aiNamespaceCond(groupOnly)
	var removed int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM ai_messages WHERE `+cond)
		if err != nil {
			return fmt.Errorf("store: bulk delete ai messages: %w", err)
		}
		if removed, err = res.RowsAffected(); err != nil {
			return fmt.Errorf("store: count bulk ai delete: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM ai_chat_state WHERE `+cond); err != nil {
			return fmt.Errorf("store: bulk delete ai chat state: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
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
