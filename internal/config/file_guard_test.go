package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestPrivateAutoAIGuardRoundTrip: the live v1 guard block must survive
// LoadFile → Update (deep copy) → SaveFile without loss or reordering harm.
func TestPrivateAutoAIGuardRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	live := `{
	  "owner": ["628xxx"],
	  "cfg": {
	    "public": true,
	    "private_auto_ai_guard": {
	      "enabled": true,
	      "code_context_keywords": ["kode", "otp", "jangan bagikan"],
	      "categories": [
	        {
	          "reason": "transactional",
	          "keyword_groups": [["transaksi", "pembayaran"], ["berhasil", "gagal"]],
	          "requires_machine_signal": true
	        }
	      ]
	    }
	  }
	}`
	if err := os.WriteFile(path, []byte(live), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := LoadFileWithRecovery(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	mgr := NewManager(path, cfg)
	guard := mgr.Snapshot().Cfg.PrivateAutoAIGuard
	if guard == nil || !guard.GuardEnabled() || len(guard.Categories) != 1 {
		t.Fatalf("guard not loaded: %+v", guard)
	}
	if got := guard.Categories[0].Reason; got != "transactional" {
		t.Errorf("category reason = %q", got)
	}
	// Unrelated .set-style update must preserve the guard block.
	if err := mgr.Update(func(fc *FileConfig) error { fc.Cfg.AutoTyping = true; return nil }); err != nil {
		t.Fatalf("update: %v", err)
	}
	raw, _ := os.ReadFile(path)
	var check struct {
		Cfg struct {
			PrivateAutoAIGuard *json.RawMessage `json:"private_auto_ai_guard"`
		} `json:"cfg"`
	}
	if err := json.Unmarshal(raw, &check); err != nil {
		t.Fatalf("saved json invalid: %v", err)
	}
	if check.Cfg.PrivateAutoAIGuard == nil {
		t.Fatal("guard block lost after unrelated Update")
	}
	if !mgr.Snapshot().Cfg.AutoTyping {
		t.Error("update did not apply")
	}
}

// TestRuntimeCfgKnownKeysCoverTypedFields: call / reactsw /
// private_auto_ai_guard are modeled struct fields; they must never leak into
// the extras map (extras is for genuinely unknown operator keys only), and a
// disabled guard must survive a save→load round trip byte-for-byte.
func TestRuntimeCfgKnownKeysCoverTypedFields(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"cfg":{
		"call":{"block":true,"reject":true},
		"reactsw":{"on":true,"emojis":["❤️"]},
		"private_auto_ai_guard":{"enabled":false,"code_context_keywords":["kode"],"categories":[]},
		"genuinely_unknown":1
	}}`)
	cfg, err := ParseFileConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"call", "reactsw", "private_auto_ai_guard"} {
		if cfg.Cfg.extras[key] != nil {
			t.Errorf("typed key %q captured as extra", key)
		}
	}
	if cfg.Cfg.extras["genuinely_unknown"] == nil {
		t.Error("unknown key missing from extras")
	}

	// Round trip: the disabled guard, call and reactsw settings survive.
	path := filepath.Join(t.TempDir(), "config.json")
	mgr := NewManager(path, cfg)
	if err := mgr.Update(func(fc *FileConfig) error { fc.Cfg.Public = true; return nil }); err != nil {
		t.Fatalf("update: %v", err)
	}
	reloaded, _, err := LoadFileWithRecovery(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	guard := reloaded.Cfg.PrivateAutoAIGuard
	if guard == nil || guard.GuardEnabled() {
		t.Fatalf("disabled guard not preserved: %+v", guard)
	}
	if len(guard.CodeContextKeyword) != 1 || guard.CodeContextKeyword[0] != "kode" {
		t.Errorf("guard keywords = %v", guard.CodeContextKeyword)
	}
	if !reloaded.Cfg.Call.Block || !reloaded.Cfg.Call.Reject {
		t.Errorf("call policy = %+v", reloaded.Cfg.Call)
	}
	if !reloaded.Cfg.ReactSW.On || len(reloaded.Cfg.ReactSW.Emojis) != 1 {
		t.Errorf("reactsw = %+v", reloaded.Cfg.ReactSW)
	}
	if reloaded.Cfg.extras["private_auto_ai_guard"] != nil {
		t.Error("guard re-captured as extra on reload")
	}
}

// TestAIGuardEnabledDefault: an operator guard block without an explicit
// "enabled" key runs ENABLED (v1 getGuardConfig spreads the fallback whose
// enabled is true, and only `enabled === false` disables).
func TestAIGuardEnabledDefault(t *testing.T) {
	t.Parallel()
	cfg, err := ParseFileConfig([]byte(`{"cfg":{"private_auto_ai_guard":{"code_context_keywords":["otp"]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	guard := cfg.Cfg.PrivateAutoAIGuard
	if guard == nil {
		t.Fatal("guard block not loaded")
	}
	if !guard.GuardEnabled() {
		t.Error("guard defaults to disabled; v1 default is enabled")
	}
	if len(guard.CodeContextKeyword) != 1 || guard.CodeContextKeyword[0] != "otp" {
		t.Errorf("keywords = %v", guard.CodeContextKeyword)
	}
}
