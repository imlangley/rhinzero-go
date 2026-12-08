// Command schema-probe rehearses the app-data schema upgrade on a caller-supplied
// database copy and prints only schema version, integrity/FK results and row counts.
// It never reads env/config/session state, never opens the whatsmeow container,
// and never contacts the network.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/store"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "schema-probe:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("schema-probe", flag.ContinueOnError)
	dbPath := fs.String("db", "", "path to an existing app-data SQLite copy (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*dbPath) == "" {
		return errors.New("-db is required")
	}
	info, err := os.Stat(*dbPath)
	if err != nil {
		return fmt.Errorf("stat %s: %w", *dbPath, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", *dbPath)
	}

	ctx := context.Background()
	db, err := store.Open(ctx, store.Options{AppDataPath: *dbPath})
	if err != nil {
		return fmt.Errorf("open/migrate: %w", err)
	}
	defer db.Close()

	var version int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	var failures []string
	rows, err := db.Query(`PRAGMA integrity_check`)
	if err != nil {
		return fmt.Errorf("integrity_check: %w", err)
	}
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			rows.Close()
			return fmt.Errorf("scan integrity_check: %w", err)
		}
		if line != "ok" {
			failures = append(failures, "integrity: "+line)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("integrity_check: %w", err)
	}
	rows, err = db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("foreign_key_check: %w", err)
	}
	fkIssues := 0
	for rows.Next() {
		fkIssues++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("foreign_key_check: %w", err)
	}

	fmt.Printf("schema_version=%d\n", version)
	fmt.Printf("integrity_check=%s\n", verdict(len(failures) == 0))
	fmt.Printf("foreign_key_check=%s issues=%d\n", verdict(fkIssues == 0), fkIssues)

	names, err := tableNames(db)
	if err != nil {
		return err
	}
	for _, name := range names {
		var n int64
		// names come from sqlite_master, not user input.
		if err := db.QueryRow(`SELECT COUNT(*) FROM "` + strings.ReplaceAll(name, `"`, `""`) + `"`).Scan(&n); err != nil {
			return fmt.Errorf("count %s: %w", name, err)
		}
		fmt.Printf("rows.%s=%d\n", name, n)
	}
	if len(failures) > 0 {
		return fmt.Errorf("%s", strings.Join(failures, "; "))
	}
	if fkIssues > 0 {
		return fmt.Errorf("foreign_key_check failed: %d issues", fkIssues)
	}
	return nil
}

func verdict(ok bool) string {
	if ok {
		return "ok"
	}
	return "FAILED"
}

func tableNames(db *store.DB) ([]string, error) {
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan table name: %w", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	sort.Strings(names)
	return names, nil
}
