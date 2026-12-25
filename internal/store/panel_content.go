package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// panel_content.go lists the owner-made automatic answers of every chat and
// copies the live database.

const maxListedCustom = 2000

// ListAllCustomResponses returns every automatic answer, newest first. Payload
// is only filled for text answers.
func (db *DB) ListAllCustomResponses(ctx context.Context) ([]CustomResponse, error) {
	rows, err := db.QueryContext(ctx, `SELECT chat_jid, trig_key, leaf_kind, CASE leaf_kind WHEN 'text' THEN payload END, created_at, updated_at
		FROM custom_responses ORDER BY updated_at DESC, chat_jid, trig_key LIMIT ?`, maxListedCustom)
	if err != nil {
		return nil, fmt.Errorf("store: list all custom responses: %w", err)
	}
	defer rows.Close()
	var out []CustomResponse
	for rows.Next() {
		var r CustomResponse
		if err := rows.Scan(&r.ChatJID, &r.TriggerKey, &r.LeafKind, &r.Payload, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan custom response: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListAllCustomMediaCommands returns every media command, newest first.
func (db *DB) ListAllCustomMediaCommands(ctx context.Context) ([]CustomMediaCommand, error) {
	rows, err := db.QueryContext(ctx, `SELECT chat_jid, media_hash, command, args, created_at, updated_at
		FROM custom_media_cmds ORDER BY updated_at DESC, chat_jid, media_hash LIMIT ?`, maxListedCustom)
	if err != nil {
		return nil, fmt.Errorf("store: list all media commands: %w", err)
	}
	defer rows.Close()
	var out []CustomMediaCommand
	for rows.Next() {
		var c CustomMediaCommand
		if err := rows.Scan(&c.ChatJID, &c.MediaHash, &c.Command, &c.Args, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan media command: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Backup writes a consistent copy of the live app database to path, which must
// not exist yet. Writers carry on meanwhile.
func (db *DB) Backup(ctx context.Context, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("store: backup dir: %w", err)
	}
	// Create it first: SQLite accepts an empty file, and would make a new one
	// readable by others.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("store: backup file: %w", err)
	}
	if err = f.Close(); err == nil {
		err = db.copyTo(ctx, path)
	}
	if err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("store: backup: %w", err)
	}
	return nil
}

// copyTo uses a connection of its own: the readers refuse VACUUM, and the
// single writer must stay free.
func (db *DB) copyTo(ctx context.Context, path string) error {
	src, err := sql.Open("sqlite", db.path+"?"+dsnPragmas)
	if err != nil {
		return err
	}
	_, err = src.ExecContext(ctx, `VACUUM INTO ?`, path)
	return errors.Join(err, src.Close())
}
