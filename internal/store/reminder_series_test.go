package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// ── helpers ────────────────────────────────────────────────────────────────

func seriesRows(t *testing.T, db *DB, owner, seriesID string) []Reminder {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `SELECT `+reminderColumns+`
		FROM personal_reminders WHERE owner_jid = ? AND series_id = ?
		ORDER BY occurrence_index ASC`, owner, seriesID)
	if err != nil {
		t.Fatalf("series rows: %v", err)
	}
	defer rows.Close()
	var out []Reminder
	for rows.Next() {
		r, err := scanReminder(rows)
		if err != nil {
			t.Fatalf("scan series row: %v", err)
		}
		out = append(out, r)
	}
	return out
}

func mustCreateSeries(t *testing.T, db *DB, owner string, dues []int64, now int64) ReminderSeries {
	t.Helper()
	s, err := db.CreateReminderSeries(context.Background(), CreateReminderSeriesInput{
		OwnerJID: owner, ChatJID: owner, Text: "minum obat", Schedule: "setiap hari", DueTimes: dues,
	}, now)
	if err != nil {
		t.Fatalf("create series: %v", err)
	}
	return s
}

func spacedTimes(now int64, n int) []int64 {
	out := make([]int64, n)
	for i := range out {
		out[i] = now + int64(i+1)*60_000
	}
	return out
}

// buildV12Database builds a REAL v12 app-data DB by applying the shipped
// migrations 1..12 (including v12's backfill fn), then seeds rows. It is not
// "open latest and stamp": the v13 upgrade must run against the real v12 shape.
func buildV12Database(t *testing.T, seed func(*sql.DB)) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app-data.sqlite")
	raw, err := sql.Open("sqlite", path+"?"+dsnPragmas)
	if err != nil {
		t.Fatalf("open v12 raw: %v", err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	if _, err := raw.Exec(`CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, m := range migrations {
		if m.version > 12 {
			break
		}
		if m.sql != "" {
			if _, err := raw.Exec(m.sql); err != nil {
				t.Fatalf("apply v%d sql: %v", m.version, err)
			}
		}
		if m.fn != nil {
			tx, err := raw.Begin()
			if err != nil {
				t.Fatalf("begin v%d fn: %v", m.version, err)
			}
			if err := m.fn(tx); err != nil {
				_ = tx.Rollback()
				t.Fatalf("apply v%d fn: %v", m.version, err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatalf("commit v%d fn: %v", m.version, err)
			}
		}
		if _, err := raw.Exec(`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, 0)`,
			m.version, m.name); err != nil {
			t.Fatalf("record v%d: %v", m.version, err)
		}
	}
	if seed != nil {
		seed(raw)
	}
	return path
}

// ── create ─────────────────────────────────────────────────────────────────

func TestCreateReminderSeriesPrematerializesOccurrences(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	owner := "628100000001@s.whatsapp.net"
	now := int64(1_800_000_000_000)
	dues := []int64{now + 3_600_000, now + 7_200_000, now + 10_800_000}
	s := mustCreateSeries(t, db, owner, dues, now)

	if !ValidReminderSeriesID(s.SeriesID) {
		t.Fatalf("bad series id %q", s.SeriesID)
	}
	if s.Status != ReminderSeriesActive || s.TotalCount != 3 ||
		s.FirstDueAt != dues[0] || s.LastDueAt != dues[2] || s.ExpiresAt != now+ReminderSeriesHorizonMS {
		t.Fatalf("series = %+v", s)
	}
	got := seriesRows(t, db, owner, s.SeriesID)
	if len(got) != 3 {
		t.Fatalf("occurrences = %d, want 3", len(got))
	}
	for i, r := range got {
		if !ValidReminderID(r.ReminderID) {
			t.Fatalf("bad reminder id %q", r.ReminderID)
		}
		if r.OccurrenceIndex != i+1 || r.OccurrenceVersion != 0 || r.ScheduledDueAt != dues[i] || r.DueAt != dues[i] {
			t.Fatalf("occ %d = %+v", i, r)
		}
		if r.Status != ReminderPending || r.SeriesID != s.SeriesID || r.CancelReason != "" {
			t.Fatalf("occ %d state = %+v", i, r)
		}
	}
	// Owner-scoped reads.
	if gs, err := db.GetReminderSeries(ctx, owner, s.SeriesID); err != nil || gs.SeriesID != s.SeriesID {
		t.Fatalf("get series = %+v, %v", gs, err)
	}
	if _, err := db.GetReminderSeries(ctx, "628999999999@s.whatsapp.net", s.SeriesID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign series err = %v, want ErrNotFound", err)
	}
	if _, err := db.GetReminder(ctx, "628999999999@s.whatsapp.net", got[0].ReminderID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign reminder err = %v, want ErrNotFound", err)
	}
}

func TestCreateReminderSeriesRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	owner := "628100000002@s.whatsapp.net"
	now := int64(1_800_000_000_000)
	base := []int64{now + 60_000, now + 120_000}
	longText := strings.Repeat("a", MaxReminderSeriesTextUnits+1)
	longSchedule := strings.Repeat("s", MaxReminderSeriesSchedule+1)

	cases := []struct {
		name string
		in   CreateReminderSeriesInput
		want error
	}{
		{"empty-owner", CreateReminderSeriesInput{OwnerJID: "", ChatJID: owner, Text: "t", Schedule: "s", DueTimes: base}, ErrInvalidOwner},
		{"no-times", CreateReminderSeriesInput{OwnerJID: owner, ChatJID: owner, Text: "t", Schedule: "s"}, ErrInvalidReminderSeries},
		{"too-many", CreateReminderSeriesInput{OwnerJID: owner, ChatJID: owner, Text: "t", Schedule: "s", DueTimes: spacedTimes(now, MaxReminderSeriesOccurrences+1)}, ErrInvalidReminderSeries},
		{"past", CreateReminderSeriesInput{OwnerJID: owner, ChatJID: owner, Text: "t", Schedule: "s", DueTimes: []int64{now - 1000}}, ErrInvalidReminderSeries},
		{"too-soon", CreateReminderSeriesInput{OwnerJID: owner, ChatJID: owner, Text: "t", Schedule: "s", DueTimes: []int64{now + 1000}}, ErrInvalidReminderSeries},
		{"not-increasing", CreateReminderSeriesInput{OwnerJID: owner, ChatJID: owner, Text: "t", Schedule: "s", DueTimes: []int64{now + 120_000, now + 60_000}}, ErrInvalidReminderSeries},
		{"duplicate", CreateReminderSeriesInput{OwnerJID: owner, ChatJID: owner, Text: "t", Schedule: "s", DueTimes: []int64{now + 60_000, now + 60_000}}, ErrInvalidReminderSeries},
		{"beyond-horizon", CreateReminderSeriesInput{OwnerJID: owner, ChatJID: owner, Text: "t", Schedule: "s", DueTimes: []int64{now + ReminderSeriesHorizonMS + 1000}}, ErrInvalidReminderSeries},
		{"text-too-long", CreateReminderSeriesInput{OwnerJID: owner, ChatJID: owner, Text: longText, Schedule: "s", DueTimes: base}, ErrInvalidReminderSeries},
		{"schedule-too-long", CreateReminderSeriesInput{OwnerJID: owner, ChatJID: owner, Text: "t", Schedule: longSchedule, DueTimes: base}, ErrInvalidReminderSeries},
	}
	for _, tc := range cases {
		if _, err := db.CreateReminderSeries(ctx, tc.in, now); !errors.Is(err, tc.want) {
			t.Errorf("%s err = %v, want %v", tc.name, err, tc.want)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM reminder_series`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("series rows after rejects = %d, %v", n, err)
	}
}

func TestReminderSeriesCreateCapBoundaryRollback(t *testing.T) {
	cases := []struct {
		seed        int
		occurrences int
	}{
		{MaxActiveReminders - 1, 2}, // 99 + 2 exceeds the shared 100 cap
		{MaxActiveReminders, 1},     // already full
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("seed%d+series%d", tc.seed, tc.occurrences), func(t *testing.T) {
			ctx := context.Background()
			db := newTestDB(t)
			owner := "cap-boundary@lid"
			now := int64(1_800_000_000_000)
			for i := 0; i < tc.seed; i++ {
				if _, err := db.CreateReminder(ctx, CreateReminderInput{
					OwnerJID: owner, ChatJID: owner, Text: "x", DueAt: now + 60_000,
				}, now); err != nil {
					t.Fatalf("seed reminder %d: %v", i, err)
				}
			}
			_, err := db.CreateReminderSeries(ctx, CreateReminderSeriesInput{
				OwnerJID: owner, ChatJID: owner, Text: "y", Schedule: "tiap hari",
				DueTimes: spacedTimes(now, tc.occurrences),
			}, now)
			if !errors.Is(err, ErrPersonalCapReached) {
				t.Fatalf("cap err = %v, want ErrPersonalCapReached", err)
			}
			var series, rows int
			if err := db.QueryRow(`SELECT COUNT(*) FROM reminder_series`).Scan(&series); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow(`SELECT COUNT(*) FROM personal_reminders`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if series != 0 || rows != tc.seed {
				t.Fatalf("after cap reject series=%d rows=%d, want 0/%d (rollback)", series, rows, tc.seed)
			}
		})
	}
}

// ── snooze ─────────────────────────────────────────────────────────────────

func TestSnoozeReminderOccurrenceVersionHorizonAndReset(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	owner := "628100000004@s.whatsapp.net"
	now := int64(1_800_000_000_000)
	s := mustCreateSeries(t, db, owner, []int64{now + 3_600_000, now + 7_200_000}, now)
	occ := seriesRows(t, db, owner, s.SeriesID)[0]
	if _, ok, err := db.ClaimReminder(ctx, occ.ReminderID, now); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := db.MarkReminderSent(ctx, occ.ReminderID, now); err != nil {
		t.Fatalf("sent: %v", err)
	}

	snoozeAt := now + 60_000
	got, err := db.SnoozeReminderOccurrence(ctx, owner, occ.ReminderID, 0, snoozeAt)
	if err != nil {
		t.Fatalf("snooze: %v", err)
	}
	if got.Status != ReminderPending || got.OccurrenceVersion != 1 || got.DueAt != snoozeAt+ReminderSnoozeDelayMS {
		t.Fatalf("snoozed = %+v", got)
	}
	if got.ScheduledDueAt != occ.ScheduledDueAt || got.OccurrenceIndex != occ.OccurrenceIndex {
		t.Fatalf("snooze moved series metadata: %+v", got)
	}
	if got.SentAt != 0 || got.ClaimedAt != 0 || got.Attempts != 0 || got.LastError != "" || got.NextAttemptAt != 0 {
		t.Fatalf("snooze did not clear send state: %+v", got)
	}
	if _, err := db.SnoozeReminderOccurrence(ctx, owner, occ.ReminderID, 0, snoozeAt); !errors.Is(err, ErrPersonalNoChange) {
		t.Fatalf("stale-version snooze err = %v", err)
	}
	if _, err := db.SnoozeReminderOccurrence(ctx, owner, occ.ReminderID, 1, snoozeAt); !errors.Is(err, ErrPersonalNoChange) {
		t.Fatalf("pending snooze err = %v", err)
	}

	// Crossing the 90-day horizon is refused.
	if _, ok, err := db.ClaimReminder(ctx, occ.ReminderID, snoozeAt); err != nil || !ok {
		t.Fatalf("claim2: %v %v", ok, err)
	}
	if err := db.MarkReminderSent(ctx, occ.ReminderID, snoozeAt); err != nil {
		t.Fatalf("sent2: %v", err)
	}
	if _, err := db.SnoozeReminderOccurrence(ctx, owner, occ.ReminderID, 1, s.ExpiresAt); !errors.Is(err, ErrInvalidReminderSeries) {
		t.Fatalf("horizon snooze err = %v", err)
	}

	legacy, err := db.CreateReminder(ctx, CreateReminderInput{OwnerJID: owner, ChatJID: owner, Text: "l", DueAt: now + 60_000}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SnoozeReminderOccurrence(ctx, owner, legacy.ReminderID, 0, now); !errors.Is(err, ErrInvalidReminderSeries) {
		t.Fatalf("legacy snooze err = %v", err)
	}
}

func TestSnoozeReopensDoneSeries(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	owner := "628100000005@s.whatsapp.net"
	now := int64(1_800_000_000_000)
	s := mustCreateSeries(t, db, owner, []int64{now + 3_600_000}, now)
	occ := seriesRows(t, db, owner, s.SeriesID)[0]
	if _, ok, err := db.ClaimReminder(ctx, occ.ReminderID, now); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := db.MarkReminderSent(ctx, occ.ReminderID, now); err != nil {
		t.Fatal(err)
	}
	if gs, _ := db.GetReminderSeries(ctx, owner, s.SeriesID); gs.Status != ReminderSeriesDone {
		t.Fatalf("series status = %q, want done", gs.Status)
	}
	if _, err := db.SnoozeReminderOccurrence(ctx, owner, occ.ReminderID, 0, now+60_000); err != nil {
		t.Fatalf("snooze: %v", err)
	}
	if gs, _ := db.GetReminderSeries(ctx, owner, s.SeriesID); gs.Status != ReminderSeriesActive {
		t.Fatalf("reopened series = %q, want active", gs.Status)
	}
}

// ── done / cancel ──────────────────────────────────────────────────────────

func TestMarkReminderOccurrenceDoneGuards(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	owner := "628100000006@s.whatsapp.net"
	now := int64(1_800_000_000_000)
	s := mustCreateSeries(t, db, owner, []int64{now + 3_600_000, now + 7_200_000}, now)
	occ := seriesRows(t, db, owner, s.SeriesID)[0]
	if err := db.MarkReminderOccurrenceDone(ctx, owner, occ.ReminderID, 0, now); err != nil {
		t.Fatalf("done: %v", err)
	}
	got, _ := db.GetReminder(ctx, owner, occ.ReminderID)
	if got.Status != ReminderDone || got.OccurrenceVersion != 1 {
		t.Fatalf("done row = %+v", got)
	}
	if err := db.MarkReminderOccurrenceDone(ctx, owner, occ.ReminderID, 0, now); !errors.Is(err, ErrPersonalNoChange) {
		t.Fatalf("repeat done err = %v", err)
	}
	if err := db.MarkReminderOccurrenceDone(ctx, "628999999999@s.whatsapp.net", occ.ReminderID, 1, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign done err = %v", err)
	}
	legacy, _ := db.CreateReminder(ctx, CreateReminderInput{OwnerJID: owner, ChatJID: owner, Text: "l", DueAt: now + 60_000}, now)
	if err := db.MarkReminderOccurrenceDone(ctx, owner, legacy.ReminderID, 0, now); !errors.Is(err, ErrInvalidReminderSeries) {
		t.Fatalf("legacy done err = %v", err)
	}
}

func TestCancelReminderSeriesAtomic(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	owner := "628100000007@s.whatsapp.net"
	now := int64(1_800_000_000_000)
	s := mustCreateSeries(t, db, owner, []int64{now + 3_600_000, now + 7_200_000, now + 10_800_000}, now)
	rows := seriesRows(t, db, owner, s.SeriesID)
	if _, ok, err := db.ClaimReminder(ctx, rows[0].ReminderID, now); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := db.MarkReminderSent(ctx, rows[0].ReminderID, now); err != nil {
		t.Fatal(err)
	}

	if err := db.CancelReminderSeries(ctx, owner, s.SeriesID, now+1000); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if gs, _ := db.GetReminderSeries(ctx, owner, s.SeriesID); gs.Status != ReminderSeriesCancelled {
		t.Fatalf("series = %q, want cancelled", gs.Status)
	}
	after := seriesRows(t, db, owner, s.SeriesID)
	if after[0].Status != ReminderSent {
		t.Fatalf("sent occurrence relabelled: %+v", after[0])
	}
	for _, r := range after[1:] {
		if r.Status != ReminderCancelled || r.CancelReason != ReminderCancelSeriesCancelled {
			t.Fatalf("live occurrence not cancelled: %+v", r)
		}
	}
	if err := db.CancelReminderSeries(ctx, owner, s.SeriesID, now+2000); !errors.Is(err, ErrPersonalNoChange) {
		t.Fatalf("repeat cancel err = %v", err)
	}
	if err := db.CancelReminderSeries(ctx, "628999999999@s.whatsapp.net", s.SeriesID, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign cancel err = %v", err)
	}
}

// ── missed coalesce / delivery-unknown / recovery ──────────────────────────

func TestCoalesceMissedReminderOccurrences(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	owner := "628100000008@s.whatsapp.net"
	createNow := int64(1_800_000_000_000)
	dues := []int64{createNow + 3_600_000, createNow + 7_200_000, createNow + 10_800_000}
	s := mustCreateSeries(t, db, owner, dues, createNow)
	legacy, err := db.CreateReminder(ctx, CreateReminderInput{
		OwnerJID: owner, ChatJID: owner, Text: "l", DueAt: createNow + 3_600_000,
	}, createNow)
	if err != nil {
		t.Fatal(err)
	}

	now := createNow + 20_000_000 // all three occurrences are past due
	n, err := db.CoalesceMissedReminderOccurrences(ctx, now)
	if err != nil {
		t.Fatalf("coalesce: %v", err)
	}
	if n != 2 {
		t.Fatalf("coalesced = %d, want 2", n)
	}
	var pending int
	var kept int64
	for _, r := range seriesRows(t, db, owner, s.SeriesID) {
		switch r.Status {
		case ReminderPending:
			pending++
			kept = r.ScheduledDueAt
		case ReminderCancelled:
			if r.CancelReason != ReminderCancelMissedWhileOffline {
				t.Fatalf("cancel reason = %q", r.CancelReason)
			}
		default:
			t.Fatalf("unexpected status %q", r.Status)
		}
	}
	if pending != 1 || kept != dues[2] {
		t.Fatalf("pending=%d kept=%d, want 1/%d", pending, kept, dues[2])
	}
	if lr, _ := db.GetReminder(ctx, owner, legacy.ReminderID); lr.Status != ReminderPending || lr.CancelReason != "" {
		t.Fatalf("legacy one-shot coalesced: %+v", lr)
	}

	// An explicitly snoozed occurrence (version > 0) is never coalesced.
	s2 := mustCreateSeries(t, db, owner, []int64{createNow + 3_600_000}, createNow)
	o2 := seriesRows(t, db, owner, s2.SeriesID)[0]
	if _, ok, err := db.ClaimReminder(ctx, o2.ReminderID, createNow); err != nil || !ok {
		t.Fatalf("claim2: %v %v", ok, err)
	}
	if err := db.MarkReminderSent(ctx, o2.ReminderID, createNow); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SnoozeReminderOccurrence(ctx, owner, o2.ReminderID, 0, createNow+1_000_000); err != nil {
		t.Fatal(err)
	}
	if n2, err := db.CoalesceMissedReminderOccurrences(ctx, now); err != nil || n2 != 0 {
		t.Fatalf("snoozed coalesce = %d, %v; want 0", n2, err)
	}
	if o2r, _ := db.GetReminder(ctx, owner, o2.ReminderID); o2r.Status != ReminderPending || o2r.OccurrenceVersion != 1 {
		t.Fatalf("snoozed occurrence changed: %+v", o2r)
	}
}

func TestRecoverStaleRemindersSeriesFailsClosed(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	owner := "628100000009@s.whatsapp.net"
	now := int64(1_800_000_000_000)
	legacy, _ := db.CreateReminder(ctx, CreateReminderInput{
		OwnerJID: owner, ChatJID: owner, Text: "l", DueAt: now + 3_600_000,
	}, now)
	if _, ok, err := db.ClaimReminder(ctx, legacy.ReminderID, now); err != nil || !ok {
		t.Fatalf("claim legacy: %v %v", ok, err)
	}
	s := mustCreateSeries(t, db, owner, []int64{now + 3_600_000, now + 7_200_000}, now)
	occ := seriesRows(t, db, owner, s.SeriesID)[0]
	if _, ok, err := db.ClaimReminder(ctx, occ.ReminderID, now); err != nil || !ok {
		t.Fatalf("claim occ: %v %v", ok, err)
	}

	recovered, err := db.RecoverStaleReminders(ctx, now+1, now+2)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if recovered != 1 {
		t.Fatalf("recovered = %d, want 1 (legacy only)", recovered)
	}
	if lr, _ := db.GetReminder(ctx, owner, legacy.ReminderID); lr.Status != ReminderPending {
		t.Fatalf("legacy status = %q, want pending", lr.Status)
	}
	orr, _ := db.GetReminder(ctx, owner, occ.ReminderID)
	if orr.Status != ReminderFailed || orr.CancelReason != ReminderCancelCrashUnknown || orr.Attempts != MaxReminderSendAttempts {
		t.Fatalf("stale series occurrence = %+v", orr)
	}
	if gs, _ := db.GetReminderSeries(ctx, owner, s.SeriesID); gs.Status != ReminderSeriesActive {
		t.Fatalf("series status = %q, want active (one live occurrence)", gs.Status)
	}
}

func TestMarkReminderDeliveryUnknownSeriesVsLegacy(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	owner := "628100000010@s.whatsapp.net"
	now := int64(1_800_000_000_000)
	s := mustCreateSeries(t, db, owner, []int64{now + 3_600_000}, now)
	occ := seriesRows(t, db, owner, s.SeriesID)[0]
	if _, ok, err := db.ClaimReminder(ctx, occ.ReminderID, now); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := db.MarkReminderDeliveryUnknown(ctx, occ.ReminderID, now+5); err != nil {
		t.Fatalf("unknown: %v", err)
	}
	got, _ := db.GetReminder(ctx, owner, occ.ReminderID)
	if got.Status != ReminderFailed || got.CancelReason != ReminderCancelDeliveryUnknown || got.Attempts != MaxReminderSendAttempts {
		t.Fatalf("unknown row = %+v", got)
	}
	if gs, _ := db.GetReminderSeries(ctx, owner, s.SeriesID); gs.Status != ReminderSeriesDone {
		t.Fatalf("series = %q, want done", gs.Status)
	}
	if err := db.MarkReminderDeliveryUnknown(ctx, occ.ReminderID, now+6); err != nil {
		t.Fatalf("idempotent repeat: %v", err)
	}

	// Legacy sending keeps the at-least-once retry path (no relabel).
	legacy, _ := db.CreateReminder(ctx, CreateReminderInput{OwnerJID: owner, ChatJID: owner, Text: "l", DueAt: now + 60_000}, now)
	if _, ok, err := db.ClaimReminder(ctx, legacy.ReminderID, now); err != nil || !ok {
		t.Fatal("claim legacy")
	}
	if err := db.MarkReminderDeliveryUnknown(ctx, legacy.ReminderID, now+7); err != nil {
		t.Fatalf("legacy unknown: %v", err)
	}
	if lr, _ := db.GetReminder(ctx, owner, legacy.ReminderID); lr.Status != ReminderSending {
		t.Fatalf("legacy status = %q, want sending", lr.Status)
	}
}

// ── migration ──────────────────────────────────────────────────────────────

// TestReminderSeriesMigrationFromV12PreservesData upgrades a REAL v12 database
// (migrations 1..12 incl. v12's backfill fn) to v13 and proves the additive
// columns/table appear while the pre-existing top-up, ledger, one-shot reminder
// and checklist survive untouched, and that reopen is idempotent.
func TestReminderSeriesMigrationFromV12PreservesData(t *testing.T) {
	ctx := context.Background()
	currentKey := wibWindow(nowMillis()).Key
	path := buildV12Database(t, func(raw *sql.DB) {
		seed := []string{
			`INSERT INTO user_profiles (jid, plan, credits, daily_credits, daily_window_key, xp, created_at, updated_at)
			 VALUES ('mig@s.whatsapp.net', 'free', 9, 30, '` + currentKey + `', 0, 0, 0)`,
			`INSERT INTO credit_transactions (tx_id, jid, command, cost, daily_used, balance_used, status, reason, created_at, updated_at, expires_at)
			 VALUES ('tx_mig', 'mig@s.whatsapp.net', 't', 5, 5, 0, 'committed', '', 1, 1, 0)`,
			`INSERT INTO personal_reminders (reminder_id, owner_jid, chat_jid, source_chat_jid, text, due_at, time_zone, status, attempts, last_error, claimed_at, next_attempt_at, created_at, updated_at, sent_at)
			 VALUES ('rmd_00000001', 'mig@s.whatsapp.net', 'mig@s.whatsapp.net', '', 'lama', 5000, 'Asia/Jakarta', 'pending', 0, '', 0, 0, 1, 1, NULL)`,
			`INSERT INTO personal_checklists (checklist_id, owner_jid, title, status, created_at, updated_at)
			 VALUES ('chk_00000001', 'mig@s.whatsapp.net', 'belanja', 'active', 1, 1)`,
			`INSERT INTO personal_checklist_items (checklist_id, position, text, done, done_at)
			 VALUES ('chk_00000001', 1, 'susu', 0, NULL)`,
		}
		for _, q := range seed {
			if _, err := raw.Exec(q); err != nil {
				t.Fatalf("seed v12: %v", err)
			}
		}
	})

	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("open v13: %v", err)
	}
	var version int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("version = %d, %v; want %d", version, err, len(migrations))
	}
	for _, col := range []string{"series_id", "occurrence_index", "occurrence_version", "scheduled_due_at", "cancel_reason"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('personal_reminders') WHERE name = ?`, col).Scan(&n); err != nil || n != 1 {
			t.Fatalf("column %s = %d, %v", col, n, err)
		}
	}
	if r, err := db.GetReminder(ctx, "mig@s.whatsapp.net", "rmd_00000001"); err != nil || r.Status != ReminderPending || r.SeriesID != "" || r.DueAt != 5000 {
		t.Fatalf("one-shot after v13 = %+v, %v", r, err)
	}
	if p := mustProfile(t, db, "mig@s.whatsapp.net"); p.Credits != 9 {
		t.Fatalf("top-up = %d, want 9", p.Credits)
	}
	if tx, err := db.GetTransaction(ctx, "tx_mig"); err != nil || tx.Status != "committed" || tx.Cost != 5 {
		t.Fatalf("ledger = %+v, %v", tx, err)
	}
	if lists, err := db.ListChecklists(ctx, "mig@s.whatsapp.net", 10); err != nil || len(lists) != 1 || lists[0].ChecklistID != "chk_00000001" {
		t.Fatalf("checklist = %+v, %v", lists, err)
	}
	// The new series table is usable on the upgraded DB.
	if _, err := db.CreateReminderSeries(ctx, CreateReminderSeriesInput{
		OwnerJID: "mig@s.whatsapp.net", ChatJID: "mig@s.whatsapp.net", Text: "baru", Schedule: "tiap hari",
		DueTimes: []int64{nowMillis() + 3_600_000},
	}, nowMillis()); err != nil {
		t.Fatalf("create series after v13: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	if err := db2.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("reopen version = %d, %v; want %d", version, err, len(migrations))
	}
	if n := countMigrationRows(t, db2, 13); n != 1 {
		t.Fatalf("v13 rows = %d, want 1 (idempotent)", n)
	}
	if r, err := db2.GetReminder(ctx, "mig@s.whatsapp.net", "rmd_00000001"); err != nil || r.Status != ReminderPending {
		t.Fatalf("one-shot after reopen = %+v, %v", r, err)
	}
}

// ── transactional / ownership boundaries ───────────────────────────────────

// TestReminderSeriesForcedFailureRollsBack forces the additive writes to fail and
// proves neither create nor cancel leaks a partial row: create leaves no series
// row, cancel leaves the series and every occurrence exactly as before.
func TestReminderSeriesForcedFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	owner := "rollback@lid"
	now := int64(1_800_000_000_000)

	t.Run("create", func(t *testing.T) {
		db := newTestDB(t)
		if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec(`CREATE TRIGGER fail_series_insert BEFORE INSERT ON personal_reminders
				BEGIN SELECT RAISE(ABORT, 'no insert'); END`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		_, err := db.CreateReminderSeries(ctx, CreateReminderSeriesInput{
			OwnerJID: owner, ChatJID: owner, Text: "y", Schedule: "tiap hari",
			DueTimes: []int64{now + 60_000, now + 120_000},
		}, now)
		if err == nil {
			t.Fatal("create succeeded despite a failing occurrence insert")
		}
		var series, rows int
		if err := db.QueryRow(`SELECT COUNT(*) FROM reminder_series`).Scan(&series); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT COUNT(*) FROM personal_reminders`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if series != 0 || rows != 0 {
			t.Fatalf("partial rows after failed create: series=%d rows=%d", series, rows)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		db := newTestDB(t)
		s := mustCreateSeries(t, db, owner, []int64{now + 60_000, now + 120_000}, now)
		if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec(`CREATE TRIGGER fail_series_update BEFORE UPDATE ON personal_reminders
				BEGIN SELECT RAISE(ABORT, 'no update'); END`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.CancelReminderSeries(ctx, owner, s.SeriesID, now+1); err == nil {
			t.Fatal("cancel succeeded despite a failing child update")
		}
		if gs, _ := db.GetReminderSeries(ctx, owner, s.SeriesID); gs.Status != ReminderSeriesActive {
			t.Fatalf("series after failed cancel = %q, want active (rolled back)", gs.Status)
		}
		for _, r := range seriesRows(t, db, owner, s.SeriesID) {
			if r.Status != ReminderPending {
				t.Fatalf("occurrence changed by failed cancel: %+v", r)
			}
		}
	})
}

// TestReminderSeriesCancelInteractions covers the at-least-once race (a cancel
// during an in-flight send must survive a late sent/failure mark) and the legacy
// occurrence-cancel path (which must finish the parent series, not leave it a
// ghost-active).
func TestReminderSeriesCancelInteractions(t *testing.T) {
	ctx := context.Background()
	owner := "cancel-race@lid"
	now := int64(1_800_000_000_000)

	t.Run("in-flight-send-stays-cancelled", func(t *testing.T) {
		db := newTestDB(t)
		s := mustCreateSeries(t, db, owner, []int64{now + 60_000}, now)
		occ := seriesRows(t, db, owner, s.SeriesID)[0]
		if _, ok, err := db.ClaimReminder(ctx, occ.ReminderID, now); err != nil || !ok {
			t.Fatalf("claim: %v %v", ok, err)
		}
		if err := db.CancelReminderSeries(ctx, owner, s.SeriesID, now+1); err != nil {
			t.Fatal(err)
		}
		if err := db.MarkReminderSent(ctx, occ.ReminderID, now+2); err != nil {
			t.Fatal(err)
		}
		if err := db.ReleaseReminderFailure(ctx, occ.ReminderID, "boom", now+3, now+3); err != nil {
			t.Fatal(err)
		}
		got, _ := db.GetReminder(ctx, owner, occ.ReminderID)
		if got.Status != ReminderCancelled || got.CancelReason != ReminderCancelSeriesCancelled {
			t.Fatalf("late send/failure resurrected a cancelled occurrence: %+v", got)
		}
	})

	t.Run("legacy-cancel-finishes-parent", func(t *testing.T) {
		db := newTestDB(t)
		s := mustCreateSeries(t, db, owner, []int64{now + 60_000}, now)
		occ := seriesRows(t, db, owner, s.SeriesID)[0]
		if err := db.CancelReminder(ctx, owner, occ.ReminderID, now+1); err != nil {
			t.Fatalf("legacy cancel: %v", err)
		}
		if gs, _ := db.GetReminderSeries(ctx, owner, s.SeriesID); gs.Status != ReminderSeriesDone {
			t.Fatalf("parent series = %q after legacy occurrence cancel, want done", gs.Status)
		}
	})
}

// TestReminderSeriesContextCancelAndOpaqueOwner proves a cancelled context writes
// nothing, and that the same digits in the PN and LID namespaces are distinct
// owners for every series mutation (no cross-namespace read or write).
func TestReminderSeriesContextCancelAndOpaqueOwner(t *testing.T) {
	db := newTestDB(t)
	now := int64(1_800_000_000_000)
	pn := "628100000099@s.whatsapp.net"
	lid := "628100000099@lid"

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := db.CreateReminderSeries(canceled, CreateReminderSeriesInput{
		OwnerJID: pn, ChatJID: pn, Text: "x", Schedule: "s", DueTimes: []int64{now + 60_000},
	}, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled-ctx create err = %v, want context.Canceled", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM reminder_series`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("cancelled ctx wrote %d series rows (%v)", n, err)
	}

	ctx := context.Background()
	s := mustCreateSeries(t, db, pn, []int64{now + 60_000}, now)
	occ := seriesRows(t, db, pn, s.SeriesID)[0]
	if _, err := db.GetReminderSeries(ctx, lid, s.SeriesID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("PN series readable by LID owner: %v", err)
	}
	if _, err := db.SnoozeReminderOccurrence(ctx, lid, occ.ReminderID, 0, now+1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LID snooze on PN occurrence err = %v, want ErrNotFound", err)
	}
	if err := db.MarkReminderOccurrenceDone(ctx, lid, occ.ReminderID, 0, now+1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LID done on PN occurrence err = %v, want ErrNotFound", err)
	}
	if err := db.CancelReminderSeries(ctx, lid, s.SeriesID, now+1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LID cancel on PN series err = %v, want ErrNotFound", err)
	}
}
