// Package migrate imports the v1 JSON-document SQLite store into v2's normalized schema.
package migrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
	_ "modernc.org/sqlite"
)

var (
	ErrCorruptV1Document             = errors.New("migration: corrupt v1 document")
	ErrMigrationIntegrityMismatch    = errors.New("migration: integrity mismatch")
	ErrDocMigrationIntegrityMismatch = errors.New("migration: document integrity mismatch")
)

type Options struct {
	DryRun bool
	// Strict fails loud on any corrupt v1 document. Nil (the zero value)
	// means strict, so loose mode must pass an explicit &false.
	Strict *bool
	// V1DataDir is the folder holding v1's whole-collection JSON files.
	// Empty means no file docs; SQLite doc tables are still scanned.
	V1DataDir string
	// ImportLIDs, ImportUsers and SetCmdChat are consent gates. SetCmdChat
	// is used verbatim as the target chat key (no identity derivation).
	ImportLIDs  bool
	ImportUsers bool
	SetCmdChat  string
}

// isStrict reports whether corrupt documents must abort the migration.
func (o Options) isStrict() bool { return o.Strict == nil || *o.Strict }

type Report struct {
	SourceProfiles          int64  `json:"source_profiles"`
	SourceCreditSum         int64  `json:"source_credit_sum"`
	SourceDailyCreditSum    int64  `json:"source_daily_credit_sum"`
	SourcePeriodUsedSum     int64  `json:"source_period_used_sum"`
	SourceXPSum             int64  `json:"source_xp_sum"`
	SourceTransactions      int64  `json:"source_transactions"`
	SourceConversations     int64  `json:"source_conversations"`
	SourceMessages          int64  `json:"source_messages"`
	SourceGroups            int64  `json:"source_groups"`
	SourceCmdDocs           int64  `json:"source_cmd_docs"`
	SourcePrefChats         int64  `json:"source_pref_chats"`
	SourcePrefToggles       int64  `json:"source_pref_toggles"`
	SourcePrefSchedules     int64  `json:"source_pref_schedules"`
	SourceUsers             int64  `json:"source_users"`
	SourceBadwords          int64  `json:"source_badwords"`
	SourceLinksGlobal       int64  `json:"source_links_global"`
	SourceLids              int64  `json:"source_lids"`
	SourceFquoted           int64  `json:"source_fquoted"`
	SourceAudioLists        int64  `json:"source_audio_lists"`
	SourceAudioURLs         int64  `json:"source_audio_urls"`
	SourceSetCmd            int64  `json:"source_set_cmd"`
	SourceResponse          int64  `json:"source_response"`
	TargetProfiles          int64  `json:"target_profiles"`
	TargetCreditSum         int64  `json:"target_credit_sum"`
	TargetDailyCreditSum    int64  `json:"target_daily_credit_sum"`
	TargetPeriodUsedSum     int64  `json:"target_period_used_sum"`
	TargetXPSum             int64  `json:"target_xp_sum"`
	TargetTransactions      int64  `json:"target_transactions"`
	TargetConversations     int64  `json:"target_conversations"`
	TargetMessages          int64  `json:"target_messages"`
	TargetGroups            int64  `json:"target_groups"`
	TargetPrefFeatures      int64  `json:"target_pref_features"`
	TargetBannedCmdMerged   int64  `json:"target_banned_cmd_merged"`
	TargetPrefSchedules     int64  `json:"target_pref_schedules"`
	TargetLidsMapped        int64  `json:"target_lids_mapped"`
	TargetUsersLegacyMerged int64  `json:"target_users_legacy_merged"`
	TargetAudioURLs         int64  `json:"target_audio_urls"`
	TargetBadwords          int64  `json:"target_badwords"`
	TargetCustomMediaCmds   int64  `json:"target_custom_media_cmds"`
	TargetCustomResponses   int64  `json:"target_custom_responses"`
	SkippedCorruptDoc       int64  `json:"skipped_corrupt_doc"`
	SkippedPrivatePref      int64  `json:"skipped_private_pref"`
	SkippedPrefNoGroup      int64  `json:"skipped_pref_no_group"`
	SkippedTextConflict     int64  `json:"skipped_text_conflict"`
	SkippedUnknownList      int64  `json:"skipped_unknown_list"`
	SkippedInvalidURL       int64  `json:"skipped_invalid_url"`
	SkippedCap              int64  `json:"skipped_cap"`
	SkippedCmd              int64  `json:"skipped_cmd"`
	SkippedBadwords         int64  `json:"skipped_badwords"`
	SkippedLinksGlobal      int64  `json:"skipped_links_global"`
	SkippedFquoted          int64  `json:"skipped_fquoted"`
	SkippedResponse         int64  `json:"skipped_response"`
	SkippedUnmappedLID      int64  `json:"skipped_unmapped_lid"`
	SkippedLIDs             int64  `json:"skipped_lids"`
	SkippedUsers            int64  `json:"skipped_users"`
	SkippedUserNoProfile    int64  `json:"skipped_user_no_profile"`
	SkippedUserConflict     int64  `json:"skipped_user_conflict"`
	SkippedLIDNoProfile     int64  `json:"skipped_lid_no_profile"`
	SkippedSetCmd           int64  `json:"skipped_set_cmd"`
	SourceDigest            string `json:"source_digest"`
	TargetDigest            string `json:"target_digest"`
	DocSourceDigest         string `json:"doc_source_digest"`
	DocTargetDigest         string `json:"doc_target_digest"`
	DryRun                  bool   `json:"dry_run"`
}

type document struct {
	table, id string
	raw       []byte
	fields    map[string]json.RawMessage
}
type sourceData struct {
	profiles      []document
	conversations []document
	groups        []document
	report        Report
}

// Migrate reads the source in query-only mode and imports all rows atomically. Strict defaults to true.
func Migrate(ctx context.Context, sourcePath string, target *store.DB, opts Options) (Report, error) {
	var report Report
	if sourcePath == "" {
		return report, errors.New("migration: source path required")
	}
	if target == nil && !opts.DryRun {
		return report, errors.New("migration: target database required")
	}
	src, err := sql.Open("sqlite", "file:"+sourcePath+"?mode=ro&_pragma=query_only(ON)")
	if err != nil {
		return report, fmt.Errorf("migration: open v1 read-only: %w", err)
	}
	defer src.Close()
	src.SetMaxOpenConns(1)
	if _, err = src.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return report, fmt.Errorf("migration: enforce source query_only: %w", err)
	}
	data, err := readSource(ctx, src, opts.isStrict())
	if err != nil {
		return report, err
	}
	groupJIDs := collectGroupJIDs(data.groups)
	docs, err := readDocSources(ctx, src, opts, groupJIDs, &data.report, opts.isStrict())
	if err != nil {
		return report, err
	}
	report = data.report
	report.DryRun = opts.DryRun
	if opts.DryRun {
		target, err = store.Open(ctx, store.Options{AppDataPath: ":memory:"})
		if err != nil {
			return report, fmt.Errorf("migration: open dry-run database: %w", err)
		}
		defer target.Close()
	}
	if err := target.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := importData(ctx, tx, data); err != nil {
			return err
		}
		return verifyTx(ctx, tx, &report)
	}); err != nil {
		return report, fmt.Errorf("migration: import transaction rolled back: %w", err)
	}
	// Document imports are deliberately a SECOND transaction: verifyTx's
	// profile/setting digest must observe only the normalized import.
	if docs.hasEntries() {
		if err := target.WriteTx(ctx, func(tx *sql.Tx) error {
			return importDocs(ctx, tx, docs, opts, &report)
		}); err != nil {
			return report, fmt.Errorf("migration: document import rolled back: %w", err)
		}
	} else {
		report.DocTargetDigest = digestOf(nil)
	}
	return report, nil
}

func readSource(ctx context.Context, db *sql.DB, strict bool) (sourceData, error) {
	out := sourceData{}
	for _, table := range []string{"user_profiles", "ai_conversations", "group_settings", "groups"} {
		ok, err := tableExists(ctx, db, table)
		if err != nil {
			return out, err
		}
		if !ok {
			continue
		}
		rows, err := db.QueryContext(ctx, `SELECT _id, doc FROM "`+table+`"`)
		if err != nil {
			return out, fmt.Errorf("migration: read %s: %w", table, err)
		}
		for rows.Next() {
			var id string
			var raw []byte
			if err := rows.Scan(&id, &raw); err != nil {
				rows.Close()
				return out, err
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
				e := fmt.Errorf("%w: table=%s _id=%s: %v", ErrCorruptV1Document, table, id, err)
				if strict {
					rows.Close()
					return out, e
				}
				continue
			}
			d := document{table: table, id: id, raw: raw, fields: fields}
			switch table {
			case "user_profiles":
				out.profiles = append(out.profiles, d)
			case "ai_conversations":
				out.conversations = append(out.conversations, d)
			default:
				out.groups = append(out.groups, d)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return out, fmt.Errorf("migration: scan %s: %w", table, err)
		}
		rows.Close()
	}
	// Validate the financial boundary and drop any rejected doc in place, so the
	// source digest and importData never see a doc the sums loop skipped.
	kept := out.profiles[:0]
	for _, d := range out.profiles {
		if err := validateV1Financials(d); err != nil {
			if strict {
				return out, err
			}
			// Lenient mode drops the profile from source AND target (reported as
			// a skipped doc) rather than importing a clamped value.
			out.report.SkippedCorruptDoc++
			continue
		}
		kept = append(kept, d)
		jid := str(d.fields, "jid")
		if jid == "" {
			jid = d.id
		}
		out.report.SourceProfiles++
		out.report.SourceCreditSum += integer(d.fields, "credits", "topupCreditBalance")
		out.report.SourceDailyCreditSum += resolveV1DailyCredits(d.fields)
		out.report.SourcePeriodUsedSum += resolveV1PeriodCreditUsed(d.fields)
		out.report.SourceXPSum += integer(d.fields, "xp")
		txs, err := array(d.fields, "creditTransactions")
		if err != nil {
			return out, corrupt(d, err)
		}
		out.report.SourceTransactions += int64(len(txs))
		_ = jid
	}
	out.profiles = kept
	for _, d := range out.conversations {
		out.report.SourceConversations++
		msgs, err := array(d.fields, "messages")
		if err != nil {
			return out, corrupt(d, err)
		}
		out.report.SourceMessages += int64(len(msgs))
	}
	out.report.SourceGroups = int64(len(out.groups))
	out.report.SourceDigest = sourceDigest(out.profiles)
	return out, nil
}
func tableExists(ctx context.Context, db *sql.DB, name string) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	return n > 0, err
}
func importData(ctx context.Context, tx *sql.Tx, d sourceData) error {
	now := time.Now().UnixMilli()
	for _, doc := range d.profiles {
		f := doc.fields
		jid := str(f, "jid")
		if jid == "" {
			jid = doc.id
		}
		if jid == "" {
			return corrupt(doc, errors.New("missing jid"))
		}
		known := map[string]bool{}
		for _, k := range []string{"jid", "lid", "pushName", "name", "plan", "credits", "topupCreditBalance", "dailyCredits", "periodCreditUsed", "dailyWindowKey", "creditWindowKey", "xp", "aiUsageCount", "commandCount", "usageCount", "affinity", "affinityOverride", "banned", "creditTransactions", "createdAt", "updatedAt", "lastUpdated"} {
			known[k] = true
		}
		extra := map[string]json.RawMessage{}
		for k, v := range f {
			if !known[k] {
				extra[k] = v
			}
		}
		extraJSON, _ := json.Marshal(extra)
		created := timestamp(f, "createdAt", now)
		updated := timestamp(f, "updatedAt", timestamp(f, "lastUpdated", created))
		var affinityValue any
		if stored := v1StoredAffinity(f); stored != "" {
			affinityValue = stored
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO user_profiles(jid,lid,push_name,plan,credits,daily_credits,period_credit_used,daily_window_key,xp,ai_usage_count,command_count,affinity_override,banned,extra_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(jid) DO UPDATE SET lid=excluded.lid,push_name=excluded.push_name,plan=excluded.plan,credits=excluded.credits,daily_credits=excluded.daily_credits,period_credit_used=excluded.period_credit_used,daily_window_key=excluded.daily_window_key,xp=excluded.xp,ai_usage_count=excluded.ai_usage_count,command_count=excluded.command_count,affinity_override=excluded.affinity_override,banned=excluded.banned,extra_json=excluded.extra_json,created_at=excluded.created_at,updated_at=excluded.updated_at`, jid, str(f, "lid"), firstStr(f, "pushName", "name"), defaultStr(str(f, "plan"), "free"), integer(f, "credits", "topupCreditBalance"), resolveV1DailyCredits(f), resolveV1PeriodCreditUsed(f), firstStr(f, "dailyWindowKey", "creditWindowKey"), integer(f, "xp"), integer(f, "aiUsageCount"), integer(f, "commandCount", "usageCount"), affinityValue, boolInt(f, "banned"), string(extraJSON), created, updated)
		if err != nil {
			return fmt.Errorf("profile %s: %w", jid, err)
		}
		txs, err := array(f, "creditTransactions")
		if err != nil {
			return corrupt(doc, err)
		}
		for i, raw := range txs {
			var m map[string]json.RawMessage
			if err := json.Unmarshal(raw, &m); err != nil || m == nil {
				return corrupt(doc, fmt.Errorf("creditTransactions[%d]: %v", i, err))
			}
			id := firstStr(m, "id", "txId")
			if id == "" {
				id = fmt.Sprintf("v1-%s-%d", jid, i)
			}
			status, ok := normalizeV1TxStatus(str(m, "status"))
			if !ok {
				return corrupt(doc, fmt.Errorf("transaction %s has unsupported status %q", id, str(m, "status")))
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO credit_transactions(tx_id,jid,command,cost,daily_used,balance_used,refunded,status,reason,created_at,updated_at,expires_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(tx_id) DO UPDATE SET jid=excluded.jid,command=excluded.command,cost=excluded.cost,daily_used=excluded.daily_used,balance_used=excluded.balance_used,refunded=excluded.refunded,status=excluded.status,reason=excluded.reason,created_at=excluded.created_at,updated_at=excluded.updated_at,expires_at=excluded.expires_at`, id, jid, str(m, "command"), integer(m, "cost", "amount"), integer(m, "dailyUsed", "planAmount"), integer(m, "balanceUsed", "topupAmount"), integer(m, "refunded", "refundAmount"), status, str(m, "reason"), timestamp(m, "createdAt", now), timestamp(m, "updatedAt", timestamp(m, "createdAt", now)), timestamp(m, "expiresAt", 0))
			if err != nil {
				return fmt.Errorf("transaction %s: %w", id, err)
			}
		}
	}
	for _, doc := range d.conversations {
		f := doc.fields
		chat := firstStr(f, "chatId", "jid")
		if chat == "" {
			chat = doc.id
		}
		if chat == "" {
			return corrupt(doc, errors.New("missing chat id"))
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO ai_chat_state(chat_jid,summary,total_tokens,updated_at) VALUES(?,?,?,?) ON CONFLICT(chat_jid) DO UPDATE SET summary=excluded.summary,total_tokens=excluded.total_tokens,updated_at=excluded.updated_at`, chat, str(f, "summary"), integer(f, "totalTokens"), timestamp(f, "lastUpdated", now))
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM ai_messages WHERE chat_jid=?`, chat); err != nil {
			return err
		}
		msgs, err := array(f, "messages")
		if err != nil {
			return corrupt(doc, err)
		}
		for _, raw := range msgs {
			var m map[string]json.RawMessage
			if err := json.Unmarshal(raw, &m); err != nil || m == nil {
				return corrupt(doc, fmt.Errorf("invalid message: %v", err))
			}
			role := str(m, "role")
			content := str(m, "content")
			_, err = tx.ExecContext(ctx, `INSERT INTO ai_messages(chat_jid,sender_jid,role,content,token_est,created_at) VALUES(?,?,?,?,?,?)`, chat, str(m, "senderJid"), role, content, integer(m, "tokenEst", "token_est"), timestamp(m, "createdAt", timestamp(m, "timestamp", now)))
			if err != nil {
				return fmt.Errorf("message in %s: %w", chat, err)
			}
		}
	}
	for _, doc := range d.groups {
		f := doc.fields
		jid := firstStr(f, "groupJid", "jid", "id")
		if jid == "" {
			if meta := obj(f, "metadata"); meta != nil {
				jid = str(meta, "id")
			}
		}
		if jid == "" {
			jid = doc.id
		}
		if jid == "" {
			return corrupt(doc, errors.New("missing group id"))
		}
		banned := f["bannedCommands"]
		if len(banned) == 0 {
			banned = []byte("[]")
		}
		if !json.Valid(banned) {
			return corrupt(doc, errors.New("invalid bannedCommands"))
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO group_settings(group_jid,welcome_enabled,antilink_mode,antibot_enabled,antitoxic_enabled,welcome_text,leave_text,banned_cmds_json,ephemeral_known,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(group_jid) DO UPDATE SET welcome_enabled=excluded.welcome_enabled,antilink_mode=excluded.antilink_mode,antibot_enabled=excluded.antibot_enabled,antitoxic_enabled=excluded.antitoxic_enabled,welcome_text=excluded.welcome_text,leave_text=excluded.leave_text,banned_cmds_json=excluded.banned_cmds_json,ephemeral_known=excluded.ephemeral_known,updated_at=excluded.updated_at`, jid, boolInt(f, "welcome"), antilinkMode(f), boolInt(f, "antibot"), boolInt(f, "antitoxic"), str(f, "welcomeText"), str(f, "leaveText"), string(banned), boolInt(f, "ephemeralKnown"), timestamp(f, "updatedAt", now))
		if err != nil {
			return fmt.Errorf("group %s: %w", jid, err)
		}
	}
	return nil
}
func verifyTx(ctx context.Context, tx *sql.Tx, r *Report) error {
	q := `SELECT COUNT(*),COALESCE(SUM(credits),0),COALESCE(SUM(daily_credits),0),COALESCE(SUM(period_credit_used),0),COALESCE(SUM(xp),0) FROM user_profiles`
	if err := tx.QueryRowContext(ctx, q).Scan(&r.TargetProfiles, &r.TargetCreditSum, &r.TargetDailyCreditSum, &r.TargetPeriodUsedSum, &r.TargetXPSum); err != nil {
		return err
	}
	for query, dst := range map[string]*int64{
		`SELECT COUNT(*) FROM credit_transactions`: &r.TargetTransactions,
		`SELECT COUNT(*) FROM ai_chat_state`:       &r.TargetConversations,
		`SELECT COUNT(*) FROM ai_messages`:         &r.TargetMessages,
		`SELECT COUNT(*) FROM group_settings`:      &r.TargetGroups,
	} {
		if err := tx.QueryRowContext(ctx, query).Scan(dst); err != nil {
			return err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT jid, plan, credits, daily_credits, period_credit_used, xp, ai_usage_count FROM user_profiles ORDER BY jid`)
	if err != nil {
		return err
	}
	defer rows.Close()
	h := sha256.New()
	for rows.Next() {
		var jid, plan string
		var c, d, u, x, a int64
		if err := rows.Scan(&jid, &plan, &c, &d, &u, &x, &a); err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%s\x00%d\x00%d\x00%d\x00%d\x00%d\n", jid, plan, c, d, u, x, a)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	r.TargetDigest = hex.EncodeToString(h.Sum(nil))
	if r.SourceProfiles != r.TargetProfiles || r.SourceCreditSum != r.TargetCreditSum ||
		r.SourceDailyCreditSum != r.TargetDailyCreditSum || r.SourcePeriodUsedSum != r.TargetPeriodUsedSum ||
		r.SourceXPSum != r.TargetXPSum ||
		r.SourceTransactions != r.TargetTransactions || r.SourceConversations != r.TargetConversations ||
		r.SourceMessages != r.TargetMessages || r.SourceGroups != r.TargetGroups ||
		r.SourceDigest != r.TargetDigest {
		return fmt.Errorf("%w: profiles %d/%d credits %d/%d daily %d/%d used %d/%d xp %d/%d transactions %d/%d conversations %d/%d messages %d/%d groups %d/%d digest %s/%s",
			ErrMigrationIntegrityMismatch,
			r.SourceProfiles, r.TargetProfiles, r.SourceCreditSum, r.TargetCreditSum,
			r.SourceDailyCreditSum, r.TargetDailyCreditSum, r.SourcePeriodUsedSum, r.TargetPeriodUsedSum,
			r.SourceXPSum, r.TargetXPSum,
			r.SourceTransactions, r.TargetTransactions, r.SourceConversations, r.TargetConversations,
			r.SourceMessages, r.TargetMessages, r.SourceGroups, r.TargetGroups, r.SourceDigest, r.TargetDigest)
	}
	return nil
}
func sourceDigest(ds []document) string {
	type row struct {
		jid, plan     string
		c, d, u, x, a int64
	}
	rs := make([]row, 0, len(ds))
	for _, doc := range ds {
		f := doc.fields
		j := str(f, "jid")
		if j == "" {
			j = doc.id
		}
		rs = append(rs, row{j, defaultStr(str(f, "plan"), "free"), integer(f, "credits", "topupCreditBalance"), resolveV1DailyCredits(f), resolveV1PeriodCreditUsed(f), integer(f, "xp"), integer(f, "aiUsageCount")})
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].jid < rs[j].jid })
	h := sha256.New()
	for _, r := range rs {
		fmt.Fprintf(h, "%s\x00%s\x00%d\x00%d\x00%d\x00%d\x00%d\n", r.jid, r.plan, r.c, r.d, r.u, r.x, r.a)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func normalizeV1TxStatus(raw string) (string, bool) {
	switch raw {
	case "reserved":
		return "reserved", true
	case "committed", "topup", "deducted", "completed", "used":
		return "committed", true
	case "refunded", "partial_refunded":
		return "refunded", true
	case "expired", "expired_refunded":
		return "expired", true
	default:
		return "", false
	}
}

// validateV1Financials enforces the import trust boundary for the v1 credit
// fields. periodCreditUsed and dailyCredits, when present as non-null JSON, must
// each be a single non-negative int64 (a JSON integer, or a legacy decimal
// string parsed in full). A negative, mistyped, trailing-garbage or overflowing
// value is corrupt: the resolver would otherwise silently clamp it to 0 and
// change the imported debt, so strict mode aborts (lenient mode reports and
// skips the document). Null is treated the same as absent.
func validateV1Financials(d document) error {
	for _, key := range []string{"periodCreditUsed", "dailyCredits"} {
		raw, ok := d.fields[key]
		if !ok || len(raw) == 0 || string(raw) == "null" {
			continue
		}
		n, err := strictV1Int64(raw)
		if err != nil {
			return corrupt(d, fmt.Errorf("%s: %w", key, err))
		}
		if n < 0 {
			return corrupt(d, fmt.Errorf("%s must be non-negative, got %d", key, n))
		}
	}
	return nil
}

// strictV1Int64 parses a JSON integer, or a legacy decimal string, in full. A
// JSON number that overflows int64, a non-integer type, or a string with
// trailing garbage fails — unlike integer(), whose fmt.Sscan fallback accepts
// "75xyz" as 75.
func strictV1Int64(raw json.RawMessage) (int64, error) {
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	}
	return 0, errors.New("not a JSON integer or decimal string")
}

func resolveV1DailyCredits(f map[string]json.RawMessage) int64 {
	if len(f["dailyCredits"]) > 0 && string(f["dailyCredits"]) != "null" {
		return integer(f, "dailyCredits")
	}
	if len(f["periodCreditUsed"]) > 0 && string(f["periodCreditUsed"]) != "null" {
		plan := defaultStr(str(f, "plan"), "free")
		limit := v1PlanLimit(plan)
		used := integer(f, "periodCreditUsed")
		if limit > used {
			return limit - used
		}
		return 0
	}
	return 0
}

// v1StoredAffinity returns the canonical stored tier, preferring v1's resolved
// "affinity" field over the explicit "affinityOverride".
func v1StoredAffinity(f map[string]json.RawMessage) string {
	for _, key := range []string{"affinity", "affinityOverride"} {
		if tier := strings.ToLower(strings.TrimSpace(str(f, key))); store.AffinityTierValid(tier) {
			return tier
		}
	}
	return ""
}

// resolveV1PeriodCreditUsed preserves the explicit v1 periodCreditUsed exactly
// (including debt above the limit); a negative value is corrupt and reads as 0.
// With only the legacy dailyCredits mirror, the usage is derived conservatively
// from the OLD billing basis (store plan limit + stored-tier bonus), never from
// the new XP-derived tier, so the import cannot invent or erase debt.
func resolveV1PeriodCreditUsed(f map[string]json.RawMessage) int64 {
	if len(f["periodCreditUsed"]) > 0 && string(f["periodCreditUsed"]) != "null" {
		used := integer(f, "periodCreditUsed")
		if used < 0 {
			return 0
		}
		return used
	}
	if len(f["dailyCredits"]) > 0 && string(f["dailyCredits"]) != "null" {
		allowance := v1PlanLimit(defaultStr(str(f, "plan"), "free")) + store.AffinityBonus(v1StoredAffinity(f))
		used := allowance - integer(f, "dailyCredits")
		if used < 0 {
			return 0
		}
		return used
	}
	return 0
}

func v1PlanLimit(plan string) int64 {
	switch plan {
	case "lite":
		return 250
	case "plus":
		return 700
	case "pro":
		return 1800
	case "vip":
		return 5000
	default: // free, owner, unknown: the v2 store bills a persisted owner as free
		return 40
	}
}
func corrupt(d document, err error) error {
	return fmt.Errorf("%w: table=%s _id=%s: %v", ErrCorruptV1Document, d.table, d.id, err)
}
func array(f map[string]json.RawMessage, k string) ([]json.RawMessage, error) {
	raw := f[k]
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var a []json.RawMessage
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	return a, nil
}
func str(f map[string]json.RawMessage, k string) string {
	var s string
	if json.Unmarshal(f[k], &s) == nil {
		return s
	}
	return ""
}

// obj returns f[k] decoded as map[string]json.RawMessage (nil if absent or wrong type).
func obj(f map[string]json.RawMessage, k string) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(f[k], &m) == nil {
		return m
	}
	return nil
}
func firstStr(f map[string]json.RawMessage, ks ...string) string {
	for _, k := range ks {
		if v := str(f, k); v != "" {
			return v
		}
	}
	return ""
}
func defaultStr(v, d string) string {
	if v == "" {
		return d
	}
	return v
}
func integer(f map[string]json.RawMessage, ks ...string) int64 {
	for _, k := range ks {
		if len(f[k]) > 0 {
			var n int64
			if json.Unmarshal(f[k], &n) == nil {
				return n
			}
			var s string
			if json.Unmarshal(f[k], &s) == nil {
				var x int64
				_, _ = fmt.Sscan(s, &x)
				return x
			}
		}
	}
	return 0
}
func boolInt(f map[string]json.RawMessage, k string) int {
	var b bool
	if json.Unmarshal(f[k], &b) == nil && b {
		return 1
	}
	var n int
	if json.Unmarshal(f[k], &n) == nil && n != 0 {
		return 1
	}
	return 0
}

// antilinkMode maps the v1 boolean toggle onto the v2 TEXT mode column.
func antilinkMode(f map[string]json.RawMessage) string {
	if raw, ok := f["antilink"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		if boolInt(f, "antilink") == 1 {
			return "on"
		}
	}
	return ""
}
func timestamp(f map[string]json.RawMessage, k string, fallback int64) int64 {
	r := f[k]
	if len(r) == 0 || string(r) == "null" {
		return fallback
	}
	var n int64
	if json.Unmarshal(r, &n) == nil {
		if n < 100000000000 {
			return n * 1000
		}
		return n
	}
	var s string
	if json.Unmarshal(r, &s) == nil {
		if t, e := time.Parse(time.RFC3339Nano, s); e == nil {
			return t.UnixMilli()
		}
		var n int64
		_, _ = fmt.Sscan(s, &n)
		if n > 0 {
			return n
		}
	}
	var date map[string]int64
	if json.Unmarshal(r, &date) == nil && date["$date"] > 0 {
		return date["$date"]
	}
	return fallback
}
