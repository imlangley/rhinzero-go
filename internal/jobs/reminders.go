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
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// ErrAmbiguousReminderDelivery marks a recurring-series occurrence send whose
// outcome is unknown: the message crossed the socket boundary but no
// acknowledgement arrived. The app delivery layer joins it into the send error
// for a series occurrence so the dispatcher journals the row no-retry instead of
// requeueing a possible duplicate. Legacy one-shot sends never carry it and stay
// on the documented at-least-once retry path.
var ErrAmbiguousReminderDelivery = errors.New("jobs: ambiguous reminder delivery")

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

// ReminderDelivery is one validated reminder send handed to an
// OccurrenceSendFunc. It carries the whole row so a series occurrence can be
// rendered as a structured notification while a legacy one-shot still resolves
// to plain text.
type ReminderDelivery struct {
	Reminder  store.Reminder
	MessageID string
	Text      string
}

// OccurrenceSendFunc delivers one ReminderDelivery. The new production path uses
// it to distinguish a legacy one-shot (plain conversation) from a recurring
// series occurrence (native-flow notification with snooze/done/cancel buttons).
type OccurrenceSendFunc func(ctx context.Context, delivery ReminderDelivery) error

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
//
// This is the legacy one-shot entry point: it adapts a SendFunc into an
// OccurrenceSendFunc and runs the same shared pass,
// DispatchDueReminderOccurrences.
func DispatchDueReminders(ctx context.Context, db *store.DB, send SendFunc, now time.Time) (DispatchReport, error) {
	pctx, cancel := context.WithTimeout(ctx, DeliveryPassBudget)
	defer cancel()
	return dispatchDueReminders(pctx, db, send, now)
}

// DispatchDueReminderOccurrences runs the same pass as DispatchDueReminders but
// hands each claimed row to an OccurrenceSendFunc, so a recurring-series
// occurrence can be delivered as a structured notification. Budget and bounds
// are identical.
func DispatchDueReminderOccurrences(ctx context.Context, db *store.DB, send OccurrenceSendFunc, now time.Time) (DispatchReport, error) {
	pctx, cancel := context.WithTimeout(ctx, DeliveryPassBudget)
	defer cancel()
	return dispatchOccurrences(pctx, db, send, now)
}

// dispatchDueReminders adapts the legacy SendFunc API onto the shared pass so
// the existing tests and callers keep their behavior unchanged.
func dispatchDueReminders(ctx context.Context, db *store.DB, send SendFunc, now time.Time) (DispatchReport, error) {
	var occ OccurrenceSendFunc
	if send != nil {
		occ = func(ctx context.Context, d ReminderDelivery) error {
			return send(ctx, d.Reminder.ChatJID, d.MessageID, d.Text)
		}
	}
	return dispatchOccurrences(ctx, db, occ, now)
}

// dispatchOccurrences is the one pass body shared by both entry points; the
// caller owns the budget so a test can prove cancellation without waiting out
// DeliveryPassBudget.
func dispatchOccurrences(ctx context.Context, db *store.DB, send OccurrenceSendFunc, now time.Time) (DispatchReport, error) {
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

	// Without a sender (WA not attached), recover stale rows but coalesce and
	// claim nothing: the "latest missed only" collapse must not fire while
	// nothing can be delivered, and a claimed row would strand in 'sending'.
	if send == nil {
		due, err := db.DueReminders(ctx, nowMS, store.ReminderBatchLimit)
		if err != nil {
			return rep, err
		}
		rep.Checked = len(due)
		return rep, nil
	}

	// Collapse a downtime backlog to the newest still-pending occurrence per
	// active series before selecting due rows (operator card 2026-12-08):
	// older missed originals are cancelled, not replayed.
	if _, err := db.CoalesceMissedReminderOccurrences(ctx, nowMS); err != nil {
		return rep, err
	}

	due, err := db.DueReminders(ctx, nowMS, store.ReminderBatchLimit)
	if err != nil {
		return rep, err
	}
	rep.Checked = len(due)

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
		delivery := ReminderDelivery{
			Reminder:  claimed,
			MessageID: reminderOccurrenceMessageID(claimed),
			Text:      ReminderMessagePrefix + claimed.Text,
		}
		if err := send(ctx, delivery); err != nil {
			rep.Failed++
			// An ambiguous series send is journaled no-retry: replaying a
			// possibly-delivered occurrence would duplicate it. A store error
			// here leaves the row 'sending'; stale recovery then fails a series
			// occurrence closed (crash_unknown) without replaying it.
			if errors.Is(err, ErrAmbiguousReminderDelivery) {
				if uerr := db.MarkReminderDeliveryUnknown(ctx, claimed.ReminderID, nowMS); uerr != nil {
					return rep, uerr
				}
				continue
			}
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

// reminderOccurrenceMessageID adds the occurrence version to a series
// occurrence's transport ID when it has been snoozed: OccurrenceVersion > 0
// means a genuinely new send that must not be collapsed into the earlier message
// by a transport that honors caller-supplied IDs. Version 0 (legacy or a fresh
// series occurrence) keeps the plain stable ID.
func reminderOccurrenceMessageID(r store.Reminder) string {
	if r.OccurrenceVersion > 0 {
		return reminderMessageID(r.ReminderID) + "v" + strconv.FormatInt(r.OccurrenceVersion, 10)
	}
	return reminderMessageID(r.ReminderID)
}
