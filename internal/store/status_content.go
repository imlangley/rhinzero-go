// status_content.go — bounded retention of status (SW) content the bot posted.
//
// A reply to a WhatsApp status carries only the status's stanza id in
// ContextInfo (remoteJid=status@broadcast); the quoted leaf is omitted, so the
// AI turn would otherwise see "quoted content unavailable". When the bot posts a
// status itself (.bc mode sw / .upswgc) it records the caption and one
// vision-usable image (the image bytes, or a video's JPEG thumbnail) here,
// keyed by the sent status id. Only bot-posted statuses are stored; 7-day TTL,
// 200 rows. No secrets, no inbound/private chat content.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// StatusContentSchemaSQL is the additive DDL appended as migration 15.
const StatusContentSchemaSQL = `
CREATE TABLE IF NOT EXISTS bot_status_content (
	status_id  TEXT PRIMARY KEY,
	media_kind TEXT NOT NULL DEFAULT '',
	mime       TEXT NOT NULL DEFAULT '',
	caption    TEXT NOT NULL DEFAULT '',
	image      BLOB,
	created_ms INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_bot_status_content_expiry ON bot_status_content(created_ms);
`

const (
	// StatusContentTTL is the retention window for a recorded status.
	StatusContentTTL = 7 * 24 * time.Hour
	// MaxStatusContentRows is the hard row cap, pruned on write.
	MaxStatusContentRows = 200
	maxStatusIDBytes     = 256
	maxStatusMimeBytes   = 255
	// maxStatusCaptionRunes bounds the stored caption.
	maxStatusCaptionRunes = 4096
	// maxStatusImageBytes bounds the stored vision image to the shared local
	// status-cache guard; a larger payload is dropped (the caption still
	// records) instead of parking an unbounded blob in the store.
	maxStatusImageBytes = media.MaxStatusCacheBytes
)

// ErrStatusContentInvalid rejects a record missing its status id.
var ErrStatusContentInvalid = errors.New("store: status content invalid")

// StatusContent is one recorded bot-posted status. MediaKind is the transport's
// spec kind ("", "image", "video", "audio", "sticker"); Mime/Image describe the
// vision-usable image (the image bytes or a video thumbnail), never the video
// itself.
type StatusContent struct {
	StatusID  string
	MediaKind string
	Mime      string
	Caption   string
	Image     []byte
	CreatedMs int64
}

// RecordStatusContent stores one status, expires old rows and prunes the table
// to MaxStatusContentRows. It is idempotent for the same status id.
func (db *DB) RecordStatusContent(ctx context.Context, rec StatusContent) error {
	rec.StatusID = strings.TrimSpace(rec.StatusID)
	rec.MediaKind = strings.TrimSpace(rec.MediaKind)
	rec.Mime = strings.TrimSpace(rec.Mime)
	if rec.StatusID == "" || len(rec.StatusID) > maxStatusIDBytes {
		return ErrStatusContentInvalid
	}
	if len(rec.Mime) > maxStatusMimeBytes {
		rec.Mime = ""
	}
	rec.Caption = statusCaptionText(rec.Caption)
	if len(rec.Image) > maxStatusImageBytes {
		rec.Image = nil
	}
	now := nowMillis()
	cutoff := now - StatusContentTTL.Milliseconds()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM bot_status_content WHERE created_ms < ?`, cutoff); err != nil {
			return fmt.Errorf("store: expire status content: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO bot_status_content
			(status_id, media_kind, mime, caption, image, created_ms)
			VALUES (?,?,?,?,?,?)
			ON CONFLICT(status_id) DO UPDATE SET
				media_kind = excluded.media_kind, mime = excluded.mime,
				caption = excluded.caption, image = excluded.image,
				created_ms = excluded.created_ms`,
			rec.StatusID, rec.MediaKind, rec.Mime, rec.Caption, rec.Image, now); err != nil {
			return fmt.Errorf("store: insert status content: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM bot_status_content
			WHERE status_id NOT IN (
				SELECT status_id FROM bot_status_content
				ORDER BY created_ms DESC, rowid DESC LIMIT ?)`,
			MaxStatusContentRows); err != nil {
			return fmt.Errorf("store: prune status content: %w", err)
		}
		return nil
	})
}

// StatusContent returns one live recorded status. ok=false for an unknown or
// expired id (a write after expiry also prunes it).
func (db *DB) StatusContent(ctx context.Context, statusID string) (StatusContent, bool, error) {
	statusID = strings.TrimSpace(statusID)
	if statusID == "" || len(statusID) > maxStatusIDBytes {
		return StatusContent{}, false, nil
	}
	var rec StatusContent
	var image []byte
	err := db.QueryRowContext(ctx, `SELECT status_id, media_kind, mime, caption, image, created_ms
		FROM bot_status_content WHERE status_id = ? AND created_ms >= ?`,
		statusID, nowMillis()-StatusContentTTL.Milliseconds()).Scan(
		&rec.StatusID, &rec.MediaKind, &rec.Mime, &rec.Caption, &image, &rec.CreatedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return StatusContent{}, false, nil
	}
	if err != nil {
		return StatusContent{}, false, fmt.Errorf("store: get status content: %w", err)
	}
	if len(image) <= maxStatusImageBytes {
		rec.Image = image
	}
	return rec, true, nil
}

// statusCaptionText keeps newlines, strips control bytes and caps at a rune
// boundary.
func statusCaptionText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.Map(func(r rune) rune {
		if r == 0 || (r < 0x20 && r != '\n' && r != '\t') {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxStatusCaptionRunes {
		s = string([]rune(s)[:maxStatusCaptionRunes])
	}
	return s
}
