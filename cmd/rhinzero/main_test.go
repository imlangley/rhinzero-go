package main

import (
	"os"
	"testing"
)

func TestRunVersionFlag(t *testing.T) {
	if err := run([]string{"-version"}); err != nil {
		t.Fatalf("run(-version) failed: %v", err)
	}
}

func TestRunCheckCleanDir(t *testing.T) {
	t.Chdir(t.TempDir())

	// No config, no env: -check must still exit 0 (missing config is a warn).
	if err := run([]string{"-check"}); err != nil {
		t.Fatalf("run(-check) in clean dir failed: %v", err)
	}
}

func TestRunCheckWithValidConfig(t *testing.T) {
	t.Chdir(t.TempDir())

	valid := `{"owner":["628123456789"],"botname":"TestBot","cfg":{}}`
	if err := os.WriteFile("config.json", []byte(valid), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := run([]string{"-check", "-config", "config.json"}); err != nil {
		t.Fatalf("run(-check) with valid config failed: %v", err)
	}
}

func TestRunCheckFailsOnCorruptConfig(t *testing.T) {
	t.Chdir(t.TempDir())

	if err := os.WriteFile("config.json", []byte(`{"owner": [broken`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := run([]string{"-check"}); err == nil {
		t.Fatal("run(-check) should fail on corrupt config")
	}
}
