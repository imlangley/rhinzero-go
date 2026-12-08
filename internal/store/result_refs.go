// result_refs.go — bounded result references for follow-up turns.
//
// v1 actionMemory kept only command-level metadata (type/source/query/count)
// in toolkit/ai/actionMemory.js. It never kept what an individual result was,
// so "yang nomor 2 tadi" could not be resolved after the RAM cache turned over
// or the process restarted. This table is the additive, per-item reference:
//
//   - keyed by the exact chat + requester + acknowledged bot message id and the
//     item ordinal the user actually saw (stable: a later search appends new
//     rows, it never renumbers an older item);
//   - Summary is a bounded copy of output the bot ALREADY produced (its own
//     analysis text, or a provider title/body it already delivered), never a
//     new provider call, never media bytes and never a model-supplied path;
//   - SourceURL is a public provider page URL only when one was actually
//     available and valid;
//   - at most MaxResultRefsPerRequester rows are PERSISTED per chat+requester
//     (enforced at write time, not only in the prompt), and every row expires
//     after one hour. Pruning drops whole oldest messages first and keeps the
//     lowest item ordinals of the newest message, so a surviving item number is
//     always the number the user actually saw.
//
// bot_actions keeps its minimal metadata-only contract; this is a separate
// table so neither privacy promise weakens.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// ResultRefSchemaSQL is the exact additive DDL appended as migration 14.
const ResultRefSchemaSQL = `
CREATE TABLE result_refs (
	chat_jid      TEXT NOT NULL,
	requester_jid TEXT NOT NULL,
	message_id    TEXT NOT NULL,
	item_ordinal  INTEGER NOT NULL,
	command       TEXT NOT NULL,
	kind          TEXT NOT NULL,
	summary       TEXT NOT NULL DEFAULT '',
	source_url    TEXT NOT NULL DEFAULT '',
	created_at    INTEGER NOT NULL,
	PRIMARY KEY (chat_jid, message_id, item_ordinal)
);
CREATE INDEX idx_result_refs_recent
	ON result_refs(chat_jid, requester_jid, created_at DESC);
CREATE INDEX idx_result_refs_message ON result_refs(chat_jid, message_id);
CREATE INDEX idx_result_refs_expiry ON result_refs(created_at);
`

const (
	// ResultRefTTL is the one-hour retention the operator approved for W4.
	ResultRefTTL = time.Hour
	// MaxResultRefsPerRequester is the hard persisted cap per chat+requester.
	MaxResultRefsPerRequester = 8
	// maxResultRefFieldBytes bounds every identifier stored in one row.
	maxResultRefFieldBytes = 256
	// maxResultRefSummaryRunes bounds the copied analysis/output snippet.
	maxResultRefSummaryRunes = 400
	// maxResultRefURLBytes bounds a stored public source URL.
	maxResultRefURLBytes = 2048
)

// ErrResultRefInvalid rejects a record missing its normalized identity fields.
var ErrResultRefInvalid = errors.New("store: result ref invalid")

// ResultRef is one bounded reference to a result the bot already produced.
// CreatedAt is server-owned and set by AppendResultRef. Summary/SourceURL are
// sanitized by the store: control characters are stripped, the summary is
// capped and an invalid URL is dropped instead of failing the capture.
type ResultRef struct {
	ChatJID      string
	RequesterJID string
	MessageID    string
	Command      string
	Kind         string
	Summary      string
	SourceURL    string
	ItemOrdinal  int
	CreatedAt    int64
}

// AppendResultRef stores one result reference, expires old rows and prunes the
// chat+requester ring down to MaxResultRefsPerRequester persisted rows. It is
// idempotent for the same message id + item ordinal.
func (db *DB) AppendResultRef(ctx context.Context, rec ResultRef) error {
	rec.ChatJID = strings.TrimSpace(rec.ChatJID)
	rec.RequesterJID = strings.TrimSpace(rec.RequesterJID)
	rec.MessageID = strings.TrimSpace(rec.MessageID)
	rec.Command = strings.TrimSpace(rec.Command)
	rec.Kind = strings.TrimSpace(rec.Kind)
	if rec.ChatJID == "" || rec.RequesterJID == "" || rec.MessageID == "" ||
		rec.Command == "" || rec.Kind == "" || rec.ItemOrdinal < 1 ||
		len(rec.ChatJID) > maxResultRefFieldBytes || len(rec.RequesterJID) > maxResultRefFieldBytes ||
		len(rec.MessageID) > maxResultRefFieldBytes || len(rec.Command) > maxResultRefFieldBytes ||
		len(rec.Kind) > maxResultRefFieldBytes {
		return ErrResultRefInvalid
	}
	rec.Summary = resultRefText(rec.Summary, maxResultRefSummaryRunes)
	rec.SourceURL = resultRefURL(rec.SourceURL)
	now := nowMillis()
	cutoff := now - ResultRefTTL.Milliseconds()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM result_refs WHERE created_at < ?`, cutoff); err != nil {
			return fmt.Errorf("store: expire result refs: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO result_refs
			(chat_jid, requester_jid, message_id, item_ordinal, command, kind,
			 summary, source_url, created_at)
			VALUES (?,?,?,?,?,?,?,?,?)
			ON CONFLICT(chat_jid, message_id, item_ordinal) DO NOTHING`,
			rec.ChatJID, rec.RequesterJID, rec.MessageID, rec.ItemOrdinal, rec.Command,
			rec.Kind, rec.Summary, rec.SourceURL, now); err != nil {
			return fmt.Errorf("store: insert result ref: %w", err)
		}
		return pruneResultRefs(ctx, tx, rec.ChatJID, rec.RequesterJID)
	})
}

// pruneResultRefs enforces the persisted cap. Newest message groups win; within
// a message the lowest item ordinals are kept, so the surviving item numbers are
// exactly the numbers the user saw. It never renumbers a retained row.
func pruneResultRefs(ctx context.Context, tx *sql.Tx, chatJID, requesterJID string) error {
	groups, err := tx.QueryContext(ctx, `SELECT message_id FROM result_refs
		WHERE chat_jid = ? AND requester_jid = ?
		GROUP BY message_id
		ORDER BY MAX(rowid) DESC`,
		chatJID, requesterJID)
	if err != nil {
		return fmt.Errorf("store: list result ref groups: %w", err)
	}
	messageIDs := make([]string, 0, MaxResultRefsPerRequester)
	for groups.Next() {
		var id string
		if err := groups.Scan(&id); err != nil {
			groups.Close()
			return fmt.Errorf("store: scan result ref group: %w", err)
		}
		messageIDs = append(messageIDs, id)
	}
	if err := groups.Err(); err != nil {
		groups.Close()
		return fmt.Errorf("store: iterate result ref groups: %w", err)
	}
	groups.Close()

	keep := make([]int64, 0, MaxResultRefsPerRequester)
	for _, messageID := range messageIDs {
		if len(keep) >= MaxResultRefsPerRequester {
			break
		}
		rows, err := tx.QueryContext(ctx, `SELECT rowid FROM result_refs
			WHERE chat_jid = ? AND requester_jid = ? AND message_id = ?
			ORDER BY item_ordinal ASC LIMIT ?`,
			chatJID, requesterJID, messageID, MaxResultRefsPerRequester-len(keep))
		if err != nil {
			return fmt.Errorf("store: list result ref rows: %w", err)
		}
		for rows.Next() {
			var rowID int64
			if err := rows.Scan(&rowID); err != nil {
				rows.Close()
				return fmt.Errorf("store: scan result ref row: %w", err)
			}
			keep = append(keep, rowID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("store: iterate result ref rows: %w", err)
		}
		rows.Close()
	}
	if len(keep) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(keep)), ",")
	args := make([]any, 2+len(keep))
	args[0] = chatJID
	args[1] = requesterJID
	for i, rowID := range keep {
		args[i+2] = rowID
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM result_refs
		WHERE chat_jid = ? AND requester_jid = ? AND rowid NOT IN (`+placeholders+`)`, args...); err != nil {
		return fmt.Errorf("store: prune result refs: %w", err)
	}
	return nil
}

// ListResultRefs returns the live references for one chat+requester, newest
// first. Storage already enforces the cap, so this is a defensive LIMIT.
func (db *DB) ListResultRefs(ctx context.Context, chatJID, requesterJID string) ([]ResultRef, error) {
	rows, err := db.QueryContext(ctx, `SELECT chat_jid, requester_jid, message_id,
		item_ordinal, command, kind, summary, source_url, created_at
		FROM result_refs
		WHERE chat_jid = ? AND requester_jid = ? AND created_at >= ?
		ORDER BY created_at DESC, rowid DESC LIMIT ?`,
		strings.TrimSpace(chatJID), strings.TrimSpace(requesterJID),
		nowMillis()-ResultRefTTL.Milliseconds(), MaxResultRefsPerRequester)
	if err != nil {
		return nil, fmt.Errorf("store: list result refs: %w", err)
	}
	defer rows.Close()
	out := make([]ResultRef, 0, MaxResultRefsPerRequester)
	for rows.Next() {
		var rec ResultRef
		if err := rows.Scan(&rec.ChatJID, &rec.RequesterJID, &rec.MessageID, &rec.ItemOrdinal,
			&rec.Command, &rec.Kind, &rec.Summary, &rec.SourceURL, &rec.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan result ref: %w", err)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// ResultRefsForMessage returns the live references for one exact
// chat+requester+message id, ordered by the item ordinal the user saw. The
// requester filter is applied in SQL so a caller can never resolve another
// speaker's summary by quoting their message.
func (db *DB) ResultRefsForMessage(ctx context.Context, chatJID, requesterJID, messageID string) ([]ResultRef, error) {
	rows, err := db.QueryContext(ctx, `SELECT chat_jid, requester_jid, message_id,
		item_ordinal, command, kind, summary, source_url, created_at
		FROM result_refs
		WHERE chat_jid = ? AND requester_jid = ? AND message_id = ? AND created_at >= ?
		ORDER BY item_ordinal ASC`,
		strings.TrimSpace(chatJID), strings.TrimSpace(requesterJID), strings.TrimSpace(messageID),
		nowMillis()-ResultRefTTL.Milliseconds())
	if err != nil {
		return nil, fmt.Errorf("store: result refs for message: %w", err)
	}
	defer rows.Close()
	var out []ResultRef
	for rows.Next() {
		var rec ResultRef
		if err := rows.Scan(&rec.ChatJID, &rec.RequesterJID, &rec.MessageID, &rec.ItemOrdinal,
			&rec.Command, &rec.Kind, &rec.Summary, &rec.SourceURL, &rec.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan result ref: %w", err)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// DeleteResultRefs forgets every reference one requester has in one chat. It is
// the explicit scoped forget; it never touches another requester's rows.
func (db *DB) DeleteResultRefs(ctx context.Context, chatJID, requesterJID string) (int64, error) {
	var removed int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`DELETE FROM result_refs WHERE chat_jid = ? AND requester_jid = ?`,
			strings.TrimSpace(chatJID), strings.TrimSpace(requesterJID))
		if err != nil {
			return fmt.Errorf("store: delete result refs: %w", err)
		}
		removed, err = res.RowsAffected()
		return err
	})
	return removed, err
}

// DeleteExpiredResultRefs physically removes rows older than the logical 1h TTL.
// The read paths already filter by the same cutoff (hard logical expiry); this
// reclaims rows on the shared janitor's next successful tick (normally 1m).
// A stopped process or failed write can delay cleanup, never logical expiry.
func (db *DB) DeleteExpiredResultRefs(ctx context.Context, now time.Time) (int64, error) {
	var removed int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`DELETE FROM result_refs WHERE created_at < ?`,
			now.UnixMilli()-ResultRefTTL.Milliseconds())
		if err != nil {
			return fmt.Errorf("store: delete expired result refs: %w", err)
		}
		removed, err = res.RowsAffected()
		return err
	})
	return removed, err
}

// resultRefText strips control characters, collapses whitespace and caps the
// snippet at a rune boundary.
func resultRefText(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r == 0 || (r < 0x20 && r != '\n' && r != '\t') {
			return ' '
		}
		return r
	}, s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

// resultRefURL keeps a public absolute http(s) URL only; anything malformed is
// dropped rather than failing an already-accepted send.
func resultRefURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxResultRefURLBytes {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return raw
	}
	return ""
}
