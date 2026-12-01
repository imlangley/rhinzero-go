package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestBotActionRecordAndLookup(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)

	first := BotAction{ChatJID: "120363000000000001@g.us", MessageID: "m1",
		RequesterJID: "628111@s.whatsapp.net", Command: "sticker",
		Kind: "sticker", Detail: "private body https://example.invalid"}
	if err := db.AppendBotAction(ctx, first); err != nil {
		t.Fatalf("append first: %v", err)
	}
	second := first
	second.MessageID = "m2"
	second.Detail = "caption must not persist"
	if err := db.AppendBotAction(ctx, second); err != nil {
		t.Fatalf("append second: %v", err)
	}

	got, ok, err := db.GetBotAction(ctx, first.ChatJID, "m1")
	if err != nil || !ok {
		t.Fatalf("get m1: ok=%v err=%v", ok, err)
	}
	if got.RequesterJID != first.RequesterJID || got.Command != "sticker" ||
		got.Kind != "sticker" || got.Detail != "" || got.CreatedAt == 0 {
		t.Fatalf("m1 row = %+v", got)
	}
	if _, ok, err := db.GetBotAction(ctx, "other@g.us", "m1"); err != nil || ok {
		t.Fatalf("cross-chat lookup: ok=%v err=%v, want absent", ok, err)
	}
	if _, ok, err := db.GetBotAction(ctx, first.ChatJID, "missing"); err != nil || ok {
		t.Fatalf("missing lookup: ok=%v err=%v, want absent", ok, err)
	}

	recent, err := db.ListBotActions(ctx, first.ChatJID, first.RequesterJID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(recent) != 2 || recent[0].MessageID != "m2" || recent[1].MessageID != "m1" {
		t.Fatalf("recent = %+v, want newest-first m2,m1", recent)
	}
	other, err := db.ListBotActions(ctx, first.ChatJID, "628999@s.whatsapp.net")
	if err != nil || len(other) != 0 {
		t.Fatalf("other requester list = %v, err=%v", other, err)
	}
}

func TestBotActionBoundsExpiryAndValidity(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const chat = "120363000000000002@g.us"
	const user = "628222@s.whatsapp.net"

	for i := 0; i < MaxBotActionsPerRequester+2; i++ {
		rec := BotAction{ChatJID: chat, MessageID: "b" + string(rune('a'+i)),
			RequesterJID: user, Command: "ai", Kind: "text", Detail: "d"}
		if err := db.AppendBotAction(ctx, rec); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	recent, err := db.ListBotActions(ctx, chat, user)
	if err != nil {
		t.Fatalf("list bounded: %v", err)
	}
	if len(recent) != MaxBotActionsPerRequester {
		t.Fatalf("kept %d rows, want %d", len(recent), MaxBotActionsPerRequester)
	}
	if _, ok, _ := db.GetBotAction(ctx, chat, "ba"); ok {
		t.Fatal("oldest row ba should have been pruned")
	}
	if _, ok, _ := db.GetBotAction(ctx, chat, "bc"); !ok {
		t.Fatal("newest row bc missing")
	}

	// The same message id is a different record in another chat.
	other := BotAction{ChatJID: "120363000000000003@g.us", MessageID: "bc",
		RequesterJID: user, Command: "ai", Kind: "text", Detail: "other"}
	if err := db.AppendBotAction(ctx, other); err != nil {
		t.Fatalf("append other chat: %v", err)
	}
	if got, ok, _ := db.GetBotAction(ctx, other.ChatJID, "bc"); !ok || got.ChatJID != other.ChatJID {
		t.Fatalf("same-id other chat = %+v ok=%v", got, ok)
	}

	// Expiry is derived from the server timestamp: an old row is invisible.
	old := nowMillis() - BotActionTTL.Milliseconds() - 1000
	execBotAction(t, db, `UPDATE bot_actions SET created_at = ? WHERE chat_jid = ? AND message_id = ?`,
		old, chat, "bc")
	if _, ok, err := db.GetBotAction(ctx, chat, "bc"); err != nil || ok {
		t.Fatalf("expired get: ok=%v err=%v", ok, err)
	}
	expired, err := db.ListBotActions(ctx, chat, user)
	if err != nil {
		t.Fatalf("list expired: %v", err)
	}
	for _, rec := range expired {
		if rec.MessageID == "bc" {
			t.Fatal("expired row still listed")
		}
	}

	if err := db.AppendBotAction(ctx, BotAction{ChatJID: chat, MessageID: "", RequesterJID: user,
		Command: "ai", Kind: "text"}); !errors.Is(err, ErrBotActionInvalid) {
		t.Fatalf("empty id err = %v, want ErrBotActionInvalid", err)
	}
	if err := db.AppendBotAction(ctx, BotAction{ChatJID: chat, MessageID: "x",
		RequesterJID: user, Command: "", Kind: "text"}); !errors.Is(err, ErrBotActionInvalid) {
		t.Fatalf("empty command err = %v, want ErrBotActionInvalid", err)
	}
	long := BotAction{ChatJID: chat, MessageID: "long", RequesterJID: user,
		Command: "ai", Kind: "text", Detail: "long body with https://example.invalid/secret"}
	if err := db.AppendBotAction(ctx, long); err != nil {
		t.Fatalf("append long detail: %v", err)
	}
	got, ok, _ := db.GetBotAction(ctx, chat, "long")
	if !ok || got.Detail != "" {
		t.Fatalf("long detail persisted: %q ok=%v, want empty", got.Detail, ok)
	}

	removed, err := db.ClearBotActions(ctx, chat)
	if err != nil || removed == 0 {
		t.Fatalf("clear: removed=%d err=%v", removed, err)
	}
	if left, _ := db.ListBotActions(ctx, chat, user); len(left) != 0 {
		t.Fatalf("clear left %d rows", len(left))
	}
}

// TestBotActionUpgradeFromV8 proves the additive migration 9 applies to an
// already-v8 database without touching existing rows.
func TestBotActionUpgradeFromV8(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app-data.sqlite")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatalf("create ledger: %v", err)
	}
	for _, m := range migrations {
		if m.version > 8 {
			break
		}
		if _, err := raw.Exec(m.sql); err != nil {
			t.Fatalf("apply v%d: %v", m.version, err)
		}
		if _, err := raw.Exec(`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?,?,?)`,
			m.version, m.name, upgradeTS); err != nil {
			t.Fatalf("record v%d: %v", m.version, err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO user_profiles (jid, plan, credits, created_at, updated_at)
		VALUES (?, 'pro', 10, ?, ?)`, upgradePNJID, upgradeTS, upgradeTS); err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}

	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("open upgraded: %v", err)
	}
	defer db.Close()
	var plan string
	var credits int
	if err := db.QueryRow(`SELECT plan, credits FROM user_profiles WHERE jid = ?`, upgradePNJID).
		Scan(&plan, &credits); err != nil {
		t.Fatalf("read preserved profile: %v", err)
	}
	if plan != "pro" || credits != 10 {
		t.Fatalf("profile drifted: plan=%q credits=%d", plan, credits)
	}
	var version int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	if version != len(migrations) {
		t.Fatalf("schema version = %d, want %d", version, len(migrations))
	}
	if err := db.AppendBotAction(ctx, BotAction{ChatJID: "chat@g.us", MessageID: "after",
		RequesterJID: "u@s.whatsapp.net", Command: "ai", Kind: "text"}); err != nil {
		t.Fatalf("use migrated table: %v", err)
	}
}

func execBotAction(t *testing.T, db *DB, q string, args ...any) {
	t.Helper()
	if err := db.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(q, args...)
		return err
	}); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}
