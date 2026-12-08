package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"testing"
)

func TestSeriesSnoozeActiveSeriesRespectsSharedCap(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	now := int64(1_800_000_000_000)
	const owner = "cap-owner@lid"
	s := mustCreateSeries(t, db, owner, []int64{now + 60_000, now + 120_000}, now)
	r := seriesRows(t, db, owner, s.SeriesID)[0]
	if _, ok, err := db.ClaimReminder(ctx, r.ReminderID, now); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := db.MarkReminderSent(ctx, r.ReminderID, now); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxActiveReminders-1; i++ {
		if _, err := db.CreateReminder(ctx, CreateReminderInput{OwnerJID: owner, ChatJID: owner, Text: "other", DueAt: now + 180_000}, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SnoozeReminderOccurrence(ctx, owner, r.ReminderID, 0, now+1); !errors.Is(err, ErrPersonalCapReached) {
		t.Fatalf("active-series snooze exceeded shared cap: %v", err)
	}
	got, err := db.GetReminder(ctx, owner, r.ReminderID)
	if err != nil || got.Status != ReminderSent || got.OccurrenceVersion != 0 {
		t.Fatalf("cap failure mutated occurrence: %+v %v", got, err)
	}
}

func TestSeriesSnoozeCannotReopenExplicitlyDoneOccurrence(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	now := int64(1_800_000_000_000)
	const owner = "done-owner@lid"
	s := mustCreateSeries(t, db, owner, []int64{now + 60_000}, now)
	r := seriesRows(t, db, owner, s.SeriesID)[0]
	if err := db.MarkReminderOccurrenceDone(ctx, owner, r.ReminderID, 0, now+1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SnoozeReminderOccurrence(ctx, owner, r.ReminderID, 1, now+2); !errors.Is(err, ErrPersonalNoChange) {
		t.Fatalf("Selesai was undone by snooze: %v", err)
	}
}

func TestSeriesCreateValidatesRequiredBoundedFields(t *testing.T) {
	db := newTestDB(t)
	now := int64(1_800_000_000_000)
	base := CreateReminderSeriesInput{OwnerJID: "owner@lid", ChatJID: "owner@lid", Text: "reminder", Schedule: "tiap hari 08:00 WIB", DueTimes: []int64{now + 60_000}}
	for _, name := range []string{"empty text", "blank text", "empty schedule", "long owner", "long chat", "long source"} {
		t.Run(name, func(t *testing.T) {
			in := base
			switch name {
			case "empty text":
				in.Text = ""
			case "blank text":
				in.Text = "   "
			case "empty schedule":
				in.Schedule = ""
			case "long owner":
				in.OwnerJID = strings.Repeat("x", 257)
			case "long chat":
				in.ChatJID = strings.Repeat("x", 257)
			case "long source":
				in.SourceChatJID = strings.Repeat("x", 257)
			}
			if _, err := db.CreateReminderSeries(context.Background(), in, now); err == nil {
				t.Fatalf("accepted %s", name)
			}
		})
	}
}

func TestSeriesOccurrenceVersionDoesNotWrap(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	now := int64(1_800_000_000_000)
	const owner = "version-owner@lid"
	s := mustCreateSeries(t, db, owner, []int64{now + 60_000, now + 120_000}, now)
	r := seriesRows(t, db, owner, s.SeriesID)[0]
	for _, action := range []string{"done", "snooze"} {
		if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE personal_reminders SET status = 'sent', occurrence_version = ? WHERE reminder_id = ?`, int64(math.MaxInt64), r.ReminderID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var err error
		if action == "done" {
			err = db.MarkReminderOccurrenceDone(ctx, owner, r.ReminderID, math.MaxInt64, now)
		} else {
			_, err = db.SnoozeReminderOccurrence(ctx, owner, r.ReminderID, math.MaxInt64, now)
		}
		if !errors.Is(err, ErrInvalidReminderSeries) {
			t.Errorf("%s wrapped version instead of refusing: %v", action, err)
		}
	}
}
