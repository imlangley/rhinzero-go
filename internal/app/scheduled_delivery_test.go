package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/jobs"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

func TestReminderDeliveryPassesStableIDAcrossRetry(t *testing.T) {
	a, _ := e2eApp(t)
	ctx := context.Background()
	now := time.Now()
	const owner = "6281111111111@s.whatsapp.net"
	r, err := a.Store.CreateReminder(ctx, store.CreateReminderInput{
		OwnerJID: owner, ChatJID: owner, SourceChatJID: owner, Text: "fixture reminder", DueAt: now.UnixMilli(),
	}, now.Add(-time.Hour).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	send := reminderOccurrenceDelivery(func(sendCtx context.Context, to types.JID, msg *waE2E.Message, extra *whatsmeow.SendRequestExtra) (wa.SendResult, error) {
		if sendCtx == nil || to.String() != owner || msg.GetConversation() != jobs.ReminderMessagePrefix+r.Text || extra == nil {
			t.Fatal("reminder transport lost context, target or payload")
		}
		if _, ok := sendCtx.Deadline(); !ok {
			t.Fatal("reminder transport lost the delivery pass budget")
		}
		ids = append(ids, extra.ID)
		if len(ids) == 1 {
			return wa.SendResult{}, errors.New("send failed")
		}
		return wa.SendResult{ID: extra.ID}, nil
	}, ".")
	first, err := jobs.DispatchDueReminderOccurrences(ctx, a.Store, send, now)
	if err != nil || first.Failed != 1 || first.Sent != 0 {
		t.Fatalf("first pass = %+v err=%v", first, err)
	}
	second, err := jobs.DispatchDueReminderOccurrences(ctx, a.Store, send, now.Add(time.Duration(store.ReminderRetryDelayMS+1)*time.Millisecond))
	if err != nil || second.Sent != 1 || len(ids) != 2 || ids[0] == "" || ids[0] != ids[1] {
		t.Fatalf("retry = %+v ids=%v err=%v", second, ids, err)
	}
}

func TestReminderDeliveryRejectsInvalidAndCanceledTargets(t *testing.T) {
	calls := 0
	send := reminderOccurrenceDelivery(func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wa.SendResult, error) {
		calls++
		return wa.SendResult{}, nil
	}, ".")
	for _, target := range []string{"invalid", "120363000000@g.us", "status@broadcast", "@lid"} {
		if err := send(context.Background(), jobs.ReminderDelivery{Reminder: store.Reminder{ChatJID: target}, MessageID: "RMDfixture", Text: "fixture"}); err == nil {
			t.Fatalf("invalid target accepted: %s", target)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := send(ctx, jobs.ReminderDelivery{Reminder: store.Reminder{ChatJID: "6281111111111@s.whatsapp.net"}, MessageID: "RMDfixture", Text: "fixture"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel = %v", err)
	}
	if calls != 0 {
		t.Fatal("invalid/canceled reminder reached transport")
	}
}

type scheduleTransport struct {
	*fakeEnforcement
	locked []bool
	err    error
}

func (s *scheduleTransport) GroupSetOpen(_ context.Context, _ string, locked bool) error {
	s.locked = append(s.locked, locked)
	return s.err
}

func TestGroupScheduleDeliveryFailureRetriesBeforeAdvance(t *testing.T) {
	a, _ := e2eApp(t)
	ctx := context.Background()
	now := time.Now()
	s := store.GroupSchedule{ScheduleID: "sch_fixture", GroupJID: "120363000000@g.us", Message: "fixture", Action: "close", Kind: "once", TimeHHMM: "00:00", NextRunAt: now.UnixMilli(), Status: store.GroupSchedulePending}
	if err := a.Store.UpsertGroupSchedule(ctx, s); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("group action failed")
	transport := &scheduleTransport{fakeEnforcement: &fakeEnforcement{}, err: cause}
	sends := 0
	deliver := groupScheduleDelivery(transport, func(sendCtx context.Context, to types.JID, text string) (wa.SendResult, error) {
		sends++
		if sendCtx == nil || to.String() != s.GroupJID || text != s.Message {
			t.Fatal("schedule transport lost context or payload")
		}
		if _, ok := sendCtx.Deadline(); !ok {
			t.Fatal("schedule transport lost the delivery pass budget")
		}
		return wa.SendResult{}, nil
	})
	first, err := jobs.DispatchDueGroupSchedules(ctx, a.Store, deliver, now)
	if err != nil || first.Failed != 1 || first.Fired != 0 || sends != 0 {
		t.Fatalf("failed action = %+v sends=%d err=%v", first, sends, err)
	}
	transport.err = nil
	second, err := jobs.DispatchDueGroupSchedules(ctx, a.Store, deliver, now.Add(time.Duration(store.GroupScheduleRetryDelayMS+1)*time.Millisecond))
	if err != nil || second.Fired != 1 || sends != 1 || len(transport.locked) != 2 || !transport.locked[0] || !transport.locked[1] {
		t.Fatalf("retry = %+v locked=%v sends=%d err=%v", second, transport.locked, sends, err)
	}
	var status string
	if err := a.Store.QueryRowContext(ctx, `SELECT status FROM group_schedules WHERE schedule_id = ?`, s.ScheduleID).Scan(&status); err != nil || status != store.GroupScheduleDone {
		t.Fatalf("schedule not advanced: status=%s err=%v", status, err)
	}
}

func TestGroupScheduleDeliveryValidatesBeforeEffect(t *testing.T) {
	transport := &scheduleTransport{fakeEnforcement: &fakeEnforcement{}}
	deliver := groupScheduleDelivery(transport, nil)
	for _, s := range []store.GroupSchedule{
		{GroupJID: "6281111111111@s.whatsapp.net", Action: "close"},
		{GroupJID: "120363000000@g.us", Action: "close", Message: "fixture"},
		{GroupJID: "120363000000@g.us", Action: "invalid"},
	} {
		if err := deliver(context.Background(), s); err == nil {
			t.Fatal("invalid schedule accepted")
		}
	}
	if len(transport.locked) != 0 {
		t.Fatal("invalid schedule performed group mutation")
	}
}
