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
	v1DataDir := fs.String("v1-data-dir", "", "folder holding v1 JSON collections; users read from <dir>/user/users.json")
	dryRun := fs.Bool("dry-run", false, "migrate into a throwaway in-memory database and verify parity; leaves -v2-db untouched")
	lenient := fs.Bool("lenient", false, "skip corrupt v1 documents instead of failing")
	importLIDs := fs.Bool("import-lids", false, "consent gate: import lids.json into user_profiles.lid")
	importUsers := fs.Bool("import-users", false, "consent gate: merge users.json into extra_json.legacy_users")
	setCmdChat := fs.String("import-setcmd-chat", "", "consent gate: import setCmd.json into this chat JID")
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
	strict := !*lenient
	report, err := migrate.Migrate(ctx, *v1Path, target, migrate.Options{
		DryRun:      *dryRun,
		Strict:      &strict,
		V1DataDir:   *v1DataDir,
		ImportLIDs:  *importLIDs,
		ImportUsers: *importUsers,
		SetCmdChat:  *setCmdChat,
	})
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
	fmt.Printf("doc migration: pref_features=%d pref_schedules=%d banned_cmds=%d lids=%d users=%d "+
		"audio_urls=%d custom_media_cmds=%d custom_responses=%d source_digest=%s target_digest=%s\n",
		report.TargetPrefFeatures, report.TargetPrefSchedules, report.TargetBannedCmdMerged,
		report.TargetLidsMapped, report.TargetUsersLegacyMerged, report.TargetAudioURLs,
		report.TargetCustomMediaCmds, report.TargetCustomResponses,
		report.DocSourceDigest, report.DocTargetDigest)
	fmt.Printf("skipped cmd docs=%d\n", report.SkippedCmd)
	fmt.Printf("skipped badwords entries=%d\n", report.SkippedBadwords)
	fmt.Printf("skipped links global entries=%d\n", report.SkippedLinksGlobal)
	fmt.Printf("skipped fquoted docs=%d\n", report.SkippedFquoted)
	fmt.Printf("skipped response docs=%d\n", report.SkippedResponse)
	fmt.Printf("skipped extra: corrupt=%d private_pref=%d no_group=%d text_conflict=%d unknown_list=%d "+
		"invalid_url=%d cap=%d unmapped_lid=%d lid_no_profile=%d lids=%d users=%d no_profile=%d "+
		"user_conflict=%d setcmd=%d\n",
		report.SkippedCorruptDoc, report.SkippedPrivatePref, report.SkippedPrefNoGroup,
		report.SkippedTextConflict, report.SkippedUnknownList, report.SkippedInvalidURL, report.SkippedCap,
		report.SkippedUnmappedLID, report.SkippedLIDNoProfile, report.SkippedLIDs, report.SkippedUsers,
		report.SkippedUserNoProfile, report.SkippedUserConflict, report.SkippedSetCmd)
	return nil
}
