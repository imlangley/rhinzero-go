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
	{
		version: 2,
		name:    "normalized personal reminders and checklists",
		// v1 kept both features as JSON documents in the app-data collection
		// facade (services/personal/{reminders,checklists}.js): items lived
		// inside the checklist blob and the dispatcher rewrote the whole
		// document to bump one counter. Normalizing splits the owner, the
		// scheduling fields and the items into indexed rows so cap checks,
		// due-claims and per-item updates are single statements.
		//
		// claimed_at/next_attempt_at carry the dispatcher's at-least-once
		// state: claimed_at>0 while status='sending' marks an in-flight send
		// (stale ones are recovered after ReminderStaleClaimAfter), and
		// next_attempt_at spaces retries so a failing target is not hammered
		// on every janitor tick.
		sql: `
CREATE TABLE personal_reminders (
	reminder_id     TEXT PRIMARY KEY,
	owner_jid       TEXT NOT NULL,
	chat_jid        TEXT NOT NULL,
	source_chat_jid TEXT NOT NULL DEFAULT '',
	text            TEXT NOT NULL,
	due_at          INTEGER NOT NULL,
	time_zone       TEXT NOT NULL DEFAULT 'Asia/Jakarta',
	status          TEXT NOT NULL CHECK(status IN ('pending','sending','sent','failed','cancelled','done')),
	attempts        INTEGER NOT NULL DEFAULT 0,
	last_error      TEXT NOT NULL DEFAULT '',
	claimed_at      INTEGER NOT NULL DEFAULT 0,
	next_attempt_at INTEGER NOT NULL DEFAULT 0,
	created_at      INTEGER NOT NULL,
	updated_at      INTEGER NOT NULL,
	sent_at         INTEGER
);
CREATE INDEX idx_personal_reminders_owner ON personal_reminders(owner_jid, status, due_at);
CREATE INDEX idx_personal_reminders_due ON personal_reminders(status, due_at);
CREATE INDEX idx_personal_reminders_stale ON personal_reminders(status, claimed_at);

CREATE TABLE personal_checklists (
	checklist_id TEXT PRIMARY KEY,
	owner_jid    TEXT NOT NULL,
	title        TEXT NOT NULL,
	status       TEXT NOT NULL CHECK(status IN ('active','done','archived')),
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL
);
CREATE INDEX idx_personal_checklists_owner ON personal_checklists(owner_jid, status, updated_at);

CREATE TABLE personal_checklist_items (
	checklist_id TEXT NOT NULL REFERENCES personal_checklists(checklist_id) ON DELETE CASCADE,
	position     INTEGER NOT NULL,
	text         TEXT NOT NULL,
	done         INTEGER NOT NULL DEFAULT 0,
	done_at      INTEGER,
	PRIMARY KEY (checklist_id, position)
);
`,
	},
	{
		version: 3,
		name:    "group feature preferences, warnings, schedules and AFK",
		// v1 kept every per-group control in one JSON document
		// (helpers/Events/group.js Data.preferences[<gid>]): welcome/leave,
		// mute, onlyadmin, the media-block family, antilink links, antitoxic,
		// and the bot's own feature toggles. It also stashed warning counters
		// (utils.js warnGc), the open/close schedules (group.js `.schedule`)
		// and AFK state (group.js `.afk`) in the same/bespoke stores.
		//
		// v2 adds ONE features_json column rather than ~20 boolean columns:
		// feature readers decode a typed struct and PRESERVE unknown keys, so a
		// key this build does not know survives a round-trip. The scalars that
		// older callers already read (welcome_enabled/antilink_mode/…) stay
		// untouched for backward compatibility.
		//
		// Warnings are keyed (group, sender, type) with a bounded counter and a
		// 24h reset stamp (v1 warn[jid][type].reset). Schedules carry the
		// resolved next_run_at so a janitor pass claims due rows instead of
		// holding a timer per schedule (v1 setTimeout); status is constrained to
		// the states the dispatcher actually uses and attempts/claimed_at/
		// last_error give crash-stale recovery with bounded retries. AFK is
		// canonical per sender, matching v1's archiveMemories.setItem(sender,"afk",…).
		sql: `
ALTER TABLE group_settings ADD COLUMN features_json TEXT NOT NULL DEFAULT '{}';

CREATE TABLE group_warnings (
	group_jid  TEXT NOT NULL,
	sender_jid TEXT NOT NULL,
	warn_type  TEXT NOT NULL,
	count      INTEGER NOT NULL DEFAULT 0,
	reset_at   INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (group_jid, sender_jid, warn_type)
);

CREATE TABLE group_schedules (
	schedule_id TEXT PRIMARY KEY,
	group_jid   TEXT NOT NULL,
	message     TEXT NOT NULL DEFAULT '',
	action      TEXT NOT NULL CHECK(action IN ('open','close','none')),
	kind        TEXT NOT NULL CHECK(kind IN ('daily','weekly','once')),
	time_hhmm   TEXT NOT NULL,
	days_json   TEXT NOT NULL DEFAULT '[]',
	time_zone   TEXT NOT NULL DEFAULT 'Asia/Jakarta',
	next_run_at INTEGER NOT NULL,
	status      TEXT NOT NULL DEFAULT 'pending'
		CHECK(status IN ('pending','sending','done','failed')),
	attempts    INTEGER NOT NULL DEFAULT 0,
	claimed_at  INTEGER NOT NULL DEFAULT 0,
	last_error  TEXT NOT NULL DEFAULT '',
	created_at  INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL
);
CREATE INDEX idx_group_schedules_due ON group_schedules(status, next_run_at);

CREATE TABLE group_afk (
	sender_jid TEXT PRIMARY KEY,
	reason     TEXT NOT NULL DEFAULT '',
	since_at   INTEGER NOT NULL
);
`,
	},
	{
		version: 4,
		name:    "AFK tag counters",
		// v1 kept per-tagger counters inside the AFK target's memory entry
		// (interactive.js:947-951: tagAfk.taggedBy[sender]++). Those lived in an
		// unbounded in-memory map; v2 persists one bounded row per
		// (target, tagger) pair so the ban-at-10 rule survives a restart and can
		// never grow without a matching AFK target.
		sql: `
CREATE TABLE group_afk_tags (
	target_jid TEXT NOT NULL,
	tagger_jid TEXT NOT NULL,
	count      INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (target_jid, tagger_jid)
);
`,
	},
	{
		version: 5,
		name:    "per-chat custom responses and media commands",
		// Additive DDL owned by the custom lane (store/custom_repo.go); this
		// file only carries the migration entry. Additive on the existing
		// ledger, so an already-migrated operator DB picks up exactly version 5.
		sql: CustomSchemaSQL,
	},
	{
		version: 6,
		name:    "global welcome/leave audio lists",
		// v1 kept these as one global Data.audio JSON document (audio.json,
		// toolkit/set/global.js:262). Additive DDL owned by audio_list_repo.go;
		// no existing row or config key is rewritten.
		sql: AudioListSchemaSQL,
	},
	{
		version: 7,
		name:    "global badword list",
		// v1 kept the owner's global Data.badwords as one process-global JSON
		// array (owner.js `.badword`). Additive DDL owned by badword_repo.go;
		// no existing row or config key is rewritten.
		sql: BadwordSchemaSQL,
	},
	{
		version: 8,
		name:    "group member command and sticker counters",
		// v1 tracked three counters per group member — messages, commands and
		// stickers (appDataStore.upsertGroupMemberStats) — but v2 only carried
		// msg_count, so the other two were dropped. Additive columns default 0
		// for every existing row.
		sql: `
ALTER TABLE group_member_stats ADD COLUMN commands INTEGER NOT NULL DEFAULT 0;
ALTER TABLE group_member_stats ADD COLUMN stickers INTEGER NOT NULL DEFAULT 0;
`,
	},
	{
		version: 9,
		name:    "bot-produced send result metadata",
		// v1 actionMemory kept a one-hour, eight-entry per-requester ring in
		// memory (toolkit/ai/actionMemory.js). Additive DDL owned by
		// bot_actions.go; no existing row or history table is rewritten.
		sql: BotActionSchemaSQL,
	},
	{
		version: 10,
		name:    "explicit user facts",
		// v1 kept a ten-fact per-sender ring in appDataStore under
		// toolkit/ai/userFacts.js. Additive DDL owned by user_facts.go; no
		// existing profile, credit, history or group row is rewritten.
		sql: UserFactSchemaSQL,
	},
	{
		version: 11,
		name:    "durable inbound view-once payloads",
		// Replaces the bounded RAM view-once cache with the same TTL and caps in
		// SQL. Additive DDL owned by viewonce_repo.go; no existing row is touched.
		sql: ViewOnceSchemaSQL,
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
