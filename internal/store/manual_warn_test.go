package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestManualWarnStore pins the manual ledger contract: capped at 3, no 24h
// expiry, isolated from the automatic warn types and from other groups.
func TestManualWarnStore(t *testing.T) {
	ctx := context.Background()
	opts := Options{AppDataPath: filepath.Join(t.TempDir(), "manual.sqlite")}
	db, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UnixMilli()
	const group = "120363021212121212@g.us"
	const member = "628222222222@s.whatsapp.net"

	for want := 1; want <= ManualWarnMax; want++ {
		got, err := db.ManualWarnAdd(ctx, group, member, now)
		if err != nil {
			t.Fatalf("add #%d: %v", want, err)
		}
		if got != want {
			t.Fatalf("add #%d = %d, want %d", want, got, want)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	db = reopened
	if got, err := db.ManualWarnCount(ctx, group, member); err != nil || got != ManualWarnMax {
		t.Fatalf("count after reopen = %d, err=%v", got, err)
	}
	if got, err := db.ManualWarnAdd(ctx, group, member, now); err != nil || got != ManualWarnMax {
		t.Fatalf("capped add = %d err=%v, want %d", got, err, ManualWarnMax)
	}

	// A manual counter never expires: a decade later it still increments.
	const other = "628333333333@s.whatsapp.net"
	future := now + 10*365*24*60*60*1000
	if got, err := db.ManualWarnAdd(ctx, group, other, now); err != nil || got != 1 {
		t.Fatalf("fresh add = %d err=%v, want 1", got, err)
	}
	if got, err := db.ManualWarnAdd(ctx, group, other, future); err != nil || got != 2 {
		t.Fatalf("add after 10y = %d err=%v, want 2 (no expiry)", got, err)
	}

	// Decrement floors at 0 and deletes the row.
	for want := 1; want >= 0; want-- {
		got, err := db.ManualWarnDecrement(ctx, group, other, now)
		if err != nil || got != want {
			t.Fatalf("decrement = %d err=%v, want %d", got, err, want)
		}
	}
	if got, err := db.ManualWarnDecrement(ctx, group, other, now); err != nil || got != 0 {
		t.Fatalf("decrement below zero = %d err=%v, want 0", got, err)
	}
	if got, err := db.ManualWarnCount(ctx, group, other); err != nil || got != 0 {
		t.Fatalf("count after clear = %d err=%v", got, err)
	}

	// Automatic warn types stay isolated from the manual counter.
	if _, err := db.WarnUpsert(ctx, group, member, "antibot", 3, now); err != nil {
		t.Fatalf("auto warn: %v", err)
	}
	if got, err := db.ManualWarnCount(ctx, group, member); err != nil || got != ManualWarnMax {
		t.Fatalf("manual count after auto write = %d err=%v, want %d", got, err, ManualWarnMax)
	}

	// Another group is untouched.
	if _, err := db.ManualWarnAdd(ctx, "999@g.us", member, now); err != nil {
		t.Fatalf("other group add: %v", err)
	}
	if got, err := db.ManualWarnCount(ctx, group, member); err != nil || got != ManualWarnMax {
		t.Fatalf("group A count after group B write = %d err=%v", got, err)
	}

	// Clear removes the row.
	if err := db.ManualWarnClear(ctx, group, member); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if got, err := db.ManualWarnCount(ctx, group, member); err != nil || got != 0 {
		t.Fatalf("count after clear = %d err=%v", got, err)
	}
}

func TestManualWarnListPaging(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	now := time.Now().UnixMilli()
	const group = "120363021212121212@g.us"
	for i := 0; i < 12; i++ {
		member := "6285555" + string(rune('a'+i)) + "@s.whatsapp.net"
		if _, err := db.ManualWarnAdd(ctx, group, member, now+int64(i)); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	page1, total, err := db.ManualWarnList(ctx, group, 10, 0)
	if err != nil || total != 12 || len(page1) != 10 {
		t.Fatalf("page1 len=%d total=%d err=%v", len(page1), total, err)
	}
	page2, total, err := db.ManualWarnList(ctx, group, 10, 10)
	if err != nil || total != 12 || len(page2) != 2 {
		t.Fatalf("page2 len=%d total=%d err=%v", len(page2), total, err)
	}
	if rows, total, err := db.ManualWarnList(ctx, "999@g.us", 10, 0); err != nil || total != 0 || len(rows) != 0 {
		t.Fatalf("empty group rows=%d total=%d err=%v", len(rows), total, err)
	}
}
