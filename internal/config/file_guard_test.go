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
	if guard == nil || !guard.Enabled || len(guard.Categories) != 1 {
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
