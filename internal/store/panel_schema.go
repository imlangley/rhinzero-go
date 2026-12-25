package store

// PanelSchemaSQL holds the web panel tables. Nothing outside the panel reads
// them, so an older binary keeps working on a migrated database.
const PanelSchemaSQL = `
CREATE TABLE panel_sessions (
	token_hash   TEXT PRIMARY KEY,
	auth_tag     TEXT NOT NULL,
	login        TEXT NOT NULL,
	device       TEXT NOT NULL DEFAULT '',
	created_at   INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL,
	confirmed_at INTEGER NOT NULL
);
CREATE TABLE audit_log (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at INTEGER NOT NULL,
	origin     TEXT NOT NULL,
	action     TEXT NOT NULL,
	target     TEXT NOT NULL DEFAULT '',
	before     TEXT NOT NULL DEFAULT '',
	after      TEXT NOT NULL DEFAULT '',
	result     TEXT NOT NULL,
	request_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_audit_log_target ON audit_log(target, id);
CREATE INDEX idx_audit_log_created ON audit_log(created_at);
CREATE TABLE daily_metrics (
	day      TEXT NOT NULL,
	kind     TEXT NOT NULL,
	name     TEXT NOT NULL,
	count    INTEGER NOT NULL DEFAULT 0,
	failed   INTEGER NOT NULL DEFAULT 0,
	total_ms INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (day, kind, name)
) WITHOUT ROWID;
CREATE TABLE command_overrides (
	command    TEXT PRIMARY KEY,
	reason     TEXT NOT NULL DEFAULT '',
	expires_at INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
CREATE TABLE broadcast_runs (
	run_id      TEXT PRIMARY KEY,
	origin      TEXT NOT NULL,
	mode        TEXT NOT NULL,
	kind        TEXT NOT NULL,
	status      TEXT NOT NULL,
	total       INTEGER NOT NULL,
	created_at  INTEGER NOT NULL,
	finished_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_broadcast_runs_created ON broadcast_runs(created_at);
CREATE TABLE broadcast_targets (
	run_id  TEXT NOT NULL REFERENCES broadcast_runs(run_id) ON DELETE CASCADE,
	jid     TEXT NOT NULL,
	subject TEXT NOT NULL DEFAULT '',
	status  TEXT NOT NULL,
	PRIMARY KEY (run_id, jid)
) WITHOUT ROWID;
CREATE INDEX idx_credit_tx_created ON credit_transactions(created_at);
CREATE INDEX idx_credit_tx_jid_created ON credit_transactions(jid, created_at);
CREATE INDEX idx_user_facts_owner ON user_facts(owner_jid);
`

// PanelManageSchemaSQL adds what the panel manages beyond what WhatsApp
// commands store. Every column has a default, so an older binary still writes.
const PanelManageSchemaSQL = `
ALTER TABLE command_overrides ADD COLUMN for_owner INTEGER NOT NULL DEFAULT 0;
ALTER TABLE group_schedules ADD COLUMN paused INTEGER NOT NULL DEFAULT 0;
CREATE TABLE user_notes (
	jid        TEXT PRIMARY KEY,
	note       TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE plan_terms (
	jid      TEXT PRIMARY KEY,
	ends_at  INTEGER NOT NULL
);
CREATE INDEX idx_plan_terms_end ON plan_terms(ends_at);
CREATE TABLE group_hours (
	group_jid TEXT NOT NULL,
	day       TEXT NOT NULL,
	hour      INTEGER NOT NULL,
	msg_count INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (group_jid, day, hour)
) WITHOUT ROWID;
CREATE INDEX idx_group_hours_day ON group_hours(day);
CREATE TABLE broadcast_plans (
	plan_id    TEXT PRIMARY KEY,
	name       TEXT NOT NULL,
	mode       TEXT NOT NULL,
	text       TEXT NOT NULL DEFAULT '',
	mime       TEXT NOT NULL DEFAULT '',
	media      BLOB,
	targets    TEXT NOT NULL DEFAULT '[]',
	status     TEXT NOT NULL,
	send_at    INTEGER NOT NULL DEFAULT 0,
	run_id     TEXT NOT NULL DEFAULT '',
	problem    TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL
);
CREATE INDEX idx_broadcast_plans_due ON broadcast_plans(status, send_at);
CREATE TABLE target_lists (
	list_id TEXT PRIMARY KEY,
	name    TEXT NOT NULL UNIQUE,
	targets TEXT NOT NULL
);
CREATE TABLE health_samples (
	at        INTEGER PRIMARY KEY,
	memory    INTEGER NOT NULL,
	disk_free INTEGER NOT NULL,
	waiting   INTEGER NOT NULL,
	online    INTEGER NOT NULL
);
`
