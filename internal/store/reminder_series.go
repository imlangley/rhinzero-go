// reminder_series.go — recurring reminder series storage (Wave 2).
//
// A series prematerializes its occurrences as ordinary personal_reminders rows
// carrying series_id/occurrence_index/occurrence_version/scheduled_due_at, so
// the existing dispatcher, claim, sent and failure paths keep working unchanged.
// Only the additive metadata is new; legacy one-shot rows keep the zero values.
//
// Delivery honesty matches the one-shot lane: a series occurrence is claimed,
// sent and marked sent. The difference is crash handling — a stale 'sending'
// series occurrence is failed closed (crash_unknown) instead of replayed,
// because a crash after the claim cannot prove the message was not delivered.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Series bounds and IDs (operator card 2026-12-08).
const (
	MaxReminderSeriesOccurrences = 30
	// MaxReminderSeriesInputIDs is a trust-boundary cap on the incoming slice,
	// well above the 30-occurrence semantics, so a hostile caller cannot force a
	// huge allocation before the semantic checks run.
	MaxReminderSeriesInputIDs = 256
	// MaxReminderSeriesIdentityBytes bounds owner/chat/source identity keys at
	// the store trust boundary.
	MaxReminderSeriesIdentityBytes = 256
	ReminderSeriesHorizonDays      = 90
	ReminderSeriesHorizonMS        = int64(ReminderSeriesHorizonDays) * 24 * 60 * 60 * 1000
	ReminderSeriesMinLeadMS        = 30 * 1000
	ReminderSnoozeDelayMS          = 15 * 60 * 1000
	MaxReminderSeriesTextUnits     = 500 // UTF-16 code units (WhatsApp-style bound)
	MaxReminderSeriesSchedule      = 128 // runes

	seriesIDPrefix = "rms"
)

// ErrInvalidReminderSeries is returned when a series request is malformed at the
// store trust boundary (empty identity, text/schedule too long, bad time
// sequence, or a snooze that would cross the 90-day horizon).
var ErrInvalidReminderSeries = errors.New("store: invalid reminder series")

var seriesIDPattern = regexp.MustCompile(`^rms_[a-f0-9]{8}$`)

// ValidReminderSeriesID reports whether id matches the series ID shape.
func ValidReminderSeriesID(id string) bool { return seriesIDPattern.MatchString(id) }

// Series statuses.
const (
	ReminderSeriesActive    = "active"
	ReminderSeriesDone      = "done"
	ReminderSeriesCancelled = "cancelled"
)

// Series cancel/failure reasons stored in personal_reminders.cancel_reason.
const (
	ReminderCancelMissedWhileOffline = "missed_while_offline"
	ReminderCancelSeriesCancelled    = "series_cancelled"
	ReminderCancelDeliveryUnknown    = "delivery_unknown"
	ReminderCancelCrashUnknown       = "crash_unknown"
)

// CreateReminderSeriesInput carries one already-built series request. The
// command layer owns natural-language parsing; the store only trusts these
// concrete times and text.
type CreateReminderSeriesInput struct {
	OwnerJID      string
	ChatJID       string
	SourceChatJID string
	Text          string
	Schedule      string
	DueTimes      []int64
}

// ReminderSeries is one reminder_series row.
type ReminderSeries struct {
	SeriesID      string
	OwnerJID      string
	ChatJID       string
	SourceChatJID string
	Text          string
	Schedule      string
	Status        string
	TotalCount    int
	FirstDueAt    int64
	LastDueAt     int64
	ExpiresAt     int64
	CreatedAt     int64
	UpdatedAt     int64
}

const reminderSeriesColumns = `series_id, owner_jid, chat_jid, source_chat_jid, text, schedule,
	status, total_count, first_due_at, last_due_at, expires_at, created_at, updated_at`

func scanReminderSeries(row interface{ Scan(...any) error }) (ReminderSeries, error) {
	var s ReminderSeries
	if err := row.Scan(&s.SeriesID, &s.OwnerJID, &s.ChatJID, &s.SourceChatJID, &s.Text,
		&s.Schedule, &s.Status, &s.TotalCount, &s.FirstDueAt, &s.LastDueAt,
		&s.ExpiresAt, &s.CreatedAt, &s.UpdatedAt); err != nil {
		return s, err
	}
	return s, nil
}

// reminderRowQuerier is the shared single-row read surface of *sql.DB and
// *sql.Tx so owner-scoped lookups serve both the read path and a transaction.
type reminderRowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func getReminderRow(ctx context.Context, q reminderRowQuerier, ownerJID, reminderID string) (Reminder, error) {
	row := q.QueryRowContext(ctx, `SELECT `+reminderColumns+` FROM personal_reminders
		WHERE reminder_id = ? AND owner_jid = ?`, reminderID, ownerJID)
	r, err := scanReminder(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Reminder{}, ErrNotFound
		}
		return Reminder{}, fmt.Errorf("store: get reminder: %w", err)
	}
	return r, nil
}

func getReminderSeriesRow(ctx context.Context, q reminderRowQuerier, ownerJID, seriesID string) (ReminderSeries, error) {
	row := q.QueryRowContext(ctx, `SELECT `+reminderSeriesColumns+` FROM reminder_series
		WHERE series_id = ? AND owner_jid = ?`, seriesID, ownerJID)
	s, err := scanReminderSeries(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ReminderSeries{}, ErrNotFound
		}
		return ReminderSeries{}, fmt.Errorf("store: get reminder series: %w", err)
	}
	return s, nil
}

// GetReminder returns one owner's reminder in any status (truthful views), and
// ErrNotFound for a foreign or unknown id.
func (db *DB) GetReminder(ctx context.Context, ownerJID, reminderID string) (Reminder, error) {
	return getReminderRow(ctx, db, ownerJID, reminderID)
}

// GetReminderSeries returns one owner's series in any status, and ErrNotFound
// for a foreign or unknown id.
func (db *DB) GetReminderSeries(ctx context.Context, ownerJID, seriesID string) (ReminderSeries, error) {
	return getReminderSeriesRow(ctx, db, ownerJID, seriesID)
}

func countActiveRemindersTx(ctx context.Context, tx *sql.Tx, ownerJID string) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM personal_reminders
		WHERE owner_jid = ? AND status IN (?, ?)`,
		ownerJID, ReminderPending, ReminderSending).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count reminders: %w", err)
	}
	return n, nil
}

// refreshReminderSeriesDone flips an active series to done once it has no live
// occurrence left. It only touches active rows, so a cancelled series keeps its
// terminal state.
func refreshReminderSeriesDone(ctx context.Context, tx *sql.Tx, seriesID string, now int64) error {
	var live int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM personal_reminders
		WHERE series_id = ? AND status IN (?, ?)`,
		seriesID, ReminderPending, ReminderSending).Scan(&live); err != nil {
		return fmt.Errorf("store: count series occurrences: %w", err)
	}
	if live > 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE reminder_series SET status = ?, updated_at = ?
		WHERE series_id = ? AND status = ?`,
		ReminderSeriesDone, now, seriesID, ReminderSeriesActive); err != nil {
		return fmt.Errorf("store: finish series: %w", err)
	}
	return nil
}

// CreateReminderSeries validates the request against the store trust boundary
// and prematerializes every occurrence in one transaction with the series row
// and the active-reminder cap check. Every occurrence is a fresh rmd id at a
// 1-based index, so delivery/claim logic is identical to a one-shot reminder.
func (db *DB) CreateReminderSeries(ctx context.Context, in CreateReminderSeriesInput, now int64) (ReminderSeries, error) {
	if in.OwnerJID == "" || in.ChatJID == "" {
		return ReminderSeries{}, ErrInvalidOwner
	}
	for _, id := range []string{in.OwnerJID, in.ChatJID, in.SourceChatJID} {
		if len(id) > MaxReminderSeriesIdentityBytes {
			return ReminderSeries{}, ErrInvalidReminderSeries
		}
	}
	if strings.TrimSpace(in.OwnerJID) == "" || strings.TrimSpace(in.ChatJID) == "" {
		return ReminderSeries{}, ErrInvalidReminderSeries
	}
	if in.SourceChatJID != "" && strings.TrimSpace(in.SourceChatJID) == "" {
		return ReminderSeries{}, ErrInvalidReminderSeries
	}
	if len(in.DueTimes) > MaxReminderSeriesInputIDs {
		return ReminderSeries{}, ErrInvalidReminderSeries
	}
	if len(in.DueTimes) == 0 || len(in.DueTimes) > MaxReminderSeriesOccurrences {
		return ReminderSeries{}, ErrInvalidReminderSeries
	}
	if strings.TrimSpace(in.Text) == "" || len(utf16.Encode([]rune(in.Text))) > MaxReminderSeriesTextUnits {
		return ReminderSeries{}, ErrInvalidReminderSeries
	}
	if strings.TrimSpace(in.Schedule) == "" || utf8.RuneCountInString(in.Schedule) > MaxReminderSeriesSchedule {
		return ReminderSeries{}, ErrInvalidReminderSeries
	}
	if now > math.MaxInt64-ReminderSeriesHorizonMS || now > math.MaxInt64-ReminderSeriesMinLeadMS {
		return ReminderSeries{}, ErrInvalidReminderSeries
	}
	horizon := now + ReminderSeriesHorizonMS
	minDue := now + ReminderSeriesMinLeadMS
	prev := int64(math.MinInt64)
	for _, dt := range in.DueTimes {
		if dt < minDue || dt > horizon || dt <= prev {
			return ReminderSeries{}, ErrInvalidReminderSeries
		}
		prev = dt
	}

	seriesID, err := newPersonalID(seriesIDPrefix)
	if err != nil {
		return ReminderSeries{}, err
	}
	s := ReminderSeries{
		SeriesID: seriesID, OwnerJID: in.OwnerJID, ChatJID: in.ChatJID,
		SourceChatJID: in.SourceChatJID, Text: in.Text, Schedule: in.Schedule,
		Status: ReminderSeriesActive, TotalCount: len(in.DueTimes),
		FirstDueAt: in.DueTimes[0], LastDueAt: in.DueTimes[len(in.DueTimes)-1],
		ExpiresAt: horizon, CreatedAt: now, UpdatedAt: now,
	}
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		active, err := countActiveRemindersTx(ctx, tx, in.OwnerJID)
		if err != nil {
			return err
		}
		if active+len(in.DueTimes) > MaxActiveReminders {
			return ErrPersonalCapReached
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO reminder_series (`+reminderSeriesColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			s.SeriesID, s.OwnerJID, s.ChatJID, s.SourceChatJID, s.Text, s.Schedule,
			s.Status, s.TotalCount, s.FirstDueAt, s.LastDueAt, s.ExpiresAt,
			s.CreatedAt, s.UpdatedAt); err != nil {
			return fmt.Errorf("store: insert reminder series: %w", err)
		}
		for i, dt := range in.DueTimes {
			id, err := newPersonalID(reminderIDPrefix)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO personal_reminders (
				reminder_id, owner_jid, chat_jid, source_chat_jid, text, due_at, time_zone,
				status, attempts, last_error, claimed_at, next_attempt_at, created_at, updated_at, sent_at,
				series_id, occurrence_index, occurrence_version, scheduled_due_at, cancel_reason)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, '', 0, 0, ?, ?, NULL, ?, ?, 0, ?, '')`,
				id, s.OwnerJID, s.ChatJID, s.SourceChatJID, s.Text, dt, "Asia/Jakarta",
				ReminderPending, now, now, s.SeriesID, i+1, dt); err != nil {
				return fmt.Errorf("store: insert series occurrence: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return ReminderSeries{}, err
	}
	return s, nil
}

// SnoozeReminderOccurrence re-arms one delivered/failed series occurrence for a
// single +15m retry without shifting the rest of the series. It is guarded by
// the caller's expected version (so a stale tap is a no-op) and cannot cross the
// series 90-day horizon. A fully-done series is reopened when a still-eligible
// occurrence is scheduled again and the owner is under the active cap.
func (db *DB) SnoozeReminderOccurrence(ctx context.Context, ownerJID, reminderID string, expectedVersion, now int64) (Reminder, error) {
	if expectedVersion < 0 || expectedVersion == math.MaxInt64 {
		return Reminder{}, ErrInvalidReminderSeries
	}
	if now > math.MaxInt64-ReminderSnoozeDelayMS {
		return Reminder{}, ErrInvalidReminderSeries
	}
	newDue := now + ReminderSnoozeDelayMS
	var out Reminder
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		r, err := getReminderRow(ctx, tx, ownerJID, reminderID)
		if err != nil {
			return err
		}
		if r.SeriesID == "" {
			return ErrInvalidReminderSeries
		}
		s, err := getReminderSeriesRow(ctx, tx, ownerJID, r.SeriesID)
		if err != nil {
			return err
		}
		if s.Status == ReminderSeriesCancelled {
			return ErrPersonalNoChange
		}
		if r.OccurrenceVersion != expectedVersion {
			return ErrPersonalNoChange
		}
		// Only a delivered or failed occurrence may be re-armed. An explicitly
		// closed occurrence (Selesai/done) is never undone by a snooze.
		if r.Status != ReminderSent && r.Status != ReminderFailed {
			return ErrPersonalNoChange
		}
		if newDue > s.ExpiresAt {
			return ErrInvalidReminderSeries
		}
		// Any occurrence becoming pending again counts against the shared active
		// cap, even when its parent series is still active.
		active, err := countActiveRemindersTx(ctx, tx, ownerJID)
		if err != nil {
			return err
		}
		if active >= MaxActiveReminders {
			return ErrPersonalCapReached
		}
		// A still-present sent/failed occurrence whose parent already finished is
		// an explicit user reschedule, so reopen the series.
		if s.Status == ReminderSeriesDone {
			if _, err := tx.ExecContext(ctx, `UPDATE reminder_series SET status = ?, updated_at = ?
				WHERE series_id = ? AND status = ?`,
				ReminderSeriesActive, now, s.SeriesID, ReminderSeriesDone); err != nil {
				return fmt.Errorf("store: reopen series: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE personal_reminders SET
			status = ?, due_at = ?, occurrence_version = ?, attempts = 0, last_error = '',
			next_attempt_at = 0, claimed_at = 0, sent_at = NULL, cancel_reason = '', updated_at = ?
			WHERE reminder_id = ? AND owner_jid = ? AND series_id = ? AND occurrence_version = ?`,
			ReminderPending, newDue, expectedVersion+1, now,
			reminderID, ownerJID, s.SeriesID, expectedVersion); err != nil {
			return fmt.Errorf("store: snooze occurrence: %w", err)
		}
		out, err = getReminderRow(ctx, tx, ownerJID, reminderID)
		return err
	})
	if err != nil {
		return Reminder{}, err
	}
	return out, nil
}

// MarkReminderOccurrenceDone closes one series occurrence (Selesai). It is
// version-guarded and only moves a live or already-delivered occurrence to done;
// a repeat tap or stale version is ErrPersonalNoChange. A closed series follows
// automatically when no live occurrence remains.
func (db *DB) MarkReminderOccurrenceDone(ctx context.Context, ownerJID, reminderID string, expectedVersion, now int64) error {
	if expectedVersion < 0 || expectedVersion == math.MaxInt64 {
		return ErrInvalidReminderSeries
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		r, err := getReminderRow(ctx, tx, ownerJID, reminderID)
		if err != nil {
			return err
		}
		if r.SeriesID == "" {
			return ErrInvalidReminderSeries
		}
		if r.OccurrenceVersion != expectedVersion {
			return ErrPersonalNoChange
		}
		switch r.Status {
		case ReminderPending, ReminderSending, ReminderSent, ReminderFailed:
		default:
			return ErrPersonalNoChange
		}
		if _, err := tx.ExecContext(ctx, `UPDATE personal_reminders
			SET status = ?, occurrence_version = ?, updated_at = ?
			WHERE reminder_id = ? AND owner_jid = ? AND occurrence_version = ?`,
			ReminderDone, expectedVersion+1, now, reminderID, ownerJID, expectedVersion); err != nil {
			return fmt.Errorf("store: mark occurrence done: %w", err)
		}
		return refreshReminderSeriesDone(ctx, tx, r.SeriesID, now)
	})
}

// CancelReminderSeries cancels the series and every not-yet-delivered occurrence
// in one transaction. Sent/done occurrences are never resurrected or relabelled;
// a repeat cancel is ErrPersonalNoChange.
func (db *DB) CancelReminderSeries(ctx context.Context, ownerJID, seriesID string, now int64) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		s, err := getReminderSeriesRow(ctx, tx, ownerJID, seriesID)
		if err != nil {
			return err
		}
		if s.Status == ReminderSeriesCancelled {
			return ErrPersonalNoChange
		}
		if _, err := tx.ExecContext(ctx, `UPDATE reminder_series SET status = ?, updated_at = ?
			WHERE series_id = ? AND owner_jid = ? AND status <> ?`,
			ReminderSeriesCancelled, now, seriesID, ownerJID, ReminderSeriesCancelled); err != nil {
			return fmt.Errorf("store: cancel series: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE personal_reminders SET status = ?, cancel_reason = ?, updated_at = ?
			WHERE series_id = ? AND owner_jid = ? AND status IN (?, ?, ?)`,
			ReminderCancelled, ReminderCancelSeriesCancelled, now, seriesID, ownerJID,
			ReminderPending, ReminderSending, ReminderFailed); err != nil {
			return fmt.Errorf("store: cancel series occurrences: %w", err)
		}
		return nil
	})
}

// CoalesceMissedReminderOccurrences runs once before a dispatch pass. After any
// downtime it cancels all but the newest still-pending original occurrence
// (occurrence_version = 0) per active series, so the operator gets at most the
// latest missed reminder instead of a replay of the whole backlog. Explicitly
// snoozed occurrences (version > 0) and legacy one-shots are never touched.
func (db *DB) CoalesceMissedReminderOccurrences(ctx context.Context, now int64) (int64, error) {
	var cancelled int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT reminder_id, series_id
			FROM personal_reminders
			WHERE status = ? AND occurrence_version = 0 AND series_id <> '' AND due_at <= ?
			  AND series_id IN (SELECT series_id FROM reminder_series WHERE status = ?)
			ORDER BY series_id ASC, scheduled_due_at ASC, occurrence_index ASC`,
			ReminderPending, now, ReminderSeriesActive)
		if err != nil {
			return fmt.Errorf("store: list missed occurrences: %w", err)
		}
		type missed struct{ id, series string }
		var all []missed
		for rows.Next() {
			var m missed
			if err := rows.Scan(&m.id, &m.series); err != nil {
				rows.Close()
				return fmt.Errorf("store: scan missed occurrence: %w", err)
			}
			all = append(all, m)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("store: list missed occurrences: %w", err)
		}
		rows.Close()
		// ORDER BY makes the last row per series the newest scheduled one.
		keep := make(map[string]string, len(all))
		for _, m := range all {
			keep[m.series] = m.id
		}
		for _, m := range all {
			if keep[m.series] == m.id {
				continue
			}
			res, err := tx.ExecContext(ctx, `UPDATE personal_reminders
				SET status = ?, cancel_reason = ?, updated_at = ?
				WHERE reminder_id = ? AND status = ?`,
				ReminderCancelled, ReminderCancelMissedWhileOffline, now, m.id, ReminderPending)
			if err != nil {
				return fmt.Errorf("store: coalesce missed occurrence: %w", err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("store: coalesce missed rows: %w", err)
			}
			cancelled += n
		}
		return nil
	})
	return cancelled, err
}

// MarkReminderDeliveryUnknown records an ambiguous send outcome for a series
// occurrence: a row still 'sending' becomes 'failed' with reason
// delivery_unknown and the attempt budget exhausted, so it is never retried.
// Legacy one-shots are left on the documented at-least-once retry path. The call
// is idempotent (no matching row is not an error).
func (db *DB) MarkReminderDeliveryUnknown(ctx context.Context, reminderID string, now int64) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE personal_reminders SET
			status = ?, cancel_reason = ?, attempts = ?, claimed_at = 0, updated_at = ?
			WHERE reminder_id = ? AND series_id <> '' AND status = ?`,
			ReminderFailed, ReminderCancelDeliveryUnknown, MaxReminderSendAttempts, now,
			reminderID, ReminderSending)
		if err != nil {
			return fmt.Errorf("store: mark delivery unknown: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: mark delivery unknown rows: %w", err)
		}
		if n == 0 {
			return nil
		}
		var seriesID string
		if err := tx.QueryRowContext(ctx, `SELECT series_id FROM personal_reminders WHERE reminder_id = ?`, reminderID).Scan(&seriesID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("store: load unknown-delivery series: %w", err)
		}
		return refreshReminderSeriesDone(ctx, tx, seriesID, now)
	})
}
