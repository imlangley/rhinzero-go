package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEnvOverridesWinOverDotenvAndGoBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "own.json")
	t.Setenv("AI_MODEL", "from-env")
	t.Setenv("RHIN_API_KEY", "kunci-lama")
	t.Cleanup(func() { overrides.base = nil })
	find := func(name string) EnvSetting {
		t.Helper()
		list, err := EditableEnv(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range list {
			if e.Name == name {
				return e
			}
		}
		t.Fatalf("%s is missing", name)
		return EnvSetting{}
	}
	if _, err := SaveEnvOverride(path, "AI_MODEL", " openai/baru-1.5 "); err != nil {
		t.Fatal(err)
	}
	if e := find("AI_MODEL"); e.Value != "from-env" || e.Own != "openai/baru-1.5" || !e.Waiting {
		t.Fatalf("before the restart = %+v", e)
	}
	if err := ApplyEnvOverrides(path); err != nil {
		t.Fatal(err)
	}
	if e := find("AI_MODEL"); LoadEnv(os.LookupEnv).Model != "openai/baru-1.5" || e.FromFile != "from-env" || e.Waiting {
		t.Fatalf("after the restart = %+v", e)
	}
	if before, err := SaveEnvOverride(path, "AI_MODEL", ""); err != nil || before != "openai/baru-1.5" || !find("AI_MODEL").Waiting {
		t.Fatalf("back to .env = %q, %v", before, err)
	}
	for name, value := range map[string]string{"RHIN_API_KEY": "x", "PANEL_PASSWORD": "x", "GALLERY_DL_BINARY": "/bin/sh", "YTDLP_CONCURRENCY": "99", "LOG_LEVEL": "semua", "FAST_MODEL": "a b\nX=1", "TIDAK_ADA": "1"} {
		if _, err := SaveEnvOverride(path, name, value); !errors.Is(err, ErrEnvValue) {
			t.Errorf("%s=%q = %v", name, value, err)
		}
	}
	// A file edited by hand cannot reach what the panel may not change.
	if err := os.WriteFile(path, []byte(`{"RHIN_API_KEY":"jahat","YTDLP_CONCURRENCY":"0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ApplyEnvOverrides(path); err != nil || os.Getenv("RHIN_API_KEY") != "kunci-lama" {
		t.Fatalf("a key was replaced, %v", err)
	}
	if err := os.WriteFile(path, []byte(`{rusak`), 0o600); err != nil {
		t.Fatal(err)
	}
	if ApplyEnvOverrides(path) == nil {
		t.Fatal("a damaged file went unnoticed")
	}
	for name := range envRules {
		if e := find2(name); e == nil || e.hidden {
			t.Errorf("%s may be changed but is unknown or secret", name)
		}
	}
}

func find2(name string) *struct {
	name, group string
	hidden      bool
} {
	for i := range envSettings {
		if envSettings[i].name == name {
			return &envSettings[i]
		}
	}
	return nil
}
