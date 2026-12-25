package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Panel session lifetimes.
const (
	PanelSessionIdle = 12 * time.Hour
	PanelSessionMax  = 7 * 24 * time.Hour
)

// PanelSession is one signed-in browser. TokenHash is a digest, never the
// cookie value; AuthTag ties the session to the password it was opened with.
type PanelSession struct {
	TokenHash, AuthTag, Login, Device string
	CreatedAt, LastSeenAt             int64
	ConfirmedAt                       int64
}

// CreatePanelSession stores a new session.
func (db *DB) CreatePanelSession(ctx context.Context, s PanelSession) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO panel_sessions
			(token_hash, auth_tag, login, device, created_at, last_seen_at, confirmed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			s.TokenHash, s.AuthTag, s.Login, s.Device, s.CreatedAt, s.LastSeenAt, s.ConfirmedAt); err != nil {
			return fmt.Errorf("store: create panel session: %w", err)
		}
		return nil
	})
}

const panelSessionCols = `token_hash, auth_tag, login, device, created_at, last_seen_at, confirmed_at`

func scanPanelSession(row interface{ Scan(...any) error }) (PanelSession, error) {
	var s PanelSession
	err := row.Scan(&s.TokenHash, &s.AuthTag, &s.Login, &s.Device, &s.CreatedAt, &s.LastSeenAt, &s.ConfirmedAt)
	return s, err
}

// GetPanelSession returns a live session, or ErrNotFound when it is unknown,
// expired, or was opened with another password.
func (db *DB) GetPanelSession(ctx context.Context, tokenHash, authTag string, now time.Time) (PanelSession, error) {
	s, err := scanPanelSession(db.QueryRowContext(ctx, `SELECT `+panelSessionCols+` FROM panel_sessions
		WHERE token_hash = ? AND auth_tag = ? AND last_seen_at > ? AND created_at > ?`,
		tokenHash, authTag, now.Add(-PanelSessionIdle).UnixMilli(), now.Add(-PanelSessionMax).UnixMilli()))
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotFound
	}
	if err != nil {
		return s, fmt.Errorf("store: get panel session: %w", err)
	}
	return s, nil
}

// TouchPanelSession moves the idle deadline; confirmed also restarts the
// window in which irreversible actions need no new password.
func (db *DB) TouchPanelSession(ctx context.Context, tokenHash string, now time.Time, confirmed bool) error {
	q := `UPDATE panel_sessions SET last_seen_at = ? WHERE token_hash = ?`
	args := []any{now.UnixMilli(), tokenHash}
	if confirmed {
		q = `UPDATE panel_sessions SET last_seen_at = ?, confirmed_at = ? WHERE token_hash = ?`
		args = []any{now.UnixMilli(), now.UnixMilli(), tokenHash}
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(q, args...); err != nil {
			return fmt.Errorf("store: touch panel session: %w", err)
		}
		return nil
	})
}

// ListPanelSessions returns the live sessions of the current password.
func (db *DB) ListPanelSessions(ctx context.Context, authTag string, now time.Time) ([]PanelSession, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+panelSessionCols+` FROM panel_sessions
		WHERE auth_tag = ? AND last_seen_at > ? AND created_at > ? ORDER BY last_seen_at DESC LIMIT 100`,
		authTag, now.Add(-PanelSessionIdle).UnixMilli(), now.Add(-PanelSessionMax).UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("store: list panel sessions: %w", err)
	}
	defer rows.Close()
	var out []PanelSession
	for rows.Next() {
		s, err := scanPanelSession(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan panel session: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// DeletePanelSession signs one browser out; an empty hash signs all of them out.
func (db *DB) DeletePanelSession(ctx context.Context, tokenHash string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM panel_sessions WHERE ? = '' OR token_hash = ?`, tokenHash, tokenHash); err != nil {
			return fmt.Errorf("store: delete panel session: %w", err)
		}
		return nil
	})
}
