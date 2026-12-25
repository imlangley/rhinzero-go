package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// UserQuery filters the owner's user list; zero fields match everything.
type UserQuery struct {
	Text     string // part of the name or of the number
	Plan     string
	Banned   bool
	EndsBy   int64 // only users whose plan ends before this time
	IdleFrom int64 // only users last seen before this time
	Sort     string
	Limit    int
	Offset   int
}

// UserRow is one profile with the time it last did something.
type UserRow struct {
	Profile
	LastSeenAt int64
}

const lastSeenExpr = `MAX(pc_last_seen_at, COALESCE((SELECT MAX(t.created_at) FROM credit_transactions t
	WHERE t.jid = user_profiles.jid AND t.command NOT IN ('addcredit', 'deductcredit')), 0))`

var userSorts = map[string]string{
	"":        "seen DESC, jid",
	"credits": "credits DESC, jid",
	"name":    "push_name = '', push_name COLLATE NOCASE, jid",
	"xp":      "xp DESC, jid",
}

// ListUsers returns one page of users and how many match.
func (db *DB) ListUsers(ctx context.Context, q UserQuery) ([]UserRow, int64, error) {
	where, args := []string{"1 = 1"}, []any{}
	if text := strings.TrimSpace(q.Text); text != "" {
		// instr, not LIKE: '%' and '_' in a search are ordinary characters.
		cond := `instr(lower(push_name), lower(?)) > 0`
		args = append(args, text)
		digits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, text)
		if len(digits) >= 3 {
			digits = strings.TrimPrefix(digits, "0")
			cond = `(` + cond + ` OR instr(jid, ?) > 0)`
			args = append(args, digits)
		}
		where = append(where, cond)
	}
	if q.Plan != "" {
		where, args = append(where, "plan = ?"), append(args, q.Plan)
	}
	if q.Banned {
		where = append(where, "banned = 1")
	}
	if q.EndsBy > 0 {
		where, args = append(where, "jid IN (SELECT jid FROM plan_terms WHERE ends_at <= ?)"), append(args, q.EndsBy)
	}
	if q.IdleFrom > 0 {
		where, args = append(where, "seen < ?"), append(args, q.IdleFrom)
	}
	order, ok := userSorts[q.Sort]
	if !ok {
		order = userSorts[""]
	}
	from := ` FROM (SELECT ` + profileColumns + `, ` + lastSeenExpr + ` AS seen FROM user_profiles) WHERE ` + strings.Join(where, " AND ")
	var total int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*)`+from, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count users: %w", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT `+profileColumns+`, seen`+from+` ORDER BY `+order+` LIMIT ? OFFSET ?`,
		append(args, clampLimit(q.Limit), max(0, q.Offset))...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list users: %w", err)
	}
	defer rows.Close()
	var out []UserRow
	for rows.Next() {
		var u UserRow
		p, err := scanProfile(scanWith{rows, []any{&u.LastSeenAt}})
		if err != nil {
			return nil, 0, fmt.Errorf("store: scan user: %w", err)
		}
		u.Profile = *p
		out = append(out, u)
	}
	return out, total, rows.Err()
}

// scanWith appends extra targets to a row scan.
type scanWith struct {
	row   interface{ Scan(...any) error }
	extra []any
}

func (s scanWith) Scan(dst ...any) error { return s.row.Scan(append(dst, s.extra...)...) }

// LastSeen is when a user last chatted privately or ran a command.
func (db *DB) LastSeen(ctx context.Context, jid string) (at int64, err error) {
	if err = db.QueryRowContext(ctx, `SELECT `+lastSeenExpr+` FROM user_profiles WHERE jid = ?`, jid).Scan(&at); err != nil {
		return 0, fmt.Errorf("store: last seen: %w", err)
	}
	return at, nil
}

// BanDeadline returns when an active ban ends; 0 means not banned.
func (p *Profile) BanDeadline(now time.Time) int64 {
	if !p.Banned {
		return 0
	}
	extra, err := decodeExtraJSON(p.ExtraJSON)
	if err != nil {
		return 0
	}
	until, ok, err := banDeadline(extra)
	if err != nil || !ok || until <= now.UnixMilli() {
		return 0
	}
	return until
}

// ClearAffinityOverride returns a user to the tier their XP earns.
func (db *DB) ClearAffinityOverride(ctx context.Context, jid string) error {
	key, err := validateUserJID(jid)
	if err != nil {
		return err
	}
	now := nowMillis()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		before, err := profileField(tx, key, "affinity_override")
		if err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE user_profiles SET affinity_override = NULL, updated_at = ? WHERE jid = ?`, now, key)
		if err != nil {
			return fmt.Errorf("store: clear affinity override: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return ErrNotFound
		}
		if err := auditTx(ctx, tx, "user.affinity", key, before, "otomatis"); err != nil {
			return err
		}
		return refreshDailyMirrorTx(tx, key, now, db.affinityThresholds())
	})
}

// TransactionQuery filters the credit journal, newest first.
type TransactionQuery struct {
	JID, Status string
	Since       int64
	Before      int64 // rowid cursor
	Limit       int
}

// TransactionRow is one journal line with its cursor and the user's name.
type TransactionRow struct {
	CreditTransaction
	Cursor int64
	Name   string
}

// EachTransaction streams matching journal lines; limit 0 means all of them.
func (db *DB) EachTransaction(ctx context.Context, q TransactionQuery, fn func(TransactionRow) error) error {
	where, args := []string{"1 = 1"}, []any{}
	add := func(cond string, v any) { where, args = append(where, cond), append(args, v) }
	if q.JID != "" {
		add("t.jid = ?", q.JID)
	}
	if q.Status != "" {
		add("t.status = ?", q.Status)
	}
	if q.Since > 0 {
		add("t.created_at >= ?", q.Since)
	}
	if q.Before > 0 {
		add("t.rowid < ?", q.Before)
	}
	limit := -1
	if q.Limit > 0 {
		limit = q.Limit
	}
	rows, err := db.QueryContext(ctx, `SELECT t.rowid, t.tx_id, t.jid, t.command, t.cost, t.daily_used, t.balance_used,
			t.refunded, t.status, t.reason, t.created_at, t.updated_at, t.expires_at, COALESCE(p.push_name, '')
		FROM credit_transactions t LEFT JOIN user_profiles p ON p.jid = t.jid
		WHERE `+strings.Join(where, " AND ")+` ORDER BY t.rowid DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return fmt.Errorf("store: list transactions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var t TransactionRow
		if err := rows.Scan(&t.Cursor, &t.TxID, &t.JID, &t.Command, &t.Cost, &t.DailyUsed, &t.BalanceUsed,
			&t.Refunded, &t.Status, &t.Reason, &t.CreatedAt, &t.UpdatedAt, &t.ExpiresAt, &t.Name); err != nil {
			return fmt.Errorf("store: scan transaction: %w", err)
		}
		if err := fn(t); err != nil {
			return err
		}
	}
	return rows.Err()
}

// CommandSpending is what one command cost over a period.
type CommandSpending struct {
	Command string `json:"command"`
	Runs    int64  `json:"runs"`
	Credits int64  `json:"credits"`
}

// ListSpending ranks commands by spent credit since sinceMS, for one user or,
// with an empty jid, for everyone.
func (db *DB) ListSpending(ctx context.Context, jid string, sinceMS int64, limit int) ([]CommandSpending, error) {
	rows, err := db.QueryContext(ctx, `SELECT command, COUNT(*), SUM(daily_used + balance_used) AS spent FROM credit_transactions
		WHERE (? = '' OR jid = ?) AND created_at >= ? AND status = 'committed' AND command NOT IN ('addcredit', 'deductcredit')
		GROUP BY command ORDER BY spent DESC, command LIMIT ?`, jid, jid, sinceMS, clampLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("store: list spending: %w", err)
	}
	defer rows.Close()
	out := []CommandSpending{}
	for rows.Next() {
		var s CommandSpending
		if err := rows.Scan(&s.Command, &s.Runs, &s.Credits); err != nil {
			return nil, fmt.Errorf("store: scan spending: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// OwnedFact is one remembered fact and the chat it belongs to.
type OwnedFact struct {
	ChatJID string
	UserFact
}

// ListFactsOf returns everything the AI remembers about one person.
func (db *DB) ListFactsOf(ctx context.Context, ownerJID string) ([]OwnedFact, error) {
	rows, err := db.QueryContext(ctx, `SELECT chat_jid, fact_key, fact_value, updated_at FROM user_facts
		WHERE owner_jid = ? ORDER BY updated_at DESC LIMIT 500`, ownerJID)
	if err != nil {
		return nil, fmt.Errorf("store: list facts of user: %w", err)
	}
	defer rows.Close()
	var out []OwnedFact
	for rows.Next() {
		var f OwnedFact
		if err := rows.Scan(&f.ChatJID, &f.Key, &f.Value, &f.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan fact: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ClearFactsOf forgets one person in every chat.
func (db *DB) ClearFactsOf(ctx context.Context, ownerJID string) (removed int64, err error) {
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM user_facts WHERE owner_jid = ?`, ownerJID)
		if err != nil {
			return fmt.Errorf("store: clear facts of user: %w", err)
		}
		if removed, err = res.RowsAffected(); err != nil {
			return fmt.Errorf("store: count cleared facts: %w", err)
		}
		return auditTx(ctx, tx, "user.memory_clear", ownerJID, fmt.Sprintf("%d ingatan", removed), "")
	})
	return removed, err
}

// PersonalCounts is how much a user has stored, without its content.
type PersonalCounts struct {
	Facts     int64 `json:"facts"`
	Pending   int64 `json:"pending"`
	Failed    int64 `json:"failed"`
	Reminders int64 `json:"reminders"`
}

// CountPersonal counts one user's facts and reminders.
func (db *DB) CountPersonal(ctx context.Context, ownerJID string) (c PersonalCounts, err error) {
	err = db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM user_facts WHERE owner_jid = ?),
		COALESCE(SUM(status IN ('pending', 'sending')), 0), COALESCE(SUM(status = 'failed'), 0), COUNT(*)
		FROM personal_reminders WHERE owner_jid = ?`, ownerJID, ownerJID).Scan(&c.Facts, &c.Pending, &c.Failed, &c.Reminders)
	if err != nil {
		return c, fmt.Errorf("store: count personal data: %w", err)
	}
	return c, nil
}
