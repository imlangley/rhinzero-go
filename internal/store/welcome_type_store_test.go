// welcome_type_store_test.go — v1 wtype/ltype live in the same per-group
// preferences document as the existing feature flags. This test upgrades a
// real schema-1 fixture, seeds a v1-style features_json, then proves the typed
// keys survive restart and a later unrelated feature flip without dropping
// unknown future keys.
package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

const legacyWelcomeFeatures = `{"welcome":true,"wtype":"text","ltype":"image","future":{"nested":42}}`

func TestWelcomeTypesFromLegacyPreferencesSurviveUpgradeAndRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app-data.sqlite")
	seedSchema1Fixture(t, path)

	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("upgrade open: %v", err)
	}
	// v1 preferences carried wtype/ltype as plain JSON keys. The pre-v6 store
	// preserved them as unknowns; typing those keys must not drop them.
	execWrite(t, db, `UPDATE group_settings SET features_json = ? WHERE group_jid = ?`,
		legacyWelcomeFeatures, upgradeGroup)
	if err := db.Close(); err != nil {
		t.Fatalf("close after upgrade: %v", err)
	}

	db, err = Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("restart open: %v", err)
	}
	f, err := db.GetGroupFeatures(ctx, upgradeGroup)
	if err != nil {
		t.Fatalf("decoded features: %v", err)
	}
	if !f.Welcome || f.WelcomeType != "text" || f.LeaveType != "image" {
		t.Fatalf("legacy types lost: %+v", f)
	}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatalf("marshal features: %v", err)
	}
	if !strings.Contains(string(raw), `"future":{"nested":42}`) {
		t.Fatalf("unknown key dropped: %s", raw)
	}
	if err := db.SetGroupFeature(ctx, upgradeGroup, func(f *GroupFeatures) { f.Mute = true }); err != nil {
		t.Fatalf("unrelated feature flip: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close after flip: %v", err)
	}

	db, err = Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("second restart open: %v", err)
	}
	defer db.Close()
	f, err = db.GetGroupFeatures(ctx, upgradeGroup)
	if err != nil {
		t.Fatalf("decoded features after flip: %v", err)
	}
	if !f.Mute || f.WelcomeType != "text" || f.LeaveType != "image" {
		t.Fatalf("types drifted after feature flip: %+v", f)
	}
	raw, err = json.Marshal(f)
	if err != nil {
		t.Fatalf("marshal features after flip: %v", err)
	}
	if !strings.Contains(string(raw), `"future":{"nested":42}`) {
		t.Fatalf("unknown key dropped after flip: %s", raw)
	}
}

// TestWelcomeTypeSetRoundTrips proves the command-facing setter stores both
// keys independently in one features document without a schema migration.
func TestWelcomeTypeSetRoundTrips(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, Options{AppDataPath: filepath.Join(t.TempDir(), "app-data.sqlite")})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	gid := "120363000000000099@g.us"
	if err := db.SetGroupFeature(ctx, gid, func(f *GroupFeatures) { f.WelcomeType = "linkpreview" }); err != nil {
		t.Fatalf("set wtype: %v", err)
	}
	if err := db.SetGroupFeature(ctx, gid, func(f *GroupFeatures) { f.LeaveType = "product" }); err != nil {
		t.Fatalf("set ltype: %v", err)
	}
	f, err := db.GetGroupFeatures(ctx, gid)
	if err != nil {
		t.Fatalf("get features: %v", err)
	}
	if f.WelcomeType != "linkpreview" || f.LeaveType != "product" {
		t.Fatalf("types = %+v", f)
	}
	// v1's default is "unset", not an explicit text type.
	if f.WelcomeType == "" && f.LeaveType == "" {
		t.Fatal("both types unexpectedly unset")
	}
}
