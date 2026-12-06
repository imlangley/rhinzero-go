// reminders.go — one dispatcher pass over due personal reminders, driven by
// the parent's periodic janitor (Registered as a cleanup callback).
//
// v1 ran services/personal/reminderDispatcher.js on a 30s setInterval with an
// isDispatching guard; pick the due rows, claim one at a time, send, mark sent
// (or release after a failure). v2 keeps that shape but runs on the shared
// janitor cadence the parent already owns, so there is no per-reminder timer
// or goroutine.
//
// Delivery is at-least-once, stated honestly:
//   - A due row is claimed (pending→sending) in one transaction before the
//     send, so two dispatcher passes never send the same row concurrently.
//   - A crash between the claim and the sent-mark leaves a stale 'sending'
//     row; RecoverStaleReminders returns it to 'pending' and it is retried.
//   - The retry carries a stable, reminder-derived message ID. A transport
//     that honors it (whatsmeow SendRequestExtra.ID) collapses the resend into
//     the same message; one that ignores it produces a bounded duplicate. The
//     dispatcher never claims exactly-once.
package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// ReminderMessagePrefix is v1 formatReminderMessage's heading.
const ReminderMessagePrefix = "reminder lu nih:\n\n"

// SendFunc delivers one validated reminder message to chatJID.
//
// messageID is stable and reminder-derived: the same reminder retried after a
// crash reuses it, so a transport that honors caller-supplied IDs (whatsmeow
// SendRequestExtra.ID) makes the resend idempotent. A transport that ignores
// it will deliver a duplicate; that is the documented at-least-once boundary.
//
// Parent wiring: v1 started the dispatcher on a 30s interval
// (DEFAULT_REMINDER_DISPATCH_INTERVAL_MS) once WhatsApp was up. v2 runs it as
// a janitor cleanup callback, so it inherits the janitor's 1m SweepInterval;
// register it only while WA is present, and build the real sender over
// wa.Service.Sender(), passing messageID as SendRequestExtra.ID.
type SendFunc func(ctx context.Context, chatJID, messageID, text string) error

// DispatchReport summarizes one pass.
type DispatchReport struct {
	Checked   int // due rows examined this pass
	Sent      int
	Failed    int
	Recovered int64 // stale 'sending' rows returned to pending
}

// DeliveryPassBudget bounds one reminder or group-schedule pass so a slow
// transport cannot hold the shared janitor for the whole batch. It sits above
// whatsmeow's 75s default request timeout (one slow send can finish) but below
// two, capping the worst case at roughly one provider timeout per pass.
const DeliveryPassBudget = 90 * time.Second

// DispatchDueReminders runs one pass: recover crash-stale claims, then claim
// and send up to ReminderBatchLimit due reminders. A send error bumps the
// attempt and backdates the retry; after MaxReminderSendAttempts the reminder
// is marked failed. The transaction is never held across a send. A pass cut by
// DeliveryPassBudget mid-send leaves that claimed row to stale-claim recovery,
// exactly like shutdown cancellation does today; the stable message ID keeps
// the retry on the documented at-least-once boundary.
func DispatchDueReminders(ctx context.Context, db *store.DB, send SendFunc, now time.Time) (DispatchReport, error) {
	pctx, cancel := context.WithTimeout(ctx, DeliveryPassBudget)
	defer cancel()
	return dispatchDueReminders(pctx, db, send, now)
}

// dispatchDueReminders is the pass body; the caller owns the budget so a test
// can prove cancellation without waiting out DeliveryPassBudget.
func dispatchDueReminders(ctx context.Context, db *store.DB, send SendFunc, now time.Time) (DispatchReport, error) {
	if db == nil {
		return DispatchReport{}, fmt.Errorf("jobs: reminders need a store")
	}
	nowMS := now.UnixMilli()
	var rep DispatchReport

	recovered, err := db.RecoverStaleReminders(ctx, nowMS-store.ReminderStaleClaimAfterMS, nowMS)
	if err != nil {
		return rep, err
	}
	rep.Recovered = recovered

	due, err := db.DueReminders(ctx, nowMS, store.ReminderBatchLimit)
	if err != nil {
		return rep, err
	}
	rep.Checked = len(due)

	// Without a sender (WA not attached), recover stale rows but claim nothing:
	// claiming then skipping would strand rows in 'sending' until stale recovery.
	if send == nil {
		return rep, nil
	}

	for _, r := range due {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		claimed, ok, err := db.ClaimReminder(ctx, r.ReminderID, nowMS)
		if err != nil {
			return rep, err
		}
		if !ok {
			continue // another pass won the row
		}
		text := ReminderMessagePrefix + claimed.Text
		if err := send(ctx, claimed.ChatJID, reminderMessageID(claimed.ReminderID), text); err != nil {
			rep.Failed++
			if rerr := db.ReleaseReminderFailure(ctx, claimed.ReminderID,
				err.Error(), nowMS+store.ReminderRetryDelayMS, nowMS); rerr != nil {
				return rep, rerr
			}
			continue
		}
		rep.Sent++
		// Use the injected clock so a test's virtual time is reproducible (v1
		// used new Date(); the tick time is within the same window here).
		if err := db.MarkReminderSent(ctx, claimed.ReminderID, nowMS); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

// reminderMessageID is the stable transport ID for one reminder. It is derived
// from the reminder ID so a retry reuses it; WhatsApp IDs are opaque strings,
// so the "RMD" tag keeps it recognisable in logs without colliding with the
// reminder's own public id.
func reminderMessageID(reminderID string) string { return "RMD" + reminderID }
