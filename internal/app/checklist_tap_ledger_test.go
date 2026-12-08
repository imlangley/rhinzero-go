package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestChecklistOutboundTapLedgerAndStableItem(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(fmt.Sprintf("native=%v", native), func(t *testing.T) {
			ctx := context.Background()
			a, replies := e2eApp(t)
			out := &captureInteractive{}
			a.pending.cmdDeps.InteractiveSender = out
			const user = "6282222222222@s.whatsapp.net"
			const foreign = "6283333333333@s.whatsapp.net"
			c, err := a.Store.CreateChecklist(ctx, user, "Private list", []string{"one", "two", "three"}, time.Now().UnixMilli())
			if err != nil {
				t.Fatal(err)
			}
			if got := a.HandleInboundMessage(ctx, dmEvent("check-show", user, user, ".checklist show "+c.ChecklistID)); got != dispatch.ResultOK {
				t.Fatalf("show = %v", got)
			}
			if len(out.sent) != 1 || len(replies.texts) != 0 {
				t.Fatalf("show interactive=%d text=%v", len(out.sent), replies.texts)
			}
			var doneID, deleteID string
			for _, row := range packListRows(t, out.sent[0]) {
				if strings.Contains(row.ID, "checklist done "+c.ChecklistID+" 1") {
					doneID = row.ID
				}
				if strings.Contains(row.ID, "checklist deleteitem "+c.ChecklistID+" 2") {
					deleteID = row.ID
				}
			}
			if doneID == "" || deleteID == "" {
				t.Fatalf("actual outbound IDs missing: done=%q delete=%q", doneID, deleteID)
			}
			tap := func(id, sender, action string) dispatch.Result {
				evt := dmEvent(id, sender, sender, "")
				if native {
					params, err := json.Marshal(map[string]string{"id": action})
					if err != nil {
						t.Fatal(err)
					}
					evt.Message = &waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
						InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
							NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{ParamsJSON: proto.String(string(params))},
						},
					}}
				} else {
					evt.Message = &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
						SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(action)},
					}}
				}
				return a.HandleInboundMessage(ctx, evt)
			}
			if got := tap("check-done", user, doneID); got != dispatch.ResultOK {
				t.Fatalf("done tap=%v", got)
			}
			row, err := a.Store.GetChecklist(ctx, user, c.ChecklistID)
			if err != nil || !row.Items[0].Done {
				t.Fatalf("done effect=%+v, %v", row, err)
			}
			if got := tap("check-done", user, doneID); got != dispatch.ResultDuplicate {
				t.Fatalf("duplicate=%v", got)
			}
			if rows := passiveLedger(t, a); len(rows) != 2 {
				t.Fatalf("duplicate billed: %+v", rows)
			}
			if got := tap("check-done-fresh", user, doneID); got != dispatch.ResultOK {
				t.Fatalf("no-change=%v", got)
			}
			if got := tap("check-foreign", foreign, deleteID); got != dispatch.ResultOK {
				t.Fatalf("foreign=%v", got)
			}
			if got := tap("check-delete", user, deleteID); got != dispatch.ResultOK {
				t.Fatalf("delete tap=%v", got)
			}
			if got := tap("check-delete-stale", user, deleteID); got != dispatch.ResultOK {
				t.Fatalf("stale delete=%v", got)
			}
			row, err = a.Store.GetChecklist(ctx, user, c.ChecklistID)
			if err != nil || len(row.Items) != 2 || row.Items[0].Position != 1 || !row.Items[0].Done || row.Items[1].Position != 3 || row.Items[1].Text != "three" || row.Items[1].Done {
				t.Fatalf("stale/foreign tap moved item identity: %+v, %v", row, err)
			}
			rows := passiveLedger(t, a)
			if len(rows) != 6 {
				t.Fatalf("ledger rows=%+v", rows)
			}
			for i, r := range rows {
				want := "committed"
				if i == 2 || i == 3 || i == 5 {
					want = "refunded"
				}
				if r.Command != "checklist" || r.Cost != 1 || r.Status != want || (want == "refunded" && r.Refunded != 1) {
					t.Fatalf("ledger[%d]=%+v want %s cost1", i, r, want)
				}
			}
			profile, err := a.Store.GetProfile(ctx, user)
			if err != nil || profile.PeriodCreditUsed != 3 || profile.DailyCredits != 37 {
				t.Fatalf("user credit=%+v, %v", profile, err)
			}
			other, err := a.Store.GetProfile(ctx, foreign)
			if err != nil || other.PeriodCreditUsed != 0 || other.DailyCredits != 40 {
				t.Fatalf("foreign credit=%+v, %v", other, err)
			}
			if len(out.sent) != 3 {
				t.Fatalf("successful views/mutations=%d want3", len(out.sent))
			}
		})
	}
}
