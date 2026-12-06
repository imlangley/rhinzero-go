// group_schedules.go — one dispatcher pass over due group schedules, driven by
// the parent's periodic janitor (no per-schedule goroutine or timer).
//
// v1 (helpers/Events/group.js `.schedule`) kept schedules in memory and armed a
// setTimeout per entry, so a restart lost every pending schedule. v2 persists
// them (migration 3) and runs this bounded pass on the shared janitor cadence:
// recover crash-stale claims, claim one due row at a time, run the action on a
// cancellable context OUTSIDE the transaction, then advance or release.
//
// Delivery is at-least-once, stated honestly:
//   - A due row is claimed (pending→sending) in one transaction before the
//     action, so two passes never fire the same row concurrently.
//   - A crash between claim and advance leaves a stale 'sending' row;
//     RecoverStaleGroupSchedules returns it to pending and it is retried.
//   - Attempts are bounded; after MaxGroupScheduleAttempts the row is marked
//     failed rather than retried forever.
package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// GroupScheduleAction performs one due schedule's effect: send the message
// and/or open/close the group. It runs OUTSIDE the store transaction on the
// pass's cancellable context. A non-nil error makes the pass release the row
// for retry; returning nil advances the schedule.
//
// Parent wiring (after handoff): build this over wa.Service.Sender() for the
// message and commands.GroupActionTransport for open/close, deriving the
// transport action from store.GroupSchedule.Action ("open"/"close"/"none").
type GroupScheduleAction func(ctx context.Context, s store.GroupSchedule) error

// GroupScheduleReport summarizes one pass.
type GroupScheduleReport struct {
	Checked   int   // due rows examined this pass
	Fired     int   // actions that succeeded and advanced
	Failed    int   // actions that errored and were released for retry
	Recovered int64 // stale 'sending' rows returned to pending
}

// DispatchDueGroupSchedules runs one bounded pass. A nil action recovers stale
// claims and reports due rows but fires nothing (WA not attached): claiming
// then skipping would strand rows in 'sending' until stale recovery. A pass cut
// by DeliveryPassBudget mid-action leaves the claimed row to the same stale
// recovery path.
func DispatchDueGroupSchedules(ctx context.Context, db *store.DB, act GroupScheduleAction, now time.Time) (GroupScheduleReport, error) {
	pctx, cancel := context.WithTimeout(ctx, DeliveryPassBudget)
	defer cancel()
	return dispatchDueGroupSchedules(pctx, db, act, now)
}

// dispatchDueGroupSchedules is the pass body; the caller owns the budget so a
// test can prove cancellation without waiting out DeliveryPassBudget.
func dispatchDueGroupSchedules(ctx context.Context, db *store.DB, act GroupScheduleAction, now time.Time) (GroupScheduleReport, error) {
	if db == nil {
		return GroupScheduleReport{}, fmt.Errorf("jobs: group schedules need a store")
	}
	nowMS := now.UnixMilli()
	var rep GroupScheduleReport

	recovered, err := db.RecoverStaleGroupSchedules(ctx, nowMS-store.GroupScheduleStaleClaimAfter, nowMS)
	if err != nil {
		return rep, err
	}
	rep.Recovered = recovered

	due, err := db.DueGroupSchedules(ctx, nowMS, 50)
	if err != nil {
		return rep, err
	}
	rep.Checked = len(due)
	if act == nil {
		return rep, nil
	}

	for _, s := range due {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		claimed, ok, err := db.ClaimGroupSchedule(ctx, s.ScheduleID, nowMS)
		if err != nil {
			return rep, err
		}
		if !ok {
			continue // another pass won the row
		}
		if err := act(ctx, claimed); err != nil {
			rep.Failed++
			if rerr := db.ReleaseGroupScheduleFailure(ctx, claimed.ScheduleID, err.Error(),
				nowMS+store.GroupScheduleRetryDelayMS, nowMS); rerr != nil {
				return rep, rerr
			}
			continue
		}
		next, done := NextGroupScheduleRun(claimed, now)
		if err := db.AdvanceGroupSchedule(ctx, claimed.ScheduleID, next.UnixMilli(), done); err != nil {
			return rep, err
		}
		rep.Fired++
	}
	return rep, nil
}

// NextGroupScheduleRun computes a fired schedule's next run and whether it is
// exhausted. daily → next occurrence of HH:MM; weekly → next matching weekday
// (first entry of days_json); once → done.
func NextGroupScheduleRun(s store.GroupSchedule, now time.Time) (time.Time, bool) {
	loc := groups.LocationForTimeZone(s.TimeZone)
	hh, mm, ok := groups.ParseHHMM(s.TimeHHMM)
	if !ok {
		return now, true // unparseable time: retire rather than loop
	}
	switch s.Kind {
	case "once":
		return now, true
	case "weekly":
		if wd, ok := firstWeekday(s.DaysJSON); ok {
			return groups.NextWeeklyRun(now, wd, hh, mm, loc), false
		}
		return groups.NextDailyRun(now, hh, mm, loc), false
	default: // daily
		return groups.NextDailyRun(now, hh, mm, loc), false
	}
}

// firstWeekday reads the first weekday token from a days_json array. Tokens are
// v1 day names (minggu..sabtu) or 0..6.
func firstWeekday(daysJSON string) (time.Weekday, bool) {
	var days []string
	if err := json.Unmarshal([]byte(daysJSON), &days); err != nil || len(days) == 0 {
		return 0, false
	}
	return groups.ParseWeekday(days[0])
}
