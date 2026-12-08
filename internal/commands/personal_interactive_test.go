// personal_interactive_test.go — W2 focused regressions for the checklist
// one-message native surface. Every action id is taken from the real outbound
// payload and fed back through ingest.Normalize + the real Dispatcher, so a
// builder that renders but never routes (or bills) fails here.
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

const personalTestGroup = "120363000000000000@g.us"

// nativeButtons returns the native-flow buttons of a message, unwrapping the
// view-once envelope the list builders use.
func nativeButtons(t *testing.T, msg *waE2E.Message) []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton {
	t.Helper()
	im := msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	if im == nil {
		im = msg.GetInteractiveMessage()
	}
	if im == nil {
		t.Fatalf("message has no interactive flow: %v", msg)
	}
	return im.GetNativeFlowMessage().GetButtons()
}

// nativeBody returns the interactive body text, unwrapping view-once.
func nativeBody(t *testing.T, msg *waE2E.Message) string {
	t.Helper()
	im := msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	if im == nil {
		im = msg.GetInteractiveMessage()
	}
	if im == nil {
		t.Fatalf("message has no interactive body: %v", msg)
	}
	return im.GetBody().GetText()
}

// nativeListRowIDs extracts every single_select row id (the quick-reply pager
// buttons are ignored).
func nativeListRowIDs(t *testing.T, msg *waE2E.Message) []string {
	t.Helper()
	var ids []string
	for _, b := range nativeButtons(t, msg) {
		if b.GetName() != "single_select" {
			continue
		}
		var params struct {
			Sections []struct {
				Rows []struct {
					ID string `json:"id"`
				} `json:"rows"`
			} `json:"sections"`
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("list params: %v", err)
		}
		for _, s := range params.Sections {
			for _, r := range s.Rows {
				if r.ID != "" {
					ids = append(ids, r.ID)
				}
			}
		}
	}
	return ids
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// personalListTapEvent is the real inbound a phone sends when a list row is
// chosen; ingest.Normalize turns the row id back into a command.
func personalListTapEvent(msgID, rowID string, group bool) *events.Message {
	return personalListTapEventFrom(msgID, rowID, userJID, group)
}

func personalListTapEventFrom(msgID, rowID, senderJID string, group bool) *events.Message {
	chat, _ := types.ParseJID(userJID)
	sender, _ := types.ParseJID(senderJID)
	if group {
		chat, _ = types.ParseJID(personalTestGroup)
	}
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsGroup: group},
			ID:            msgID,
			Timestamp:     time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{
			ListResponseMessage: &waE2E.ListResponseMessage{
				Title:             proto.String("Pilih"),
				SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(rowID)},
			},
		},
	}
}

// TestPersonalChecklistTapLedgerRealDispatch proves the emitted ids route end to
// end: done/delete mutate the store, duplicates and repeats refund instead of
// billing again, a foreign owner is denied, and positions stay stable.
func TestPersonalChecklistTapLedgerRealDispatch(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	c, err := h.db.CreateChecklist(ctx, userJID, "Belanja", []string{"beras", "telur", "susu"}, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}

	// One list page, then open the detail from a row id captured off the wire.
	if got := h.dispatch("pl-1", "checklist", "list", false); got != dispatch.ResultOK {
		t.Fatalf("list = %v", got)
	}
	rows := nativeListRowIDs(t, h.lastPager(t).msg)
	if !containsString(rows, ".checklist show "+c.ChecklistID) {
		t.Fatalf("list rows = %v, want a show row for %s", rows, c.ChecklistID)
	}
	if got := h.tap(t, "pl-2", ".checklist show "+c.ChecklistID, false); got != dispatch.ResultOK {
		t.Fatalf("show tap = %v", got)
	}
	showRows := nativeListRowIDs(t, h.lastPager(t).msg)
	doneID := ".checklist done " + c.ChecklistID + " 1"
	deleteID := ".checklist deleteitem " + c.ChecklistID + " 2"
	if !containsString(showRows, doneID) || !containsString(showRows, deleteID) {
		t.Fatalf("detail rows = %v, want %q and %q", showRows, doneID, deleteID)
	}

	// done
	if got := h.tap(t, "pl-3", doneID, false); got != dispatch.ResultOK {
		t.Fatalf("done tap = %v", got)
	}
	row, err := h.db.GetChecklist(ctx, userJID, c.ChecklistID)
	if err != nil || row.Items[0].Position != 1 || !row.Items[0].Done {
		t.Fatalf("done effect = %+v, %v", row, err)
	}
	// same frame => duplicate, no second effect
	if got := h.tap(t, "pl-3", doneID, false); got != dispatch.ResultDuplicate {
		t.Fatalf("duplicate = %v", got)
	}
	// fresh frame, already done => UsageError: served, refunded, not committed
	if got := h.tap(t, "pl-4", doneID, false); got != dispatch.ResultOK {
		t.Fatalf("repeat done = %v", got)
	}
	if !strings.Contains(h.msgr.last().Text, "udah beres") {
		t.Fatalf("repeat done hint = %q", h.msgr.last().Text)
	}
	// foreign owner => not found, served as a refundable UsageError
	if got := h.tapAs(t, "pl-5", deleteID, "628777777777@s.whatsapp.net"); got != dispatch.ResultOK {
		t.Fatalf("foreign = %v", got)
	}
	row, err = h.db.GetChecklist(ctx, userJID, c.ChecklistID)
	if err != nil || len(row.Items) != 3 {
		t.Fatalf("foreign tap mutated: %+v, %v", row, err)
	}
	// delete item 2: positions stay stable (1 and 3 remain)
	if got := h.tap(t, "pl-6", deleteID, false); got != dispatch.ResultOK {
		t.Fatalf("delete tap = %v", got)
	}
	row, err = h.db.GetChecklist(ctx, userJID, c.ChecklistID)
	if err != nil || len(row.Items) != 2 || row.Items[0].Position != 1 || row.Items[1].Position != 3 || row.Items[1].Text != "susu" {
		t.Fatalf("positions not stable: %+v, %v", row, err)
	}
	// stale delete => out of range, served/refunded
	if got := h.tap(t, "pl-7", deleteID, false); got != dispatch.ResultOK {
		t.Fatalf("stale delete = %v", got)
	}

	// Only list, show, done and delete committed; repeats/foreign/stale refunded.
	if got := h.committed(t, userJID); got != 4 {
		t.Fatalf("committed = %d, want 4", got)
	}
	if got := h.daily(t, userJID); got != 36 {
		t.Fatalf("daily credits = %d, want 36", got)
	}
}

// TestPersonalChecklistDetailPaginationGaps proves a 50-item checklist with
// deleted positions is fully reachable across pages with no position math bug.
func TestPersonalChecklistDetailPaginationGaps(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	items := make([]string, 50)
	for i := range items {
		items[i] = fmt.Sprintf("item-%02d", i+1)
	}
	c, err := h.db.CreateChecklist(ctx, userJID, "Besar", items, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	for _, pos := range []int{2, 5} {
		if _, err := h.db.DeleteChecklistItem(ctx, userJID, c.ChecklistID, pos, time.Now().UnixMilli()); err != nil {
			t.Fatalf("seed gap at %d: %v", pos, err)
		}
	}

	if got := h.tap(t, "gp-1", ".checklist show "+c.ChecklistID+" 1", false); got != dispatch.ResultOK {
		t.Fatalf("page 1 = %v", got)
	}
	body1 := nativeBody(t, h.lastPager(t).msg)
	if !strings.Contains(body1, "item-01") || !strings.Contains(body1, "item-03") || !strings.Contains(body1, "Halaman: 1/5") {
		t.Fatalf("page 1 body = %q", body1)
	}
	if rows := nativeListRowIDs(t, h.lastPager(t).msg); !containsString(rows, ".checklist deleteitem "+c.ChecklistID+" 3") {
		t.Fatalf("page 1 rows lost the stable position 3: %v", rows)
	}

	if got := h.tap(t, "gp-2", ".checklist show "+c.ChecklistID+" 2", false); got != dispatch.ResultOK {
		t.Fatalf("page 2 = %v", got)
	}
	body2 := nativeBody(t, h.lastPager(t).msg)
	if !strings.Contains(body2, "Halaman: 2/5") || !strings.Contains(body2, "item-13") {
		t.Fatalf("page 2 body = %q", body2)
	}

	if got := h.tap(t, "gp-5", ".checklist show "+c.ChecklistID+" 5", false); got != dispatch.ResultOK {
		t.Fatalf("page 5 = %v", got)
	}
	body5 := nativeBody(t, h.lastPager(t).msg)
	if !strings.Contains(body5, "item-50") || !strings.Contains(body5, "Halaman: 5/5") {
		t.Fatalf("page 5 body = %q", body5)
	}

	if got := h.tap(t, "gp-6", ".checklist show "+c.ChecklistID+" 6", false); got != dispatch.ResultOK {
		t.Fatalf("page 6 = %v, want a served UsageError", got)
	}
	if !strings.Contains(h.msgr.last().Text, "halaman 6 kosong") {
		t.Fatalf("wrong page hint = %q", h.msgr.last().Text)
	}

	// A raw JID is not a checklist id: it never reaches a row in another namespace.
	if got := h.tap(t, "gp-x", ".checklist show 628111111111@s.whatsapp.net", false); got != dispatch.ResultOK {
		t.Fatalf("cross-namespace id = %v, want a served UsageError", got)
	}
	if !strings.Contains(h.msgr.last().Text, "id checklist ga valid") {
		t.Fatalf("cross-namespace hint = %q", h.msgr.last().Text)
	}
}

// TestPersonalChecklistReceiptPageByOrdinal proves a mutation receipt shows the
// page that actually holds the affected item after earlier deletes shifted the
// ordinals, not the page implied by the stable position.
func TestPersonalChecklistReceiptPageByOrdinal(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	items := make([]string, 50)
	for i := range items {
		items[i] = fmt.Sprintf("item-%02d", i+1)
	}
	c, err := h.db.CreateChecklist(ctx, userJID, "Besar", items, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	// Delete positions 2..20 so stable position 31 sits at ordinal 11 (page 2),
	// while (31-1)/10+1 would wrongly name page 4.
	for pos := 2; pos <= 20; pos++ {
		if _, err := h.db.DeleteChecklistItem(ctx, userJID, c.ChecklistID, pos, time.Now().UnixMilli()); err != nil {
			t.Fatalf("seed gap at %d: %v", pos, err)
		}
	}
	if got := h.tap(t, "or-1", ".checklist done "+c.ChecklistID+" 31", false); got != dispatch.ResultOK {
		t.Fatalf("done pos31 = %v", got)
	}
	body := nativeBody(t, h.lastPager(t).msg)
	if !strings.Contains(body, "Halaman: 2/4") || !strings.Contains(body, "item-31") {
		t.Fatalf("done receipt page = %q, want page 2 holding item-31", body)
	}

	// 11 items, delete position 10: the receipt must stay on page 1 and name the
	// nearest surviving item (11), not a page the item never occupied.
	h2 := newPersonalDispatchHarness(t, false)
	c2, err := h2.db.CreateChecklist(ctx, userJID, "Kecil",
		[]string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"}, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if got := h2.tap(t, "or-2", ".checklist deleteitem "+c2.ChecklistID+" 10", false); got != dispatch.ResultOK {
		t.Fatalf("delete pos10 = %v", got)
	}
	body2 := nativeBody(t, h2.lastPager(t).msg)
	if !strings.Contains(body2, "Halaman: 1/1") || !strings.Contains(body2, "11. k") {
		t.Fatalf("delete receipt page = %q, want page 1 holding the survivor k", body2)
	}
}

// TestPersonalChecklistOneCompleteAndSendFailure proves a DM list/detail is ONE
// native message (never text-then-pager), and that a failed native send never
// falls back to text or replays.
func TestPersonalChecklistOneCompleteAndSendFailure(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.CreateChecklist(ctx, userJID, "Belanja", []string{"beras"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}

	if got := h.dispatch("oc-1", "checklist", "list", false); got != dispatch.ResultOK {
		t.Fatalf("list = %v", got)
	}
	if len(h.pagers) != 1 {
		t.Fatalf("DM list interactive sends = %d, want exactly 1", len(h.pagers))
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("DM list also sent text: %+v", h.msgr.replies)
	}
	if h.pagers[0].chat != userJID {
		t.Fatalf("DM target = %q, want %q", h.pagers[0].chat, userJID)
	}

	// Native send fails: the handler must not fall back to a second text body.
	h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		return errors.New("audit: native down")
	})
	if got := h.dispatch("oc-2", "checklist", "list", false); got != dispatch.ResultFailed {
		t.Fatalf("failed native send = %v, want ResultFailed", got)
	}
	for _, m := range h.msgr.toChat(userJID) {
		if strings.Contains(m.Text, "Belanja") {
			t.Fatalf("failed send fell back to the detail text: %q", m.Text)
		}
	}
	before := len(h.msgr.replies)
	if got := h.dispatch("oc-2", "checklist", "list", false); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	if len(h.msgr.replies) != before {
		t.Fatal("redelivery replayed the failed frame")
	}
}

// TestPersonalChecklistGroupAckOnly proves a group show DMs the one interactive
// detail to the owner and leaves only a generic ack in the group.
func TestPersonalChecklistGroupAckOnly(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	c, err := h.db.CreateChecklist(ctx, userJID, "Belanja", []string{"beras"}, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if got := h.dispatch("ga-1", "checklist", "show "+c.ChecklistID, true); got != dispatch.ResultOK {
		t.Fatalf("group show = %v", got)
	}
	if len(h.pagers) != 1 || h.pagers[0].chat != userJID {
		t.Fatalf("group detail not DM'd to owner: %+v", h.pagers)
	}
	if !strings.Contains(nativeBody(t, h.pagers[0].msg), "Belanja") {
		t.Fatalf("owner DM missing detail: %q", nativeBody(t, h.pagers[0].msg))
	}
	group := h.msgr.toChat(personalTestGroup)
	if len(group) != 1 {
		t.Fatalf("group messages = %+v, want one ack", group)
	}
	if strings.Contains(group[0].Text, "Belanja") {
		t.Fatalf("group ack leaked the title: %q", group[0].Text)
	}
}

// TestPersonalChecklistCancelledNoSend proves a cancelled request sends nothing.
func TestPersonalChecklistCancelledNoSend(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: userJID, SenderJID: userJID, Prefix: ".", Command: "checklist", RawArgs: "list"},
		Reply:    h.msgr,
	}
	if err := h.deps.checklistCmd()(ctx, cc); err == nil {
		t.Fatal("cancelled list returned nil")
	}
	if len(h.pagers) != 0 || len(h.msgr.replies) != 0 {
		t.Fatal("cancelled list sent a message")
	}
}

// TestPersonalRemindAddAbsoluteWIB proves remindAdd is wired to the absolute
// parser and stores the resolved WIB time (not a relative duration).
func TestPersonalRemindAddAbsoluteWIB(t *testing.T) {
	h := newPersonalHarness(t)
	before := time.Now().In(wibZone)
	h.run(t, "remind", "add besok jam 08:00|rapat", false)
	list, err := h.db.ListReminders(context.Background(), userJID, 5)
	if err != nil || len(list) != 1 {
		t.Fatalf("reminders = %+v, %v", list, err)
	}
	due := time.UnixMilli(list[0].DueAt).In(wibZone)
	if due.Hour() != 8 || due.Minute() != 0 || due.Second() != 0 {
		t.Fatalf("due = %v, want 08:00:00 WIB", due)
	}
	after := time.Now().In(wibZone)
	wantBefore := time.Date(before.Year(), before.Month(), before.Day()+1, 8, 0, 0, 0, wibZone)
	wantAfter := time.Date(after.Year(), after.Month(), after.Day()+1, 8, 0, 0, 0, wibZone)
	if !due.Equal(wantBefore) && !due.Equal(wantAfter) {
		t.Fatalf("due = %v, want tomorrow 08:00 WIB (%v or %v)", due, wantBefore, wantAfter)
	}
}
