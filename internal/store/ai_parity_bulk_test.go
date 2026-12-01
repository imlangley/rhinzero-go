package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestAIParityBulkResetNamespace proves the bulk reset targets only verified
// namespaces (groups, or PN/LID private chats), atomically, and returns the
// deleted message count. Status/broadcast/newsletter/opaque chats, checklists,
// user facts and the rest of the DB stay untouched across a reopen.
func TestAIParityBulkResetNamespace(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app-data.sqlite")
	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatal(err)
	}
	const (
		group, private, lid = "120363000000000001@g.us", "6281111111111@s.whatsapp.net", "998877@lid"
		status, news        = "status@broadcast", "123456@newsletter"
	)
	for _, chat := range []string{group, private, lid} {
		for i := 0; i < 2; i++ {
			if err := db.AppendAIMessage(ctx, chat, "user", "user", "hi", 2); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, chat := range []string{status, news} {
		if err := db.AppendAIMessage(ctx, chat, "user", "user", "opaque", 1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.CreateChecklist(ctx, private, "Belanja", []string{"beras"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertUserFacts(ctx, private, private, []UserFact{{Key: "kota", Value: "Bandung"}}); err != nil {
		t.Fatal(err)
	}
	ids, err := db.AIChatIDs(ctx, true)
	if err != nil || len(ids) != 1 || ids[0] != group {
		t.Fatalf("group ids=%v err=%v", ids, err)
	}
	ids, err = db.AIChatIDs(ctx, false)
	if err != nil || len(ids) != 2 || ids[0] != private || ids[1] != lid {
		t.Fatalf("private ids=%v err=%v, want only PN/LID", ids, err)
	}

	removed, err := db.ResetAIAllChats(ctx, true)
	if err != nil || removed != 2 {
		t.Fatalf("group removed=%d err=%v, want 2", removed, err)
	}
	removed, err = db.ResetAIAllChats(ctx, false)
	if err != nil || removed != 4 {
		t.Fatalf("private removed=%d err=%v, want 4", removed, err)
	}
	for _, chat := range []string{group, private, lid} {
		if n, _ := db.CountAIMessages(ctx, chat); n != 0 {
			t.Fatalf("%s rows=%d after reset", chat, n)
		}
	}
	for _, chat := range []string{status, news} {
		if n, _ := db.CountAIMessages(ctx, chat); n != 1 {
			t.Fatalf("opaque %s rows=%d, want untouched", chat, n)
		}
	}
	if lists, err := db.ListChecklists(ctx, private, 10); err != nil || len(lists) != 1 {
		t.Fatalf("checklist lost: %v err=%v", lists, err)
	}
	if facts, err := db.ListUserFacts(ctx, private, private); err != nil || len(facts) != 1 {
		t.Fatalf("user facts lost: %v err=%v", facts, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen: the deletes are durable and the opaque chats are still there.
	db, err = Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if n, _ := db.CountAIMessages(ctx, private); n != 0 {
		t.Fatalf("reopened private rows=%d", n)
	}
	if n, _ := db.CountAIMessages(ctx, status); n != 1 {
		t.Fatalf("reopened status rows=%d", n)
	}
}
