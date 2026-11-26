package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/jobs"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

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
