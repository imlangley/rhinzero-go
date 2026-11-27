// ops_docs_import.go — docs-only, single-transaction import for an already
// upgraded v2 app-data DB. It never calls Migrate/importData, so profiles,
// credit ledger and AI history stay byte-identical.
package migrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// ErrDocsConflict aborts the import transaction when a target row already holds
// a different payload; nothing is overwritten and no success is claimed.
var ErrDocsConflict = errors.New("migration: docs import conflict")

var errDocsDryRun = errors.New("migration: docs dry-run rollback")

var checklistItemIDPattern = regexp.MustCompile(`^itm_[0-9]+$`)

// DocsOptions configures ImportOpsDocs. ImportUsers is an explicit consent for
// the safe extras merge (users.json -> extra_json.legacy_users). Identity-map
// (LIDs) consent is deliberately absent: no unverified PN/LID mapping is ever
// imported by this wrapper.
type DocsOptions struct {
	V1DataDir   string
	SetCmdChat  string // explicit operator consent; never derived
	ImportUsers bool   // explicit consent; extras only, never core profile columns
	DryRun      bool
	Strict      *bool
}

func (o DocsOptions) isStrict() bool { return o.Strict == nil || *o.Strict }

// DocsReport counts only; no row content or digest of row content is exported
// as JSON by the CLI.
type DocsReport struct {
	Report                                // shared doc-import counters and digests
	TargetChecklists     int64            `json:"target_checklists"`
	TargetChecklistItems int64            `json:"target_checklist_items"`
	TargetReminders      int64            `json:"target_reminders"`
	SkippedChecklists    int64            `json:"skipped_checklists"`
	SkippedReminders     int64            `json:"skipped_reminders"`
	SkippedConflicts     int64            `json:"skipped_conflicts"`
	UnknownFields        int64            `json:"unknown_fields"`
	PendingSetCmd        int64            `json:"pending_setcmd"`
	Partial              bool             `json:"partial"`
	DryRun               bool             `json:"dry_run"`
	Unsupported          map[string]int64 `json:"unsupported,omitempty"`
	Pending              map[string]int64 `json:"pending,omitempty"`
}

type checklistItemSource struct {
	position int
	text     string
	done     bool
	doneAt   int64 // 0 == NULL
}

type checklistSource struct {
	id, owner, title, status string
	created, updated         int64
	items                    []checklistItemSource
}

type reminderSource struct {
	id, owner, chat, sourceChat, text, timeZone, status, lastError string
	dueAt, created, updated, attempts, sentAt                      int64
}

// ImportOpsDocs reads the v1 source read-only (SQLite doc tables + optional
// private JSON snapshot) and applies docs, group settings seeds, checklists and
// reminders in ONE target transaction. Dry-run rolls that transaction back.
func ImportOpsDocs(ctx context.Context, sourcePath string, target *store.DB, opts DocsOptions) (DocsReport, error) {
	var rep DocsReport
	rep.Unsupported = map[string]int64{}
	if strings.TrimSpace(sourcePath) == "" {
		return rep, errors.New("migration: source path required")
	}
	if target == nil {
		return rep, errors.New("migration: target database required")
	}
	if info, err := os.Stat(sourcePath); err != nil || !info.Mode().IsRegular() {
		return rep, fmt.Errorf("%w: source snapshot", ErrCorruptV1Document)
	}
	strict := opts.isStrict()

	src, err := sql.Open("sqlite", "file:"+sourcePath+"?mode=ro&_pragma=query_only(ON)")
	if err != nil {
		return rep, fmt.Errorf("migration: open v1 read-only: %w", err)
	}
	defer src.Close()
	src.SetMaxOpenConns(1)
	if _, err := src.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return rep, fmt.Errorf("migration: enforce source query_only: %w", err)
	}

	groupJIDs, err := deriveGroupJIDs(ctx, src, opts)
	if err != nil {
		return rep, err
	}
	docOpts := Options{V1DataDir: opts.V1DataDir, SetCmdChat: opts.SetCmdChat, ImportUsers: opts.ImportUsers}
	docs, err := readDocSources(ctx, src, docOpts, groupJIDs, &rep.Report, strict)
	if err != nil {
		return rep, err
	}
	rep.PendingSetCmd = rep.Report.SkippedSetCmd

	checklists, err := readChecklists(ctx, src, &rep)
	if err != nil {
		return rep, err
	}
	reminders, err := readReminders(ctx, src, &rep)
	if err != nil {
		return rep, err
	}

	// extra_json is the intended destination for legacy users; excluding it
	// keeps the core invariant about balances/ledger/history, not the merge.
	before, err := coreDigest(ctx, target, false)
	if err != nil {
		return rep, err
	}
	rep.DryRun = opts.DryRun
	err = target.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := seedGroupSettings(ctx, tx, groupJIDs); err != nil {
			return err
		}
		if err := normalizeEqualPrefTexts(ctx, tx, docs, &rep); err != nil {
			return err
		}
		if rep.SkippedConflicts > 0 {
			return fmt.Errorf("%w: group preference differs from target", ErrDocsConflict)
		}
		if err := importDocs(ctx, tx, docs, docOpts, &rep.Report); err != nil {
			return err
		}
		rep.SkippedConflicts += rep.Report.SkippedTextConflict + rep.Report.SkippedUserConflict
		if rep.SkippedConflicts > 0 {
			return fmt.Errorf("%w: preference text or legacy user differs from target", ErrDocsConflict)
		}
		if err := importChecklists(ctx, tx, checklists, &rep); err != nil {
			return err
		}
		if err := importReminders(ctx, tx, reminders, &rep); err != nil {
			return err
		}
		after, err := coreDigest(ctx, tx, false)
		if err != nil {
			return err
		}
		if after != before {
			return fmt.Errorf("%w: core profile/ledger/AI digest changed", ErrMigrationIntegrityMismatch)
		}
		if opts.DryRun {
			return errDocsDryRun
		}
		return nil
	})
	if errors.Is(err, errDocsDryRun) {
		err = nil
	}

	if rep.Report.SourceCmdDocs > 0 {
		rep.Unsupported["cmd"] = rep.Report.SourceCmdDocs
	}
	if rep.Report.SourceLinksGlobal > 0 {
		rep.Unsupported["links"] = rep.Report.SourceLinksGlobal
	}
	if rep.Report.SourceResponse > 0 {
		rep.Unsupported["response"] = rep.Report.SourceResponse
	}
	if rep.Report.SourceFquoted > 0 {
		rep.Unsupported["fquoted"] = rep.Report.SourceFquoted
	}
	rep.Pending = map[string]int64{}
	for key, n := range rep.Unsupported {
		rep.Pending[key] = n
	}
	if rep.Report.SkippedPrivatePref > 0 {
		rep.Pending["private_prefs"] = rep.Report.SkippedPrivatePref
	}
	if rep.Report.SkippedUsers > 0 {
		rep.Pending["users"] = rep.Report.SkippedUsers
	}
	if rep.Report.SkippedLIDs > 0 {
		rep.Pending["lids"] = rep.Report.SkippedLIDs
	}
	if rep.PendingSetCmd > 0 {
		rep.Pending["setcmd"] = rep.PendingSetCmd
	}
	rep.Partial = len(rep.Pending) > 0
	return rep, err
}

// deriveGroupJIDs takes group IDs strictly from @g.us keys of the source
// preferences documents: v1's app-data DB has no groups table.
func deriveGroupJIDs(ctx context.Context, src *sql.DB, opts DocsOptions) (map[string]bool, error) {
	out := map[string]bool{}
	ok, err := tableExists(ctx, src, "preferences")
	if err != nil {
		return nil, err
	}
	if ok {
		rows, err := src.QueryContext(ctx, `SELECT doc FROM "preferences" ORDER BY _id`)
		if err != nil {
			return nil, fmt.Errorf("migration: read preferences: %w", err)
		}
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				rows.Close()
				return nil, err
			}
			if err := collectPrefKeys(raw, out); err != nil {
				rows.Close()
				return nil, err
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	if opts.V1DataDir != "" {
		raw, err := os.ReadFile(opts.V1DataDir + string(os.PathSeparator) + "preferences.json")
		switch {
		case err == nil:
			if err := collectPrefKeys(raw, out); err != nil {
				return nil, err
			}
		case errors.Is(err, os.ErrNotExist):
		default:
			return nil, fmt.Errorf("migration: read preferences file: %w", err)
		}
	}
	return out, nil
}

func collectPrefKeys(raw []byte, out map[string]bool) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return fmt.Errorf("%w: preferences document", ErrCorruptV1Document)
	}
	for key := range obj {
		if strings.HasSuffix(key, "@g.us") {
			out[key] = true
		}
	}
	return nil
}

// seedGroupSettings only creates the minimal row a preference update needs.
// INSERT OR IGNORE never rewrites an existing Go row.
func seedGroupSettings(ctx context.Context, tx *sql.Tx, groupJIDs map[string]bool) error {
	now := time.Now().UnixMilli()
	for jid := range groupJIDs {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO group_settings (group_jid, updated_at) VALUES (?, ?)`, jid, now); err != nil {
			return fmt.Errorf("seed group settings: %w", err)
		}
	}
	return nil
}

// normalizeEqualPrefTexts detects conflicts before any preference write and
// drops a source notice text already stored verbatim, so a rerun is a no-op
// instead of a reported text conflict. Array features union by design; a
// differing scalar feature is a conflict and aborts the transaction.
func normalizeEqualPrefTexts(ctx context.Context, tx *sql.Tx, d *docSource, rep *DocsReport) error {
	for i := range d.prefs {
		p := &d.prefs[i]
		var welcome, leave, featuresJSON string
		err := tx.QueryRowContext(ctx, `SELECT welcome_text, leave_text, COALESCE(features_json,'{}')
			FROM group_settings WHERE group_jid = ?`, p.chat).
			Scan(&welcome, &leave, &featuresJSON)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read group settings: %w", err)
		}
		var existing map[string]json.RawMessage
		if err := json.Unmarshal([]byte(featuresJSON), &existing); err != nil || existing == nil {
			return fmt.Errorf("decode target group features: %w", ErrDocMigrationIntegrityMismatch)
		}
		for key, value := range p.features {
			if prefArrayKeys[key] {
				continue
			}
			if current, ok := existing[key]; ok && !jsonSemanticEqual(current, value) {
				rep.SkippedConflicts++
			}
		}
		if p.wtxt == "" && p.ltxt == "" {
			continue
		}
		if p.wtxt != "" {
			if welcome == p.wtxt {
				p.wtxt = ""
			} else if welcome != "" {
				rep.SkippedConflicts++
			}
		}
		if p.ltxt != "" {
			if leave == p.ltxt {
				p.ltxt = ""
			} else if leave != "" {
				rep.SkippedConflicts++
			}
		}
	}
	return nil
}

// ── personal documents (checklists, reminders) ────────────────────────────

func readChecklists(ctx context.Context, src *sql.DB, rep *DocsReport) ([]checklistSource, error) {
	ok, err := tableExists(ctx, src, "personal_checklists")
	if err != nil || !ok {
		return nil, err
	}
	rows, err := src.QueryContext(ctx, `SELECT doc FROM "personal_checklists" ORDER BY _id`)
	if err != nil {
		return nil, fmt.Errorf("migration: read personal_checklists: %w", err)
	}
	defer rows.Close()
	var out []checklistSource
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		c, unknown, err := parseChecklist(raw)
		if err != nil {
			rep.SkippedChecklists++
			return nil, err
		}
		rep.UnknownFields += unknown
		out = append(out, c)
	}
	return out, rows.Err()
}

func parseChecklist(raw []byte) (checklistSource, int64, error) {
	var f map[string]json.RawMessage
	if err := json.Unmarshal(raw, &f); err != nil || f == nil {
		return checklistSource{}, 0, fmt.Errorf("%w: checklist document", ErrCorruptV1Document)
	}
	var c checklistSource
	var unknown int64
	known := map[string]bool{"checklistId": true, "ownerJid": true, "title": true, "items": true, "status": true, "createdAt": true, "updatedAt": true}
	for key := range f {
		if !known[key] {
			unknown++
		}
	}
	id, ok := requireString(f, "checklistId")
	if !ok || !store.ValidChecklistID(id) {
		return c, unknown, fmt.Errorf("%w: checklist id", ErrCorruptV1Document)
	}
	owner, ok := requireString(f, "ownerJid")
	if !ok || !validPersonalJID(owner, false) {
		return c, unknown, fmt.Errorf("%w: checklist owner", ErrCorruptV1Document)
	}
	title, ok := requireString(f, "title")
	if !ok || title == "" || len([]rune(title)) > 120 {
		return c, unknown, fmt.Errorf("%w: checklist title", ErrCorruptV1Document)
	}
	status, ok := requireString(f, "status")
	if !ok || (status != store.ChecklistActive && status != store.ChecklistDone && status != store.ChecklistArchived) {
		return c, unknown, fmt.Errorf("%w: checklist status", ErrCorruptV1Document)
	}
	created, ok := strictMillis(f, "createdAt")
	if !ok {
		return c, unknown, fmt.Errorf("%w: checklist createdAt", ErrCorruptV1Document)
	}
	updated, ok := strictMillis(f, "updatedAt")
	if !ok {
		return c, unknown, fmt.Errorf("%w: checklist updatedAt", ErrCorruptV1Document)
	}
	itemsRaw, ok := decodeArray(f["items"])
	if !ok || len(itemsRaw) == 0 || len(itemsRaw) > 50 {
		return c, unknown, fmt.Errorf("%w: checklist items", ErrCorruptV1Document)
	}
	items := make([]checklistItemSource, 0, len(itemsRaw))
	allDone := true
	for i, rawItem := range itemsRaw {
		var item map[string]json.RawMessage
		if err := json.Unmarshal(rawItem, &item); err != nil || item == nil {
			return c, unknown, fmt.Errorf("%w: checklist item", ErrCorruptV1Document)
		}
		itemKnown := map[string]bool{"itemId": true, "text": true, "done": true, "doneAt": true}
		for key := range item {
			if !itemKnown[key] {
				unknown++
			}
		}
		itemID, ok := requireString(item, "itemId")
		if !ok || !checklistItemIDPattern.MatchString(itemID) || itemID != "itm_"+strconv.Itoa(i+1) {
			return c, unknown, fmt.Errorf("%w: checklist item id", ErrCorruptV1Document)
		}
		text, ok := requireString(item, "text")
		if !ok || text == "" || len([]rune(text)) > 200 {
			return c, unknown, fmt.Errorf("%w: checklist item text", ErrCorruptV1Document)
		}
		done, ok := decodeBool(item["done"])
		if !ok {
			return c, unknown, fmt.Errorf("%w: checklist item done", ErrCorruptV1Document)
		}
		doneAt := int64(0)
		if done {
			doneAt, ok = strictMillis(item, "doneAt")
			if !ok {
				return c, unknown, fmt.Errorf("%w: checklist item doneAt", ErrCorruptV1Document)
			}
		} else {
			allDone = false
			if rawAt, present := item["doneAt"]; present && string(rawAt) != "null" {
				return c, unknown, fmt.Errorf("%w: checklist item doneAt", ErrCorruptV1Document)
			}
		}
		items = append(items, checklistItemSource{position: i + 1, text: text, done: done, doneAt: doneAt})
	}
	if status == store.ChecklistDone && !allDone {
		return c, unknown, fmt.Errorf("%w: done checklist has open items", ErrCorruptV1Document)
	}
	c = checklistSource{id: id, owner: owner, title: title, status: status, created: created, updated: updated, items: items}
	return c, unknown, nil
}

func readReminders(ctx context.Context, src *sql.DB, rep *DocsReport) ([]reminderSource, error) {
	ok, err := tableExists(ctx, src, "personal_reminders")
	if err != nil || !ok {
		return nil, err
	}
	rows, err := src.QueryContext(ctx, `SELECT doc FROM "personal_reminders" ORDER BY _id`)
	if err != nil {
		return nil, fmt.Errorf("migration: read personal_reminders: %w", err)
	}
	defer rows.Close()
	var out []reminderSource
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		r, unknown, err := parseReminder(raw)
		if err != nil {
			rep.SkippedReminders++
			return nil, err
		}
		rep.UnknownFields += unknown
		out = append(out, r)
	}
	return out, rows.Err()
}

func parseReminder(raw []byte) (reminderSource, int64, error) {
	var f map[string]json.RawMessage
	if err := json.Unmarshal(raw, &f); err != nil || f == nil {
		return reminderSource{}, 0, fmt.Errorf("%w: reminder document", ErrCorruptV1Document)
	}
	var r reminderSource
	var unknown int64
	known := map[string]bool{"reminderId": true, "ownerJid": true, "chatJid": true, "sourceChatJid": true,
		"text": true, "dueAt": true, "timeZone": true, "status": true, "attempts": true, "lastError": true,
		"createdAt": true, "updatedAt": true, "sentAt": true}
	for key := range f {
		if !known[key] {
			unknown++
		}
	}
	id, ok := requireString(f, "reminderId")
	if !ok || !store.ValidReminderID(id) {
		return r, unknown, fmt.Errorf("%w: reminder id", ErrCorruptV1Document)
	}
	owner, ok := requireString(f, "ownerJid")
	if !ok || !validPersonalJID(owner, false) {
		return r, unknown, fmt.Errorf("%w: reminder owner", ErrCorruptV1Document)
	}
	chat, ok := requireString(f, "chatJid")
	if !ok || !validPersonalJID(chat, true) {
		return r, unknown, fmt.Errorf("%w: reminder chat", ErrCorruptV1Document)
	}
	sourceChat := str(f, "sourceChatJid")
	if sourceChat != "" && !validPersonalJID(sourceChat, true) {
		return r, unknown, fmt.Errorf("%w: reminder source chat", ErrCorruptV1Document)
	}
	text, ok := requireString(f, "text")
	if !ok || strings.TrimSpace(text) == "" || len([]rune(text)) > 500 {
		return r, unknown, fmt.Errorf("%w: reminder text", ErrCorruptV1Document)
	}
	due, ok := strictMillis(f, "dueAt")
	if !ok {
		return r, unknown, fmt.Errorf("%w: reminder dueAt", ErrCorruptV1Document)
	}
	zone, ok := requireString(f, "timeZone")
	if !ok || !groups.ValidTimeZone(zone) {
		return r, unknown, fmt.Errorf("%w: reminder timeZone", ErrCorruptV1Document)
	}
	status, ok := requireString(f, "status")
	if !ok {
		return r, unknown, fmt.Errorf("%w: reminder status", ErrCorruptV1Document)
	}
	switch status {
	case store.ReminderSending:
		status = store.ReminderPending // claimed_at 0, next_attempt_at 0
	case store.ReminderPending, store.ReminderSent, store.ReminderFailed, store.ReminderCancelled, store.ReminderDone:
	default:
		return r, unknown, fmt.Errorf("%w: reminder status", ErrCorruptV1Document)
	}
	attempts := integer(f, "attempts")
	if attempts < 0 || attempts > store.MaxReminderSendAttempts {
		return r, unknown, fmt.Errorf("%w: reminder attempts", ErrCorruptV1Document)
	}
	created, ok := strictMillis(f, "createdAt")
	if !ok {
		return r, unknown, fmt.Errorf("%w: reminder createdAt", ErrCorruptV1Document)
	}
	updated, ok := strictMillis(f, "updatedAt")
	if !ok {
		return r, unknown, fmt.Errorf("%w: reminder updatedAt", ErrCorruptV1Document)
	}
	sentAt := int64(0)
	if rawSent, present := f["sentAt"]; present && string(rawSent) != "null" {
		sentAt, ok = strictMillis(f, "sentAt")
		if !ok {
			return r, unknown, fmt.Errorf("%w: reminder sentAt", ErrCorruptV1Document)
		}
	}
	r = reminderSource{id: id, owner: owner, chat: chat, sourceChat: sourceChat, text: text,
		dueAt: due, timeZone: zone, status: status, lastError: str(f, "lastError"),
		created: created, updated: updated, attempts: attempts, sentAt: sentAt}
	return r, unknown, nil
}

func importChecklists(ctx context.Context, tx *sql.Tx, list []checklistSource, rep *DocsReport) error {
	for _, c := range list {
		existing := checklistSource{}
		var found bool
		var created, updated int64
		err := tx.QueryRowContext(ctx, `SELECT title, status, created_at, updated_at FROM personal_checklists WHERE checklist_id = ?`, c.id).
			Scan(&existing.title, &existing.status, &created, &updated)
		if err == nil {
			found = true
			existing.created, existing.updated = created, updated
			items, err := loadOpsChecklistItems(ctx, tx, c.id)
			if err != nil {
				return err
			}
			for _, it := range items {
				existing.items = append(existing.items, checklistItemSource{position: it.Position, text: it.Text, done: it.Done, doneAt: it.DoneAt})
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read checklist: %w", err)
		}
		owner := ""
		if found {
			if err := tx.QueryRowContext(ctx, `SELECT owner_jid FROM personal_checklists WHERE checklist_id = ?`, c.id).Scan(&owner); err != nil {
				return fmt.Errorf("read checklist owner: %w", err)
			}
			if !sameChecklist(c, owner, existing) {
				rep.SkippedConflicts++
				return fmt.Errorf("%w: checklist %s differs", ErrDocsConflict, c.id)
			}
			rep.TargetChecklists++
			rep.TargetChecklistItems += int64(len(c.items))
			continue
		}
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM personal_checklists WHERE owner_jid = ? AND status = ?`,
			c.owner, store.ChecklistActive).Scan(&active); err != nil {
			return fmt.Errorf("count checklists: %w", err)
		}
		if c.status == store.ChecklistActive && active >= store.MaxActiveChecklists {
			rep.SkippedChecklists++
			rep.SkippedCap++
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO personal_checklists
			(checklist_id, owner_jid, title, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
			c.id, c.owner, c.title, c.status, c.created, c.updated); err != nil {
			return fmt.Errorf("insert checklist: %w", err)
		}
		for _, it := range c.items {
			var doneAt any
			if it.doneAt > 0 {
				doneAt = it.doneAt
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO personal_checklist_items
				(checklist_id, position, text, done, done_at) VALUES (?, ?, ?, ?, ?)`,
				c.id, it.position, it.text, boolToInt(it.done), doneAt); err != nil {
				return fmt.Errorf("insert checklist item: %w", err)
			}
		}
		rep.TargetChecklists++
		rep.TargetChecklistItems += int64(len(c.items))
	}
	return nil
}

type opsChecklistItem struct {
	Position int
	Text     string
	Done     bool
	DoneAt   int64
}

func loadOpsChecklistItems(ctx context.Context, tx *sql.Tx, checklistID string) ([]opsChecklistItem, error) {
	rows, err := tx.QueryContext(ctx, `SELECT position, text, done, done_at
		FROM personal_checklist_items WHERE checklist_id = ? ORDER BY position ASC`, checklistID)
	if err != nil {
		return nil, fmt.Errorf("load checklist items: %w", err)
	}
	defer rows.Close()
	var items []opsChecklistItem
	for rows.Next() {
		var it opsChecklistItem
		var done int
		var doneAt sql.NullInt64
		if err := rows.Scan(&it.Position, &it.Text, &done, &doneAt); err != nil {
			return nil, fmt.Errorf("scan checklist item: %w", err)
		}
		it.Done = done != 0
		if doneAt.Valid {
			it.DoneAt = doneAt.Int64
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func sameChecklist(src checklistSource, owner string, dst checklistSource) bool {
	if src.title != dst.title || src.status != dst.status || owner != src.owner ||
		src.created != dst.created || src.updated != dst.updated || len(src.items) != len(dst.items) {
		return false
	}
	for i := range src.items {
		if src.items[i] != dst.items[i] {
			return false
		}
	}
	return true
}

func importReminders(ctx context.Context, tx *sql.Tx, list []reminderSource, rep *DocsReport) error {
	for _, r := range list {
		var owner, status string
		var claimed, next, attempts, created, updated, due int64
		var text, zone, lastError string
		var sentAt sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT owner_jid, status, claimed_at, next_attempt_at, attempts,
			created_at, updated_at, due_at, text, time_zone, last_error, sent_at
			FROM personal_reminders WHERE reminder_id = ?`, r.id).
			Scan(&owner, &status, &claimed, &next, &attempts, &created, &updated, &due, &text, &zone, &lastError, &sentAt)
		if err == nil {
			sent := int64(0)
			if sentAt.Valid {
				sent = sentAt.Int64
			}
			if !sameReminder(r, owner, status, claimed, next, attempts, created, updated, due, text, zone, lastError, sent) {
				rep.SkippedConflicts++
				return fmt.Errorf("%w: reminder %s differs", ErrDocsConflict, r.id)
			}
			rep.TargetReminders++
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read reminder: %w", err)
		}
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM personal_reminders
			WHERE owner_jid = ? AND status IN (?, ?)`,
			r.owner, store.ReminderPending, store.ReminderSending).Scan(&active); err != nil {
			return fmt.Errorf("count reminders: %w", err)
		}
		if r.status == store.ReminderPending && active >= store.MaxActiveReminders {
			rep.SkippedReminders++
			rep.SkippedCap++
			continue
		}
		var sent any
		if r.sentAt > 0 {
			sent = r.sentAt
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO personal_reminders
			(reminder_id, owner_jid, chat_jid, source_chat_jid, text, due_at, time_zone, status,
			 attempts, last_error, claimed_at, next_attempt_at, created_at, updated_at, sent_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?, ?, ?)`,
			r.id, r.owner, r.chat, r.sourceChat, r.text, r.dueAt, r.timeZone, r.status,
			r.attempts, r.lastError, r.created, r.updated, sent); err != nil {
			return fmt.Errorf("insert reminder: %w", err)
		}
		rep.TargetReminders++
	}
	return nil
}

func sameReminder(src reminderSource, owner, status string, claimed, next, attempts, created, updated, due int64,
	text, zone, lastError string, sent int64) bool {
	return src.owner == owner && src.status == status && claimed == 0 && next == 0 &&
		src.attempts == attempts && src.created == created && src.updated == updated &&
		src.dueAt == due && src.text == text && src.timeZone == zone &&
		src.lastError == lastError && src.sentAt == sent
}

// coreDigest covers every user_profiles column plus the credit ledger and AI
// history. extra_json is included unless a consented users-extras merge is
// enabled; the wrapper never writes core identity/financial columns or the
// ledger/AI tables.
func coreDigest(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, includeExtraJSON bool) (string, error) {
	h := sha256.New()
	profileQuery := `SELECT jid,lid,push_name,plan,credits,daily_credits,daily_window_key,xp,ai_usage_count,command_count,
			COALESCE(affinity_override,'<null>'),banned,extra_json,created_at,updated_at FROM user_profiles ORDER BY jid`
	if !includeExtraJSON {
		profileQuery = `SELECT jid,lid,push_name,plan,credits,daily_credits,daily_window_key,xp,ai_usage_count,command_count,
			COALESCE(affinity_override,'<null>'),banned,created_at,updated_at FROM user_profiles ORDER BY jid`
	}
	queries := []string{
		profileQuery,
		`SELECT tx_id,jid,command,cost,daily_used,balance_used,refunded,status,reason,created_at,updated_at,expires_at
			FROM credit_transactions ORDER BY tx_id`,
		`SELECT id,chat_jid,sender_jid,role,content,token_est,created_at FROM ai_messages ORDER BY id`,
		`SELECT chat_jid,summary,total_tokens,updated_at FROM ai_chat_state ORDER BY chat_jid`,
	}
	for _, query := range queries {
		rows, err := q.QueryContext(ctx, query)
		if err != nil {
			return "", fmt.Errorf("core digest query: %w", err)
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			return "", err
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return "", err
			}
			for _, v := range vals {
				switch value := v.(type) {
				case nil:
					fmt.Fprint(h, "<null>|")
				case []byte:
					fmt.Fprintf(h, "%s|", value)
				default:
					fmt.Fprintf(h, "%v|", value)
				}
			}
			fmt.Fprintln(h)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", err
		}
		rows.Close()
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func requireString(f map[string]json.RawMessage, key string) (string, bool) {
	value, ok := decodeString(f[key])
	return value, ok
}

// strictMillis accepts ISO string, unix seconds/millis and mongo {$date:ms}.
func strictMillis(f map[string]json.RawMessage, key string) (int64, bool) {
	raw, present := f[key]
	if !present || len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	n := timestamp(f, key, 0)
	return n, n > 0
}

func validPersonalJID(jid string, allowGroup bool) bool {
	if jid == "" || strings.ContainsAny(jid, " \t\r\n") {
		return false
	}
	at := strings.LastIndexByte(jid, '@')
	if at <= 0 {
		return false
	}
	switch jid[at+1:] {
	case "s.whatsapp.net", "lid":
		return true
	case "g.us":
		return allowGroup
	}
	return false
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
