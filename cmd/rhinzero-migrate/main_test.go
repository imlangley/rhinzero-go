package main

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func sqlOpen(path string) (*sql.DB, error) { return sql.Open("sqlite", path) }

// v1Doc is a minimal but realistic v1 document-store database.
const v1Doc = `{"jid":"628111@s.whatsapp.net","plan":"plus","topupCreditBalance":42,"xp":9,"creditTransactions":[{"id":"credit_1","command":"ai","amount":3,"planAmount":3,"topupAmount":0,"status":"committed","createdAt":"2026-11-10T00:00:00.000Z"}]}`

func writeV1(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app-data.sqlite")
	db, err := sqlOpen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE user_profiles (_id TEXT PRIMARY KEY, doc TEXT NOT NULL); INSERT INTO user_profiles VALUES ('p1', ?)`, v1Doc); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunDryRunJSON(t *testing.T) {
	v1 := writeV1(t)
	out := captureStdout(t, func() error {
		return run([]string{"-v1-db", v1, "-dry-run", "-json"})
	})
	var report struct {
		TargetProfiles int64 `json:"target_profiles"`
		DryRun         bool  `json:"dry_run"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("stdout not JSON: %v\n%s", err, out)
	}
	if report.TargetProfiles != 1 || !report.DryRun {
		t.Fatalf("report wrong: %+v", report)
	}
}

func TestRunMissingFlags(t *testing.T) {
	if err := run([]string{}); err == nil || !strings.Contains(err.Error(), "-v1-db") {
		t.Fatalf("want -v1-db required error, got %v", err)
	}
	if err := run([]string{"-v1-db", "x.sqlite"}); err == nil || !strings.Contains(err.Error(), "-v2-db") {
		t.Fatalf("want -v2-db required error, got %v", err)
	}
}

func captureStdout(t *testing.T, fn func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	err = fn()
	os.Stdout = old
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64*1024)
	n, _ := r.Read(buf)
	return string(buf[:n])
}
