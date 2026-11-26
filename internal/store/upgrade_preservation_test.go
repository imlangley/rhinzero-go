// upgrade_preservation_test.go — proves an in-place upgrade from the deployed
// schema 1 DDL preserves every operational row.
//
// testdata/schema1.sql is a verbatim copy of migrations[0] ("initial normalized
// schema") from the deployed commit d69299a, and is byte-identical to the
// current migrations[0]. The fixture seeds it through the SAME mechanism the old
// binary used (one tx.Exec of the migration SQL), inserts operator-like rows,
// closes, then reopens with the current build and asserts the additive
// migrations 2..N neither dropped, rewrote nor re-keyed anything.
//
// Scope note: this verifies SCHEMA/DML-level upgrade compatibility only. It is
// NOT a run of the real old binary; that operational probe is owned by the parent.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dbQuerier is the read surface shared by the raw seed handle and store.DB.
type dbQuerier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

const (
	upgradePNJID  = "628111000111@s.whatsapp.net"
	upgradeLIDJID = "100222333444555@lid" // distinct from the PN, never derived
	upgradeGroup  = "120363000000000001@g.us"
	upgradeTS     = int64(1763000000000)
)

// upgradeTables is the original schema 1 surface, fingerprinted in full so a
// dropped or renamed column fails loudly instead of shifting the scan.
var upgradeTables = []struct {
	table string
	cols  []string
	order string
}{
	{"user_profiles", []string{"jid", "lid", "push_name", "plan", "credits",
		"daily_credits", "daily_window_key", "xp", "ai_usage_count",
		"command_count", "affinity_override", "banned", "extra_json",
		"created_at", "updated_at"}, "jid"},
	{"credit_transactions", []string{"tx_id", "jid", "command", "cost",
		"daily_used", "balance_used", "refunded", "status", "reason",
		"created_at", "updated_at", "expires_at"}, "tx_id"},
	{"ai_messages", []string{"id", "chat_jid", "sender_jid", "role", "content",
		"token_est", "created_at"}, "id"},
	{"ai_chat_state", []string{"chat_jid", "summary", "total_tokens", "updated_at"}, "chat_jid"},
	// group_settings is checked over its ORIGINAL columns; the added
	// features_json is exercised by rollbackCompatibilityProbe.
	{"group_settings", []string{"group_jid", "welcome_enabled", "antilink_mode",
		"antibot_enabled", "antitoxic_enabled", "welcome_text", "leave_text",
		"banned_cmds_json", "ephemeral_known", "updated_at"}, "group_jid"},
	{"group_member_stats", []string{"group_jid", "member_jid", "msg_count",
		"last_seen_at"}, "member_jid"},
	{"rate_limits", []string{"scope_key", "count", "window_end_ms"}, "scope_key"},
}

// TestUpgradePreservesOperationalRows is the whole contract: seed real schema 1,
// reopen on current code, every original table's full rows are unchanged and the
// migration ledger reaches len(migrations).
func TestUpgradePreservesOperationalRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app-data.sqlite")

	baseline := seedSchema1Fixture(t, path)

	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("open upgraded db: %v", err)
	}
	defer db.Close()

	for _, p := range upgradeTables {
		if got, want := tableFingerprint(t, db, p.table, p.cols, p.order), baseline[p.table]; got != want {
			t.Fatalf("%s rows changed across upgrade:\n got %q\nwant %q", p.table, got, want)
		}
	}

	// The ledger must reach every defined migration. Compare against
	// len(migrations) (never a fixed count) and require contiguity 1..len, so a
	// later additive migration does not silently break this check.
	if len(migrations) == 0 {
		t.Fatal("no migrations defined")
	}
	var count, maxVersion int
	if err := db.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(version), 0) FROM schema_migrations`).
		Scan(&count, &maxVersion); err != nil {
		t.Fatalf("read migration ledger: %v", err)
	}
	if count != len(migrations) || maxVersion != len(migrations) {
		t.Fatalf("migration ledger = %d rows up to v%d, want %d up to v%d",
			count, maxVersion, len(migrations), len(migrations))
	}

	// Concrete spot-checks so a table/column rename cannot pass on a matching
	// fingerprint alone: the PN keeps its numbers and the LID row stays distinct.
	var lid, plan string
	var credits, daily, xp int
	if err := db.QueryRow(`SELECT lid, plan, credits, daily_credits, xp FROM user_profiles WHERE jid = ?`,
		upgradePNJID).Scan(&lid, &plan, &credits, &daily, &xp); err != nil {
		t.Fatalf("read PN profile: %v", err)
	}
	if lid != upgradeLIDJID || plan != "pro" || credits != 850 || daily != 37 || xp != 4321 {
		t.Fatalf("PN profile drifted: lid=%q plan=%q credits=%d daily=%d xp=%d",
			lid, plan, credits, daily, xp)
	}
	// The LID-keyed profile is its own row, never collapsed into the PN row that
	// happens to link the same LID.
	var lidJID, lidSelf string
	var lidCredits int
	if err := db.QueryRow(`SELECT jid, lid, credits FROM user_profiles WHERE jid = ?`,
		upgradeLIDJID).Scan(&lidJID, &lidSelf, &lidCredits); err != nil {
		t.Fatalf("read LID profile: %v", err)
	}
	if lidJID != upgradeLIDJID || lidSelf != "" || lidCredits != 12 {
		t.Fatalf("LID row drifted: jid=%q lid=%q credits=%d", lidJID, lidSelf, lidCredits)
	}

	rollbackCompatibilityProbe(t, db)

	if err := db.Ping(ctx); err != nil {
		t.Fatalf("ping upgraded db: %v", err)
	}
}

// rollbackCompatibilityProbe simulates a pre-migration-3 binary that only knows
// group_settings' original explicit columns: it must still read and write them,
// and its write must not clobber migration-added columns it never names. This is
// schema/DML evidence, not a run of the old binary.
func rollbackCompatibilityProbe(t *testing.T, db *DB) {
	t.Helper()

	// Migration 3 must have added features_json with the additive default, so an
	// old row that never set it decodes cleanly.
	var features string
	if err := db.QueryRow(`SELECT features_json FROM group_settings WHERE group_jid = ?`,
		upgradeGroup).Scan(&features); err != nil {
		t.Fatalf("features_json absent after upgrade: %v", err)
	}
	if features != "{}" {
		t.Fatalf("features_json default = %q, want {}", features)
	}

	// A newer writer stores an unknown future-parity feature.
	const future = `{"welcome":true,"future_parity_key":{"nested":42}}`
	execWrite(t, db, `UPDATE group_settings SET features_json = ? WHERE group_jid = ?`,
		future, upgradeGroup)

	// Old-binary write: names ONLY original schema 1 columns.
	execWrite(t, db, `UPDATE group_settings SET welcome_enabled = 0, antilink_mode = 'off',
		antibot_enabled = 1, antitoxic_enabled = 1, welcome_text = '',
		leave_text = '', banned_cmds_json = '["ping"]', ephemeral_known = 1,
		updated_at = ? WHERE group_jid = ?`, upgradeTS+9000, upgradeGroup)

	var welcome, antibot, antitoxic, ephemeral int
	var antilink, banned string
	if err := db.QueryRow(`SELECT welcome_enabled, antilink_mode, antibot_enabled,
		antitoxic_enabled, banned_cmds_json, ephemeral_known FROM group_settings
		WHERE group_jid = ?`, upgradeGroup).
		Scan(&welcome, &antilink, &antibot, &antitoxic, &banned, &ephemeral); err != nil {
		t.Fatalf("old-style read: %v", err)
	}
	if welcome != 0 || antilink != "off" || antibot != 1 || antitoxic != 1 ||
		banned != `["ping"]` || ephemeral != 1 {
		t.Fatalf("old-style columns not readable: welcome=%d antilink=%q antibot=%d antitoxic=%d banned=%q ephemeral=%d",
			welcome, antilink, antibot, antitoxic, banned, ephemeral)
	}
	if err := db.QueryRow(`SELECT features_json FROM group_settings WHERE group_jid = ?`,
		upgradeGroup).Scan(&features); err != nil {
		t.Fatalf("re-read features_json: %v", err)
	}
	if features != future {
		t.Fatalf("old-style write clobbered features_json: %q, want %q", features, future)
	}
}

// seedSchema1Fixture builds a database exactly as the deployed binary would have
// left it: schema 1 DDL applied in one Exec, ledger row v1, then rows. It
// returns order-stable fingerprints of every original table's full rows.
func seedSchema1Fixture(t *testing.T, path string) map[string]string {
	t.Helper()
	ddl, err := os.ReadFile(filepath.Join("testdata", "schema1.sql"))
	if err != nil {
		t.Fatalf("read schema1 fixture: %v", err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open seed db: %v", err)
	}
	defer raw.Close()

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := raw.Exec(q, args...); err != nil {
			t.Fatalf("seed exec %q: %v", q, err)
		}
	}
	if _, err := raw.Exec(string(ddl)); err != nil {
		t.Fatalf("apply schema1 DDL: %v", err)
	}
	exec(`CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`)
	exec(`INSERT INTO schema_migrations (version, name, applied_at) VALUES (1, 'initial normalized schema', ?)`,
		upgradeTS)

	exec(`INSERT INTO user_profiles (jid, lid, push_name, plan, credits, daily_credits,
		daily_window_key, xp, ai_usage_count, command_count, affinity_override, banned,
		extra_json, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		upgradePNJID, upgradeLIDJID, "Operator", "pro", 850, 37, "2026-11-13:07", 4321, 128, 990,
		`{"locale":"id"}`, 0, `{"note":"keep"}`, upgradeTS-5000, upgradeTS)
	exec(`INSERT INTO user_profiles (jid, lid, push_name, plan, credits, daily_credits,
		daily_window_key, xp, ai_usage_count, command_count, affinity_override, banned,
		extra_json, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		upgradeLIDJID, "", "", "free", 12, 40, "2026-11-13:07", 77, 3, 5,
		`7`, 1, `{}`, upgradeTS-4000, upgradeTS-100)

	exec(`INSERT INTO credit_transactions (tx_id, jid, command, cost, daily_used,
		balance_used, refunded, status, reason, created_at, updated_at, expires_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		"tx-committed-1", upgradePNJID, "ai", 5, 5, 0, 0, "committed", "chat",
		upgradeTS-3000, upgradeTS-2900, upgradeTS+900000)
	exec(`INSERT INTO credit_transactions (tx_id, jid, command, cost, daily_used,
		balance_used, refunded, status, reason, created_at, updated_at, expires_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		"tx-reserved-2", upgradePNJID, "sticker", 3, 0, 3, 0, "reserved", "inflight",
		upgradeTS-2000, upgradeTS-2000, upgradeTS+600000)

	exec(`INSERT INTO ai_messages (chat_jid, sender_jid, role, content, token_est, created_at)
		VALUES (?,?,?,?,?,?)`, upgradePNJID, upgradePNJID, "user", "halo", 4, upgradeTS-1500)
	exec(`INSERT INTO ai_messages (chat_jid, sender_jid, role, content, token_est, created_at)
		VALUES (?,?,?,?,?,?)`, upgradePNJID, "", "assistant", "hai, ada yang bisa dibantu?", 11, upgradeTS-1400)

	exec(`INSERT INTO ai_chat_state (chat_jid, summary, total_tokens, updated_at)
		VALUES (?,?,?,?)`, upgradePNJID, "ringkasan percakapan lama", 2048, upgradeTS-1000)

	exec(`INSERT INTO group_settings (group_jid, welcome_enabled, antilink_mode,
		antibot_enabled, antitoxic_enabled, welcome_text, leave_text, banned_cmds_json,
		ephemeral_known, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		upgradeGroup, 1, "delete", 0, 1, "selamat datang", "sampai jumpa", `["spam"]`, 0, upgradeTS-800)

	exec(`INSERT INTO group_member_stats (group_jid, member_jid, msg_count, last_seen_at)
		VALUES (?,?,?,?)`, upgradeGroup, upgradePNJID, 42, upgradeTS-700)
	exec(`INSERT INTO group_member_stats (group_jid, member_jid, msg_count, last_seen_at)
		VALUES (?,?,?,?)`, upgradeGroup, upgradeLIDJID, 9, upgradeTS-600)

	exec(`INSERT INTO rate_limits (scope_key, count, window_end_ms) VALUES (?,?,?)`,
		"cmd:"+upgradePNJID, 7, upgradeTS+86400000)
	exec(`INSERT INTO rate_limits (scope_key, count, window_end_ms) VALUES (?,?,?)`,
		"cmd:"+upgradeLIDJID, 2, upgradeTS+86400000)

	baseline := make(map[string]string, len(upgradeTables))
	for _, p := range upgradeTables {
		baseline[p.table] = tableFingerprint(t, raw, p.table, p.cols, p.order)
	}
	return baseline
}

// tableFingerprint is an order-stable digest of every full row in table, read
// through an explicit column list so a dropped or renamed column fails loudly.
func tableFingerprint(t *testing.T, q dbQuerier, table string, cols []string, order string) string {
	t.Helper()
	rows, err := q.Query(fmt.Sprintf("SELECT %s FROM %s ORDER BY %s",
		strings.Join(cols, ", "), table, order))
	if err != nil {
		t.Fatalf("fingerprint %s: %v", table, err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatalf("scan %s: %v", table, err)
		}
		for _, v := range vals {
			switch x := v.(type) {
			case nil:
				b.WriteString("<null>")
			case []byte:
				b.Write(x)
			default:
				fmt.Fprintf(&b, "%v", x)
			}
			b.WriteByte('|')
		}
		b.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	return b.String()
}
