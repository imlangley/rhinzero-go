package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestStatusContentRecordAndLookup(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	rec := StatusContent{
		StatusID:  "STATUS-1",
		MediaKind: "video",
		Mime:      "image/jpeg",
		Caption:   "waspadalah\r\n\r\nBroadcast from langg",
		Image:     []byte("thumb-bytes"),
	}
	if err := db.RecordStatusContent(ctx, rec); err != nil {
		t.Fatalf("record: %v", err)
	}
	got, ok, err := db.StatusContent(ctx, "STATUS-1")
	if err != nil || !ok {
		t.Fatalf("lookup ok=%v err=%v, want found", ok, err)
	}
	if got.MediaKind != "video" || got.Mime != "image/jpeg" ||
		got.Caption != "waspadalah\n\nBroadcast from langg" || string(got.Image) != "thumb-bytes" {
		t.Fatalf("record = %+v, want normalized caption + image", got)
	}
	// Same id replaces the row (idempotent).
	if err := db.RecordStatusContent(ctx, StatusContent{StatusID: "STATUS-1", Caption: "second"}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	got, ok, err = db.StatusContent(ctx, "STATUS-1")
	if err != nil || !ok || got.Caption != "second" || len(got.Image) != 0 {
		t.Fatalf("replaced = %+v ok=%v err=%v, want second without image", got, ok, err)
	}
	if _, ok, err := db.StatusContent(ctx, "missing"); err != nil || ok {
		t.Fatalf("unknown lookup ok=%v err=%v, want not found", ok, err)
	}
	if err := db.RecordStatusContent(ctx, StatusContent{}); !errors.Is(err, ErrStatusContentInvalid) {
		t.Fatalf("empty id err = %v, want ErrStatusContentInvalid", err)
	}
}

func TestStatusContentExpires(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	if err := db.RecordStatusContent(ctx, StatusContent{StatusID: "OLD", Caption: "old"}); err != nil {
		t.Fatalf("record: %v", err)
	}
	stale := nowMillis() - StatusContentTTL.Milliseconds() - 1000
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE bot_status_content SET created_ms = ? WHERE status_id = 'OLD'`, stale)
		return err
	}); err != nil {
		t.Fatalf("age row: %v", err)
	}
	if _, ok, err := db.StatusContent(ctx, "OLD"); err != nil || ok {
		t.Fatalf("expired lookup ok=%v err=%v, want not found", ok, err)
	}
}

func TestStatusContentRowCap(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	for i := 0; i < MaxStatusContentRows+5; i++ {
		if err := db.RecordStatusContent(ctx, StatusContent{
			StatusID: fmt.Sprintf("s-%03d", i), Caption: "c",
		}); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM bot_status_content`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != MaxStatusContentRows {
		t.Fatalf("rows = %d, want cap %d", n, MaxStatusContentRows)
	}
	if _, ok, _ := db.StatusContent(ctx, "s-000"); ok {
		t.Fatal("oldest row survived the cap")
	}
	if _, ok, _ := db.StatusContent(ctx, fmt.Sprintf("s-%03d", MaxStatusContentRows+4)); !ok {
		t.Fatal("newest row was pruned")
	}
}

// TestStatusContentTTLIsSevenDays pins the operator-approved retention.
func TestStatusContentTTLIsSevenDays(t *testing.T) {
	if StatusContentTTL != 7*24*time.Hour {
		t.Fatalf("StatusContentTTL = %v, want 7 days", StatusContentTTL)
	}
}

// TestStatusContentDropsOversizeImage pins the small cache guard: a vision
// image above the 16 MiB status cache cap is dropped (the caption still
// records), so one status can never park an unbounded blob in the store.
func TestStatusContentDropsOversizeImage(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	if err := db.RecordStatusContent(ctx, StatusContent{
		StatusID: "BIG", MediaKind: "image", Caption: "cap",
		Image: make([]byte, maxStatusImageBytes+1),
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	got, ok, err := db.StatusContent(ctx, "BIG")
	if err != nil || !ok {
		t.Fatalf("lookup ok=%v err=%v", ok, err)
	}
	if len(got.Image) != 0 {
		t.Fatalf("stored %d image bytes, want the oversize image dropped", len(got.Image))
	}
	if got.Caption != "cap" || got.MediaKind != "image" {
		t.Fatalf("record = %+v, want the caption kept without the image", got)
	}
}
