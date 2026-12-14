// manual_warn.go — manual, admin-issued group warnings (.warn family).
//
// This is a DIFFERENT ledger from the automatic moderation ladder in
// group_features_repo.go (WarnUpsert): that one resets after 24h and kicks on
// the (max+1)th violation. A manual warning is recorded by a group admin
// against one member, never expires on its own, and stops at ManualWarnMax —
// the third warning only offers kick/forgive/cancel to the admin, it never
// auto-kicks. It reuses the existing group_warnings table under the
// warn_type "manual" (the composite primary key keeps it isolated from every
// automatic warn type and from other groups), so no schema change is needed.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ManualWarnType is the group_warnings discriminator for admin-issued warnings.
const ManualWarnType = "manual"

// ManualWarnMax is the manual warning ceiling; the third warning is the last
// counted value and only offers kick/forgive/cancel.
const ManualWarnMax = 3

// ManualWarnRow is one group member's manual warning count.
type ManualWarnRow struct {
	MemberJID string
	Count     int
}

// ManualWarnAdd increments one member's manual counter and returns the new
// value, capped at ManualWarnMax. A counter already at the ceiling is returned
// unchanged, so a repeated .warn re-offers the decision instead of counting past
// 3. The manual ladder has no window/expiry.
func (db *DB) ManualWarnAdd(ctx context.Context, groupJID, memberJID string, nowMS int64) (int, error) {
	count := 0
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		var cur int
		e := tx.QueryRowContext(ctx, `SELECT count FROM group_warnings
			WHERE group_jid = ? AND sender_jid = ? AND warn_type = ?`,
			groupJID, memberJID, ManualWarnType).Scan(&cur)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return fmt.Errorf("store: read manual warning: %w", e)
		}
		if e == nil {
			count = cur
		}
		if count >= ManualWarnMax {
			return nil
		}
		count++
		if _, e := tx.ExecContext(ctx, `INSERT INTO group_warnings
			(group_jid, sender_jid, warn_type, count, reset_at, updated_at)
			VALUES (?, ?, ?, ?, 0, ?)
			ON CONFLICT(group_jid, sender_jid, warn_type) DO UPDATE SET
				count = excluded.count, reset_at = 0, updated_at = excluded.updated_at`,
			groupJID, memberJID, ManualWarnType, count, nowMS); e != nil {
			return fmt.Errorf("store: upsert manual warning: %w", e)
		}
		return nil
	})
	return count, err
}

// ManualWarnDecrement lowers one member's manual counter by one (floor 0,
// deleting the row at zero) and returns the new value.
func (db *DB) ManualWarnDecrement(ctx context.Context, groupJID, memberJID string, nowMS int64) (int, error) {
	count := 0
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		var cur int
		e := tx.QueryRowContext(ctx, `SELECT count FROM group_warnings
			WHERE group_jid = ? AND sender_jid = ? AND warn_type = ?`,
			groupJID, memberJID, ManualWarnType).Scan(&cur)
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		if e != nil {
			return fmt.Errorf("store: read manual warning: %w", e)
		}
		if cur <= 1 {
			if _, e := tx.ExecContext(ctx, `DELETE FROM group_warnings
				WHERE group_jid = ? AND sender_jid = ? AND warn_type = ?`,
				groupJID, memberJID, ManualWarnType); e != nil {
				return fmt.Errorf("store: clear manual warning: %w", e)
			}
			return nil
		}
		count = cur - 1
		if _, e := tx.ExecContext(ctx, `UPDATE group_warnings SET count = ?, updated_at = ?
			WHERE group_jid = ? AND sender_jid = ? AND warn_type = ?`,
			count, nowMS, groupJID, memberJID, ManualWarnType); e != nil {
			return fmt.Errorf("store: decrement manual warning: %w", e)
		}
		return nil
	})
	return count, err
}

// ManualWarnClear removes one member's manual counter (no-op when absent).
func (db *DB) ManualWarnClear(ctx context.Context, groupJID, memberJID string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM group_warnings
			WHERE group_jid = ? AND sender_jid = ? AND warn_type = ?`,
			groupJID, memberJID, ManualWarnType); err != nil {
			return fmt.Errorf("store: clear manual warning: %w", err)
		}
		return nil
	})
}

// ManualWarnCount reads one member's manual counter (0 when absent).
func (db *DB) ManualWarnCount(ctx context.Context, groupJID, memberJID string) (int, error) {
	var count int
	err := db.QueryRowContext(ctx, `SELECT count FROM group_warnings
		WHERE group_jid = ? AND sender_jid = ? AND warn_type = ?`,
		groupJID, memberJID, ManualWarnType).Scan(&count)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: count manual warnings: %w", err)
	}
	return count, nil
}

// ManualWarnList returns one bounded page of a group's manual warnings plus the
// total row count, newest activity first.
func (db *DB) ManualWarnList(ctx context.Context, groupJID string, limit, offset int) ([]ManualWarnRow, int, error) {
	if limit <= 0 {
		limit = 10
	}
	if offset < 0 {
		offset = 0
	}
	var total int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM group_warnings
		WHERE group_jid = ? AND warn_type = ? AND count > 0`,
		groupJID, ManualWarnType).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count manual warnings: %w", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT sender_jid, count FROM group_warnings
		WHERE group_jid = ? AND warn_type = ? AND count > 0
		ORDER BY updated_at DESC, sender_jid LIMIT ? OFFSET ?`,
		groupJID, ManualWarnType, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list manual warnings: %w", err)
	}
	defer rows.Close()
	out := make([]ManualWarnRow, 0, limit)
	for rows.Next() {
		var row ManualWarnRow
		if err := rows.Scan(&row.MemberJID, &row.Count); err != nil {
			return nil, 0, fmt.Errorf("store: scan manual warning: %w", err)
		}
		out = append(out, row)
	}
	return out, total, rows.Err()
}
