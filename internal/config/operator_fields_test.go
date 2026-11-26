package config

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

func TestOperatorFieldsRoundTripAndIsolation(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json")
	seed, err := ParseFileConfig([]byte(`{"cfg":{"offline":{"reason":"fixture","time":1,"max":10},"gcurl":["https://chat.whatsapp.com/Fixture"],"future":{"keep":true}}}`))
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(path, seed)
	if err := mgr.Update(func(fc *FileConfig) error {
		fc.Cfg.Offline.Reason = "updated"
		fc.Cfg.GCURLs[0] = "https://chat.whatsapp.com/Updated"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if seed.Cfg.Offline.Reason != "fixture" || seed.Cfg.GCURLs[0] != "https://chat.whatsapp.com/Fixture" {
		t.Fatal("operator update mutated a published snapshot")
	}
	loaded, _, err := LoadFileWithRecovery(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Cfg.Offline.Reason != "updated" || !slices.Equal(loaded.Cfg.GCURLs, []string{"https://chat.whatsapp.com/Updated"}) {
		t.Fatal("operator settings did not round-trip")
	}
	var future map[string]bool
	if err := json.Unmarshal(loaded.Cfg.extras["future"], &future); err != nil || !future["keep"] {
		t.Fatal("unknown operator setting was lost")
	}
	if err := mgr.Update(func(fc *FileConfig) error { fc.Cfg.Offline = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	loaded, _, err = LoadFileWithRecovery(path)
	if err != nil || loaded.Cfg.Offline != nil {
		t.Fatal("cleared offline mode was resurrected")
	}
}
