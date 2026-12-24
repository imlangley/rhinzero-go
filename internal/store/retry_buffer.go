package store

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	wmstore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

const (
	retryKeep       = 30 * 24 * time.Hour
	retryPruneEvery = time.Hour
)

// retryBuffer keeps the bot's sent messages on disk so a phone that could not
// decrypt one can ask for it again after a restart. whatsmeow drops them after
// 7 days; this keeps them for 30.
type retryBuffer struct {
	wmstore.EventBuffer
	db     *DB
	ourJID string
	pruned atomic.Int64 // unix ms of the last prune
}

// RetryBuffer wraps the session's event buffer with the longer retention.
func (db *DB) RetryBuffer(inner wmstore.EventBuffer, ourJID types.JID) wmstore.EventBuffer {
	return &retryBuffer{EventBuffer: inner, db: db, ourJID: ourJID.String()}
}

// AddOutgoingEvent never fails a send: whatsmeow would drop the message when
// this copy cannot be stored, and the copy only matters for a rare retry.
func (b *retryBuffer) AddOutgoingEvent(ctx context.Context, chat types.JID, id types.MessageID, format string, plaintext []byte) error {
	if err := b.EventBuffer.AddOutgoingEvent(ctx, chat, id, format, plaintext); err != nil {
		slog.Warn("retry_buffer_store_failed", "err", err.Error())
	}
	return nil
}

// DeleteOldOutgoingEvents is called by whatsmeow on every send, so it works at
// most once an hour.
func (b *retryBuffer) DeleteOldOutgoingEvents(ctx context.Context) error {
	now := time.Now()
	last := b.pruned.Load()
	if now.UnixMilli()-last < retryPruneEvery.Milliseconds() || !b.pruned.CompareAndSwap(last, now.UnixMilli()) {
		return nil
	}
	if _, err := b.db.whatsmeowSQL.ExecContext(ctx, `DELETE FROM whatsmeow_retry_buffer WHERE our_jid = ? AND timestamp < ?`,
		b.ourJID, now.Add(-retryKeep).UnixMilli()); err != nil {
		slog.Warn("retry_buffer_prune_failed", "err", err.Error())
	}
	return nil
}
