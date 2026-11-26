// audio_list_repo.go — v1's global Data.audio {welcome:[], leave:[]}
// (toolkit/set/global.js:262). The lists are owner-managed and consumed by
// group join/leave notices (helpers/stubTypeMsg.js:125-129,209-213).
//
// v1 persisted the lists in one process-global JSON file with no bounds. v2
// stores each URL as a row in the app-data DB: append is atomic, the per-list
// cap is checked in the same transaction, and the config file is never touched
// (so its unknown operator fields stay byte-for-byte intact).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// AudioListSchemaSQL is the additive DDL appended as migration 6. The parent
// migration ledger owns the version; this file only describes its tables.
const AudioListSchemaSQL = `
CREATE TABLE welcome_audio (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	list_name  TEXT NOT NULL CHECK(list_name IN ('welcome','leave')),
	audio_url  TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX idx_welcome_audio_list ON welcome_audio(list_name);
`

const (
	// WelcomeAudioList and LeaveAudioList are the only v1 audio list names.
	WelcomeAudioList = "welcome"
	LeaveAudioList   = "leave"
	// MaxAudioListEntries bounds one list; v1 had no cap.
	MaxAudioListEntries = 32
	// MaxAudioURLBytes bounds one stored URL (path/query included).
	MaxAudioURLBytes = 2048
)

var (
	ErrAudioListInvalid = errors.New("store: audio list invalid")
	ErrAudioURLInvalid  = errors.New("store: audio URL invalid")
	ErrAudioListFull    = errors.New("store: audio list full")
)

// ValidAudioList reports whether name is one of the two v1 keys.
func ValidAudioList(name string) bool {
	return name == WelcomeAudioList || name == LeaveAudioList
}

// ValidAudioListURL checks only the wire shape: http(s), a host, no embedded
// credentials and no whitespace. Public-address/DNS validation belongs to the
// command trust boundary (ai/tools.ValidatePublicURL) and to every fetch hop.
func ValidAudioListURL(raw string) bool {
	if raw == "" || len(raw) > MaxAudioURLBytes || strings.IndexFunc(raw, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\r' || r == '\n'
	}) >= 0 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
}

// AppendAudioURL appends one URL to a global list. The cap is checked inside
// the same write transaction as the insert, so concurrent appends cannot
// exceed it. Nothing is overwritten or silently replaced on a bad value.
func (db *DB) AppendAudioURL(ctx context.Context, list, rawURL string) error {
	if !ValidAudioList(list) {
		return ErrAudioListInvalid
	}
	value := strings.TrimSpace(rawURL)
	if !ValidAudioListURL(value) {
		return ErrAudioURLInvalid
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM welcome_audio WHERE list_name = ?`, list).Scan(&n); err != nil {
			return fmt.Errorf("store: count audio list: %w", err)
		}
		if n >= MaxAudioListEntries {
			return ErrAudioListFull
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO welcome_audio (list_name, audio_url, created_at) VALUES (?, ?, ?)`,
			list, value, nowMillis()); err != nil {
			return fmt.Errorf("store: append audio URL: %w", err)
		}
		return nil
	})
}

// ListAudioURLs returns the list in insertion order. A corrupt list name is
// refused; an absent list is an empty slice, matching v1's optional chain.
func (db *DB) ListAudioURLs(ctx context.Context, list string) ([]string, error) {
	if !ValidAudioList(list) {
		return nil, ErrAudioListInvalid
	}
	rows, err := db.QueryContext(ctx,
		`SELECT audio_url FROM welcome_audio WHERE list_name = ? ORDER BY id`, list)
	if err != nil {
		return nil, fmt.Errorf("store: list audio URLs: %w", err)
	}
	defer rows.Close()
	urls := make([]string, 0)
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, fmt.Errorf("store: scan audio URL: %w", err)
		}
		urls = append(urls, value)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: audio URL rows: %w", err)
	}
	return urls, nil
}

// DeleteAudioURLs removes EVERY exact match in one list (v1
// `data.filter((a) => a !== t3)` at owner.js:1386). It returns the number of
// removed rows so the caller can report "not found" truthfully. No network or
// public-address check is needed here: deletion only compares stored strings
// and uses bound parameters.
func (db *DB) DeleteAudioURLs(ctx context.Context, list, rawURL string) (int64, error) {
	if !ValidAudioList(list) {
		return 0, ErrAudioListInvalid
	}
	value := strings.TrimSpace(rawURL)
	if !ValidAudioListURL(value) {
		return 0, ErrAudioURLInvalid
	}
	var removed int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`DELETE FROM welcome_audio WHERE list_name = ? AND audio_url = ?`, list, value)
		if err != nil {
			return fmt.Errorf("store: delete audio URL: %w", err)
		}
		removed, err = res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: audio delete count: %w", err)
		}
		return nil
	})
	return removed, err
}

// ClearAudioList removes every row for one list (v1 `delete Data.audio[t2]`
// for `all` at owner.js:1376-1379). The other list is never touched.
func (db *DB) ClearAudioList(ctx context.Context, list string) (int64, error) {
	if !ValidAudioList(list) {
		return 0, ErrAudioListInvalid
	}
	var removed int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM welcome_audio WHERE list_name = ?`, list)
		if err != nil {
			return fmt.Errorf("store: clear audio list: %w", err)
		}
		removed, err = res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: audio clear count: %w", err)
		}
		return nil
	})
	return removed, err
}
