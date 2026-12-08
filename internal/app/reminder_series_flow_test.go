package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/jobs"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// reminderSeriesTapEvent builds the native-flow frame a phone sends for a
// tapped interactive button: params.id is the exact action string carried by the
// message, so ingest turns it back into a command exactly like typed text.
func reminderSeriesTapEvent(id, chat, sender, action string) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(sender)
	params, _ := json.Marshal(map[string]string{"id": action})
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID, IsFromMe: false},
			ID:            id, PushName: "tester", Timestamp: time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
				NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
					ParamsJSON: proto.String(string(params)),
				},
			},
		}},
	}
}

func wantLedger(t *testing.T, got, want []passiveLedgerRow) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("ledger = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ledger[%d] = %+v, want %+v (full %+v)", i, got[i], want[i], got)
		}
	}
}

// TestReminderSeriesActualNotificationTapLedger exercises the real production
// chain: a bounded series created through the live command runtime, its
// occurrence delivered by the real series dispatcher into the actual native-flow
// notification payload, and the real button ids tapped back through
// a.HandleInboundMessage (never a direct handler call). It proves the
// notification bills nothing, each real snooze/done/cancel tap bills exactly 1
// once, duplicates are free, and stale versions / foreign owners refund without
// mutating. The series and version ids are read off the actual payload.
func TestReminderSeriesActualNotificationTapLedger(t *testing.T) {
	a, _ := e2eApp(t)
	ctx := context.Background()
	interactive := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = interactive

	// Create the series through the real runtime command path.
	if got := a.HandleInboundMessage(ctx, dmEvent("sf-create", personalChat, personalUser, ".remind add tiap hari 8 pagi 3 kali|minum obat")); got != dispatch.ResultOK {
		t.Fatalf("series create dispatch = %v", got)
	}
	if len(interactive.sent) != 1 {
		t.Fatalf("create interactive DMs = %d, want one owner receipt", len(interactive.sent))
	}
	live, err := a.Store.ListReminders(ctx, personalUser, store.MaxActiveReminders)
	if err != nil || len(live) != 3 {
		t.Fatalf("occurrences = %d err=%v, want 3", len(live), err)
	}
	occ := live[0] // ListReminders orders by due_at, so this is the soonest
	if !store.ValidReminderSeriesID(occ.SeriesID) {
		t.Fatalf("series id = %q", occ.SeriesID)
	}

	// Deliver the first occurrence through the real dispatcher; capture the
	// actual notification payload and transport id.
	var msgs []*waE2E.Message
	var extraIDs []string
	send := func(_ context.Context, _ types.JID, msg *waE2E.Message, ex *whatsmeow.SendRequestExtra) (wa.SendResult, error) {
		msgs = append(msgs, msg)
		extraIDs = append(extraIDs, string(ex.ID))
		return wa.SendResult{ID: ex.ID}, nil
	}
	deliver := reminderOccurrenceDelivery(send, ".")
	rep, err := jobs.DispatchDueReminderOccurrences(ctx, a.Store, deliver, time.UnixMilli(occ.DueAt+1000))
	if err != nil || rep.Sent != 1 || len(msgs) != 1 {
		t.Fatalf("notification dispatch = %+v err=%v sends=%d, want one", rep, err, len(msgs))
	}
	ids := quickReplyIDs(t, msgs[0])
	if len(ids) != 3 || !strings.Contains(ids[0], "snooze") || !strings.Contains(ids[1], "done") || !strings.Contains(ids[2], "cancelseries") {
		t.Fatalf("notification buttons = %v", ids)
	}
	snoozeID, cancelID := ids[0], ids[2]
	doneV0 := ids[1]

	// Delivery is a notification only: it must not add a credit row.
	wantLedger(t, passiveLedger(t, a), []passiveLedgerRow{{Command: "remind", Cost: 1, Status: "committed"}})

	// A foreign owner (PN and LID) can neither complete nor see the occurrence:
	// each tap (in the foreign user's own chat) is a full refund with no effect.
	for i, foreign := range []string{"6287777777777@s.whatsapp.net", "999999999999999@lid"} {
		if got := a.HandleInboundMessage(ctx, reminderSeriesTapEvent(fmt.Sprintf("sf-foreign-%d", i), foreign, foreign, doneV0)); got != dispatch.ResultOK {
			t.Fatalf("foreign done %d = %v", i, got)
		}
	}

	// The real snooze tap moves only this occurrence +15m and bumps the version;
	// a duplicate of the same frame is free and stale versions refund untouched.
	snoozeEvt := reminderSeriesTapEvent("sf-snooze", personalChat, personalUser, snoozeID)
	if got := a.HandleInboundMessage(ctx, snoozeEvt); got != dispatch.ResultOK {
		t.Fatalf("snooze = %v", got)
	}
	snoozed, err := a.Store.GetReminder(ctx, personalUser, occ.ReminderID)
	if err != nil || snoozed.Status != store.ReminderPending || snoozed.OccurrenceVersion != 1 {
		t.Fatalf("snooze effect = %+v err=%v", snoozed, err)
	}
	if d := snoozed.DueAt - time.Now().UnixMilli(); d < 14*60*1000 || d > 16*60*1000 {
		t.Fatalf("snooze due offset = %d ms, want ~15m", d)
	}
	if got := a.HandleInboundMessage(ctx, snoozeEvt); got != dispatch.ResultDuplicate {
		t.Fatalf("duplicate snooze = %v", got)
	}
	if got := a.HandleInboundMessage(ctx, reminderSeriesTapEvent("sf-snooze-stale", personalChat, personalUser, snoozeID)); got != dispatch.ResultOK {
		t.Fatalf("stale snooze = %v", got)
	}
	if row, _ := a.Store.GetReminder(ctx, personalUser, occ.ReminderID); row.OccurrenceVersion != 1 {
		t.Fatalf("stale snooze mutated version: %+v", row)
	}

	// Re-dispatch at the snoozed due time: the new notification carries version
	// 1 in both its transport id and its buttons.
	msgs, extraIDs = nil, nil
	if rep, err := jobs.DispatchDueReminderOccurrences(ctx, a.Store, deliver, time.UnixMilli(snoozed.DueAt+1000)); err != nil || rep.Sent != 1 || len(msgs) != 1 {
		t.Fatalf("snoozed dispatch = %+v err=%v sends=%d", rep, err, len(msgs))
	}
	if extraIDs[0] != "RMD"+occ.ReminderID+"v1" {
		t.Fatalf("snoozed transport id = %q", extraIDs[0])
	}
	newIDs := quickReplyIDs(t, msgs[0])
	if !strings.HasSuffix(newIDs[1], " 1") {
		t.Fatalf("snoozed done button = %v, want version 1", newIDs[1])
	}

	// A stale-version done refunds; the actual new-version done closes the
	// occurrence for good.
	if got := a.HandleInboundMessage(ctx, reminderSeriesTapEvent("sf-done-stale", personalChat, personalUser, doneV0)); got != dispatch.ResultOK {
		t.Fatalf("stale done = %v", got)
	}
	if got := a.HandleInboundMessage(ctx, reminderSeriesTapEvent("sf-done", personalChat, personalUser, newIDs[1])); got != dispatch.ResultOK {
		t.Fatalf("done v1 = %v", got)
	}
	if row, _ := a.Store.GetReminder(ctx, personalUser, occ.ReminderID); row.Status != store.ReminderDone {
		t.Fatalf("done effect = %+v", row)
	}

	// The actual cancelseries button cancels the rest; a fresh repeat refunds.
	if got := a.HandleInboundMessage(ctx, reminderSeriesTapEvent("sf-cancel", personalChat, personalUser, cancelID)); got != dispatch.ResultOK {
		t.Fatalf("cancel = %v", got)
	}
	if s, err := a.Store.GetReminderSeries(ctx, personalUser, occ.SeriesID); err != nil || s.Status != store.ReminderSeriesCancelled {
		t.Fatalf("series = %+v err=%v", s, err)
	}
	if got := a.HandleInboundMessage(ctx, reminderSeriesTapEvent("sf-cancel-dup", personalChat, personalUser, cancelID)); got != dispatch.ResultOK {
		t.Fatalf("repeat cancel = %v", got)
	}

	// One create plus one row per genuinely delivered tap; a refunded row is the
	// no-change outcome. The notification itself wrote nothing.
	refunded := passiveLedgerRow{Command: "remind", Cost: 1, Refunded: 1, Status: "refunded"}
	wantLedger(t, passiveLedger(t, a), []passiveLedgerRow{
		{Command: "remind", Cost: 1, Status: "committed"}, // create
		refunded, // foreign done (PN)
		refunded, // foreign done (LID)
		{Command: "remind", Cost: 1, Status: "committed"}, // snooze
		refunded, // stale snooze
		refunded, // stale done
		{Command: "remind", Cost: 1, Status: "committed"}, // done (v1)
		{Command: "remind", Cost: 1, Status: "committed"}, // cancel series
		refunded, // repeat cancel
	})

	// The profile usage matches the committed rows exactly: only create + three
	// real taps were billed; the foreign sender was refunded back to full.
	if p, err := a.Store.GetProfile(ctx, personalUser); err != nil || p.PeriodCreditUsed != 4 || p.DailyCredits != 36 {
		t.Fatalf("owner credit = %+v err=%v, want used 4 / daily 36", p, err)
	}
	if p, err := a.Store.GetProfile(ctx, "6287777777777@s.whatsapp.net"); err != nil || p.PeriodCreditUsed != 0 || p.DailyCredits != 40 {
		t.Fatalf("foreign credit = %+v err=%v, want untouched", p, err)
	}
}

// TestAIReminderSeriesAddBilling proves the AI-bridged series create bills the
// same way as the one-shot bridge: the outer AI lease plus one child remind
// lease (never one per occurrence), owned by a single series; a redelivery
// re-charges nothing; an owner bypasses both leases; and an insufficient daily
// allowance refunds the outer lease without persisting any occurrence.
func TestAIReminderSeriesAddBilling(t *testing.T) {
	const seriesArgs = `{"action":"add","duration":"tiap hari 8 pagi 3 kali","text":"minum obat"}`
	ctx := context.Background()

	t.Run("one series charges parent and child once", func(t *testing.T) {
		a, _, p := personalActionApp(t, "remind", seriesArgs, ".rhin ingetin minum obat tiap hari")
		if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_remind") {
			t.Fatalf("remind not offered once as action_remind: reqs=%d", len(p.reqs))
		}
		rems, err := a.Store.ListReminders(ctx, personalUser, 10)
		if err != nil || len(rems) != 3 {
			t.Fatalf("occurrences = %d err=%v, want 3", len(rems), err)
		}
		sid := rems[0].SeriesID
		if !store.ValidReminderSeriesID(sid) {
			t.Fatalf("series id = %q", sid)
		}
		for _, r := range rems {
			if r.SeriesID != sid {
				t.Fatalf("occurrence split across series: %+v", r)
			}
		}
		rows := passiveLedger(t, a)
		if len(rows) != 2 ||
			rows[0].Command != "rhin" || rows[0].Cost != 1 || rows[0].Status != "committed" ||
			rows[1].Command != "remind" || rows[1].Cost != 1 || rows[1].Status != "committed" {
			t.Fatalf("ledger = %+v, want rhin(1)+remind(1)", rows)
		}
		// Same-frame redelivery is free and never re-runs the model.
		dup := dmEvent("personal-remind", personalChat, personalUser, ".rhin ingetin minum obat tiap hari")
		if got := a.HandleInboundMessage(ctx, dup); got != dispatch.ResultDuplicate {
			t.Fatalf("redelivery = %v, want Duplicate", got)
		}
		if len(p.reqs) != 1 || len(passiveLedger(t, a)) != 2 {
			t.Fatalf("redelivery recharged: provider=%d ledger=%+v", len(p.reqs), passiveLedger(t, a))
		}
	})

	t.Run("owner bypasses both leases", func(t *testing.T) {
		a, _ := e2eApp(t)
		if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
			fc.Owner = []string{personalUser}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_remind", seriesArgs))
		bridgeDispatch(t, a, dmEvent("sf-owner", personalChat, personalUser, ".rhin ingetin minum obat tiap hari"))
		rems, err := a.Store.ListReminders(ctx, personalUser, 10)
		if err != nil || len(rems) != 3 || len(p.reqs) != 1 || len(passiveLedger(t, a)) != 0 {
			t.Fatalf("owner reminders=%d err=%v provider=%d ledger=%+v", len(rems), err, len(p.reqs), passiveLedger(t, a))
		}
	})

	t.Run("insufficient child credit persists nothing and refunds the outer lease", func(t *testing.T) {
		a, _ := e2eApp(t)
		seed, err := a.Store.ReserveCredits(ctx, store.ReserveRequest{JID: personalUser, Command: "fixture", Cost: 39})
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Store.CommitReservation(ctx, seed.TxID, 0); err != nil {
			t.Fatal(err)
		}
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_remind", seriesArgs))
		bridgeDispatch(t, a, dmEvent("sf-insufficient", personalChat, personalUser, ".rhin ingetin minum obat tiap hari"))
		rems, err := a.Store.ListReminders(ctx, personalUser, 10)
		if err != nil || len(rems) != 0 || len(p.reqs) != 1 {
			t.Fatalf("reminders = %d err=%v provider=%d, want none/no-child", len(rems), err, len(p.reqs))
		}
		rows := passiveLedger(t, a)
		if len(rows) != 2 ||
			rows[0].Command != "fixture" || rows[0].Status != "committed" ||
			rows[1].Command != "rhin" || rows[1].Status != "refunded" || rows[1].Refunded != 1 {
			t.Fatalf("ledger = %+v", rows)
		}
		if got := passiveCommandCount(t, a, personalUser); got != 0 {
			t.Fatalf("command count = %d, want 0", got)
		}
	})
}
