package config

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

func TestTTSVoicesRoundTripAndSnapshotIsolation(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json")
	mustWrite(t, path, `{"tts_voices":["FixtureVoice","OtherVoice"],"future_root":{"keep":true},"cfg":{}}`)
	seed, _, err := LoadFileWithRecovery(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := seed.extras["tts_voices"]; exists {
		t.Fatal("typed voice catalog leaked into extras")
	}
	mgr := NewManager(path, seed)
	if err := mgr.Update(func(c *FileConfig) error {
		c.TTSVoices[0] = "UpdatedVoice"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if seed.TTSVoices[0] != "FixtureVoice" {
		t.Fatal("Update mutated the published snapshot")
	}
	saved, _, err := LoadFileWithRecovery(path)
	if err != nil {
		t.Fatal(err)
	}
	var future map[string]bool
	if err := json.Unmarshal(saved.extras["future_root"], &future); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(saved.TTSVoices, []string{"UpdatedVoice", "OtherVoice"}) || !future["keep"] {
		t.Fatal("voice catalog or unknown operator field was lost")
	}
	if _, err := ParseFileConfig([]byte(`{"tts_voices":"not-an-array"}`)); err == nil {
		t.Fatal("wrong-type catalog was accepted")
	}
}
