package migrate

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
)

const opsGroup = "120363000000000101@g.us"

func opsSources(t *testing.T, extra map[string][][2]string) string {
	t.Helper()
	docs := map[string][][2]string{
		"preferences": {
			{"p1", `{"` + opsGroup + `":{"welcome":true,"wtype":"linkpreview","wtxt":"halo grup","unknown_future":"keep"},
				"628999@s.whatsapp.net":{"welcome":true}}`},
		},
		"audio":    {{"a1", `{"welcome":["https://example.com/welcome.mp3"],"menu":["ignored"]}`}},
		"badwords": {{"b1", `["badword"]`}},
		"personal_checklists": {{"c1", `{"checklistId":"chk_11111111","ownerJid":"628111@s.whatsapp.net","title":"belanja",
			"items":[{"itemId":"itm_1","text":"beras","done":true,"doneAt":{"$date":1700000000000}},
			         {"itemId":"itm_2","text":"telur","done":false,"doneAt":null}],
			"status":"active","createdAt":{"$date":1690000000000},"updatedAt":{"$date":1700000000000},"mystery":"x"}`}},
		"personal_reminders": {{"r1", `{"reminderId":"rmd_11111111","ownerJid":"628111@s.whatsapp.net",
			"chatJid":"628111@s.whatsapp.net","sourceChatJid":"628111@s.whatsapp.net","text":"minum",
			"dueAt":{"$date":1800000000000},"timeZone":"Asia/Jakarta","status":"sending","attempts":2,
			"lastError":"boom","createdAt":{"$date":1690000000000},"updatedAt":{"$date":1695000000000},"sentAt":null}`}},
	}
	for table, rows := range extra {
		docs[table] = append(docs[table], rows...)
	}
	return buildV1(t, docs)
}

func opsTarget(t *testing.T) *store.DB {
	t.Helper()
	db := openDocTarget(t)
	if err := db.WriteTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO user_profiles (jid,lid,push_name,plan,credits,daily_credits,daily_window_key,xp,ai_usage_count,command_count,extra_json,created_at,updated_at)
			VALUES ('628111@s.whatsapp.net','111@lid','Rin','plus',4200,700,'k',306,102,57,'{"trace":"go"}',1,2)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO credit_transactions (tx_id,jid,command,cost,daily_used,balance_used,refunded,status,reason,created_at,updated_at,expires_at)
			VALUES ('tx1','628111@s.whatsapp.net','ai',3,3,0,0,'committed','',10,10,0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO ai_messages (chat_jid,sender_jid,role,content,token_est,created_at)
			VALUES ('628111@s.whatsapp.net','628111@s.whatsapp.net','user','halo',4,10)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO ai_chat_state (chat_jid,summary,total_tokens,updated_at) VALUES ('628111@s.whatsapp.net','s',4,10)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return db
}

func mustCoreDigest(t *testing.T, db *store.DB) string {
	t.Helper()
	d, err := coreDigest(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func mustCoreDigestNoExtras(t *testing.T, db *store.DB) string {
	t.Helper()
	d, err := coreDigest(context.Background(), db, false)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestImportOpsDocsGroupPrefsAndCorePreserved(t *testing.T) {
	src := opsSources(t, nil)
	target := opsTarget(t)
	ctx := context.Background()
	before := mustCoreDigest(t, target)
	if err := target.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO group_settings (group_jid, features_json, updated_at) VALUES (?, '{"go_unknown":true}', 5)`, opsGroup)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rep, err := ImportOpsDocs(ctx, src, target, DocsOptions{})
	if err != nil {
		t.Fatalf("ImportOpsDocs: %v", err)
	}
	if !rep.Partial || rep.Pending["private_prefs"] != 1 {
		t.Fatalf("private prefs not reported as pending: %+v", rep)
	}
	if rep.TargetPrefFeatures != 1 || rep.SkippedPrivatePref != 1 {
		t.Fatalf("preference counters wrong: %+v", rep.Report)
	}
	if len(rep.Unsupported) != 0 {
		t.Fatalf("unexpected unsupported blockers: %+v", rep.Unsupported)
	}
	if mustCoreDigest(t, target) != before {
		t.Fatal("core profile/ledger/AI digest changed")
	}
	var features, welcome string
	if err := target.QueryRowContext(ctx, `SELECT features_json, welcome_text FROM group_settings WHERE group_jid=?`, opsGroup).
		Scan(&features, &welcome); err != nil {
		t.Fatalf("group row: %v", err)
	}
	if welcome != "halo grup" {
		t.Fatalf("welcome text = %q", welcome)
	}
	var extra int64
	if err := target.QueryRowContext(ctx, `SELECT json_extract(features_json,'$.go_unknown') FROM group_settings WHERE group_jid=?`, opsGroup).Scan(&extra); err != nil {
		t.Fatalf("features extras: %v", err)
	}
	if extra != 1 {
		t.Fatal("go-only feature extra not preserved")
	}

	// Repeat import must be a no-op with identical target digest.
	rep2, err := ImportOpsDocs(ctx, src, target, DocsOptions{})
	if err != nil {
		t.Fatalf("repeat ImportOpsDocs: %v", err)
	}
	if rep2.DocTargetDigest != rep.DocTargetDigest || rep2.SkippedConflicts != 0 {
		t.Fatalf("repeat not idempotent: %+v vs %+v", rep2, rep)
	}
	var groups int
	if err := target.QueryRowContext(ctx, `SELECT COUNT(*) FROM group_settings`).Scan(&groups); err != nil {
		t.Fatal(err)
	}
	if groups != 1 {
		t.Fatalf("group rows = %d, want 1", groups)
	}
}

func TestImportOpsDocsConflictRollsBack(t *testing.T) {
	// Seed conflict and a new group in one source; both must roll back.
	target := opsTarget(t)
	ctx := context.Background()
	if err := target.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO group_settings (group_jid, features_json, updated_at) VALUES (?, '{"welcome":false}', 5)`, opsGroup)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A second seed-only group must be rolled back with the conflict.
	src := buildV1(t, map[string][][2]string{
		"preferences": {
			{"p1", `{"` + opsGroup + `":{"welcome":true},"120363000000000102@g.us":{"mute":true}}`},
		},
	})
	before := mustCoreDigest(t, target)
	rep, err := ImportOpsDocs(ctx, src, target, DocsOptions{})
	if !errors.Is(err, ErrDocsConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
	if rep.SkippedConflicts == 0 {
		t.Fatal("conflict count not reported")
	}
	var groups int
	if err := target.QueryRowContext(ctx, `SELECT COUNT(*) FROM group_settings`).Scan(&groups); err != nil {
		t.Fatal(err)
	}
	if groups != 1 {
		t.Fatalf("seed rows survived rollback: groups=%d", groups)
	}
	var features string
	if err := target.QueryRowContext(ctx, `SELECT features_json FROM group_settings WHERE group_jid=?`, opsGroup).Scan(&features); err != nil {
		t.Fatal(err)
	}
	if features != `{"welcome":false}` {
		t.Fatalf("existing features overwritten: %s", features)
	}
	if mustCoreDigest(t, target) != before {
		t.Fatal("core changed on conflict rollback")
	}
}

func TestImportOpsDocsUsersExtrasConsent(t *testing.T) {
	src := buildV1(t, map[string][][2]string{
		"users": {{"u1", `{"628111":{"chat":9,"autoai":{"use":7}}}`}},
	})
	ctx := context.Background()

	// Default: users stay pending and extra_json is untouched.
	def := opsTarget(t)
	defBefore := mustCoreDigest(t, def)
	rep, err := ImportOpsDocs(ctx, src, def, DocsOptions{})
	if err != nil {
		t.Fatalf("default import: %v", err)
	}
	if rep.SkippedUsers != 1 || rep.Pending["users"] != 1 || !rep.Partial {
		t.Fatalf("users not reported as pending: %+v", rep)
	}
	if mustCoreDigest(t, def) != defBefore {
		t.Fatal("default run changed profiles")
	}

	// Explicit consent: extras merge only; identity/financial columns stable.
	consented := opsTarget(t)
	before := mustCoreDigestNoExtras(t, consented)
	rep, err = ImportOpsDocs(ctx, src, consented, DocsOptions{ImportUsers: true})
	if err != nil {
		t.Fatalf("consented import: %v", err)
	}
	if rep.TargetUsersLegacyMerged != 1 || rep.SkippedUsers != 0 {
		t.Fatalf("user extras counters wrong: %+v", rep.Report)
	}
	if _, pending := rep.Pending["users"]; pending {
		t.Fatalf("users still pending after consent: %+v", rep.Pending)
	}
	if mustCoreDigestNoExtras(t, consented) != before {
		t.Fatal("consented users merge changed core profile columns")
	}
	var legacy string
	if err := consented.QueryRowContext(ctx, `SELECT json_extract(extra_json,'$.legacy_users."628111".chat') FROM user_profiles WHERE jid='628111@s.whatsapp.net'`).Scan(&legacy); err != nil {
		t.Fatalf("legacy_users extra: %v", err)
	}
	if legacy != "9" {
		t.Fatalf("legacy extra not merged: %q", legacy)
	}
	// Repeat must be a no-op, not a conflict.
	rep, err = ImportOpsDocs(ctx, src, consented, DocsOptions{ImportUsers: true})
	if err != nil {
		t.Fatalf("repeat consented import: %v", err)
	}
	if rep.TargetUsersLegacyMerged != 1 || rep.SkippedConflicts != 0 {
		t.Fatalf("repeat not idempotent: %+v", rep.Report)
	}
}

func TestImportOpsDocsChecklistDoneAtAndReminderMapping(t *testing.T) {
	src := opsSources(t, nil)
	target := opsTarget(t)
	ctx := context.Background()
	if _, err := ImportOpsDocs(ctx, src, target, DocsOptions{}); err != nil {
		t.Fatalf("ImportOpsDocs: %v", err)
	}
	var title, status string
	var created, updated int64
	if err := target.QueryRowContext(ctx, `SELECT title, status, created_at, updated_at FROM personal_checklists WHERE checklist_id='chk_11111111'`).
		Scan(&title, &status, &created, &updated); err != nil {
		t.Fatalf("checklist row: %v", err)
	}
	if title != "belanja" || status != "active" || created != 1690000000000 || updated != 1700000000000 {
		t.Fatalf("checklist not preserved: %s %s %d %d", title, status, created, updated)
	}
	var done, position int
	var doneAt sql.NullInt64
	if err := target.QueryRowContext(ctx, `SELECT position, done, done_at FROM personal_checklist_items WHERE checklist_id='chk_11111111' AND position=1`).
		Scan(&position, &done, &doneAt); err != nil {
		t.Fatal(err)
	}
	if position != 1 || done != 1 || !doneAt.Valid || doneAt.Int64 != 1700000000000 {
		t.Fatalf("doneAt not preserved: pos=%d done=%d at=%v", position, done, doneAt)
	}
	var rstatus string
	var claimed, next, attempts int64
	var sent sql.NullInt64
	if err := target.QueryRowContext(ctx, `SELECT status, claimed_at, next_attempt_at, attempts, sent_at FROM personal_reminders WHERE reminder_id='rmd_11111111'`).
		Scan(&rstatus, &claimed, &next, &attempts, &sent); err != nil {
		t.Fatalf("reminder row: %v", err)
	}
	if rstatus != "pending" || claimed != 0 || next != 0 || attempts != 2 || sent.Valid {
		t.Fatalf("reminder mapping wrong: %s claimed=%d next=%d attempts=%d sent=%v", rstatus, claimed, next, attempts, sent)
	}
	if rep, err := ImportOpsDocs(ctx, src, target, DocsOptions{}); err != nil {
		t.Fatalf("repeat: %v", err)
	} else if rep.SkippedConflicts != 0 {
		t.Fatalf("repeat reported conflicts: %+v", rep)
	}

	// Same ID, different payload: fail the whole transaction, keep the row.
	conflict := buildV1(t, map[string][][2]string{
		"personal_checklists": {{"c1", `{"checklistId":"chk_11111111","ownerJid":"628111@s.whatsapp.net","title":"lain",
			"items":[{"itemId":"itm_1","text":"beras","done":false,"doneAt":null}],
			"status":"active","createdAt":{"$date":1690000000000},"updatedAt":{"$date":1700000000000}}`}},
	})
	if _, err := ImportOpsDocs(ctx, conflict, target, DocsOptions{}); !errors.Is(err, ErrDocsConflict) {
		t.Fatalf("want checklist conflict, got %v", err)
	}
	if err := target.QueryRowContext(ctx, `SELECT title FROM personal_checklists WHERE checklist_id='chk_11111111'`).Scan(&title); err != nil {
		t.Fatal(err)
	}
	if title != "belanja" {
		t.Fatalf("conflicting checklist overwrote target: %s", title)
	}
}

func TestImportOpsDocsUnsupportedReportedAndDryRun(t *testing.T) {
	src := buildV1(t, map[string][][2]string{
		"preferences": {{"p0", `{"` + opsGroup + `":{"welcome":true}}`}},
		"cmd":         {{"c0", `{"total":0,"cmd":[]}`}},
		"links":       {{"l0", `["https://example.com"]`}},
		"response":    {{"r0", `{"tag":{}}`}},
		"fquoted":     {{"f0", `{"welcome":{}}`}},
		"setCmd":      {{"s0", `{"short":".bad"}`}},
	})
	target := openDocTarget(t)
	ctx := context.Background()

	rep, err := ImportOpsDocs(ctx, src, target, DocsOptions{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if !rep.DryRun || !rep.Partial {
		t.Fatalf("dry-run report wrong: %+v", rep)
	}
	if rep.Unsupported["cmd"] != 1 || rep.Unsupported["links"] != 1 || rep.Unsupported["response"] != 1 || rep.Unsupported["fquoted"] != 1 {
		t.Fatalf("unsupported counts wrong: %+v", rep.Unsupported)
	}
	if rep.PendingSetCmd != 1 {
		t.Fatalf("pending setcmd = %d", rep.PendingSetCmd)
	}
	var groups, checklists int
	if err := target.QueryRowContext(ctx, `SELECT COUNT(*) FROM group_settings`).Scan(&groups); err != nil {
		t.Fatal(err)
	}
	if err := target.QueryRowContext(ctx, `SELECT COUNT(*) FROM personal_checklists`).Scan(&checklists); err != nil {
		t.Fatal(err)
	}
	if groups != 0 || checklists != 0 {
		t.Fatalf("dry-run mutated target: groups=%d checklists=%d", groups, checklists)
	}
	var features string
	if err := target.QueryRowContext(ctx, `SELECT features_json FROM group_settings WHERE group_jid=?`, opsGroup).Scan(&features); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("dry-run left a preference row: %v %v", features, err)
	}

	// Real run commits the partial import but never claims completeness.
	rep, err = ImportOpsDocs(ctx, src, target, DocsOptions{})
	if err != nil {
		t.Fatalf("real run: %v", err)
	}
	if !rep.Partial || rep.PendingSetCmd != 1 {
		t.Fatalf("partial not reported: %+v", rep)
	}
	for _, key := range []string{"cmd", "links", "response", "fquoted", "setcmd"} {
		if rep.Pending[key] == 0 {
			t.Fatalf("pending[%s] missing: %+v", key, rep.Pending)
		}
	}
	var scheduled int
	if err := target.QueryRowContext(ctx, `SELECT COUNT(*) FROM group_settings`).Scan(&scheduled); err != nil {
		t.Fatal(err)
	}
	if scheduled != 1 {
		t.Fatalf("group seed missing after commit: %d", scheduled)
	}
}

func TestImportOpsDocsRejectsMissingSource(t *testing.T) {
	target := openDocTarget(t)
	missing := filepath.Join(t.TempDir(), "nope.sqlite")
	if _, err := ImportOpsDocs(context.Background(), missing, target, DocsOptions{}); !errors.Is(err, ErrCorruptV1Document) {
		t.Fatalf("want corrupt source error, got %v", err)
	}
}

func TestParseChecklistRejectsDoneWithOpenItems(t *testing.T) {
	raw := []byte(`{"checklistId":"chk_22222222","ownerJid":"628111@s.whatsapp.net","title":"t",
		"items":[{"itemId":"itm_1","text":"x","done":false,"doneAt":null}],
		"status":"done","createdAt":{"$date":1},"updatedAt":{"$date":2}}`)
	if _, _, err := parseChecklist(raw); !errors.Is(err, ErrCorruptV1Document) {
		t.Fatalf("want corrupt, got %v", err)
	}
}
