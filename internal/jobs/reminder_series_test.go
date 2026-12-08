package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// seriesSender records every structured delivery and returns a fixed error.
type seriesSender struct {
	deliveries []ReminderDelivery
	err        error
}

func (s *seriesSender) send(_ context.Context, d ReminderDelivery) error {
	s.deliveries = append(s.deliveries, d)
	return s.err
}

func seedSeries(t *testing.T, db *store.DB, owner, text string, dueTimes []int64, createNow int64) store.ReminderSeries {
	t.Helper()
	s, err := db.CreateReminderSeries(context.Background(), store.CreateReminderSeriesInput{
		OwnerJID: owner, ChatJID: owner, SourceChatJID: owner, Text: text,
		Schedule: "fixture", DueTimes: dueTimes,
	}, createNow)
	if err != nil {
		t.Fatalf("seed series: %v", err)
	}
	return s
}

// TestDispatchOccurrencesCoalescesMissedToNewest proves a downtime backlog is
// collapsed to the newest still-pending original occurrence per series, that the
// report counts exactly that one send, and that a second pass replays nothing.
func TestDispatchOccurrencesCoalescesMissedToNewest(t *testing.T) {
	db := newPersonalDB(t)
	base := int64(10_000_000)
	now := time.UnixMilli(base + 300_000) // all three occurrences are overdue
	s := seedSeries(t, db, ownerA, "obat",
		[]int64{base, base + 60_000, base + 120_000}, base-3_600_000)

	sender := &seriesSender{}
	rep, err := DispatchDueReminderOccurrences(context.Background(), db, sender.send, now)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if rep.Checked != 1 || rep.Sent != 1 || rep.Failed != 0 {
		t.Fatalf("report = %+v, want exactly one coalesced send", rep)
	}
	if len(sender.deliveries) != 1 {
		t.Fatalf("deliveries = %d, want 1 (older missed collapsed)", len(sender.deliveries))
	}
	got := sender.deliveries[0]
	if got.Reminder.SeriesID != s.SeriesID || got.Reminder.OccurrenceIndex != 3 {
		t.Fatalf("delivered occurrence = series %q index %d, want newest index 3",
			got.Reminder.SeriesID, got.Reminder.OccurrenceIndex)
	}

	// Older originals are cancelled missed_while_offline; the newest is sent.
	rows, err := db.QueryContext(context.Background(),
		`SELECT occurrence_index, status, cancel_reason FROM personal_reminders
		 WHERE series_id = ? ORDER BY occurrence_index`, s.SeriesID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	wantStatus := map[int]string{1: store.ReminderCancelled, 2: store.ReminderCancelled, 3: store.ReminderSent}
	for rows.Next() {
		var idx int
		var status, reason string
		if err := rows.Scan(&idx, &status, &reason); err != nil {
			t.Fatal(err)
		}
		if status != wantStatus[idx] {
			t.Fatalf("index %d status = %q, want %q", idx, status, wantStatus[idx])
		}
		if idx < 3 && reason != store.ReminderCancelMissedWhileOffline {
			t.Fatalf("index %d cancel reason = %q, want missed_while_offline", idx, reason)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	// A second pass has nothing left to send.
	rep, err = DispatchDueReminderOccurrences(context.Background(), db, sender.send, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if rep.Checked != 0 || rep.Sent != 0 || len(sender.deliveries) != 1 {
		t.Fatalf("second pass replayed: report=%+v deliveries=%d", rep, len(sender.deliveries))
	}
}

// TestDispatchOccurrencesAmbiguousSeriesFailsClosed proves an ambiguous series
// send is recorded delivery_unknown with the attempt budget exhausted and is
// never requeued or replayed.
func TestDispatchOccurrencesAmbiguousSeriesFailsClosed(t *testing.T) {
	db := newPersonalDB(t)
	base := int64(20_000_000)
	now := time.UnixMilli(base + 60_000)
	s := seedSeries(t, db, ownerA, "obat", []int64{base}, base-3_600_000)

	cause := errors.New("socket timeout")
	sender := &seriesSender{err: errors.Join(ErrAmbiguousReminderDelivery, cause)}
	rep, err := DispatchDueReminderOccurrences(context.Background(), db, sender.send, now)
	if err != nil {
		t.Fatalf("dispatch should journal, not fail: %v", err)
	}
	if rep.Failed != 1 || rep.Sent != 0 {
		t.Fatalf("report = %+v, want 1 failed / 0 sent", rep)
	}

	var status, reason string
	var attempts int
	if err := db.QueryRowContext(context.Background(),
		`SELECT status, cancel_reason, attempts FROM personal_reminders WHERE series_id = ?`,
		s.SeriesID).Scan(&status, &reason, &attempts); err != nil {
		t.Fatal(err)
	}
	if status != store.ReminderFailed || reason != store.ReminderCancelDeliveryUnknown || attempts != store.MaxReminderSendAttempts {
		t.Fatalf("row = status %q reason %q attempts %d, want failed/delivery_unknown/%d",
			status, reason, attempts, store.MaxReminderSendAttempts)
	}

	// No requeue: a later pass finds nothing due and sends nothing more.
	rep, err = DispatchDueReminderOccurrences(context.Background(), db, sender.send, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if rep.Checked != 0 || len(sender.deliveries) != 1 {
		t.Fatalf("ambiguous occurrence requeued: report=%+v deliveries=%d", rep, len(sender.deliveries))
	}
}

// TestDispatchOccurrencesLegacyRetryKeepsStableID proves the legacy one-shot
// path (OccurrenceVersion 0) keeps a single stable transport ID across a failed
// attempt and its retry.
func TestDispatchOccurrencesLegacyRetryKeepsStableID(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(1_000_000)
	r := seedReminder(t, db, ownerA, "minum", now.UnixMilli()-1_000, now.UnixMilli()-10_000)

	sender := &seriesSender{err: errors.New("blocked")}
	if _, err := DispatchDueReminderOccurrences(context.Background(), db, sender.send, now); err != nil {
		t.Fatal(err)
	}
	sender.err = nil
	if _, err := DispatchDueReminderOccurrences(context.Background(), db, sender.send,
		now.Add(time.Duration(store.ReminderRetryDelayMS+1)*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if len(sender.deliveries) != 2 {
		t.Fatalf("deliveries = %d, want 2 (fail + retry)", len(sender.deliveries))
	}
	if want := "RMD" + r.ReminderID; sender.deliveries[0].MessageID != want || sender.deliveries[1].MessageID != want {
		t.Fatalf("legacy retry ids = %q / %q, want stable %q",
			sender.deliveries[0].MessageID, sender.deliveries[1].MessageID, want)
	}
}

// TestReminderMessageIDVersions pins the legacy/versioned transport ID shape.
func TestReminderMessageIDVersions(t *testing.T) {
	if got := reminderOccurrenceMessageID(store.Reminder{ReminderID: "rmd_abcd1234"}); got != "RMDrmd_abcd1234" {
		t.Fatalf("version 0 id = %q", got)
	}
	if got := reminderOccurrenceMessageID(store.Reminder{ReminderID: "rmd_abcd1234", OccurrenceVersion: 2}); got != "RMDrmd_abcd1234v2" {
		t.Fatalf("version 2 id = %q, want suffix v2", got)
	}
}
