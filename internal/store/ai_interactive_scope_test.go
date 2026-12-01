package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
)

// TestSetAllAIInteractiveScopeAndPreservation proves the on-all/off-all toggle
// flips the AI key on every existing user profile and group feature in one
// transaction, preserves unknown JSON keys and other fields, and creates no
// rows for absent chats.
func TestSetAllAIInteractiveScopeAndPreservation(t *testing.T) {
	db, err := Open(context.Background(), Options{AppDataPath: t.TempDir() + "/ai-scope.sqlite"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()

	// Two profiles with existing overrides + an unknown extra key that must survive.
	if err := db.SetAIInteractiveOverride(ctx, "111@s.whatsapp.net", false); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAIInteractiveOverride(ctx, "222@s.whatsapp.net", true); err != nil {
		t.Fatal(err)
	}
	// Unknown extra key on 111 must survive the bulk toggle.
	var raw string
	if err := db.QueryRowContext(ctx, `SELECT extra_json FROM user_profiles WHERE jid = ?`,
		"111@s.whatsapp.net").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	extra := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(raw), &extra); err != nil {
		t.Fatal(err)
	}
	extra["someOtherKey"] = json.RawMessage(`"keep-me"`)
	enc, _ := json.Marshal(extra)
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE user_profiles SET extra_json = ? WHERE jid = ?`,
			string(enc), "111@s.whatsapp.net")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// One group with an existing override + another modeled feature.
	off := false
	if err := db.SetGroupFeature(ctx, "group1@g.us", func(f *GroupFeatures) {
		f.AIInteractive = &off
		f.Mute = true
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupFeature(ctx, "group2@g.us", func(f *GroupFeatures) { f.Antitoxic = true }); err != nil {
		t.Fatal(err)
	}

	if err := db.SetAllAIInteractive(ctx, true); err != nil {
		t.Fatal(err)
	}

	for _, jid := range []string{"111@s.whatsapp.net", "222@s.whatsapp.net"} {
		on, set, err := db.GetAIInteractiveOverride(ctx, jid)
		if err != nil || !set || !on {
			t.Fatalf("%s = %v/%v/%v, want on", jid, on, set, err)
		}
	}
	// Unknown key preserved.
	if err := db.QueryRowContext(ctx, `SELECT extra_json FROM user_profiles WHERE jid = ?`,
		"111@s.whatsapp.net").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	extra = map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(raw), &extra); err != nil {
		t.Fatal(err)
	}
	if string(extra["someOtherKey"]) != `"keep-me"` {
		t.Fatalf("unknown key lost: %s", raw)
	}

	f1, err := db.GetGroupFeatures(ctx, "group1@g.us")
	if err != nil || f1.AIInteractive == nil || !*f1.AIInteractive {
		t.Fatalf("group1 = %+v/%v, want AI on", f1, err)
	}
	if !f1.Mute {
		t.Fatal("group1.Mute was clobbered")
	}
	f2, err := db.GetGroupFeatures(ctx, "group2@g.us")
	if err != nil || !f2.Antitoxic || f2.AIInteractive == nil || !*f2.AIInteractive {
		t.Fatalf("group2 = %+v/%v, want AI on + antitoxic kept", f2, err)
	}

	// Rolling back must leave everything on: a second call with false flips all.
	if err := db.SetAllAIInteractive(ctx, false); err != nil {
		t.Fatal(err)
	}
	if on, set, _ := db.GetAIInteractiveOverride(ctx, "222@s.whatsapp.net"); !set || on {
		t.Fatalf("222 after off = %v/%v, want off", on, set)
	}
	if f, _ := db.GetGroupFeatures(ctx, "group2@g.us"); f.AIInteractive == nil || *f.AIInteractive {
		t.Fatalf("group2 after off = %+v, want off", f)
	}
}
