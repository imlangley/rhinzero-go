package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
)

func seedPrefixHistory(t *testing.T, db *DB, chat string, n int) []AIMessage {
	t.Helper()
	seed := make([]AIMessage, n)
	for i := range seed {
		seed[i] = AIMessage{
			ChatJID: chat, SenderJID: fmt.Sprintf("s%d@s.whatsapp.net", i%2),
			Role: "user", Content: fmt.Sprintf("m%d", i), TokenEst: int64(10 + i),
			CreatedAt: int64(1000 + i),
		}
	}
	if err := db.ReplaceCompactedHistory(context.Background(), chat, "old summary", seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	return seed
}

func TestAIHistoryPrefixListCountAndCompact(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const chat = "prefix@g.us"
	seedPrefixHistory(t, db, chat, 8)

	count, err := db.CountAIMessages(ctx, chat)
	if err != nil || count != 8 {
		t.Fatalf("count = %d err=%v, want 8", count, err)
	}
	if got, err := db.ListAIPrefix(ctx, chat, 0); err != nil || len(got) != 0 {
		t.Fatalf("zero limit = %+v err=%v", got, err)
	}
	prefix, err := db.ListAIPrefix(ctx, chat, 3)
	if err != nil || len(prefix) != 3 || prefix[0].Content != "m0" ||
		prefix[1].Content != "m1" || prefix[2].Content != "m2" {
		t.Fatalf("prefix = %+v err=%v", prefix, err)
	}

	// Append after the snapshot: this row is newer than the cutoff and must
	// survive with its exact id/sender/content/timestamp/token estimate.
	if err := db.AppendAIMessage(ctx, chat, "future@s.whatsapp.net", "user", "future", 99); err != nil {
		t.Fatalf("append future: %v", err)
	}
	all, err := db.ListAIMessages(ctx, chat, 0)
	if err != nil || len(all) != 9 {
		t.Fatalf("all rows = %d err=%v", len(all), err)
	}
	future := all[len(all)-1]

	removed, err := db.CompactAIPrefix(ctx, chat, "old summary",
		prefix[0].ID, prefix[2].ID, len(prefix), "new summary")
	if err != nil || removed != 3 {
		t.Fatalf("compact removed=%d err=%v", removed, err)
	}
	rows, err := db.ListAIMessages(ctx, chat, 0)
	if err != nil || len(rows) != 6 {
		t.Fatalf("remaining = %d err=%v, want 6", len(rows), err)
	}
	if rows[0].Content != "m3" || rows[len(rows)-1].ID != future.ID ||
		rows[len(rows)-1].SenderJID != future.SenderJID ||
		rows[len(rows)-1].CreatedAt != future.CreatedAt ||
		rows[len(rows)-1].TokenEst != future.TokenEst {
		t.Fatalf("tail changed: first=%+v last=%+v future=%+v", rows[0], rows[len(rows)-1], future)
	}
	summary, total, err := db.GetAIChatState(ctx, chat)
	if err != nil || summary != "new summary" || total != 174 {
		t.Fatalf("state summary=%q total=%d err=%v, want 174", summary, total, err)
	}

	// Stale summary: nothing changes.
	if _, err := db.CompactAIPrefix(ctx, chat, "old summary",
		rows[0].ID, rows[0].ID, 1, "stale"); !errors.Is(err, ErrAIPrefixConflict) {
		t.Fatalf("stale summary err = %v, want ErrAIPrefixConflict", err)
	}
	// Stale cutoff/count: the old ids no longer exist.
	if _, err := db.CompactAIPrefix(ctx, chat, "new summary",
		prefix[0].ID, prefix[2].ID, len(prefix), "stale"); !errors.Is(err, ErrAIPrefixConflict) {
		t.Fatalf("stale cutoff err = %v, want ErrAIPrefixConflict", err)
	}
	after, err := db.ListAIMessages(ctx, chat, 0)
	if err != nil || len(after) != len(rows) {
		t.Fatalf("conflict changed rows: %d err=%v", len(after), err)
	}
}

func TestAIHistoryPrefixLegacyNoState(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const chat = "legacy@g.us"
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		for i := 0; i < 2; i++ {
			if _, err := tx.Exec(`INSERT INTO ai_messages
				(chat_jid, sender_jid, role, content, token_est, created_at)
				VALUES (?,?,?,?,?,?)`, chat, "u@s.whatsapp.net", "user",
				fmt.Sprintf("legacy-%d", i), 5, 2000+i); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed legacy: %v", err)
	}
	prefix, err := db.ListAIPrefix(ctx, chat, 2)
	if err != nil || len(prefix) != 2 {
		t.Fatalf("legacy prefix = %+v err=%v", prefix, err)
	}
	removed, err := db.CompactAIPrefix(ctx, chat, "",
		prefix[0].ID, prefix[1].ID, 2, "legacy summary")
	if err != nil || removed != 2 {
		t.Fatalf("legacy compact removed=%d err=%v", removed, err)
	}
	summary, total, err := db.GetAIChatState(ctx, chat)
	if err != nil || summary != "legacy summary" || total != 0 {
		t.Fatalf("legacy state = %q/%d err=%v", summary, total, err)
	}
}

func TestAIHistoryPrefixSQLFailureLeavesRows(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const chat = "sqlfailprefix@g.us"
	seedPrefixHistory(t, db, chat, 4)
	prefix, err := db.ListAIPrefix(ctx, chat, 2)
	if err != nil || len(prefix) != 2 {
		t.Fatalf("prefix = %+v err=%v", prefix, err)
	}
	if err := db.writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	if _, err := db.CompactAIPrefix(ctx, chat, "old summary",
		prefix[0].ID, prefix[1].ID, 2, "failed"); err == nil {
		t.Fatal("compact with closed writer returned nil")
	}
	rows, err := db.ListAIMessages(ctx, chat, 0)
	if err != nil || len(rows) != 4 {
		t.Fatalf("SQL failure changed rows: %d err=%v", len(rows), err)
	}
	summary, _, err := db.GetAIChatState(ctx, chat)
	if err != nil || summary != "old summary" {
		t.Fatalf("SQL failure changed summary: %q err=%v", summary, err)
	}
}

func TestAIHistoryPrefixCanceledLeavesRows(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const chat = "cancelprefix@g.us"
	seedPrefixHistory(t, db, chat, 4)
	prefix, err := db.ListAIPrefix(ctx, chat, 2)
	if err != nil || len(prefix) != 2 {
		t.Fatalf("prefix = %+v err=%v", prefix, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.CompactAIPrefix(canceled, chat, "old summary",
		prefix[0].ID, prefix[1].ID, 2, "canceled"); err == nil {
		t.Fatal("canceled compact returned nil")
	}
	rows, err := db.ListAIMessages(ctx, chat, 0)
	if err != nil || len(rows) != 4 {
		t.Fatalf("canceled compact changed rows: %d err=%v", len(rows), err)
	}
	summary, _, err := db.GetAIChatState(ctx, chat)
	if err != nil || summary != "old summary" {
		t.Fatalf("canceled compact changed summary: %q err=%v", summary, err)
	}
}
