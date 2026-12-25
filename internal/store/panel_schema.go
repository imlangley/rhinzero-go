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
