// migrations.go — versioned, atomic schema migrations for the app-data DB.
//
// schema_migrations tracks applied version numbers; each migration's SQL runs
// inside one BEGIN IMMEDIATE transaction together with its bookkeeping row, so
// a crash mid-migration can never leave a half-applied schema.
package store

import (
	"context"
	"database/sql"
	"fmt"
)

type migration struct {
	version int
	name    string
	sql     string
}

var migrations = []migration{
	{
		version: 1,
		name:    "initial normalized schema",
		sql: `
CREATE TABLE user_profiles (
	jid             TEXT PRIMARY KEY,
	lid             TEXT NOT NULL DEFAULT '',
	push_name       TEXT NOT NULL DEFAULT '',
	plan            TEXT NOT NULL DEFAULT 'free',
	credits         INTEGER NOT NULL DEFAULT 0,
	daily_credits   INTEGER NOT NULL DEFAULT 0,
	daily_window_key TEXT NOT NULL DEFAULT '',
	xp              INTEGER NOT NULL DEFAULT 0,
	ai_usage_count  INTEGER NOT NULL DEFAULT 0,
	command_count   INTEGER NOT NULL DEFAULT 0,
	affinity_override TEXT,
	banned          INTEGER NOT NULL DEFAULT 0,
	extra_json      TEXT NOT NULL DEFAULT '{}',
	created_at      INTEGER NOT NULL,
	updated_at      INTEGER NOT NULL
);
CREATE INDEX idx_user_profiles_lid ON user_profiles(lid) WHERE lid <> '';
CREATE INDEX idx_user_profiles_xp ON user_profiles(xp DESC);

CREATE TABLE credit_transactions (
	tx_id       TEXT PRIMARY KEY,
	jid         TEXT NOT NULL REFERENCES user_profiles(jid) ON DELETE CASCADE,
	command     TEXT NOT NULL,
	cost        INTEGER NOT NULL,
	daily_used  INTEGER NOT NULL DEFAULT 0,
	balance_used INTEGER NOT NULL DEFAULT 0,
	refunded    INTEGER NOT NULL DEFAULT 0,
	status      TEXT NOT NULL CHECK(status IN ('reserved','committed','refunded','expired')),
	reason      TEXT NOT NULL DEFAULT '',
	created_at  INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL,
	expires_at  INTEGER NOT NULL
);
CREATE INDEX idx_credit_tx_jid_status_exp ON credit_transactions(jid, status, expires_at);
CREATE INDEX idx_credit_tx_status_exp ON credit_transactions(status, expires_at);

CREATE TABLE ai_messages (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	chat_jid   TEXT NOT NULL,
	sender_jid TEXT NOT NULL DEFAULT '',
	role       TEXT NOT NULL,
	content    TEXT NOT NULL,
	token_est  INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
CREATE INDEX idx_ai_messages_chat ON ai_messages(chat_jid, id);

CREATE TABLE ai_chat_state (
	chat_jid     TEXT PRIMARY KEY,
	summary      TEXT NOT NULL DEFAULT '',
	total_tokens INTEGER NOT NULL DEFAULT 0,
	updated_at   INTEGER NOT NULL
);

CREATE TABLE group_settings (
	group_jid       TEXT PRIMARY KEY,
	welcome_enabled INTEGER NOT NULL DEFAULT 0,
	antilink_mode   TEXT NOT NULL DEFAULT '',
	antibot_enabled INTEGER NOT NULL DEFAULT 0,
	antitoxic_enabled INTEGER NOT NULL DEFAULT 0,
	welcome_text    TEXT NOT NULL DEFAULT '',
	leave_text      TEXT NOT NULL DEFAULT '',
	banned_cmds_json TEXT NOT NULL DEFAULT '[]',
	ephemeral_known INTEGER NOT NULL DEFAULT 0,
	updated_at      INTEGER NOT NULL
);

CREATE TABLE group_member_stats (
	group_jid    TEXT NOT NULL,
	member_jid   TEXT NOT NULL,
	msg_count    INTEGER NOT NULL DEFAULT 0,
	last_seen_at INTEGER NOT NULL,
	PRIMARY KEY (group_jid, member_jid)
);

CREATE TABLE rate_limits (
	scope_key     TEXT PRIMARY KEY,
	count         INTEGER NOT NULL,
	window_end_ms INTEGER NOT NULL
);
`,
	},
}

// migrate applies pending migrations in order, each in its own transaction.
// Safe to call on every boot: applied versions are skipped (idempotent).
func migrate(ctx context.Context, db *DB) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			applied_at INTEGER NOT NULL)`); err != nil {
			return fmt.Errorf("store: ensure schema_migrations: %w", err)
		}
		var current int
		if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&current); err != nil {
			return fmt.Errorf("store: read schema version: %w", err)
		}
		for _, m := range migrations {
			if m.version <= current {
				continue
			}
			if _, err := tx.Exec(m.sql); err != nil {
				return fmt.Errorf("store: apply migration %d (%s): %w", m.version, m.name, err)
			}
			if _, err := tx.Exec(`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
				m.version, m.name, nowMillis()); err != nil {
				return fmt.Errorf("store: record migration %d: %w", m.version, err)
			}
		}
		return nil
	})
}
