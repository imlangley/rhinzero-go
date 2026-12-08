package app

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func TestAIRemindAbsoluteCreditBoundaries(t *testing.T) {
	t.Run("verified owner bypasses both leases", func(t *testing.T) {
		a, _ := e2eApp(t)
		if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
			fc.Owner = []string{personalUser}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		args, due := remindAbsoluteArgs(t)
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_remind", args))
		bridgeDispatch(t, a, dmEvent("absolute-owner", personalChat, personalUser, ".rhin ingetin minum obat"))
		rems, err := a.Store.ListReminders(context.Background(), personalUser, 10)
		if err != nil || len(rems) != 1 || rems[0].DueAt != due || len(p.reqs) != 1 || len(passiveLedger(t, a)) != 0 {
			t.Fatalf("owner reminders=%+v err=%v provider=%d ledger=%+v", rems, err, len(p.reqs), passiveLedger(t, a))
		}
	})
	t.Run("insufficient child credit does not persist", func(t *testing.T) {
		ctx := context.Background()
		a, _ := e2eApp(t)
		seed, err := a.Store.ReserveCredits(ctx, store.ReserveRequest{JID: personalUser, Command: "fixture", Cost: 39})
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Store.CommitReservation(ctx, seed.TxID, 0); err != nil {
			t.Fatal(err)
		}
		args, _ := remindAbsoluteArgs(t)
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_remind", args))
		bridgeDispatch(t, a, dmEvent("absolute-insufficient", personalChat, personalUser, ".rhin ingetin minum obat"))
		rems, err := a.Store.ListReminders(ctx, personalUser, 10)
		if err != nil || len(rems) != 0 || len(p.reqs) != 1 {
			t.Fatalf("reminders=%+v err=%v provider=%d", rems, err, len(p.reqs))
		}
		rows := passiveLedger(t, a)
		if len(rows) != 2 || rows[0].Command != "fixture" || rows[0].Status != "committed" || rows[1].Command != "rhin" || rows[1].Status != "refunded" || rows[1].Refunded != 1 {
			t.Fatalf("insufficient child ledger=%+v", rows)
		}
		profile, err := a.Store.GetProfile(ctx, personalUser)
		if err != nil || profile.PeriodCreditUsed != 39 || profile.DailyCredits != 1 {
			t.Fatalf("credit=%+v, %v", profile, err)
		}
	})
}

func TestRemindAbsoluteAliasCredit(t *testing.T) {
	a, _ := e2eApp(t)
	due := time.Now().In(remindWIB()).Add(3 * time.Hour).Truncate(time.Minute)
	evt := dmEvent("absolute-alias", personalChat, personalUser, fmt.Sprintf(".reminder add %s|minum obat", due.Format("2006-01-02 15:04")))
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("alias dispatch=%v", got)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 1 || rows[0].Command != "reminder" || rows[0].Cost != 1 || rows[0].Status != "committed" {
		t.Fatalf("alias ledger=%+v", rows)
	}
	rems, err := a.Store.ListReminders(context.Background(), personalUser, 10)
	if err != nil || len(rems) != 1 || rems[0].DueAt != due.UnixMilli() {
		t.Fatalf("alias reminders=%+v err=%v", rems, err)
	}
}
