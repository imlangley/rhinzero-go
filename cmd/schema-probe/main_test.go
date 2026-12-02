package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// Selfcheck: probe refuses a missing path, then rehearses Open on a scratch
// fixture (fresh store => current schema) and asserts idempotent reopen.
func TestProbeSelfcheck(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "nope.sqlite")
	if _, err := capture(t, missing); err == nil {
		t.Fatal("expected error for missing -db path")
	} else if !strings.Contains(err.Error(), "stat") {
		t.Fatalf("unexpected error: %v", err)
	}

	path := filepath.Join(dir, "app-data.sqlite")
	db, err := store.Open(context.Background(), store.Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("seed store: %v", err)
	}
	db.Close()

	out, err := capture(t, path)
	if err != nil {
		t.Fatalf("probe run: %v", err)
	}
	for _, want := range []string{"schema_version=11", "integrity_check=ok", "foreign_key_check=ok issues=0", "rows.schema_migrations=11", "rows.viewonce_payloads=0"} {
		if !strings.Contains(out, want) {
			t.Errorf("probe output missing %q:\n%s", want, out)
		}
	}

	reopened, err := store.Open(context.Background(), store.Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("reopen after probe: %v", err)
	}
	reopened.Close()
}

// capture runs the probe with stdout redirected and returns what it printed.
func capture(t *testing.T, path string) (string, error) {
	t.Helper()
	tmp, err := os.CreateTemp(t.TempDir(), "probe-out-*")
	if err != nil {
		t.Fatalf("temp file: %v", err)
	}
	saved := os.Stdout
	os.Stdout = tmp
	runErr := run([]string{"-db", path})
	os.Stdout = saved
	tmp.Close()
	if runErr != nil {
		return "", runErr
	}
	data, err := os.ReadFile(tmp.Name())
	if err != nil {
		t.Fatalf("read capture: %v", err)
	}
	return string(data), nil
}
