package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestConfigRejectsNonObjectAndTrailingContent(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"null", "[]", `{"cfg":{}} {"cfg":{"public":true}}`, `{"cfg":{}} garbage`} {
		t.Run(raw, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			mustWrite(t, path, raw)
			if _, err := ParseFileConfig([]byte(raw)); err == nil {
				t.Fatal("invalid whole config accepted")
			}
			if _, _, err := LoadFileWithRecovery(path); !errors.Is(err, ErrConfigInvalidPreserved) {
				t.Fatalf("invalid config not preserved: %v", err)
			}
			for _, file := range []string{path, path + ".invalid"} {
				bytes, err := os.ReadFile(file)
				if err != nil || string(bytes) != raw {
					t.Fatal("invalid bytes changed or were lost")
				}
			}
		})
	}
}
