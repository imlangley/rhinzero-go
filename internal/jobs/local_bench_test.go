package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	localJobsOwner = "100000000001@s.whatsapp.net"
	localJobsGroup = "local-benchmark@g.us"
)

func localJobsDB(tb testing.TB) *store.DB {
	tb.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(tb.TempDir(), "synthetic-jobs.sqlite")})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := db.Close(); err != nil {
			tb.Error(err)
		}
	})
	return db
}

func localJobsExec(tb testing.TB, db *store.DB, query string, args ...any) {
	tb.Helper()
	if err := db.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), query, args...)
		return err
	}); err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkLocalJobsDispatchDueReminders(b *testing.B) {
	db := localJobsDB(b)
	ctx := context.Background()
	const batch = store.ReminderBatchLimit
	for i := 0; i < batch; i++ {
		if _, err := db.CreateReminder(ctx, store.CreateReminderInput{
			OwnerJID: localJobsOwner, ChatJID: localJobsOwner, SourceChatJID: localJobsGroup,
			Text: fmt.Sprintf("synthetic reminder %d", i), DueAt: 999, TimeZone: "Asia/Jakarta",
		}, 1); err != nil {
			b.Fatal(err)
		}
	}
	now := time.UnixMilli(1000)
	sent := 0
	send := func(_ context.Context, chatJID, messageID, text string) error {
		if chatJID != localJobsOwner || !strings.HasPrefix(messageID, "RMDrmd_") || !strings.HasPrefix(text, ReminderMessagePrefix) {
			return fmt.Errorf("synthetic send shape: %q/%q/%q", chatJID, messageID, text)
		}
		sent++
		return nil
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		localJobsExec(b, db, `UPDATE personal_reminders SET status = ?, claimed_at = 0, attempts = 0, next_attempt_at = 0, sent_at = NULL, due_at = 999 WHERE owner_jid = ?`, store.ReminderPending, localJobsOwner)
		b.StartTimer()
		sent = 0
		rep, err := DispatchDueReminders(ctx, db, send, now)
		if err != nil || rep.Checked != batch || rep.Sent != batch || rep.Failed != 0 || rep.Recovered != 0 || sent != batch {
			b.Fatalf("reminder dispatch: %+v sent=%d, %v", rep, sent, err)
		}
	}
	b.StopTimer()
	rows, err := db.ListReminders(ctx, localJobsOwner, batch)
	if err != nil || len(rows) != 0 {
		b.Fatalf("sent reminders still listed: %d, %v", len(rows), err)
	}
}

func BenchmarkLocalJobsDispatchDueGroupSchedules(b *testing.B) {
	db := localJobsDB(b)
	ctx := context.Background()
	const batch = 25
	schedules := make([]store.GroupSchedule, batch)
	for i := range schedules {
		schedules[i] = store.GroupSchedule{
			ScheduleID: fmt.Sprintf("sch_%08d", i), GroupJID: localJobsGroup,
			Message: "synthetic schedule", Action: "close", Kind: "once",
			TimeHHMM: "22:00", TimeZone: "Asia/Jakarta", NextRunAt: 999,
			Status: store.GroupSchedulePending, CreatedAt: 1,
		}
	}
	if err := db.UpsertGroupSchedules(ctx, schedules); err != nil {
		b.Fatal(err)
	}
	now := time.UnixMilli(1000)
	fired := 0
	act := func(_ context.Context, s store.GroupSchedule) error {
		if s.GroupJID != localJobsGroup || s.Action != "close" || s.Message != "synthetic schedule" {
			return fmt.Errorf("synthetic action shape: %+v", s)
		}
		fired++
		return nil
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		localJobsExec(b, db, `UPDATE group_schedules SET status = ?, claimed_at = 0, attempts = 0, next_run_at = 999 WHERE group_jid = ?`, store.GroupSchedulePending, localJobsGroup)
		b.StartTimer()
		fired = 0
		rep, err := DispatchDueGroupSchedules(ctx, db, act, now)
		if err != nil || rep.Checked != batch || rep.Fired != batch || rep.Failed != 0 || rep.Recovered != 0 || fired != batch {
			b.Fatalf("group schedule dispatch: %+v fired=%d, %v", rep, fired, err)
		}
	}
	b.StopTimer()
	rows, err := db.ListGroupSchedules(ctx, localJobsGroup)
	if err != nil || len(rows) != 0 {
		b.Fatalf("fired one-shot schedules still pending: %d, %v", len(rows), err)
	}
}

func BenchmarkLocalJobsNextGroupScheduleRun(b *testing.B) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		in   store.GroupSchedule
		done bool
	}{
		{"daily", store.GroupSchedule{Kind: "daily", TimeHHMM: "22:00", TimeZone: "Asia/Jakarta"}, false},
		{"weekly", store.GroupSchedule{Kind: "weekly", TimeHHMM: "09:00", TimeZone: "Asia/Jakarta", DaysJSON: `["senin"]`}, false},
		{"once", store.GroupSchedule{Kind: "once", TimeHHMM: "22:00", TimeZone: "Asia/Jakarta"}, true},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				next, done := NextGroupScheduleRun(tc.in, now)
				if done != tc.done {
					b.Fatalf("done = %v, want %v", done, tc.done)
				}
				if !done && !next.After(now) {
					b.Fatalf("next run %v is not after %v", next, now)
				}
			}
		})
	}
}

func BenchmarkLocalJobsReminderFailureRetry(b *testing.B) {
	db := localJobsDB(b)
	ctx := context.Background()
	const batch = store.ReminderBatchLimit
	for i := 0; i < batch; i++ {
		if _, err := db.CreateReminder(ctx, store.CreateReminderInput{
			OwnerJID: localJobsOwner, ChatJID: localJobsOwner, Text: fmt.Sprintf("synthetic retry %d", i), DueAt: 999, TimeZone: "Asia/Jakarta",
		}, 1); err != nil {
			b.Fatal(err)
		}
	}
	now := time.UnixMilli(1000)
	send := func(context.Context, string, string, string) error {
		return fmt.Errorf("synthetic transport failure")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		localJobsExec(b, db, `UPDATE personal_reminders SET status = ?, claimed_at = 0, attempts = 0, next_attempt_at = 0, last_error = '', sent_at = NULL, due_at = 999 WHERE owner_jid = ?`, store.ReminderPending, localJobsOwner)
		b.StartTimer()
		rep, err := DispatchDueReminders(ctx, db, send, now)
		if err != nil || rep.Checked != batch || rep.Sent != 0 || rep.Failed != batch {
			b.Fatalf("reminder failure dispatch: %+v, %v", rep, err)
		}
		var pending int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM personal_reminders WHERE owner_jid = ? AND status = ? AND attempts = 1 AND next_attempt_at = ?`,
			localJobsOwner, store.ReminderPending, now.UnixMilli()+store.ReminderRetryDelayMS).Scan(&pending); err != nil || pending != batch {
			b.Fatalf("retry state: %d, %v", pending, err)
		}
	}
}

func BenchmarkLocalJobsGroupScheduleFailureRetry(b *testing.B) {
	db := localJobsDB(b)
	ctx := context.Background()
	const batch = 25
	schedules := make([]store.GroupSchedule, batch)
	for i := range schedules {
		schedules[i] = store.GroupSchedule{
			ScheduleID: fmt.Sprintf("sch_%08d", i), GroupJID: localJobsGroup,
			Message: "synthetic schedule", Action: "close", Kind: "once",
			TimeHHMM: "22:00", TimeZone: "Asia/Jakarta", NextRunAt: 999,
			Status: store.GroupSchedulePending, CreatedAt: 1,
		}
	}
	if err := db.UpsertGroupSchedules(ctx, schedules); err != nil {
		b.Fatal(err)
	}
	now := time.UnixMilli(1000)
	act := func(context.Context, store.GroupSchedule) error {
		return fmt.Errorf("synthetic schedule failure")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		localJobsExec(b, db, `UPDATE group_schedules SET status = ?, claimed_at = 0, attempts = 0, next_run_at = 999, last_error = '' WHERE group_jid = ?`, store.GroupSchedulePending, localJobsGroup)
		b.StartTimer()
		rep, err := DispatchDueGroupSchedules(ctx, db, act, now)
		if err != nil || rep.Checked != batch || rep.Fired != 0 || rep.Failed != batch {
			b.Fatalf("group schedule failure dispatch: %+v, %v", rep, err)
		}
		var pending int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM group_schedules WHERE group_jid = ? AND status = ? AND attempts = 1 AND next_run_at = ?`,
			localJobsGroup, store.GroupSchedulePending, now.UnixMilli()+store.GroupScheduleRetryDelayMS).Scan(&pending); err != nil || pending != batch {
			b.Fatalf("schedule retry state: %d, %v", pending, err)
		}
	}
}

func TestLocalJobsFixtureShapes(t *testing.T) {
	db := localJobsDB(t)
	ctx := context.Background()
	r, err := db.CreateReminder(ctx, store.CreateReminderInput{
		OwnerJID: localJobsOwner, ChatJID: localJobsOwner, Text: "synthetic", DueAt: 1, TimeZone: "Asia/Jakarta",
	}, 1)
	if err != nil || !store.ValidReminderID(r.ReminderID) {
		t.Fatalf("reminder fixture: %+v, %v", r, err)
	}
	if got := reminderMessageID(r.ReminderID); got != "RMD"+r.ReminderID {
		t.Fatalf("reminder transport id: %q", got)
	}
	next, done := NextGroupScheduleRun(store.GroupSchedule{Kind: "daily", TimeHHMM: "22:00", TimeZone: "Asia/Jakarta"}, time.UnixMilli(1))
	if done || next.UnixMilli() <= 1 {
		t.Fatalf("daily schedule fixture: %v/%v", next, done)
	}
	if _, done := NextGroupScheduleRun(store.GroupSchedule{Kind: "weekly", TimeHHMM: "09:00", TimeZone: "Asia/Jakarta", DaysJSON: `["senin"]`}, time.Now()); done {
		t.Fatal("weekly schedule retired")
	}
}
