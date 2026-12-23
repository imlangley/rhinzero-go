// audit_personal_outcome_test.go — real-Dispatcher regressions for the personal
// no-work refund, failed private DM, and bounded list pagination contracts.
package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

type personalDispatchHarness struct {
	db     *store.DB
	deps   *Deps
	d      *dispatch.Dispatcher
	msgr   *auditMessenger
	pagers []pagerSend
	// interactiveAttempts counts native DM sends (the group list/detail DM
	// channel), so the failed-DM contract can be asserted on the real path.
	interactiveAttempts int
}

type pagerSend struct {
	chat string
	msg  *waE2E.Message
}

func newPersonalDispatchHarness(t *testing.T, owner bool) *personalDispatchHarness {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath: filepath.Join(t.TempDir(), "personal-dispatch.sqlite"),
	})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	deps := &Deps{DB: db, Credits: credits.NewService(db)}
	reg := dispatch.NewRegistry()
	if err := RegisterPersonalCommands(reg, deps); err != nil {
		t.Fatalf("register personal: %v", err)
	}
	msgr := &auditMessenger{}
	h := &personalDispatchHarness{db: db, deps: deps, msgr: msgr}
	h.d = &dispatch.Dispatcher{
		Router:        reg.Freeze(),
		Credits:       deps.Credits,
		DB:            db,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         msgr,
		Owner:         func(jid, _ string) bool { return owner && jid == ownerJID },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, chat string, msg *waE2E.Message) error {
		h.interactiveAttempts++
		if h.msgr.fail != nil {
			if err := h.msgr.fail(chat, ""); err != nil {
				return err
			}
		}
		h.pagers = append(h.pagers, pagerSend{chat: chat, msg: msg})
		return nil
	})
	return h
}

// lastPager returns the most recent native send, failing when none was captured.
func (h *personalDispatchHarness) lastPager(t *testing.T) pagerSend {
	t.Helper()
	if len(h.pagers) == 0 {
		t.Fatal("no interactive message captured")
	}
	return h.pagers[len(h.pagers)-1]
}

// tap routes one emitted native row/button id back through the real inbound
// parser and the real dispatcher, exactly like a phone tap.
func (h *personalDispatchHarness) tap(t *testing.T, msgID, selectedID string, group bool) dispatch.Result {
	t.Helper()
	env, decision, reason := ingest.Normalize(personalListTapEvent(msgID, selectedID, group), ingest.NormalizeOptions{})
	if decision != ingest.DecisionNext {
		t.Fatalf("tap %q: decision=%v reason=%q", selectedID, decision, reason)
	}
	return h.d.Dispatch(context.Background(), env, time.Now())
}

// tapAs is tap with an explicit sender, to prove another owner is denied.
func (h *personalDispatchHarness) tapAs(t *testing.T, msgID, selectedID, senderJID string) dispatch.Result {
	t.Helper()
	env, decision, reason := ingest.Normalize(personalListTapEventFrom(msgID, selectedID, senderJID, false), ingest.NormalizeOptions{})
	if decision != ingest.DecisionNext {
		t.Fatalf("tap %q: decision=%v reason=%q", selectedID, decision, reason)
	}
	return h.d.Dispatch(context.Background(), env, time.Now())
}

// committed counts committed ledger rows for jid.
func (h *personalDispatchHarness) committed(t *testing.T, jid string) int {
	t.Helper()
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE jid = ? AND status = 'committed'`, jid).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// daily reads jid's daily credits.
func (h *personalDispatchHarness) daily(t *testing.T, jid string) int64 {
	t.Helper()
	p, err := h.db.GetProfile(context.Background(), jid)
	if err != nil {
		t.Fatal(err)
	}
	return p.DailyCredits
}

func (h *personalDispatchHarness) dispatch(msgID, cmd, rawArgs string, group bool) dispatch.Result {
	chat := userJID
	if group {
		chat = "120363000000000000@g.us"
	}
	env := ingest.Envelope{
		MessageID: msgID, ChatJID: chat, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, IsGroup: group,
		Prefix: ".", Command: cmd, RawArgs: rawArgs, Args: strings.Fields(rawArgs),
	}
	return h.d.Dispatch(context.Background(), env, time.Now())
}

// TestAuditPersonalUsageErrorRefundsAndDoesNotCount proves bad IDs are a served
// UsageError: one hint, full refund, no committed charge and no command count.
func TestAuditPersonalUsageErrorRefundsAndDoesNotCount(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ msgID, cmd, args, want string }{
		{"audit-remind-bad", "remind", "done bad", "id reminder ga valid."},
		{"audit-check-bad", "checklist", "done chk_deadbeef 1", "checklist ga ketemu."},
	} {
		if got := h.dispatch(tc.msgID, tc.cmd, tc.args, false); got != dispatch.ResultOK {
			t.Fatalf("%s = %v, want served ResultOK", tc.cmd, got)
		}
		if last := h.msgr.last(); !strings.Contains(last.Text, tc.want) {
			t.Fatalf("%s hint = %q, want %q", tc.cmd, last.Text, tc.want)
		}
		p, err := h.db.GetProfile(ctx, userJID)
		if err != nil {
			t.Fatal(err)
		}
		if p.DailyCredits != 40 {
			t.Fatalf("daily credits = %d, want full refund to 40", p.DailyCredits)
		}
		if p.CommandCount != 0 {
			t.Fatalf("command count = %d, want 0", p.CommandCount)
		}
		var committed int
		if err := h.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions
			WHERE jid = ? AND status = 'committed'`, userJID).Scan(&committed); err != nil {
			t.Fatal(err)
		}
		if committed != 0 {
			t.Fatalf("%s committed %d charges", tc.cmd, committed)
		}
	}
}

// TestAuditPersonalGroupListDMFailureStaysFailure proves a broken private DM is
// failed truthfully: the cause survives, the group sees one failure note with
// the refund result and no private detail, and no retry can duplicate the DM.
func TestAuditPersonalGroupListDMFailureStaysFailure(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	// Seed several reminders so the private DM is the full native-list path.
	base := time.Now().Add(time.Hour).UnixMilli()
	for i := 1; i <= 25; i++ {
		if _, err := h.db.CreateReminder(ctx, store.CreateReminderInput{
			OwnerJID: userJID, ChatJID: userJID, SourceChatJID: userJID,
			Text: fmt.Sprintf("rahasia personal %02d", i), DueAt: base + int64(i)*1000,
		}, time.Now().UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	h.msgr.fail = func(chat, _ string) error {
		if chat == userJID {
			return fmt.Errorf("audit: dm down")
		}
		return nil
	}

	const groupChat = "120363000000000000@g.us"
	if got := h.dispatch("audit-dm-fail", "remind", "list", true); got != dispatch.ResultFailed {
		t.Fatalf("group list with failed DM = %v, want ResultFailed", got)
	}
	group := h.msgr.toChat(groupChat)
	if len(group) != 1 {
		t.Fatalf("group feedback = %v, want exactly one message", group)
	}
	if !strings.Contains(group[0].Text, "coba command-nya dari DM gua") {
		t.Fatalf("group hint not truthful: %q", group[0].Text)
	}
	if strings.Contains(group[0].Text, "kredit") || !strings.Contains(group[0].Text, "detail personal") {
		t.Fatalf("group hint lost the delivery failure or revealed private accounting: %q", group[0].Text)
	}
	if strings.Contains(group[0].Text, "rahasia personal") {
		t.Fatalf("group feedback leaked private detail: %q", group[0].Text)
	}
	// The private DM now travels as one native message; the failed send is the
	// DM attempt and the group sees only the dispatcher's failure note.
	if h.interactiveAttempts != 1 {
		t.Fatalf("DM interactive attempts = %d, want one failed DM", h.interactiveAttempts)
	}
	if attempts := h.msgr.attempts; attempts != 1 {
		t.Fatalf("text attempts = %d, want only the group failure note", attempts)
	}

	p, err := h.db.GetProfile(ctx, userJID)
	if err != nil {
		t.Fatal(err)
	}
	if p.DailyCredits != 40 || p.CommandCount != 0 {
		t.Fatalf("failed DM did not refund/count correctly: daily=%d count=%d", p.DailyCredits, p.CommandCount)
	}
	if got := h.dispatch("audit-dm-fail", "remind", "list", true); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate (no second DM attempt)", got)
	}
}

// TestAuditPersonalReminderListFullNativeList proves one full native reminder
// list: every fetched row is present with a stable show id, no page/halaman
// copy or navigation buttons exist, and a real tapped row opens the detail
// whose action completes exactly once with duplicate/foreign guards.
func TestAuditPersonalReminderListFullNativeList(t *testing.T) {
	h := newPersonalDispatchHarness(t, true)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UnixMilli() + 60_000
	wantIDs := make(map[string]string, 25)
	for i := 1; i <= 25; i++ {
		rem, err := h.db.CreateReminder(ctx, store.CreateReminderInput{
			OwnerJID: userJID, ChatJID: userJID, SourceChatJID: userJID,
			Text: fmt.Sprintf("rem-%02d", i), DueAt: base + int64(i)*1000,
		}, base)
		if err != nil {
			t.Fatal(err)
		}
		wantIDs[rem.ReminderID] = rem.Text
	}

	if got := h.dispatch("audit-rem-list", "remind", "list", false); got != dispatch.ResultOK {
		t.Fatalf("list = %v", got)
	}
	sent := h.lastPager(t)
	if sent.chat != userJID {
		t.Fatalf("list chat = %q, want the owner DM", sent.chat)
	}
	body := nativeBody(t, sent.msg)
	ids := nativeListRowIDs(t, sent.msg)
	if len(ids) != 25 {
		t.Fatalf("list rows = %d, want 25 full rows", len(ids))
	}
	for remID, text := range wantIDs {
		if strings.Contains(body, text) || strings.Contains(body, remID) || !slices.ContainsFunc(pickerListRows(t, sent.msg), func(r pickerListRow) bool {
			return r.ID == ".remind show "+remID && strings.Contains(r.Title+r.Description, text)
		}) {
			t.Fatalf("missing or echoed reminder row for %s", remID)
		}
		if !slices.Contains(ids, ".remind show "+remID) {
			t.Fatalf("list rows missing stable show id for %s: %v", remID, ids)
		}
	}
	for _, banned := range []string{"Halaman", "Navigasi", "Sebelumnya", "Berikutnya", ".remind list 2"} {
		if strings.Contains(body, banned) {
			t.Fatalf("list body kept pager copy %q: %q", banned, body)
		}
	}
	if buttons := pagerButtonIDs(t, sent.msg); len(buttons) != 0 {
		t.Fatalf("list kept navigation buttons: %v", buttons)
	}
	assertPersonalSectionsNoGroupBadge(t, sent.msg)

	// Tap the last emitted show row (input -> detail), then its Selesai action.
	showTap := ids[len(ids)-1]
	if got := h.tap(t, "audit-rem-show", showTap, false); got != dispatch.ResultOK {
		t.Fatalf("show tap = %v", got)
	}
	showMsg := h.lastPager(t).msg
	showIDs := pagerButtonIDs(t, showMsg)
	var doneID string
	for _, id := range showIDs {
		if strings.Contains(id, "remind done ") {
			doneID = id
			break
		}
	}
	if doneID == "" {
		t.Fatalf("show actions missing done id: %v", showIDs)
	}
	remID := strings.Fields(showTap)[2]
	if got := h.tap(t, "audit-rem-done", doneID, false); got != dispatch.ResultOK {
		t.Fatalf("done tap = %v", got)
	}
	row, err := h.db.GetReminder(ctx, userJID, remID)
	if err != nil || row.Status != store.ReminderDone {
		t.Fatalf("done effect = %+v, %v", row, err)
	}
	// Same frame duplicate is free; fresh repeated frame is a served no-change.
	if got := h.tap(t, "audit-rem-done", doneID, false); got != dispatch.ResultDuplicate {
		t.Fatalf("duplicate done = %v", got)
	}
	if got := h.tap(t, "audit-rem-done-2", doneID, false); got != dispatch.ResultOK {
		t.Fatalf("repeat done = %v", got)
	}
	// Foreign owner cannot complete a reminder.
	if got := h.tapAs(t, "audit-rem-foreign", doneID, "628777777777@s.whatsapp.net"); got != dispatch.ResultOK {
		t.Fatalf("foreign done = %v", got)
	}
	if row, err := h.db.GetReminder(ctx, userJID, remID); err != nil || row.Status != store.ReminderDone {
		t.Fatalf("foreign/repeat mutated done row: %+v, %v", row, err)
	}
	// list + show + tapped done are the only committed charges.
	if got := h.committed(t, userJID); got != 3 {
		t.Fatalf("committed = %d, want 3 (list, show, done)", got)
	}
}

// TestAuditPersonalChecklistFullListAndDetail proves the checklist picker and
// detail are full native lists (all 13 checklists, all 10 items/actions), with
// no page/halaman copy or Pager buttons and a real row tap through the handler.
func TestAuditPersonalChecklistFullListAndDetail(t *testing.T) {
	h := newPersonalDispatchHarness(t, true)
	ctx := context.Background()
	base := time.Now().UnixMilli()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	wantShow := make(map[string]bool, 13)
	for i := 1; i <= 12; i++ {
		c, err := h.db.CreateChecklist(ctx, userJID, fmt.Sprintf("list-%02d", i), []string{"satu"}, base+int64(i))
		if err != nil {
			t.Fatal(err)
		}
		wantShow[".checklist show "+c.ChecklistID] = true
	}
	items := make([]string, 10)
	for i := range items {
		items[i] = fmt.Sprintf("barang-%02d", i+1)
	}
	big, err := h.db.CreateChecklist(ctx, userJID, "Besar", items, base+100)
	if err != nil {
		t.Fatal(err)
	}
	wantShow[".checklist show "+big.ChecklistID] = true

	if got := h.dispatch("audit-chk-list", "checklist", "list", false); got != dispatch.ResultOK {
		t.Fatalf("list = %v", got)
	}
	listMsg := h.lastPager(t).msg
	body := nativeBody(t, listMsg)
	if strings.Contains(body, "barang-10") {
		t.Fatalf("list body embedded item detail: %q", body)
	}
	for _, banned := range []string{"Halaman", "Navigasi", "Sebelumnya", "Berikutnya", ".checklist list 2"} {
		if strings.Contains(body, banned) {
			t.Fatalf("list body kept pager copy %q: %q", banned, body)
		}
	}
	rows := nativeListRowIDs(t, listMsg)
	if len(rows) != 13 {
		t.Fatalf("picker rows = %d, want all 13 checklists", len(rows))
	}
	for id := range wantShow {
		if !slices.Contains(rows, id) {
			t.Fatalf("picker rows missing %q: %v", id, rows)
		}
	}
	if buttons := pagerButtonIDs(t, listMsg); len(buttons) != 0 {
		t.Fatalf("picker kept navigation buttons: %v", buttons)
	}
	assertPersonalSectionsNoGroupBadge(t, listMsg)

	if got := h.tap(t, "audit-chk-show", ".checklist show "+big.ChecklistID, false); got != dispatch.ResultOK {
		t.Fatalf("show tap = %v", got)
	}
	showMsg := h.lastPager(t).msg
	detail := nativeBody(t, showMsg)
	for _, want := range []string{"Besar", "barang-01", "barang-10", "0 dari 10 selesai"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail missing %q: %q", want, detail)
		}
	}
	if strings.Contains(detail, "Halaman") || strings.Contains(detail, "Navigasi") {
		t.Fatalf("detail kept page copy: %q", detail)
	}
	drows := nativeListRowIDs(t, showMsg)
	for _, want := range []string{
		".checklist done " + big.ChecklistID + " 1",
		".checklist done " + big.ChecklistID + " 10",
		".checklist deleteitem " + big.ChecklistID + " 1",
		".checklist deleteitem " + big.ChecklistID + " 10",
	} {
		if !slices.Contains(drows, want) {
			t.Fatalf("detail rows missing %q: %v", want, drows)
		}
	}
	if len(drows) != 20 {
		t.Fatalf("detail rows = %d, want 20 (10 selesai + 10 hapus)", len(drows))
	}
	if buttons := pagerButtonIDs(t, showMsg); len(buttons) != 0 {
		t.Fatalf("detail kept navigation buttons: %v", buttons)
	}
	assertPersonalSectionsNoGroupBadge(t, showMsg)
}

// assertPersonalSectionsNoGroupBadge proves every native section is
// unambiguous: one row per descriptive emoji-free section whose heading does
// not duplicate the row identity, and badges stay row-owned rather than totals.
func assertPersonalSectionsNoGroupBadge(t *testing.T, msg *waE2E.Message) {
	t.Helper()
	seenSections := map[string]bool{}
	for _, b := range nativeButtons(t, msg) {
		if b.GetName() != "single_select" {
			continue
		}
		var params struct {
			Sections []struct {
				Title          string `json:"title"`
				HighlightLabel string `json:"highlight_label"`
				Rows           []struct {
					Title       string `json:"title"`
					Description string `json:"description"`
					ID          string `json:"id"`
				} `json:"rows"`
			} `json:"sections"`
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("list params: %v", err)
		}
		for _, s := range params.Sections {
			if len(s.Rows) != 1 {
				t.Fatalf("section %q has %d rows, want one row per section", s.Title, len(s.Rows))
			}
			if s.Title == "" || seenSections[s.Title] {
				t.Fatalf("section title missing or repeated: %q", s.Title)
			}
			seenSections[s.Title] = true
			for _, ch := range s.Title {
				if ch > 127 {
					t.Fatalf("section title %q must be ASCII/emoji-free", s.Title)
				}
			}
			if s.HighlightLabel != "" && len(s.Rows) != 1 {
				t.Fatalf("section %q badge %q covers %d rows, want one-row sections only", s.Title, s.HighlightLabel, len(s.Rows))
			}
			for _, r := range s.Rows {
				if s.Title == r.Title || (r.Description != "" && s.Title == r.Description) {
					t.Fatalf("section heading duplicates row identity: %q / %+v", s.Title, r)
				}
				if strings.Contains(r.Title, "Sebelumnya") || strings.Contains(r.Title, "Berikutnya") || strings.Contains(r.ID, " list ") {
					t.Fatalf("row kept pagination: %+v", r)
				}
				if strings.Contains(r.Title, "Halaman") {
					t.Fatalf("row kept page copy: %+v", r)
				}
			}
		}
	}
}

// pagerButtonIDs extracts the native quick-reply action ids from a pager
// payload, unwrapping the view-once envelope the list builders use.
func pagerButtonIDs(t *testing.T, msg *waE2E.Message) []string {
	t.Helper()
	var ids []string
	for _, b := range nativeButtons(t, msg) {
		if b.GetName() != "quick_reply" {
			continue
		}
		var params map[string]string
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("button params: %v", err)
		}
		ids = append(ids, params["id"])
	}
	return ids
}
