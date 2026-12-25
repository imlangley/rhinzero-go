// group_features_repo.go — per-group feature preferences (migration 3).
//
// v1 (helpers/Events/group.js) kept every group control in one JSON document at
// Data.preferences[<gid>]: welcome/leave, mute, onlyadmin, the media-block
// family antoimg…antiaud, antitagall, antilink links, antitoxic, and the bot's
// feature toggles (autosticker, autodownload, antidelete, antitagsw,
// ai_interactive). v2 stores the same document in group_settings.features_json
// but decodes it into a typed struct for readers while PRESERVING unknown JSON
// keys, so a future key this build does not know is never dropped by a write.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// LeaveNoticeEnabled is the v1 leave-notice gate: an explicit leave value wins;
// when unset it falls back to the SAME welcome truth that gates the welcome
// notice (stubTypeMsg.js:148 `"leave" in chatDb ? chatDb.leave : welcome`).
func (f GroupFeatures) LeaveNoticeEnabled(welcomeFallback bool) bool {
	if f.Leave != nil {
		return *f.Leave
	}
	return welcomeFallback
}

// AIInteractiveEnabled resolves the per-group auto-AI gate: an explicit toggle
// wins; when never set (nil) it inherits the global group flag, matching v1
// client.js:195 (`chatDb.ai_interactive ??= cfg.ai_interactive.group`).
func (f GroupFeatures) AIInteractiveEnabled(globalGroup bool) bool {
	if f.AIInteractive != nil {
		return *f.AIInteractive
	}
	return globalGroup
}

// GroupFeatures is the typed view of one group's features_json document.
// Only keys the live command surface actually consumes are typed; anything
// else rides in extras and is written back untouched.
type GroupFeatures struct {
	// Messaging controls (v1 group.js .on/.off action list).
	Welcome bool `json:"welcome,omitempty"`
	// Leave is a pointer so an explicit `.off leave` (false) is distinguishable
	// from "never set" (nil): v1's leave gate falls back to welcome only when
	// the leave key is absent (stubTypeMsg.js:148).
	Leave *bool `json:"leave,omitempty"`
	// WelcomeType/LeaveType are v1 chatDb.wtype/ltype (group.js:1380-1386,
	// owner.js:968-1052). Empty means "never set"; the renderer applies v1's
	// linkpreview default, never a text fallback.
	WelcomeType  string `json:"wtype,omitempty"`
	LeaveType    string `json:"ltype,omitempty"`
	Mute         bool   `json:"mute,omitempty"`
	OnlyAdmin    bool   `json:"onlyadmin,omitempty"`
	Antitagall   bool   `json:"antitagall,omitempty"`
	Antitagsw    bool   `json:"antitagsw,omitempty"`
	Antibot      bool   `json:"antibot,omitempty"`
	Antitoxic    bool   `json:"antitoxic,omitempty"`
	Antidelete   bool   `json:"antidelete,omitempty"`
	AutoSticker  bool   `json:"autosticker,omitempty"`
	AutoDownload bool   `json:"autodownload,omitempty"`

	// Per-group antilink/antitoxic lists from v1 group.js:622-643 / 700-719.
	Links    []string `json:"links,omitempty"`
	Badwords []string `json:"badwords,omitempty"`
	// Blacklist is v1's per-group member blacklist (group.js:266-306
	// `.blacklist/.unblacklist`; enforced by utils.js:690 + interactive.js:996):
	// member JIDs whose every message the bot deletes in this group. It rides
	// the SAME features_json list the migrator already imports, so migrated v1
	// data takes effect on the first message. Distinct from the global
	// Data.badwords (badword_repo.go).
	Blacklist []string `json:"blacklist,omitempty"`
	// AIInteractive is a pointer so "never toggled" (nil) is distinguishable
	// from an explicit `.off ai_interactive` (false): v1 seeds the per-group
	// value from the global group flag only when the chat key is absent
	// (client.js:195 `chatDb.ai_interactive ??= cfg.ai_interactive.group`).
	AIInteractive *bool `json:"ai_interactive,omitempty"`

	// Media-block family (v1 group.js .on/.off).
	AntiIMG   bool `json:"antiimg,omitempty"`
	AntiVID   bool `json:"antivid,omitempty"`
	AntiVoice bool `json:"antivoice,omitempty"`
	AntiDoc   bool `json:"antidoct,omitempty"`
	AntiStk   bool `json:"antistk,omitempty"`
	AntiStkPk bool `json:"antistkpck,omitempty"`
	AntiAud   bool `json:"antiaud,omitempty"`

	// extras preserves every JSON key not modeled above (unknown-key safety).
	extras map[string]json.RawMessage
}

// groupFeaturesKnownKeys are the modeled keys; everything else is a passthrough.
var groupFeaturesKnownKeys = map[string]struct{}{
	"welcome": {}, "leave": {}, "wtype": {}, "ltype": {}, "mute": {}, "onlyadmin": {}, "antitagall": {},
	"antitagsw": {}, "antibot": {}, "antitoxic": {}, "antidelete": {},
	"autosticker": {}, "autodownload": {}, "ai_interactive": {},
	"antiimg": {}, "antivid": {}, "antivoice": {}, "antidoct": {},
	"antistk": {}, "antistkpck": {}, "antiaud": {},
	"links": {}, "badwords": {}, "blacklist": {},
}

// UnmarshalJSON decodes the typed keys and stashes the rest in extras so a
// later MarshalJSON round-trips the whole document.
func (f *GroupFeatures) UnmarshalJSON(data []byte) error {
	type alias GroupFeatures // break recursion; extras is unexported
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*f = GroupFeatures(a)
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	for k := range all {
		if _, known := groupFeaturesKnownKeys[k]; !known {
			if f.extras == nil {
				f.extras = make(map[string]json.RawMessage)
			}
			f.extras[k] = all[k]
		}
	}
	return nil
}

// MarshalJSON re-emits modeled keys plus every preserved unknown key.
func (f GroupFeatures) MarshalJSON() ([]byte, error) {
	// Empty document (all defaults) still marshals to "{}" not "null".
	if len(f.extras) == 0 {
		type alias GroupFeatures
		return json.Marshal(alias(f))
	}
	type alias GroupFeatures
	base, err := json.Marshal(alias(f))
	if err != nil {
		return nil, err
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(base, &out); err != nil {
		return nil, err
	}
	for k, v := range f.extras {
		out[k] = v
	}
	return json.Marshal(out)
}

// decodeGroupFeatures accepts missing state, but rejects corruption so a
// subsequent mutation cannot overwrite an operator's unreadable document.
func decodeGroupFeatures(raw string) (GroupFeatures, error) {
	var f GroupFeatures
	if raw == "" {
		return f, nil
	}
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		return GroupFeatures{}, fmt.Errorf("store: decode group features: %w", err)
	}
	return f, nil
}

// GetGroupFeatures returns the decoded features for one group; a group with no
// row yields the zero value.
func (db *DB) GetGroupFeatures(ctx context.Context, groupJID string) (GroupFeatures, error) {
	var raw string
	err := db.QueryRowContext(ctx,
		`SELECT COALESCE(features_json, '{}') FROM group_settings WHERE group_jid = ?`, groupJID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return GroupFeatures{}, nil
	}
	if err != nil {
		return GroupFeatures{}, fmt.Errorf("store: get group features: %w", err)
	}
	return decodeGroupFeatures(raw)
}

// SetGroupFeature flips ONE modeled feature without overwriting the rest of the
// document: it reads the current blob inside the write transaction (so a
// concurrent update to a different feature is never clobbered), mutates the
// typed field, and writes it back with unknown keys intact.
func (db *DB) SetGroupFeature(ctx context.Context, groupJID string, apply func(*GroupFeatures)) error {
	if apply == nil {
		return nil
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(features_json, '{}') FROM group_settings WHERE group_jid = ?`, groupJID).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: read group features: %w", err)
		}
		f, err := decodeGroupFeatures(raw)
		if err != nil {
			return err
		}
		apply(&f)
		blob, err := json.Marshal(f)
		if err != nil {
			return fmt.Errorf("store: marshal group features: %w", err)
		}
		// Insert-or-update only the features column + timestamp so the legacy
		// scalar columns (welcome_enabled, antilink_mode, …) are never wiped.
		_, err = tx.ExecContext(ctx, `INSERT INTO group_settings (group_jid, features_json, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(group_jid) DO UPDATE SET
				features_json = excluded.features_json,
				updated_at = excluded.updated_at`,
			groupJID, string(blob), nowMillis())
		if err != nil {
			return fmt.Errorf("store: set group feature: %w", err)
		}
		if before, after := DiffJSON([]byte(raw), blob); before != after {
			return auditTx(ctx, tx, "group.features", groupJID, before, after)
		}
		return nil
	})
}

// ── warnings (v1 utils.js warnGc) ──────────────────────────────────────────

// WarnResetAfterMS is v1's 24h warning-window (utils.js:804 `Date.now()+86400000`).
const WarnResetAfterMS = 24 * 60 * 60 * 1000

// WarnVerdict is the outcome of one WarnUpsert call.
type WarnVerdict struct {
	Count   int  // the counter value this violation reached (1-based)
	Kick    bool // true when count exceeded max → caller must remove the member
	ResetAt int64
}

// WarnUpsert increments the (group, sender, type) counter, resetting it when the
// stored window has elapsed, and reports whether the member should be kicked.
// v1 semantics (utils.js:797-819): the first `max` violations warn, the
// (max+1)th kicks and clears the counter; the window is 24h.
func (db *DB) WarnUpsert(ctx context.Context, groupJID, senderJID, warnType string, max int, nowMS int64) (WarnVerdict, error) {
	if max <= 0 {
		max = 3
	}
	var v WarnVerdict
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		var count int
		var resetAt int64
		err := tx.QueryRowContext(ctx, `SELECT count, reset_at FROM group_warnings
			WHERE group_jid = ? AND sender_jid = ? AND warn_type = ?`,
			groupJID, senderJID, warnType).Scan(&count, &resetAt)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: read warning: %w", err)
		}
		if errors.Is(err, sql.ErrNoRows) || resetAt < nowMS {
			count, resetAt = 0, nowMS+WarnResetAfterMS
		}
		count++
		// v1: value>max → kick + delete; else warn and keep counting.
		if count > max {
			v = WarnVerdict{Kick: true, Count: count, ResetAt: resetAt}
			_, err = tx.ExecContext(ctx, `DELETE FROM group_warnings
				WHERE group_jid = ? AND sender_jid = ? AND warn_type = ?`,
				groupJID, senderJID, warnType)
			if err != nil {
				return fmt.Errorf("store: clear warning: %w", err)
			}
			return nil
		}
		v = WarnVerdict{Count: count, ResetAt: resetAt}
		_, err = tx.ExecContext(ctx, `INSERT INTO group_warnings
			(group_jid, sender_jid, warn_type, count, reset_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(group_jid, sender_jid, warn_type) DO UPDATE SET
				count = excluded.count, reset_at = excluded.reset_at, updated_at = excluded.updated_at`,
			groupJID, senderJID, warnType, count, resetAt, nowMS)
		if err != nil {
			return fmt.Errorf("store: upsert warning: %w", err)
		}
		return nil
	})
	return v, err
}

// ── schedules (v1 group.js `.schedule`) ────────────────────────────────────

// DefaultGroupTimeZone is the v1 default schedule zone.
const DefaultGroupTimeZone = "Asia/Jakarta"

// NewGroupScheduleID builds "sch_<8 hex>" (mirrors newPersonalID's shape so the
// ID family stays consistent across the store).
func NewGroupScheduleID() (string, error) {
	return newPersonalID("sch")
}

// GroupSchedule is one persisted group schedule row.
type GroupSchedule struct {
	ScheduleID string
	GroupJID   string
	Message    string
	Action     string // "open" | "close" | "none"
	Kind       string // "daily" | "weekly" | "once"
	TimeHHMM   string
	DaysJSON   string
	TimeZone   string
	NextRunAt  int64
	Status     string
	Attempts   int
	ClaimedAt  int64
	LastError  string
	CreatedAt  int64
	UpdatedAt  int64
	Paused     bool
}

// GroupSchedule statuses (v1 had none — a schedule either existed or not; v2
// needs a claim state so two janitor passes never fire one row).
const (
	GroupSchedulePending = "pending"
	GroupScheduleSending = "sending"
	GroupScheduleDone    = "done"
	GroupScheduleFailed  = "failed"
)

// GroupSchedule retry bounds, mirroring the personal-reminder dispatcher so the
// two at-least-once surfaces fail the same way.
const (
	MaxGroupScheduleAttempts     = 5
	GroupScheduleRetryDelayMS    = 60_000
	GroupScheduleStaleClaimAfter = 5 * 60_000 // claimed >5m ago with no advance = crash
)

const groupScheduleColumns = `schedule_id, group_jid, message, action, kind, time_hhmm,
	days_json, time_zone, next_run_at, status, attempts, claimed_at, last_error,
	created_at, updated_at, paused`

func scanGroupSchedule(row interface{ Scan(...any) error }) (GroupSchedule, error) {
	var s GroupSchedule
	err := row.Scan(&s.ScheduleID, &s.GroupJID, &s.Message, &s.Action, &s.Kind,
		&s.TimeHHMM, &s.DaysJSON, &s.TimeZone, &s.NextRunAt, &s.Status,
		&s.Attempts, &s.ClaimedAt, &s.LastError, &s.CreatedAt, &s.UpdatedAt, &s.Paused)
	return s, err
}

// UpsertGroupSchedule writes one schedule row.
func (db *DB) UpsertGroupSchedule(ctx context.Context, s GroupSchedule) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		return upsertGroupScheduleTx(ctx, tx, s)
	})
}

// UpsertGroupSchedules inserts a set of weekday schedules atomically.
func (db *DB) UpsertGroupSchedules(ctx context.Context, schedules []GroupSchedule) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, s := range schedules {
			if err := upsertGroupScheduleTx(ctx, tx, s); err != nil {
				return err
			}
		}
		return nil
	})
}

func upsertGroupScheduleTx(ctx context.Context, tx *sql.Tx, s GroupSchedule) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO group_schedules
			(schedule_id, group_jid, message, action, kind, time_hhmm, days_json, time_zone,
			 next_run_at, status, attempts, claimed_at, last_error, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(schedule_id) DO UPDATE SET
				message = excluded.message, action = excluded.action, kind = excluded.kind,
				time_hhmm = excluded.time_hhmm, days_json = excluded.days_json,
				time_zone = excluded.time_zone, next_run_at = excluded.next_run_at,
				status = excluded.status, updated_at = excluded.updated_at`,
		s.ScheduleID, s.GroupJID, s.Message, s.Action, s.Kind, s.TimeHHMM, s.DaysJSON,
		s.TimeZone, s.NextRunAt, s.Status, s.Attempts, s.ClaimedAt, s.LastError,
		s.CreatedAt, nowMillis())
	if err != nil {
		return fmt.Errorf("store: upsert group schedule: %w", err)
	}
	return nil
}

// DueGroupSchedules returns up to limit pending schedules whose next_run_at has
// passed (the janitor's candidate query; ClaimGroupSchedule does the real claim).
func (db *DB) DueGroupSchedules(ctx context.Context, nowMS int64, limit int) ([]GroupSchedule, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := db.QueryContext(ctx, `SELECT `+groupScheduleColumns+`
		FROM group_schedules WHERE status = 'pending' AND paused = 0 AND next_run_at <= ?
		ORDER BY next_run_at LIMIT ?`, nowMS, limit)
	if err != nil {
		return nil, fmt.Errorf("store: due group schedules: %w", err)
	}
	defer rows.Close()
	var out []GroupSchedule
	for rows.Next() {
		s, err := scanGroupSchedule(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan group schedule: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ClaimGroupSchedule atomically moves one pending row to 'sending' and returns
// it. ok=false means another pass won the row (or it advanced first).
func (db *DB) ClaimGroupSchedule(ctx context.Context, scheduleID string, nowMS int64) (GroupSchedule, bool, error) {
	var out GroupSchedule
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE group_schedules
			SET status = ?, claimed_at = ?, updated_at = ?
			WHERE schedule_id = ? AND status = ? AND paused = 0`,
			GroupScheduleSending, nowMS, nowMS, scheduleID, GroupSchedulePending)
		if err != nil {
			return fmt.Errorf("store: claim group schedule: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: claim rows: %w", err)
		}
		if n == 0 {
			return nil
		}
		row := tx.QueryRowContext(ctx, `SELECT `+groupScheduleColumns+` FROM group_schedules WHERE schedule_id = ?`, scheduleID)
		out, err = scanGroupSchedule(row)
		if err != nil {
			return fmt.Errorf("store: reload claimed schedule: %w", err)
		}
		return nil
	})
	if err != nil {
		return GroupSchedule{}, false, err
	}
	return out, out.ScheduleID != "", nil
}

// RecoverStaleGroupSchedules returns crash-abandoned 'sending' rows (claimed
// before staleBefore) to 'pending' and reports how many were recovered (v1 had
// no recovery — a crash mid-action lost the schedule silently).
func (db *DB) RecoverStaleGroupSchedules(ctx context.Context, staleBefore, nowMS int64) (int64, error) {
	var recovered int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE group_schedules
			SET status = ?, claimed_at = 0, updated_at = ?
			WHERE status = ? AND claimed_at > 0 AND claimed_at <= ?`,
			GroupSchedulePending, nowMS, GroupScheduleSending, staleBefore)
		if err != nil {
			return fmt.Errorf("store: recover stale schedules: %w", err)
		}
		recovered, err = res.RowsAffected()
		return err
	})
	return recovered, err
}

// AdvanceGroupSchedule moves a FIRED schedule to its next run (pending) or
// marks a one-shot done, clearing the claim. Called only AFTER the action ran.
func (db *DB) AdvanceGroupSchedule(ctx context.Context, id string, nextRunAt int64, done bool) error {
	status := GroupSchedulePending
	if done {
		status = GroupScheduleDone
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE group_schedules
			SET next_run_at = ?, status = ?, claimed_at = 0, attempts = 0, last_error = '', updated_at = ?
			WHERE schedule_id = ?`,
			nextRunAt, status, nowMillis(), id)
		if err != nil {
			return fmt.Errorf("store: advance group schedule: %w", err)
		}
		return nil
	})
}

// ReleaseGroupScheduleFailure bumps the attempt counter and returns a failed
// run to pending with a backdated retry; after MaxGroupScheduleAttempts the
// schedule is marked failed (never silently dropped).
func (db *DB) ReleaseGroupScheduleFailure(ctx context.Context, id, lastError string, nextAttemptAt, nowMS int64) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE group_schedules
			SET attempts = attempts + 1,
				status = CASE WHEN attempts + 1 >= ? THEN ? ELSE ? END,
				last_error = ?, next_run_at = ?, claimed_at = 0, updated_at = ?
			WHERE schedule_id = ? AND status = ?`,
			MaxGroupScheduleAttempts, GroupScheduleFailed, GroupSchedulePending,
			lastError, nextAttemptAt, nowMS, id, GroupScheduleSending)
		if err != nil {
			return fmt.Errorf("store: release group schedule: %w", err)
		}
		return nil
	})
}

// ListGroupSchedules returns every pending schedule for one group.
func (db *DB) ListGroupSchedules(ctx context.Context, groupJID string) ([]GroupSchedule, error) {
	return db.groupSchedules(ctx, "status = 'pending' AND group_jid = ?", groupJID)
}

func (db *DB) groupSchedules(ctx context.Context, where string, args ...any) ([]GroupSchedule, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+groupScheduleColumns+`
		FROM group_schedules WHERE `+where+` ORDER BY next_run_at`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list group schedules: %w", err)
	}
	defer rows.Close()
	var out []GroupSchedule
	for rows.Next() {
		s, err := scanGroupSchedule(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan group schedule: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// DeleteGroupScheduleByTime removes schedule(s) matching a HH:MM time in a
// group (v1 `.schedule delete 22:00`).
func (db *DB) DeleteGroupScheduleByTime(ctx context.Context, groupJID, hhmm string) (int64, error) {
	var n int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`DELETE FROM group_schedules WHERE group_jid = ? AND time_hhmm = ? AND kind = 'daily'`, groupJID, hhmm)
		if err != nil {
			return fmt.Errorf("store: delete group schedule: %w", err)
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n, err
}

// DeleteWeeklyGroupSchedules removes weekly entries for selected weekdays and
// an optional open/close action (empty action removes both), in one transaction.
func (db *DB) DeleteWeeklyGroupSchedules(ctx context.Context, groupJID string, weekdays []string, action string) (int64, error) {
	if len(weekdays) == 0 {
		return 0, nil
	}
	daySet := make(map[string]bool, len(weekdays))
	for _, d := range weekdays {
		daySet[d] = true
	}
	var removed int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT schedule_id, days_json, action FROM group_schedules WHERE group_jid = ? AND kind = 'weekly'`, groupJID)
		if err != nil {
			return fmt.Errorf("store: list weekly schedules: %w", err)
		}
		var ids []string
		for rows.Next() {
			var id, rawDays, rowAction string
			if err := rows.Scan(&id, &rawDays, &rowAction); err != nil {
				rows.Close()
				return err
			}
			var days []string
			if json.Unmarshal([]byte(rawDays), &days) != nil {
				continue
			}
			for _, day := range days {
				if daySet[day] && (action == "" || action == rowAction) {
					ids = append(ids, id)
					break
				}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, id := range ids {
			res, err := tx.ExecContext(ctx, `DELETE FROM group_schedules WHERE schedule_id = ? AND group_jid = ? AND kind = 'weekly'`, id, groupJID)
			if err != nil {
				return fmt.Errorf("store: delete weekly schedule: %w", err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			removed += n
		}
		return nil
	})
	return removed, err
}

// ── AFK (v1 group.js `.afk`, canonical per sender) ─────────────────────────

// AFKEntry is one sender's away state.
type AFKEntry struct {
	SenderJID string
	Reason    string
	SinceAt   int64
}

// SetAFK stores (or replaces) one sender's AFK state.
func (db *DB) SetAFK(ctx context.Context, senderJID, reason string, sinceMS int64) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO group_afk (sender_jid, reason, since_at)
			VALUES (?, ?, ?)
			ON CONFLICT(sender_jid) DO UPDATE SET reason = excluded.reason, since_at = excluded.since_at`,
			senderJID, reason, sinceMS)
		if err != nil {
			return fmt.Errorf("store: set afk: %w", err)
		}
		return nil
	})
}

// ClearAFK removes one sender's AFK row, returning the elapsed duration in ms
// and whether the sender was actually AFK (v1 reports the duration when the
// sender speaks again).
func (db *DB) ClearAFK(ctx context.Context, senderJID string, nowMS int64) (elapsedMS int64, wasAFK bool, err error) {
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		var since int64
		e := tx.QueryRowContext(ctx, `SELECT since_at FROM group_afk WHERE sender_jid = ?`, senderJID).Scan(&since)
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		if e != nil {
			return fmt.Errorf("store: read afk: %w", e)
		}
		wasAFK = true
		elapsedMS = nowMS - since
		if _, e := tx.ExecContext(ctx, `DELETE FROM group_afk WHERE sender_jid = ?`, senderJID); e != nil {
			return fmt.Errorf("store: clear afk: %w", e)
		}
		return nil
	})
	return elapsedMS, wasAFK, err
}

// GetAFK returns one sender's AFK entry, or ok=false when not away.
func (db *DB) GetAFK(ctx context.Context, senderJID string) (AFKEntry, bool, error) {
	var e AFKEntry
	err := db.QueryRowContext(ctx, `SELECT sender_jid, reason, since_at FROM group_afk WHERE sender_jid = ?`,
		senderJID).Scan(&e.SenderJID, &e.Reason, &e.SinceAt)
	if errors.Is(err, sql.ErrNoRows) {
		return AFKEntry{}, false, nil
	}
	if err != nil {
		return AFKEntry{}, false, fmt.Errorf("store: get afk: %w", err)
	}
	return e, true, nil
}

// IncrementAFKTag bumps the (target, tagger) counter and returns the new value.
// v1 kept this in the AFK target's memory entry (interactive.js:949-951); a
// bounded row per pair keeps the ban-at-10 rule across restarts.
func (db *DB) IncrementAFKTag(ctx context.Context, targetJID, taggerJID string, nowMS int64) (int, error) {
	var count int
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT count FROM group_afk_tags
			WHERE target_jid = ? AND tagger_jid = ?`, targetJID, taggerJID).Scan(&count); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: read afk tag: %w", err)
		}
		count++
		if _, err := tx.ExecContext(ctx, `INSERT INTO group_afk_tags (target_jid, tagger_jid, count, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(target_jid, tagger_jid) DO UPDATE SET count = excluded.count, updated_at = excluded.updated_at`,
			targetJID, taggerJID, count, nowMS); err != nil {
			return fmt.Errorf("store: upsert afk tag: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// ClearAFKTag resets one (target, tagger) counter (v1 `delete taggedBy[sender]`
// after the ban).
func (db *DB) ClearAFKTag(ctx context.Context, targetJID, taggerJID string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM group_afk_tags WHERE target_jid = ? AND tagger_jid = ?`,
			targetJID, taggerJID); err != nil {
			return fmt.Errorf("store: clear afk tag: %w", err)
		}
		return nil
	})
}
