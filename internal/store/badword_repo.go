// badword_repo.go — v1's GLOBAL Data.badwords keyword blocklist
// (helpers/Events/owner.js:1273-1311 `.badword`, enforced by
// helpers/eventHub/dispatcher.js:168-183 for `badword: true` commands).
//
// v1 held one process-global array with no bound; v2 stores each word as a row
// so the list survives a restart and an over-long/corrupt import can never grow
// it without limit. This is the OWNER's global list — it is distinct from the
// per-group `.antitoxic` words kept in GroupFeatures.Badwords.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// BadwordSchemaSQL is the additive DDL appended as migration 7. The parent
// migration ledger owns the version; this file only describes its table.
const BadwordSchemaSQL = `
CREATE TABLE global_badwords (
	word       TEXT PRIMARY KEY,
	created_at INTEGER NOT NULL
);
`

const (
	// MinBadwordRunes is v1's lower floor: the handler drops any word shorter
	// than 2 characters (owner.js:1288 `.filter((a) => a.length > 1)`).
	MinBadwordRunes = 2
	// MaxBadwordRunes bounds one stored word (v1 had no upper bound).
	MaxBadwordRunes = 64
	// MaxBadwords bounds the whole list (v1 had no cap).
	MaxBadwords = 500
)

var (
	ErrBadwordInvalid = errors.New("store: badword invalid")
	ErrBadwordFull    = errors.New("store: badword list full")
)

// NormalizeBadword trims and validates one stored word against the rune floor
// and ceiling. It is the single validity contract shared by the command and the
// migrator.
func NormalizeBadword(raw string) (string, bool) {
	w := strings.TrimSpace(raw)
	n := len([]rune(w))
	if n < MinBadwordRunes || n > MaxBadwordRunes {
		return "", false
	}
	return w, true
}

// ListBadwords returns the global list in insertion order.
func (db *DB) ListBadwords(ctx context.Context) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT word FROM global_badwords ORDER BY rowid`)
	if err != nil {
		return nil, fmt.Errorf("store: list badwords: %w", err)
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var w string
		if err := rows.Scan(&w); err != nil {
			return nil, fmt.Errorf("store: scan badword: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// AddBadwords inserts the valid, deduped words and returns those newly added.
// An invalid/empty input list returns ErrBadwordInvalid; exceeding the cap
// returns ErrBadwordFull and writes nothing. Equal words are idempotent.
func (db *DB) AddBadwords(ctx context.Context, words []string) ([]string, error) {
	accepted, ok := validDedupedBadwords(words)
	if !ok {
		return nil, ErrBadwordInvalid
	}
	var added []string
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM global_badwords`).Scan(&count); err != nil {
			return fmt.Errorf("store: count badwords: %w", err)
		}
		for _, w := range accepted {
			var exists int
			e := tx.QueryRowContext(ctx, `SELECT 1 FROM global_badwords WHERE word = ?`, w).Scan(&exists)
			if e == nil {
				continue // already stored: idempotent, not counted
			}
			if !errors.Is(e, sql.ErrNoRows) {
				return fmt.Errorf("store: check badword: %w", e)
			}
			if count >= MaxBadwords {
				return ErrBadwordFull
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO global_badwords (word, created_at) VALUES (?, ?)`, w, nowMillis()); err != nil {
				return fmt.Errorf("store: insert badword: %w", err)
			}
			count++
			added = append(added, w)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return added, nil
}

// DeleteBadwords removes every exact match and returns the number of rows
// removed (0 when none of the words were stored). Bound parameters only.
func (db *DB) DeleteBadwords(ctx context.Context, words []string) (int64, error) {
	accepted, ok := validDedupedBadwords(words)
	if !ok {
		return 0, ErrBadwordInvalid
	}
	var removed int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, w := range accepted {
			res, err := tx.ExecContext(ctx, `DELETE FROM global_badwords WHERE word = ?`, w)
			if err != nil {
				return fmt.Errorf("store: delete badword: %w", err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("store: delete badword count: %w", err)
			}
			removed += n
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

// validDedupedBadwords normalizes, drops invalid words, and dedupes (exact
// match, case-sensitive — v1's Set dedupe). ok=false when the input carries no
// valid word at all.
func validDedupedBadwords(words []string) ([]string, bool) {
	out := make([]string, 0, len(words))
	seen := make(map[string]bool, len(words))
	for _, raw := range words {
		w, valid := NormalizeBadword(raw)
		if !valid || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out, len(out) > 0
}
