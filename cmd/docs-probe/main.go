// Command docs-probe imports v1 docs (preferences/audio/badwords plus personal
// checklists/reminders) into an existing upgraded v2 app-data copy. It never
// boots the bot, reads env/config or the WhatsApp session, and prints counts
// only — no IDs, message text or payloads.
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
	code := run(os.Args[1:])
	os.Exit(code)
}

func run(args []string) int {
	fs := flag.NewFlagSet("docs-probe", flag.ContinueOnError)
	v1DB := fs.String("v1-db", "", "path to the v1 app-data SQLite snapshot (required, opened read-only)")
	v1Dir := fs.String("v1-data-dir", "", "optional private folder with v1 whole-collection JSON files")
	targetDB := fs.String("target-db", "", "path to the existing upgraded v2 app-data DB (required)")
	reportPath := fs.String("report", "", "path for the private JSON report (required, mode 0600)")
	dryRun := fs.Bool("dry-run", false, "apply everything in one transaction, then roll it back")
	setCmdChat := fs.String("setcmd-chat", "", "explicit consent: target chat JID for v1 setCmd media commands")
	importUsers := fs.Bool("import-users", false, "explicit consent: merge users.json into extra_json.legacy_users (never core columns)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *v1DB == "" || *targetDB == "" || *reportPath == "" {
		fmt.Fprintln(os.Stderr, "docs-import: code=usage")
		return 1
	}
	if info, err := os.Stat(*targetDB); err != nil || !info.Mode().IsRegular() {
		fmt.Fprintln(os.Stderr, "docs-import: code=missing_target")
		return 1
	}

	report := baseReport(*dryRun)
	ctx := context.Background()
	target, err := store.Open(ctx, store.Options{AppDataPath: *targetDB})
	if err != nil {
		report.ErrorCode = "target_open_failed"
		emit(*reportPath, report, report.ErrorCode, 1)
		return 1
	}
	defer target.Close()

	rep, err := migrate.ImportOpsDocs(ctx, *v1DB, target, migrate.DocsOptions{
		V1DataDir:   *v1Dir,
		SetCmdChat:  *setCmdChat,
		ImportUsers: *importUsers,
		DryRun:      *dryRun,
	})
	report = buildReport(rep, err)
	code := 0
	switch {
	case err != nil:
		report.ErrorCode = errorCode(err)
		code = 1
	case rep.Partial:
		code = 3
	}
	emit(*reportPath, report, report.ErrorCode, code)
	return code
}

type reportDoc struct {
	OK          bool             `json:"ok"`
	Partial     bool             `json:"partial"`
	DryRun      bool             `json:"dry_run"`
	ErrorCode   string           `json:"error_code,omitempty"`
	Counts      map[string]int64 `json:"counts"`
	Unsupported map[string]int64 `json:"unsupported,omitempty"`
	Pending     map[string]int64 `json:"pending,omitempty"`
}

func baseReport(dryRun bool) reportDoc {
	return reportDoc{DryRun: dryRun, Counts: map[string]int64{}}
}

func buildReport(rep migrate.DocsReport, err error) reportDoc {
	doc := reportDoc{
		OK:          err == nil,
		Partial:     rep.Partial,
		DryRun:      rep.DryRun,
		Unsupported: rep.Unsupported,
		Pending:     rep.Pending,
		Counts: map[string]int64{
			"source_pref_chats":      rep.Report.SourcePrefChats,
			"source_pref_toggles":    rep.Report.SourcePrefToggles,
			"source_pref_schedules":  rep.Report.SourcePrefSchedules,
			"source_audio_urls":      rep.Report.SourceAudioURLs,
			"source_badwords":        rep.Report.SourceBadwords,
			"target_pref_features":   rep.Report.TargetPrefFeatures,
			"target_pref_schedules":  rep.Report.TargetPrefSchedules,
			"target_audio_urls":      rep.Report.TargetAudioURLs,
			"target_badwords":        rep.Report.TargetBadwords,
			"target_checklists":      rep.TargetChecklists,
			"target_checklist_items": rep.TargetChecklistItems,
			"target_reminders":       rep.TargetReminders,
			"skipped_private_pref":   rep.Report.SkippedPrivatePref,
			"skipped_invalid_url":    rep.Report.SkippedInvalidURL,
			"skipped_unknown_list":   rep.Report.SkippedUnknownList,
			"skipped_cap":            rep.Report.SkippedCap,
			"skipped_conflicts":      rep.SkippedConflicts,
			"skipped_checklists":     rep.SkippedChecklists,
			"skipped_reminders":      rep.SkippedReminders,
			"unknown_fields":         rep.UnknownFields,
			"skipped_lids":           rep.Report.SkippedLIDs,
			"skipped_users":          rep.Report.SkippedUsers,
			"skipped_set_cmd":        rep.Report.SkippedSetCmd,
			"pending_setcmd":         rep.PendingSetCmd,
		},
	}
	if rep.Report.SourceCmdDocs > 0 {
		doc.Counts["skipped_cmd"] = rep.Report.SourceCmdDocs
	}
	if rep.Report.SourceLinksGlobal > 0 {
		doc.Counts["skipped_links_global"] = rep.Report.SourceLinksGlobal
	}
	if rep.Report.SourceResponse > 0 {
		doc.Counts["skipped_response"] = rep.Report.SourceResponse
	}
	if rep.Report.SourceFquoted > 0 {
		doc.Counts["skipped_fquoted"] = rep.Report.SourceFquoted
	}
	return doc
}

func errorCode(err error) string {
	switch {
	case errors.Is(err, migrate.ErrDocsConflict):
		return "conflict"
	case errors.Is(err, migrate.ErrCorruptV1Document):
		return "corrupt_source"
	case errors.Is(err, migrate.ErrDocMigrationIntegrityMismatch), errors.Is(err, migrate.ErrMigrationIntegrityMismatch):
		return "integrity_mismatch"
	default:
		return "import_failed"
	}
}

// emit writes the private report (0600) and prints counts/reason only.
func emit(path string, doc reportDoc, code string, exit int) {
	_ = writeReport(path, doc)
	if exit == 0 {
		fmt.Printf("docs-import: ok=%t partial=%t dry_run=%t prefs=%d schedules=%d audio=%d badwords=%d checklists=%d reminders=%d conflicts=%d unsupported=%d pending=%d pending_setcmd=%d\n",
			doc.OK, doc.Partial, doc.DryRun, doc.Counts["target_pref_features"], doc.Counts["target_pref_schedules"],
			doc.Counts["target_audio_urls"], doc.Counts["target_badwords"], doc.Counts["target_checklists"],
			doc.Counts["target_reminders"], doc.Counts["skipped_conflicts"], len(doc.Unsupported), len(doc.Pending),
			doc.Counts["pending_setcmd"])
		return
	}
	fmt.Printf("docs-import: code=%s\n", code)
}

func writeReport(path string, doc reportDoc) string {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return ""
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return ""
	}
	defer f.Close()
	_ = f.Chmod(0o600)
	if _, err := f.Write(append(data, '\n')); err != nil {
		return ""
	}
	return path
}
