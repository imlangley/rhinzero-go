package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
)

func TestRunCheckPreservesPreexistingScratchNames(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	names := []string{"__check__app-data.sqlite", "__check__app-data.sqlite-wal", "__check__app-data.sqlite-shm", "__check__whatsmeow.sqlite", "__check__whatsmeow.sqlite-wal", "__check__whatsmeow.sqlite-shm"}
	sentinel := []byte("operator-owned file")
	for _, name := range names {
		if err := os.WriteFile(name, sentinel, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := config.LoadEnv(func(string) (string, bool) { return "", false })
	env.TempRoot = filepath.Join(dir, "scratch")
	if err := runCheck(env, filepath.Join(dir, "absent-config.json")); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		got, err := os.ReadFile(name)
		if err != nil || !bytes.Equal(got, sentinel) {
			t.Fatalf("check touched preexisting file %s", name)
		}
	}
	entries, err := os.ReadDir(env.TempRoot)
	if err != nil || len(entries) != 0 {
		t.Fatal("check left its temporary database behind")
	}
}

// checkScratchNames are the fixed CWD scratch files -check used to create and
// delete before TempRoot isolation; they must never be touched again.
var checkScratchNames = []string{
	"__check__app-data.sqlite",
	"__check__app-data.sqlite-wal",
	"__check__app-data.sqlite-shm",
	"__check__whatsmeow.sqlite",
	"__check__whatsmeow.sqlite-wal",
	"__check__whatsmeow.sqlite-shm",
}

// seedScratch drops sentinel bytes at every historical scratch path in dir and
// returns their expected contents.
func seedScratch(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	want := make(map[string][]byte, len(checkScratchNames))
	for _, name := range checkScratchNames {
		body := []byte("sentinel-" + name + "-do-not-modify")
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
		want[path] = body
	}
	return want
}

func assertScratchIntact(t *testing.T, want map[string][]byte) {
	t.Helper()
	for path, body := range want {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("scratch file %s was removed/renamed: %v", filepath.Base(path), err)
			continue
		}
		if string(got) != string(body) {
			t.Errorf("scratch file %s was modified: got %q want %q", filepath.Base(path), got, body)
		}
	}
}

// TestRunCheckIsolatesScratchState proves -check keeps all scratch state under a
// per-run dir in TempRoot and leaves CWD/AuthDir alone.
func TestRunCheckIsolatesScratchState(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir) // -check resolves scratch/config relative to CWD
	want := seedScratch(t, dir)

	tempRoot := filepath.Join(dir, "custom-tmp") // deliberately absent initially
	authDir := filepath.Join(dir, "custom-auth")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("mkdir auth: %v", err)
	}
	authSentinel := filepath.Join(authDir, "creds.json")
	if err := os.WriteFile(authSentinel, []byte("do-not-touch"), 0o600); err != nil {
		t.Fatalf("seed auth: %v", err)
	}

	env := config.LoadEnv(func(name string) (string, bool) {
		switch name {
		case "TEMP_ROOT":
			return tempRoot, true
		case "WA_AUTH_DIR":
			return authDir, true
		}
		return "", false
	})

	if err := runCheck(env, filepath.Join(dir, "absent-config.json")); err != nil {
		t.Fatalf("runCheck: %v", err)
	}

	assertScratchIntact(t, want)

	entries, err := os.ReadDir(tempRoot)
	if err != nil {
		t.Fatalf("temp root missing after success: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp root not empty after success: %d leftover entries", len(entries))
	}

	if got, err := os.ReadFile(authSentinel); err != nil || string(got) != "do-not-touch" {
		t.Fatalf("auth dir sentinel touched: got %q err %v", got, err)
	}
}

// TestRunCheckBadTempRootNoCleanup proves a failed setup (TempRoot is a file)
// never falls back to destructive cleanup of preexisting paths.
func TestRunCheckBadTempRootNoCleanup(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	want := seedScratch(t, dir)

	tempRoot := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(tempRoot, []byte("file"), 0o600); err != nil {
		t.Fatalf("seed temp root file: %v", err)
	}

	env := config.LoadEnv(func(name string) (string, bool) {
		if name == "TEMP_ROOT" {
			return tempRoot, true
		}
		return "", false
	})

	if err := runCheck(env, filepath.Join(dir, "absent-config.json")); err == nil {
		t.Fatal("runCheck should fail when TempRoot is an existing file")
	}

	assertScratchIntact(t, want)
	if got, err := os.ReadFile(tempRoot); err != nil || string(got) != "file" {
		t.Fatalf("temp root file touched: got %q err %v", got, err)
	}
}
