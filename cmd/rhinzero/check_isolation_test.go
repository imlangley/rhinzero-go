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
