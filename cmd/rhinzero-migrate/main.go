// Command rhinzero-migrate imports a v1 JSON-document app-data SQLite store
// into the v2 normalized schema. It never writes to the source: it is opened
// read-only with query_only enforced.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/imlangley/rhinzero-go/internal/migrate"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "rhinzero-migrate:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("rhinzero-migrate", flag.ContinueOnError)
	v1Path := fs.String("v1-db", "", "path to the v1 .auth/app-data.sqlite (required, opened read-only)")
	v2Path := fs.String("v2-db", "", "path to the v2 app-data SQLite file (required unless -dry-run)")
	dryRun := fs.Bool("dry-run", false, "migrate into a throwaway in-memory database and verify parity; leaves -v2-db untouched")
	asJSON := fs.Bool("json", false, "print the migration report as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *v1Path == "" {
		return errors.New("-v1-db is required")
	}
	if *v2Path == "" && !*dryRun {
		return errors.New("-v2-db is required unless -dry-run")
	}
	var err error

	ctx := context.Background()
	var target *store.DB
	if *v2Path != "" {
		target, err = store.Open(ctx, store.Options{AppDataPath: *v2Path})
		if err != nil {
			return fmt.Errorf("open v2 database: %w", err)
		}
		defer target.Close()
	}
	report, err := migrate.Migrate(ctx, *v1Path, target, migrate.Options{DryRun: *dryRun}) // Strict defaults to true
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(report)
	}
	fmt.Printf("migration ok: profiles=%d transactions=%d conversations=%d messages=%d groups=%d "+
		"credit_sum=%d daily_credit_sum=%d xp_sum=%d dry_run=%v\n",
		report.TargetProfiles, report.TargetTransactions, report.TargetConversations,
		report.TargetMessages, report.TargetGroups, report.TargetCreditSum,
		report.TargetDailyCreditSum, report.TargetXPSum, report.DryRun)
	return nil
}
