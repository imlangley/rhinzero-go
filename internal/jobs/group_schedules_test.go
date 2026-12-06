// group_schedules_test.go — the bounded janitor pass for group schedules:
// claim, truthful failure + retry, one-shot retirement, crash-stale recovery,
// and weekly next-run math. Real temp SQLite; no network.
package jobs

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

func openSchedDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "sched.sqlite")})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func seedSchedule(t *testing.T, db *store.DB, id string, nextRunAt int64, kind string) {
	t.Helper()
	s := store.GroupSchedule{
		ScheduleID: id, GroupJID: "120363000000000000@g.us", Message: "hi",
		Action: "close", Kind: kind, TimeHHMM: "22:00", DaysJSON: "[]",
		TimeZone: "Asia/Jakarta", NextRunAt: nextRunAt, Status: store.GroupSchedulePending,
	}
	if err := db.UpsertGroupSchedule(context.Background(), s); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func TestSchedulePassFiresAndAdvancesOnce(t *testing.T) {
	db := openSchedDB(t)
	ctx := context.Background()
	now := time.UnixMilli(1_000_000)
	seedSchedule(t, db, "sch_once", now.UnixMilli()-1000, "once")

	var fired []string
	act := func(_ context.Context, s store.GroupSchedule) error {
		fired = append(fired, s.ScheduleID)
		return nil
	}
	rep, err := DispatchDueGroupSchedules(ctx, db, act, now)
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	if len(fired) != 1 || rep.Fired != 1 {
		t.Fatalf("fired=%v rep=%+v, want 1", fired, rep)
	}
	// A one-shot must not fire again.
	rep, err = DispatchDueGroupSchedules(ctx, db, act, now)
	if err != nil || rep.Fired != 0 || len(fired) != 1 {
		t.Fatalf("second pass fired again: fired=%v rep=%+v err=%v", fired, rep, err)
	}
}

func TestSchedulePassFailureReleasesForRetry(t *testing.T) {
	db := openSchedDB(t)
	ctx := context.Background()
	now := time.UnixMilli(2_000_000)
	seedSchedule(t, db, "sch_fail", now.UnixMilli()-1000, "daily")

	act := func(_ context.Context, _ store.GroupSchedule) error { return errors.New("boom") }
	rep, err := DispatchDueGroupSchedules(ctx, db, act, now)
	if err != nil || rep.Failed != 1 || rep.Fired != 0 {
		t.Fatalf("fail pass rep=%+v err=%v", rep, err)
	}
	// Released to pending with a future next_run_at → not due immediately.
	due, _ := db.DueGroupSchedules(ctx, now.UnixMilli(), 10)
	if len(due) != 0 {
		t.Fatalf("failed schedule still due: %+v", due)
	}
	// After the retry delay it is due again and can succeed.
	ok := func(_ context.Context, _ store.GroupSchedule) error { return nil }
	rep, err = DispatchDueGroupSchedules(ctx, db, ok, now.Add(2*time.Minute))
	if err != nil || rep.Fired != 1 {
		t.Fatalf("retry pass did not fire: rep=%+v err=%v", rep, err)
	}
}

func TestSchedulePassRecoversStaleClaim(t *testing.T) {
	db := openSchedDB(t)
	ctx := context.Background()
	now := time.UnixMilli(3_000_000)
	seedSchedule(t, db, "sch_stale", now.UnixMilli()-1000, "daily")
	// Simulate a crash: claimed long ago, never advanced.
	if _, ok, err := db.ClaimGroupSchedule(ctx, "sch_stale", now.UnixMilli()-10*60_000); err != nil || !ok {
		t.Fatalf("pre-claim: ok=%v err=%v", ok, err)
	}
	rep, err := DispatchDueGroupSchedules(ctx, db, nil, now) // nil action: recover only
	if err != nil || rep.Recovered != 1 {
		t.Fatalf("recovery rep=%+v err=%v, want 1", rep, err)
	}
	due, _ := db.DueGroupSchedules(ctx, now.UnixMilli(), 10)
	if len(due) != 1 {
		t.Fatalf("recovered schedule not due: %+v", due)
	}
}

func TestSchedulePassCarriesDeadline(t *testing.T) {
	db := openSchedDB(t)
	now := time.UnixMilli(3_000_000)
	seedSchedule(t, db, "sch_deadline", now.UnixMilli()-1000, "once")

	var deadline time.Time
	act := func(ctx context.Context, _ store.GroupSchedule) error {
		d, ok := ctx.Deadline()
		if !ok {
			return errors.New("action ctx has no deadline")
		}
		deadline = d
		return nil
	}
	rep, err := DispatchDueGroupSchedules(context.Background(), db, act, now)
	if err != nil || rep.Fired != 1 {
		t.Fatalf("report = %+v err = %v", rep, err)
	}
	if rem := time.Until(deadline); rem <= 0 || rem > DeliveryPassBudget {
		t.Fatalf("action deadline %v out of budget (remaining %v)", deadline, rem)
	}
}

func TestSchedulePassBudgetCancelsBlockedAction(t *testing.T) {
	db := openSchedDB(t)
	now := time.UnixMilli(3_000_000)
	seedSchedule(t, db, "sch_blocked", now.UnixMilli()-1000, "once")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	act := func(actx context.Context, _ store.GroupSchedule) error {
		cancel() // stand in for the pass budget expiring mid-action
		<-actx.Done()
		return actx.Err()
	}
	if _, err := dispatchDueGroupSchedules(ctx, db, act, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("dispatch err = %v, want context.Canceled", err)
	}

	// Cancellation cannot release using the canceled context; preserve the
	// existing claim/recovery contract instead of declaring the send unsent.
	due, err := db.DueGroupSchedules(context.Background(), now.UnixMilli(), 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("cut action row must remain claimed: due=%+v err=%v", due, err)
	}
	recovered, err := db.RecoverStaleGroupSchedules(context.Background(), now.UnixMilli(), now.UnixMilli()+1)
	if err != nil || recovered != 1 {
		t.Fatalf("stale recovery = %d, %v; want 1", recovered, err)
	}
	due, err = db.DueGroupSchedules(context.Background(), now.UnixMilli(), 10)
	if err != nil || len(due) != 1 || due[0].ScheduleID != "sch_blocked" {
		t.Fatalf("post-recovery due=%+v err=%v", due, err)
	}
}

func TestNextGroupScheduleRunWeekly(t *testing.T) {
	s := store.GroupSchedule{Kind: "weekly", TimeHHMM: "09:00", TimeZone: "Asia/Jakarta", DaysJSON: `["senin"]`}
	now := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC) // Thursday
	next, done := NextGroupScheduleRun(s, now)
	if done {
		t.Fatal("weekly should not be done")
	}
	if next.Weekday() != time.Monday || !next.After(now) {
		t.Fatalf("weekly next = %v", next)
	}
}

func TestNextGroupScheduleRunOnceIsDone(t *testing.T) {
	s := store.GroupSchedule{Kind: "once", TimeHHMM: "22:00", TimeZone: "Asia/Jakarta"}
	if _, done := NextGroupScheduleRun(s, time.Now()); !done {
		t.Fatal("once schedule must be done after firing")
	}
}
