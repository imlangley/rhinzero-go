package app

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// remindWIB mirrors commands.wibZone (unexported): the fixed +7 operator clock
// absolute reminder times resolve in.
func remindWIB() *time.Location { return time.FixedZone("WIB", 7*60*60) }

// remindAbsoluteArgs builds an action_remind "add" payload whose duration is an
// absolute WIB "YYYY-MM-DD HH:mm" three hours ahead, so it lands in the
// 30s..365d window no matter when the test runs.
func remindAbsoluteArgs(t *testing.T) (args string, dueAtMS int64) {
	t.Helper()
	target := time.Now().In(remindWIB()).Add(3 * time.Hour).Truncate(time.Minute)
	return fmt.Sprintf(`{"action":"add","duration":"%s","text":"minum obat"}`, target.Format("2006-01-02 15:04")), target.UnixMilli()
}

// TestAIRemindAbsoluteOneShot proves the bridged action_remind absolute path end
// to end: an absolute WIB duration is stored as the resolved due time, charged
// as the outer AI lease plus the child remind lease (usage 2), and a redelivery
// neither re-charges nor writes twice. A bad explicit time is a no-work usage:
// both leases refund and nothing is stored. (The parser itself is proven in
// commands/personal_time_test.go; this is the integration seam.)
func TestAIRemindAbsoluteOneShot(t *testing.T) {
	t.Run("absolute stores resolved due time and charges both leases", func(t *testing.T) {
		args, dueAtMS := remindAbsoluteArgs(t)
		a, _, p := personalActionApp(t, "remind", args, ".rhin ingetin minum obat")
		if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_remind") {
			t.Fatalf("remind not offered once: reqs=%d", len(p.reqs))
		}
		rems, err := a.Store.ListReminders(context.Background(), personalUser, 10)
		if err != nil || len(rems) != 1 {
			t.Fatalf("reminders=%+v err=%v, want one", rems, err)
		}
		if rems[0].DueAt != dueAtMS || strings.TrimSpace(rems[0].Text) != "minum obat" {
			t.Fatalf("stored reminder=%+v, want dueAt=%d text=%q", rems[0], dueAtMS, "minum obat")
		}
		rows := passiveLedger(t, a)
		if len(rows) != 2 ||
			rows[0].Command != "rhin" || rows[0].Cost != 1 || rows[0].Status != "committed" ||
			rows[1].Command != "remind" || rows[1].Cost != 1 || rows[1].Status != "committed" {
			t.Fatalf("ledger=%+v, want committed rows rhin(1)+remind(1), usage 2", rows)
		}
	})

	t.Run("duplicate redelivery re-charges nothing", func(t *testing.T) {
		args, _ := remindAbsoluteArgs(t)
		a, _ := e2eApp(t)
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_remind", args))
		evt := dmEvent("remind-abs-dup", personalChat, personalUser, ".rhin ingetin minum obat")
		bridgeDispatch(t, a, evt)

		if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultDuplicate {
			t.Fatalf("redelivery=%v, want Duplicate", got)
		}
		if len(p.reqs) != 1 {
			t.Fatalf("provider calls=%d after redelivery, want one", len(p.reqs))
		}
		rems, err := a.Store.ListReminders(context.Background(), personalUser, 10)
		if err != nil || len(rems) != 1 {
			t.Fatalf("reminders=%+v err=%v, want one", rems, err)
		}
		if rows := passiveLedger(t, a); len(rows) != 2 {
			t.Fatalf("ledger=%+v, want exactly the two original leases", rows)
		}
	})

	t.Run("bad explicit time is a no-work refund of both leases", func(t *testing.T) {
		a, replies, p := personalActionApp(t, "remind",
			`{"action":"add","duration":"besok jam 25:00","text":"minum obat"}`,
			".rhin ingetin minum obat besok")
		if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_remind") {
			t.Fatalf("remind not offered once: reqs=%d", len(p.reqs))
		}
		if rems, err := a.Store.ListReminders(context.Background(), personalUser, 10); err != nil || len(rems) != 0 {
			t.Fatalf("bad time stored reminders=%+v err=%v, want none", rems, err)
		}
		rows := passiveLedger(t, a)
		if len(rows) != 2 ||
			rows[0].Command != "rhin" || rows[0].Status != "refunded" || rows[0].Refunded != rows[0].Cost ||
			rows[1].Command != "remind" || rows[1].Status != "refunded" || rows[1].Refunded != rows[1].Cost {
			t.Fatalf("ledger=%+v, want both leases fully refunded", rows)
		}
		if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "durasi reminder ga kebaca") {
			t.Fatalf("replies=%q, want one bad-duration hint", replies.texts)
		}
		if passiveCommandCount(t, a, personalUser) != 0 {
			t.Fatal("bad-time action counted a command")
		}
	})
}
