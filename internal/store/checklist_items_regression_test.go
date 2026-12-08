package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func TestChecklistItemDeleteStablePositionsAndReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "checklists.sqlite")
	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	c, err := db.CreateChecklist(ctx, "item-owner@lid", "Belanja", []string{"a", "b", "c"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.DeleteChecklistItem(ctx, c.OwnerJID, c.ChecklistID, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 2 || got.Items[0].Position != 1 || got.Items[1].Position != 3 || got.Items[1].Text != "c" {
		t.Fatalf("delete renumbered or changed items: %+v", got.Items)
	}
	if _, err := db.DeleteChecklistItem(ctx, c.OwnerJID, c.ChecklistID, 2, 3); !errors.Is(err, ErrItemOutOfRange) {
		t.Fatalf("repeat delete: %v", err)
	}
	if _, err := db.MarkChecklistItemDone(ctx, c.OwnerJID, c.ChecklistID, 2, 3); !errors.Is(err, ErrItemOutOfRange) {
		t.Fatalf("stale item ID changed a different item: %v", err)
	}
	if _, err := db.MarkChecklistItemDone(ctx, c.OwnerJID, c.ChecklistID, 1, 4); err != nil {
		t.Fatal(err)
	}
	got, err = db.DeleteChecklistItem(ctx, c.OwnerJID, c.ChecklistID, 3, 5)
	if err != nil || got.Status != ChecklistDone || len(got.Items) != 1 || !got.Items[0].Done {
		t.Fatalf("delete unfinished last item: %+v, %v", got, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := db.GetChecklist(ctx, c.OwnerJID, c.ChecklistID)
	if err != nil || !reflect.DeepEqual(loaded, got) {
		t.Fatalf("reopen = %+v, %v; want %+v", loaded, err, got)
	}
	got, err = db.DeleteChecklistItem(ctx, c.OwnerJID, c.ChecklistID, 1, 6)
	if err != nil || got.Status != ChecklistArchived || len(got.Items) != 0 {
		t.Fatalf("last delete = %+v, %v", got, err)
	}
	if _, err := db.GetChecklist(ctx, c.OwnerJID, c.ChecklistID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("archived get: %v", err)
	}
	if _, err := db.DeleteChecklistItem(ctx, c.OwnerJID, c.ChecklistID, 1, 7); !errors.Is(err, ErrNotFound) {
		t.Fatalf("archived delete: %v", err)
	}
}

func TestChecklistItemNoChangePreservesTimestamps(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	c, err := db.CreateChecklist(ctx, "same@lid", "List", []string{"a", "b"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	before, err := db.MarkChecklistItemDone(ctx, c.OwnerJID, c.ChecklistID, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.MarkChecklistItemDone(ctx, c.OwnerJID, c.ChecklistID, 1, 9); !errors.Is(err, ErrPersonalNoChange) {
		t.Fatalf("repeat done: %v", err)
	}
	after, err := db.GetChecklist(ctx, c.OwnerJID, c.ChecklistID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("no-op changed state: before %+v after %+v, %v", before, after, err)
	}
}

func TestChecklistItemOwnerIsolationAndCancel(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	c, err := db.CreateChecklist(ctx, "123@lid", "private", []string{"secret", "other"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, foreign := range []string{"123@s.whatsapp.net", "other@lid", ""} {
		if _, err := db.GetChecklist(ctx, foreign, c.ChecklistID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("foreign get %q: %v", foreign, err)
		}
		if _, err := db.DeleteChecklistItem(ctx, foreign, c.ChecklistID, 1, 2); !errors.Is(err, ErrNotFound) {
			t.Fatalf("foreign delete %q: %v", foreign, err)
		}
		if _, err := db.MarkChecklistItemDone(ctx, foreign, c.ChecklistID, 1, 2); !errors.Is(err, ErrNotFound) {
			t.Fatalf("foreign done %q: %v", foreign, err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.DeleteChecklistItem(canceled, c.OwnerJID, c.ChecklistID, 1, 3); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel delete: %v", err)
	}
	after, err := db.GetChecklist(ctx, c.OwnerJID, c.ChecklistID)
	if err != nil || !reflect.DeepEqual(c, after) {
		t.Fatalf("denied/canceled calls changed checklist: %+v, %v", after, err)
	}
}

func TestChecklistItemDeleteRollsBackOnStatusFailure(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	c, err := db.CreateChecklist(ctx, "owner@lid", "List", []string{"a", "b"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER reject_checklist_update BEFORE UPDATE ON personal_checklists
			BEGIN SELECT RAISE(ABORT, 'fixture abort'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteChecklistItem(ctx, c.OwnerJID, c.ChecklistID, 1, 2); err == nil {
		t.Fatal("delete committed despite status failure")
	}
	after, err := db.GetChecklist(ctx, c.OwnerJID, c.ChecklistID)
	if err != nil || !reflect.DeepEqual(c, after) {
		t.Fatalf("failed delete lost item: %+v, %v", after, err)
	}
}
