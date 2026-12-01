package app

import (
	"context"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// TestChecklistDirectDMReceiptFailureNoReplay: a direct .checklist add whose
// DM receipt fails keeps the one durable row, refunds the lease truthfully and
// journals no-retry, so a redelivery cannot create a second list or charge.
func TestChecklistDirectDMReceiptFailureNoReplay(t *testing.T) {
	a, _ := e2eApp(t)
	a.Dispatcher.Reply = alwaysFailReply{}
	evt := dmEvent("checklist-direct-dm", personalChat, personalUser, ".checklist add Belanja|beras")

	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch=%v, want Failed", got)
	}
	lists, err := a.Store.ListChecklists(context.Background(), personalUser, 10)
	if err != nil || len(lists) != 1 {
		t.Fatalf("first attempt lists=%+v err=%v, want one", lists, err)
	}
	assertRefundedLease(t, a, "checklist")

	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery=%v, want Duplicate (no replay after a completed write)", got)
	}
	lists, err = a.Store.ListChecklists(context.Background(), personalUser, 10)
	if err != nil || len(lists) != 1 {
		t.Fatalf("replayed lists=%+v err=%v, want one", lists, err)
	}
	assertRefundedLease(t, a, "checklist")
}

// TestRemindDirectDMReceiptFailureNoReplay: the same durable-create fence for a
// direct .remind add whose DM receipt fails.
func TestRemindDirectDMReceiptFailureNoReplay(t *testing.T) {
	a, _ := e2eApp(t)
	a.Dispatcher.Reply = alwaysFailReply{}
	evt := dmEvent("remind-direct-dm", personalChat, personalUser, ".remind add 10 menit|minum obat")

	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch=%v, want Failed", got)
	}
	rems, err := a.Store.ListReminders(context.Background(), personalUser, 10)
	if err != nil || len(rems) != 1 {
		t.Fatalf("first attempt reminders=%+v err=%v, want one", rems, err)
	}
	assertRefundedLease(t, a, "remind")

	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery=%v, want Duplicate (no replay after a completed write)", got)
	}
	rems, err = a.Store.ListReminders(context.Background(), personalUser, 10)
	if err != nil || len(rems) != 1 {
		t.Fatalf("replayed reminders=%+v err=%v, want one", rems, err)
	}
	assertRefundedLease(t, a, "remind")
}

// TestChecklistBridgedDMReceiptFailureNoReplay: the bridged action in a DM with
// a failing receipt keeps one list, refunds both leases and does not replay.
func TestChecklistBridgedDMReceiptFailureNoReplay(t *testing.T) {
	a, _ := e2eApp(t)
	a.Dispatcher.Reply = alwaysFailReply{}
	bridgeWireAction(t, a, bridgeActionCall(t, "action_checklist",
		`{"action":"add","title":"Belanja","items":["beras"]}`))
	evt := dmEvent("checklist-bridged-dm", personalChat, personalUser, ".rhin simpan checklist belanja: beras")

	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch=%v, want Failed", got)
	}
	lists, err := a.Store.ListChecklists(context.Background(), personalUser, 10)
	if err != nil || len(lists) != 1 {
		t.Fatalf("first attempt lists=%+v err=%v, want one", lists, err)
	}
	assertRefundedLease(t, a, "checklist")

	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery=%v, want Duplicate", got)
	}
	lists, err = a.Store.ListChecklists(context.Background(), personalUser, 10)
	if err != nil || len(lists) != 1 {
		t.Fatalf("replayed lists=%+v err=%v, want one", lists, err)
	}
	assertRefundedLease(t, a, "checklist")
}

// TestRemindBridgedDMReceiptFailureNoReplay: bridged action_remind DM control.
func TestRemindBridgedDMReceiptFailureNoReplay(t *testing.T) {
	a, _ := e2eApp(t)
	a.Dispatcher.Reply = alwaysFailReply{}
	bridgeWireAction(t, a, bridgeActionCall(t, "action_remind",
		`{"action":"add","duration":"10 menit","text":"minum obat"}`))
	evt := dmEvent("remind-bridged-dm", personalChat, personalUser, ".rhin ingetin minum obat 10 menit lagi")

	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch=%v, want Failed", got)
	}
	rems, err := a.Store.ListReminders(context.Background(), personalUser, 10)
	if err != nil || len(rems) != 1 {
		t.Fatalf("first attempt reminders=%+v err=%v, want one", rems, err)
	}
	assertRefundedLease(t, a, "remind")

	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery=%v, want Duplicate", got)
	}
	rems, err = a.Store.ListReminders(context.Background(), personalUser, 10)
	if err != nil || len(rems) != 1 {
		t.Fatalf("replayed reminders=%+v err=%v, want one", rems, err)
	}
	assertRefundedLease(t, a, "remind")
}

// assertRefundedLease checks the real ledger: the failed delivery refunded the
// lease in full, the named command has exactly one row and no extra charge
// exists for the same frame.
func assertRefundedLease(t *testing.T, a *App, command string) {
	t.Helper()
	named := 0
	for _, row := range passiveLedger(t, a) {
		if row.Command != command && row.Command != "rhin" {
			continue
		}
		if row.Command == command {
			named++
		}
		if row.Status != "refunded" || row.Refunded != row.Cost {
			t.Fatalf("ledger row %+v, want a full refund", row)
		}
	}
	if named != 1 {
		t.Fatalf("%s ledger rows=%d, want exactly one (no second charge)", command, named)
	}
}
