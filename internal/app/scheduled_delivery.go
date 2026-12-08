package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/diagnostics"
	"github.com/imlangley/rhinzero-go/internal/jobs"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// reminderOccurrenceDelivery is the structured counterpart of reminderDelivery.
// A legacy one-shot (SeriesID == "") is delivered as the same plain conversation
// text; a recurring-series occurrence is delivered as a native-flow notification
// with snooze/done/cancel-series buttons carrying the live command prefix, so a
// tap routes through the normal inbound parser.
func reminderOccurrenceDelivery(send func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wa.SendResult, error), prefix string) jobs.OccurrenceSendFunc {
	if prefix == "" {
		prefix = "."
	}
	return func(ctx context.Context, d jobs.ReminderDelivery) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		jid, err := types.ParseJID(d.Reminder.ChatJID)
		if err != nil || jid.User == "" || (jid.Server != types.DefaultUserServer && jid.Server != types.HiddenUserServer) {
			return errors.New("app: reminder target is not a personal chat")
		}
		if send == nil || d.MessageID == "" {
			return errors.New("app: reminder transport or message ID unavailable")
		}
		// Scheduled bot output is isolated (no human origin) but still tagged so
		// the transcript shows which reminder produced it. The observer records
		// it as unsolicited outbound with the actual target hash.
		ctx = diagnostics.WithTrace(ctx, diagnostics.Trace{Chat: observability.HashSender(jid.String()), Command: "reminder", RequestID: d.MessageID})
		if d.Reminder.SeriesID == "" {
			_, err := send(ctx, jid, &waE2E.Message{Conversation: proto.String(d.Text)}, &whatsmeow.SendRequestExtra{ID: d.MessageID})
			if err != nil {
				return fmt.Errorf("app: reminder send: %w", err)
			}
			return nil
		}
		version := strconv.FormatInt(d.Reminder.OccurrenceVersion, 10)
		body := d.Text + "\n\n" + fmt.Sprintf("Reminder berulang %s • ke-%d", d.Reminder.SeriesID, d.Reminder.OccurrenceIndex)
		msg, err := interactive.BuildNativeFlowQuickReplies("REMINDER", body, "", []interactive.QuickReply{
			{Title: "Tunda 15 menit", ID: prefix + "remind snooze " + d.Reminder.ReminderID + " " + version},
			{Title: "Selesai", ID: prefix + "remind done " + d.Reminder.ReminderID + " " + version},
			{Title: "Batal seri", ID: prefix + "remind cancelseries " + d.Reminder.SeriesID},
		})
		if err != nil {
			return fmt.Errorf("app: reminder notification build: %w", err)
		}
		extra := interactive.SendRequestExtraOf(jid, msg)
		extra.ID = d.MessageID
		if _, err := send(ctx, jid, msg, &extra); err != nil {
			if wa.IsSendAmbiguous(err) {
				return errors.Join(jobs.ErrAmbiguousReminderDelivery, fmt.Errorf("app: reminder notification send: %w", err))
			}
			return fmt.Errorf("app: reminder notification send: %w", err)
		}
		return nil
	}
}

// personalReminderPrefix resolves the live command prefix used by reminder
// notification buttons, falling back to "." like v1 and the inbound default.
func personalReminderPrefix(a *App) string {
	if a != nil && a.ConfigMgr != nil {
		if snap := a.ConfigMgr.Snapshot(); snap != nil && len(snap.Cfg.Prefixes) > 0 {
			if p := strings.TrimSpace(snap.Cfg.Prefixes[0]); p != "" {
				return p
			}
		}
	}
	return "."
}

func reminderDelivery(send func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wa.SendResult, error)) jobs.SendFunc {
	return func(ctx context.Context, chat, id, text string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		jid, err := types.ParseJID(chat)
		if err != nil || jid.User == "" || (jid.Server != types.DefaultUserServer && jid.Server != types.HiddenUserServer) {
			return errors.New("app: reminder target is not a personal chat")
		}
		if send == nil || id == "" {
			return errors.New("app: reminder transport or message ID unavailable")
		}
		_, err = send(ctx, jid, &waE2E.Message{Conversation: proto.String(text)}, &whatsmeow.SendRequestExtra{ID: id})
		if err != nil {
			return fmt.Errorf("app: reminder send: %w", err)
		}
		return nil
	}
}

func groupScheduleDelivery(transport commands.GroupActionTransport, send func(context.Context, types.JID, string) (wa.SendResult, error)) jobs.GroupScheduleAction {
	return func(ctx context.Context, schedule store.GroupSchedule) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		jid, err := types.ParseJID(schedule.GroupJID)
		if err != nil || jid.User == "" || jid.Server != types.GroupServer {
			return errors.New("app: schedule target is not a group")
		}
		if schedule.Message != "" && send == nil {
			return errors.New("app: schedule message transport unavailable")
		}
		// Tag the scheduled message (if any) for the transcript; the action-only
		// path sends nothing and the trace is simply unused.
		ctx = diagnostics.WithTrace(ctx, diagnostics.Trace{Chat: observability.HashSender(jid.String()), Command: "schedule", RequestID: schedule.ScheduleID})
		switch schedule.Action {
		case "open", "close":
			if transport == nil {
				return errors.New("app: schedule group transport unavailable")
			}
			if err := transport.GroupSetOpen(ctx, schedule.GroupJID, schedule.Action == "close"); err != nil {
				return fmt.Errorf("app: schedule group action: %w", err)
			}
		case "none":
		default:
			return errors.New("app: unsupported schedule action")
		}
		if schedule.Message != "" {
			if _, err := send(ctx, jid, schedule.Message); err != nil {
				return fmt.Errorf("app: schedule send: %w", err)
			}
		}
		return nil
	}
}
