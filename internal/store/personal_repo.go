// personal_repo.go — owner-scoped persistence for personal reminders and
// checklists (v1 services/personal/*.js on the app-data collection facade).
//
// v1 kept the two features as JSON documents: a checklist held its items
// inline and the dispatcher rewrote a whole document to bump one counter.
// v2 normalizes into three tables (migration 2) so the cap check, the due
// lookup and the pending→sending claim are each one transaction on the single
// writer connection. IDs come from crypto/rand (v1 createPublicId) and every
// read/write is keyed by owner_jid, so one owner can never touch another's row.
//
// At-least-once delivery: the dispatcher claims a due row atomically before it
// sends, then marks it sent afterwards. A crash between the send and the mark
// leaves a stale 'sending' row that RecoverStaleReminders returns to the pool;
// the resend is a possible duplicate when the transport cannot dedupe by the
// reminder-derived message ID (see jobs.SendFunc).
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// v1 caps and ID shapes (services/personal/{reminders,checklists,shared}.js).
const (
	reminderIDPrefix        = "rmd"
	checklistIDPrefix       = "chk"
	MaxActiveReminders      = 100 // per owner, status pending|sending
	MaxActiveChecklists     = 50  // per owner, status active
	MaxReminderSendAttempts = 5

	// ReminderRetryDelayMS spaces a failed reminder's next attempt so a failing
	// target is not re-sent on every dispatcher tick.
	ReminderRetryDelayMS = 60 * 1000
	// ReminderStaleClaimAfterMS is how long a 'sending' row may sit before it
	// is assumed crash-abandoned and returned to 'pending'.
	ReminderStaleClaimAfterMS = 5 * 60 * 1000
	// ReminderBatchLimit bounds one dispatcher pass (v1
	// DEFAULT_REMINDER_DISPATCH_LIMIT).
	ReminderBatchLimit = 25
)

// ErrPersonalCapReached is returned when an owner already holds the maximum
// number of active rows for the feature.
var ErrPersonalCapReached = errors.New("store: personal item limit reached")

// ErrInvalidOwner is returned when a create carries an empty owner (or chat)
// key. v1 rejected these ("target reminder ga valid." / "owner checklist ga
// valid."); without the guard an empty owner key would be readable by any
// caller that also passes "".
var ErrInvalidOwner = errors.New("store: personal owner is empty")

// ErrItemOutOfRange is returned by MarkChecklistItemDone and DeleteChecklistItem
// when the 1-based position names no item on the checklist.
var ErrItemOutOfRange = errors.New("store: checklist item out of range")

// ErrPersonalNoChange is returned by MarkChecklistItemDone when the item exists
// but is already done (v1 silently rewrote doneAt and the caller billed a second
// success). Callers map it to a no-charge receipt instead of an error.
var ErrPersonalNoChange = errors.New("store: checklist item already done")

var (
	reminderIDPattern  = regexp.MustCompile(`^rmd_[a-f0-9]{8}$`)
	checklistIDPattern = regexp.MustCompile(`^chk_[a-f0-9]{8}$`)
)

// ValidReminderID reports whether id matches v1's reminder ID shape.
func ValidReminderID(id string) bool { return reminderIDPattern.MatchString(id) }

// ValidChecklistID reports whether id matches v1's checklist ID shape.
func ValidChecklistID(id string) bool { return checklistIDPattern.MatchString(id) }

// newPersonalID builds "<prefix>_<8 hex chars>" (v1 createPublicId).
func newPersonalID(prefix string) (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("store: personal id: %w", err)
	}
	return prefix + "_" + hex.EncodeToString(b[:]), nil
}

// Reminder statuses.
const (
	ReminderPending   = "pending"
	ReminderSending   = "sending"
	ReminderSent      = "sent"
	ReminderFailed    = "failed"
	ReminderCancelled = "cancelled"
	ReminderDone      = "done"
)

// Reminder is one personal_reminders row.
type Reminder struct {
	ReminderID    string
	OwnerJID      string
	ChatJID       string
	SourceChatJID string
	Text          string
	DueAt         int64
	TimeZone      string
	Status        string
	Attempts      int
	LastError     string
	ClaimedAt     int64
	NextAttemptAt int64
	CreatedAt     int64
	UpdatedAt     int64
	SentAt        int64 // 0 == NULL

	// Recurring-series metadata (migration 13). Legacy one-shot rows keep the
	// zero values below, so every existing query and caller stays compatible.
	SeriesID          string // "" == legacy one-shot
	OccurrenceIndex   int    // 1-based position within the series
	OccurrenceVersion int64  // optimistic-concurrency guard, bumped by snooze/done
	ScheduledDueAt    int64  // original slot; snooze moves DueAt but not this
	CancelReason      string // "" unless cancelled/failed-with-reason
}

const reminderColumns = `reminder_id, owner_jid, chat_jid, source_chat_jid, text, due_at,
	time_zone, status, attempts, last_error, claimed_at, next_attempt_at, created_at, updated_at, sent_at,
	series_id, occurrence_index, occurrence_version, scheduled_due_at, cancel_reason`

func scanReminder(row interface{ Scan(...any) error }) (Reminder, error) {
	var r Reminder
	var sent sql.NullInt64
	if err := row.Scan(&r.ReminderID, &r.OwnerJID, &r.ChatJID, &r.SourceChatJID, &r.Text,
		&r.DueAt, &r.TimeZone, &r.Status, &r.Attempts, &r.LastError, &r.ClaimedAt,
		&r.NextAttemptAt, &r.CreatedAt, &r.UpdatedAt, &sent,
		&r.SeriesID, &r.OccurrenceIndex, &r.OccurrenceVersion, &r.ScheduledDueAt, &r.CancelReason); err != nil {
		return r, err
	}
	if sent.Valid {
		r.SentAt = sent.Int64
	}
	return r, nil
}

// CreateReminderInput carries one already-validated reminder (the handler owns
// text/delay validation; the store owns the active-count cap).
type CreateReminderInput struct {
	OwnerJID      string
	ChatJID       string
	SourceChatJID string
	Text          string
	DueAt         int64
	TimeZone      string
}

// CreateReminder inserts a pending reminder, refusing when the owner already
// has MaxActiveReminders pending/sending rows. The cap check and insert share
// one transaction so concurrent creates cannot exceed the cap.
func (db *DB) CreateReminder(ctx context.Context, in CreateReminderInput, now int64) (Reminder, error) {
	if in.OwnerJID == "" || in.ChatJID == "" {
		return Reminder{}, ErrInvalidOwner
	}
	id, err := newPersonalID(reminderIDPrefix)
	if err != nil {
		return Reminder{}, err
	}
	if in.TimeZone == "" {
		in.TimeZone = "Asia/Jakarta"
	}
	r := Reminder{
		ReminderID: id, OwnerJID: in.OwnerJID, ChatJID: in.ChatJID,
		SourceChatJID: in.SourceChatJID, Text: in.Text, DueAt: in.DueAt,
		TimeZone: in.TimeZone, Status: ReminderPending,
		CreatedAt: now, UpdatedAt: now,
	}
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM personal_reminders
			WHERE owner_jid = ? AND status IN (?, ?)`,
			in.OwnerJID, ReminderPending, ReminderSending).Scan(&active); err != nil {
			return fmt.Errorf("store: count reminders: %w", err)
		}
		if active >= MaxActiveReminders {
			return ErrPersonalCapReached
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO personal_reminders (`+reminderColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, '', 0, 0, 0, '')`,
			r.ReminderID, r.OwnerJID, r.ChatJID, r.SourceChatJID, r.Text, r.DueAt,
			r.TimeZone, r.Status, r.Attempts, r.LastError, r.ClaimedAt, r.NextAttemptAt,
			r.CreatedAt, r.UpdatedAt)
		if err != nil {
			return fmt.Errorf("store: insert reminder: %w", err)
		}
		return nil
	})
	return r, err
}

// ListReminders returns the owner's pending/sending/failed reminders, soonest
// due first (v1 listPendingReminders).
func (db *DB) ListReminders(ctx context.Context, ownerJID string, limit int) ([]Reminder, error) {
	return db.ListRemindersPage(ctx, ownerJID, limit, 0)
}

// ListRemindersPage returns one page of the same rows ListReminders exposes.
// Failed rows are not counted by MaxActiveReminders, so an offset (not a
// widened LIMIT) is what keeps every one reachable. The order is stable across
// pages: due_at, then created_at, then the unique reminder_id.
func (db *DB) ListRemindersPage(ctx context.Context, ownerJID string, limit, offset int) ([]Reminder, error) {
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := db.QueryContext(ctx, `SELECT `+reminderColumns+` FROM personal_reminders
		WHERE owner_jid = ? AND status IN (?, ?, ?)
		ORDER BY due_at ASC, created_at ASC, reminder_id ASC
		LIMIT ? OFFSET ?`,
		ownerJID, ReminderPending, ReminderSending, ReminderFailed, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("store: list reminders: %w", err)
	}
	defer rows.Close()
	out := make([]Reminder, 0, limit)
	for rows.Next() {
		r, err := scanReminder(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan reminder: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkReminderDone flips a live reminder to 'done' (v1 markReminderDone); an
// already-sent/failed/cancelled or foreign id yields ErrNotFound.
func (db *DB) MarkReminderDone(ctx context.Context, ownerJID, reminderID string, now int64) error {
	return db.finishReminder(ctx, ownerJID, reminderID, ReminderDone,
		[]string{ReminderPending, ReminderSending, ReminderSent, ReminderFailed}, now)
}

// CancelReminder flips a not-yet-delivered reminder to 'cancelled'
// (v1 cancelReminder); a sent reminder yields ErrNotFound.
func (db *DB) CancelReminder(ctx context.Context, ownerJID, reminderID string, now int64) error {
	return db.finishReminder(ctx, ownerJID, reminderID, ReminderCancelled,
		[]string{ReminderPending, ReminderSending, ReminderFailed}, now)
}

func (db *DB) finishReminder(ctx context.Context, ownerJID, reminderID, status string, allowed []string, now int64) error {
	args := make([]any, 0, len(allowed)+4)
	args = append(args, status, now, reminderID, ownerJID)
	placeholders := make([]string, len(allowed))
	for i, s := range allowed {
		placeholders[i] = "?"
		args = append(args, s)
	}
	query := `UPDATE personal_reminders SET status = ?, updated_at = ?
		WHERE reminder_id = ? AND owner_jid = ? AND status IN (` + strings.Join(placeholders, ", ") + `)`
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("store: finish reminder: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: finish reminder rows: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		// A series occurrence closed/cancelled through the legacy one-shot path
		// (delete/batal/done) may finish its parent series; a legacy row has an
		// empty series id and is left untouched.
		var seriesID string
		if err := tx.QueryRowContext(ctx, `SELECT series_id FROM personal_reminders WHERE reminder_id = ?`, reminderID).Scan(&seriesID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("store: load finished reminder series: %w", err)
		}
		if seriesID == "" {
			return nil
		}
		return refreshReminderSeriesDone(ctx, tx, seriesID, now)
	})
}

// DueReminders returns up to limit reminders ready to send: pending, past due
// and past any retry backoff, soonest due first (v1 getDueReminders).
func (db *DB) DueReminders(ctx context.Context, now int64, limit int) ([]Reminder, error) {
	if limit <= 0 {
		limit = ReminderBatchLimit
	}
	rows, err := db.QueryContext(ctx, `SELECT `+reminderColumns+` FROM personal_reminders
		WHERE status = ? AND due_at <= ? AND next_attempt_at <= ?
		ORDER BY due_at ASC LIMIT ?`,
		ReminderPending, now, now, limit)
	if err != nil {
		return nil, fmt.Errorf("store: due reminders: %w", err)
	}
	defer rows.Close()
	out := make([]Reminder, 0, limit)
	for rows.Next() {
		r, err := scanReminder(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan due reminder: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ClaimReminder atomically moves one pending reminder to 'sending'
// (v1 claimReminderForSending). claimed=false means another worker won the row
// or it is no longer pending.
func (db *DB) ClaimReminder(ctx context.Context, reminderID string, now int64) (Reminder, bool, error) {
	var out Reminder
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE personal_reminders
			SET status = ?, claimed_at = ?, updated_at = ?
			WHERE reminder_id = ? AND status = ?`,
			ReminderSending, now, now, reminderID, ReminderPending)
		if err != nil {
			return fmt.Errorf("store: claim reminder: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: claim reminder rows: %w", err)
		}
		if n == 0 {
			return nil // not claimed; out stays zero
		}
		row := tx.QueryRowContext(ctx, `SELECT `+reminderColumns+` FROM personal_reminders WHERE reminder_id = ?`, reminderID)
		r, err := scanReminder(row)
		if err != nil {
			return fmt.Errorf("store: reload claimed reminder: %w", err)
		}
		out = r
		return nil
	})
	if err != nil {
		return Reminder{}, false, err
	}
	return out, out.ReminderID != "", nil
}

// MarkReminderSent finalizes a claimed reminder (v1 markReminderSent). It only
// touches a row still in 'sending', so a `.remind delete` that lands between
// the claim and the send keeps its user-visible 'cancelled' state instead of
// being rewritten (the message did go out; that race is inherent to
// at-least-once delivery and is not hidden by relabelling the row).
func (db *DB) MarkReminderSent(ctx context.Context, reminderID string, now int64) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE personal_reminders
			SET status = ?, sent_at = ?, updated_at = ?, last_error = '', claimed_at = 0
			WHERE reminder_id = ? AND status = ?`,
			ReminderSent, now, now, reminderID, ReminderSending)
		if err != nil {
			return fmt.Errorf("store: mark reminder sent: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: mark reminder sent rows: %w", err)
		}
		if n == 0 {
			return nil // idempotent: nothing was in 'sending'
		}
		// A series occurrence completing may finish the whole series. Legacy
		// one-shots have series_id '' and are left as-is.
		var seriesID string
		if err := tx.QueryRowContext(ctx, `SELECT series_id FROM personal_reminders WHERE reminder_id = ?`, reminderID).Scan(&seriesID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("store: load sent reminder series: %w", err)
		}
		if seriesID == "" {
			return nil
		}
		return refreshReminderSeriesDone(ctx, tx, seriesID, now)
	})
}

// ReleaseReminderFailure records one failed send: attempts+1, status 'failed'
// once attempts reach MaxReminderSendAttempts else back to 'pending', and a
// next_attempt_at that spaces the retry (v1 releaseReminderAfterSendFailure
// plus a retry delay the tick-spaced v1 dispatcher got for free).
//
// Only a row still in 'sending' is touched: if the owner cancelled it while
// the send was in flight, the failure must not resurrect it as 'pending'.
func (db *DB) ReleaseReminderFailure(ctx context.Context, reminderID, lastError string, nextAttemptAt, now int64) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE personal_reminders
			SET attempts = attempts + 1,
			    status = CASE WHEN attempts + 1 >= ? THEN ? ELSE ? END,
			    last_error = ?,
			    next_attempt_at = ?,
			    claimed_at = 0,
			    updated_at = ?
			WHERE reminder_id = ? AND status = ?`,
			MaxReminderSendAttempts, ReminderFailed, ReminderPending,
			lastError, nextAttemptAt, now, reminderID, ReminderSending)
		if err != nil {
			return fmt.Errorf("store: release reminder: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: release reminder rows: %w", err)
		}
		if n == 0 {
			return nil
		}
		// A series occurrence that just exhausted its retries may finish the
		// series; a retry that went back to pending leaves a live row, so the
		// refresh is a no-op. Legacy one-shots do not query the series table.
		var seriesID string
		if err := tx.QueryRowContext(ctx, `SELECT series_id FROM personal_reminders WHERE reminder_id = ?`, reminderID).Scan(&seriesID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("store: load released reminder series: %w", err)
		}
		if seriesID == "" {
			return nil
		}
		return refreshReminderSeriesDone(ctx, tx, seriesID, now)
	})
}

// RecoverStaleReminders returns crash-abandoned legacy 'sending' rows (claimed
// before staleBefore) to 'pending' and reports how many legacy rows were
// recovered. v1 had no recovery: a crash mid-send lost the reminder permanently.
//
// Series occurrences are different: a crash after the claim cannot prove the
// message did not reach the chat, so replaying one would duplicate a possibly
// delivered reminder. They fail closed with an explicit reason and are NOT
// counted as "recovered" (that count keeps the legacy contract).
func (db *DB) RecoverStaleReminders(ctx context.Context, staleBefore, now int64) (int64, error) {
	var recovered int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE personal_reminders
			SET status = ?, claimed_at = 0, updated_at = ?
			WHERE status = ? AND claimed_at > 0 AND claimed_at <= ? AND series_id = ''`,
			ReminderPending, now, ReminderSending, staleBefore)
		if err != nil {
			return fmt.Errorf("store: recover stale reminders: %w", err)
		}
		recovered, err = res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: recover stale rows: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE personal_reminders
			SET status = ?, cancel_reason = ?, attempts = ?, claimed_at = 0, updated_at = ?
			WHERE status = ? AND claimed_at > 0 AND claimed_at <= ? AND series_id <> ''`,
			ReminderFailed, ReminderCancelCrashUnknown, MaxReminderSendAttempts, now,
			ReminderSending, staleBefore); err != nil {
			return fmt.Errorf("store: fail stale series occurrences: %w", err)
		}
		// Any series left without a live occurrence is finished.
		if _, err := tx.ExecContext(ctx, `UPDATE reminder_series SET status = ?, updated_at = ?
			WHERE status = ? AND NOT EXISTS (
				SELECT 1 FROM personal_reminders r
				WHERE r.series_id = reminder_series.series_id AND r.status IN (?, ?))`,
			ReminderSeriesDone, now, ReminderSeriesActive, ReminderPending, ReminderSending); err != nil {
			return fmt.Errorf("store: finish recovered series: %w", err)
		}
		return nil
	})
	return recovered, err
}

// ── checklists ─────────────────────────────────────────────────────────────

// Checklist statuses.
const (
	ChecklistActive   = "active"
	ChecklistDone     = "done"
	ChecklistArchived = "archived"
)

// ChecklistItem is one personal_checklist_items row.
type ChecklistItem struct {
	Position int
	Text     string
	Done     bool
	DoneAt   int64 // 0 == NULL
}

// Checklist is one personal_checklists row with its items in position order.
type Checklist struct {
	ChecklistID string
	OwnerJID    string
	Title       string
	Status      string
	Items       []ChecklistItem
	CreatedAt   int64
	UpdatedAt   int64
}

// CreateChecklist inserts a checklist and its items, refusing when the owner
// already has MaxActiveChecklists active rows. Cap check + both inserts share
// one transaction.
func (db *DB) CreateChecklist(ctx context.Context, ownerJID, title string, items []string, now int64) (Checklist, error) {
	if ownerJID == "" {
		return Checklist{}, ErrInvalidOwner
	}
	id, err := newPersonalID(checklistIDPrefix)
	if err != nil {
		return Checklist{}, err
	}
	c := Checklist{
		ChecklistID: id, OwnerJID: ownerJID, Title: title, Status: ChecklistActive,
		CreatedAt: now, UpdatedAt: now,
		Items: make([]ChecklistItem, len(items)),
	}
	for i, text := range items {
		c.Items[i] = ChecklistItem{Position: i + 1, Text: text}
	}
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM personal_checklists
			WHERE owner_jid = ? AND status = ?`, ownerJID, ChecklistActive).Scan(&active); err != nil {
			return fmt.Errorf("store: count checklists: %w", err)
		}
		if active >= MaxActiveChecklists {
			return ErrPersonalCapReached
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO personal_checklists
			(checklist_id, owner_jid, title, status, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)`,
			c.ChecklistID, c.OwnerJID, c.Title, c.Status, c.CreatedAt, c.UpdatedAt); err != nil {
			return fmt.Errorf("store: insert checklist: %w", err)
		}
		for _, it := range c.Items {
			if _, err := tx.ExecContext(ctx, `INSERT INTO personal_checklist_items
				(checklist_id, position, text, done, done_at) VALUES (?, ?, ?, 0, NULL)`,
				c.ChecklistID, it.Position, it.Text); err != nil {
				return fmt.Errorf("store: insert checklist item: %w", err)
			}
		}
		return nil
	})
	return c, err
}

// ListChecklists returns the owner's active checklists, most recently updated
// first, with their items (v1 listActiveChecklists).
func (db *DB) ListChecklists(ctx context.Context, ownerJID string, limit int) ([]Checklist, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := db.QueryContext(ctx, `SELECT checklist_id, owner_jid, title, status, created_at, updated_at
		FROM personal_checklists WHERE owner_jid = ? AND status = ?
		ORDER BY updated_at DESC LIMIT ?`, ownerJID, ChecklistActive, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list checklists: %w", err)
	}
	defer rows.Close()
	out := make([]Checklist, 0, limit)
	for rows.Next() {
		var c Checklist
		if err := rows.Scan(&c.ChecklistID, &c.OwnerJID, &c.Title, &c.Status, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan checklist: %w", err)
		}
		items, err := loadChecklistItems(ctx, db, c.ChecklistID)
		if err != nil {
			return nil, err
		}
		c.Items = items
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetChecklist returns one owner's non-archived checklist (active or done) with
// its items in position order. A foreign, archived or unknown id yields
// ErrNotFound, so a caller can never probe another owner's rows or the shape of
// an id it does not hold.
func (db *DB) GetChecklist(ctx context.Context, ownerJID, checklistID string) (Checklist, error) {
	var c Checklist
	row := db.QueryRowContext(ctx, `SELECT checklist_id, owner_jid, title, status, created_at, updated_at
		FROM personal_checklists WHERE checklist_id = ? AND owner_jid = ? AND status IN (?, ?)`,
		checklistID, ownerJID, ChecklistActive, ChecklistDone)
	if err := row.Scan(&c.ChecklistID, &c.OwnerJID, &c.Title, &c.Status, &c.CreatedAt, &c.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Checklist{}, ErrNotFound
		}
		return Checklist{}, fmt.Errorf("store: get checklist: %w", err)
	}
	items, err := loadChecklistItems(ctx, db, c.ChecklistID)
	if err != nil {
		return Checklist{}, err
	}
	c.Items = items
	return c, nil
}

// checklistQuerier is the shared read surface of *sql.DB and *sql.Tx, so the
// item loader serves both the list path and the in-transaction tick path.
type checklistQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func loadChecklistItems(ctx context.Context, q checklistQuerier, checklistID string) ([]ChecklistItem, error) {
	rows, err := q.QueryContext(ctx, `SELECT position, text, done, done_at
		FROM personal_checklist_items WHERE checklist_id = ? ORDER BY position ASC`, checklistID)
	if err != nil {
		return nil, fmt.Errorf("store: load checklist items: %w", err)
	}
	defer rows.Close()
	var items []ChecklistItem
	for rows.Next() {
		var it ChecklistItem
		var done int
		var doneAt sql.NullInt64
		if err := rows.Scan(&it.Position, &it.Text, &done, &doneAt); err != nil {
			return nil, fmt.Errorf("store: scan checklist item: %w", err)
		}
		it.Done = done != 0
		if doneAt.Valid {
			it.DoneAt = doneAt.Int64
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// MarkChecklistItemDone ticks one 1-based item and flips the checklist to
// 'done' when every item is done (v1 markChecklistItemDone). A missing/foreign
// or already-done checklist yields ErrNotFound; a position outside the item list
// yields ErrItemOutOfRange; an item that is already done yields
// ErrPersonalNoChange with no write, so a repeat tap is not billed twice.
func (db *DB) MarkChecklistItemDone(ctx context.Context, ownerJID, checklistID string, position int, now int64) (Checklist, error) {
	var out Checklist
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `SELECT checklist_id, owner_jid, title, status, created_at, updated_at
			FROM personal_checklists WHERE checklist_id = ? AND owner_jid = ? AND status = ?`,
			checklistID, ownerJID, ChecklistActive)
		if err := row.Scan(&out.ChecklistID, &out.OwnerJID, &out.Title, &out.Status, &out.CreatedAt, &out.UpdatedAt); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("store: load checklist: %w", err)
		}
		res, err := tx.ExecContext(ctx, `UPDATE personal_checklist_items
			SET done = 1, done_at = ?
			WHERE checklist_id = ? AND position = ? AND done = 0`, now, checklistID, position)
		if err != nil {
			return fmt.Errorf("store: tick checklist item: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: tick checklist item rows: %w", err)
		}
		if n == 0 {
			// No row changed: either the position is absent, or the item is
			// already done. Distinguish so a repeat tap is a no-charge no-op,
			// not a fabricated out-of-range error.
			var exists int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM personal_checklist_items
				WHERE checklist_id = ? AND position = ?`, checklistID, position).Scan(&exists); err != nil {
				return fmt.Errorf("store: check checklist item: %w", err)
			}
			if exists == 0 {
				return ErrItemOutOfRange
			}
			return ErrPersonalNoChange
		}
		var remaining int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM personal_checklist_items
			WHERE checklist_id = ? AND done = 0`, checklistID).Scan(&remaining); err != nil {
			return fmt.Errorf("store: count checklist items: %w", err)
		}
		if remaining == 0 {
			out.Status = ChecklistDone
		}
		if _, err := tx.ExecContext(ctx, `UPDATE personal_checklists SET status = ?, updated_at = ?
			WHERE checklist_id = ?`, out.Status, now, checklistID); err != nil {
			return fmt.Errorf("store: update checklist: %w", err)
		}
		out.UpdatedAt = now
		items, err := loadChecklistItems(ctx, tx, checklistID)
		if err != nil {
			return err
		}
		out.Items = items
		return nil
	})
	return out, err
}

// DeleteChecklistItem physically removes one 1-based item from an owner's
// active or done checklist in one transaction. Item positions are never
// renumbered, so an old tap that names position N keeps addressing the same
// item (or reports it deleted) instead of silently hitting the next one. When
// the last item is removed the checklist is archived; otherwise its status is
// recomputed from the remaining items. A foreign/archived checklist yields
// ErrNotFound; a missing position yields ErrItemOutOfRange with no changes.
func (db *DB) DeleteChecklistItem(ctx context.Context, ownerJID, checklistID string, position int, now int64) (Checklist, error) {
	var out Checklist
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `SELECT checklist_id, owner_jid, title, status, created_at, updated_at
			FROM personal_checklists WHERE checklist_id = ? AND owner_jid = ? AND status IN (?, ?)`,
			checklistID, ownerJID, ChecklistActive, ChecklistDone)
		if err := row.Scan(&out.ChecklistID, &out.OwnerJID, &out.Title, &out.Status, &out.CreatedAt, &out.UpdatedAt); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("store: load checklist: %w", err)
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM personal_checklist_items
			WHERE checklist_id = ? AND position = ?`, checklistID, position)
		if err != nil {
			return fmt.Errorf("store: delete checklist item: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: delete checklist item rows: %w", err)
		}
		if n == 0 {
			return ErrItemOutOfRange
		}
		var remaining, remainingDone int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(done), 0)
			FROM personal_checklist_items WHERE checklist_id = ?`, checklistID).Scan(&remaining, &remainingDone); err != nil {
			return fmt.Errorf("store: count checklist items: %w", err)
		}
		switch {
		case remaining == 0:
			out.Status = ChecklistArchived
		case remainingDone == remaining:
			out.Status = ChecklistDone
		default:
			out.Status = ChecklistActive
		}
		if _, err := tx.ExecContext(ctx, `UPDATE personal_checklists SET status = ?, updated_at = ?
			WHERE checklist_id = ?`, out.Status, now, checklistID); err != nil {
			return fmt.Errorf("store: update checklist: %w", err)
		}
		out.UpdatedAt = now
		items, err := loadChecklistItems(ctx, tx, checklistID)
		if err != nil {
			return err
		}
		out.Items = items
		return nil
	})
	return out, err
}

// ArchiveChecklist marks an active or done checklist archived
// (v1 archiveChecklist); a foreign or already-archived id yields ErrNotFound.
func (db *DB) ArchiveChecklist(ctx context.Context, ownerJID, checklistID string, now int64) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE personal_checklists
			SET status = ?, updated_at = ?
			WHERE checklist_id = ? AND owner_jid = ? AND status IN (?, ?)`,
			ChecklistArchived, now, checklistID, ownerJID, ChecklistActive, ChecklistDone)
		if err != nil {
			return fmt.Errorf("store: archive checklist: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: archive checklist rows: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}
