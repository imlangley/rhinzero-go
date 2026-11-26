// group_list_persistence_test.go — per-group antilink/antitoxic lists live in
// features_json; prove they survive a store close/reopen with unknown keys.
package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestGroupListsPersistAcrossReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "lists.sqlite")
	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	const gid = "120363999999999999@g.us"
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO group_settings (group_jid, features_json, updated_at)
			VALUES (?, ?, 0)`, gid, `{"future_flag":"keepme"}`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupFeature(ctx, gid, func(f *GroupFeatures) {
		f.Antitoxic = true
		f.Links = []string{"chat.whatsapp.com", "t.me"}
		f.Badwords = []string{"budot"}
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	reopened, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	got, err := reopened.GetGroupFeatures(ctx, gid)
	if err != nil {
		t.Fatalf("get features: %v", err)
	}
	if !got.Antitoxic || !reflect.DeepEqual(got.Links, []string{"chat.whatsapp.com", "t.me"}) ||
		!reflect.DeepEqual(got.Badwords, []string{"budot"}) {
		t.Fatalf("reloaded features = %+v", got)
	}
	var raw string
	if err := reopened.QueryRowContext(ctx,
		`SELECT features_json FROM group_settings WHERE group_jid = ?`, gid).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, `"future_flag":"keepme"`) {
		t.Fatalf("unknown key lost: %s", raw)
	}
}
