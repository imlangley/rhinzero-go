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
	// Seed a paginated list so the private DM is the native one-message path
	// (a single reminder has no navigation and falls back to text).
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
	if !strings.Contains(group[0].Text, "credit sudah direfund penuh") {
		t.Fatalf("group hint hid the financial result: %q", group[0].Text)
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

// TestAuditPersonalReminderPagination proves the bounded page, truthful
// has-more/previous hint and the native pager.
func TestAuditPersonalReminderPagination(t *testing.T) {
	h := newPersonalDispatchHarness(t, true)
	ctx := context.Background()
	base := time.Now().UnixMilli() + 60_000
	for i := 1; i <= 25; i++ {
		if _, err := h.db.CreateReminder(ctx, store.CreateReminderInput{
			OwnerJID: userJID, ChatJID: userJID, SourceChatJID: userJID,
			Text: fmt.Sprintf("rem-%02d", i), DueAt: base + int64(i)*1000,
		}, base); err != nil {
			t.Fatal(err)
		}
	}

	if got := h.dispatch("audit-rem-page1", "remind", "list", false); got != dispatch.ResultOK {
		t.Fatalf("page 1 = %v", got)
	}
	page1 := h.lastPager(t)
	if page1.chat != userJID {
		t.Fatalf("page 1 chat = %q, want the owner DM", page1.chat)
	}
	body1 := nativeBody(t, page1.msg)
	if n := strings.Count(body1, "ID: rmd_"); n != 20 {
		t.Fatalf("page 1 rows = %d, want 20", n)
	}
	if !strings.Contains(body1, "Halaman: 1") || !strings.Contains(body1, ".remind list 2") {
		t.Fatalf("page 1 missing next hint: %q", body1)
	}
	if strings.Contains(body1, "rem-21") {
		t.Fatalf("page 1 leaked page 2 content: %q", body1)
	}
	if ids := pagerButtonIDs(t, page1.msg); len(ids) != 1 || ids[0] != ".remind list 2" {
		t.Fatalf("page 1 buttons = %v, want [.remind list 2]", ids)
	}

	if got := h.dispatch("audit-rem-page2", "remind", "list 2", false); got != dispatch.ResultOK {
		t.Fatalf("page 2 = %v", got)
	}
	page2 := h.lastPager(t)
	body2 := nativeBody(t, page2.msg)
	if n := strings.Count(body2, "ID: rmd_"); n != 5 {
		t.Fatalf("page 2 rows = %d, want 5", n)
	}
	for _, want := range []string{"Halaman: 2", "rem-21", ".remind list 1"} {
		if !strings.Contains(body2, want) {
			t.Fatalf("page 2 missing %q: %q", want, body2)
		}
	}
	if strings.Contains(body2, ".remind list 3") {
		t.Fatalf("last page advertised another page: %q", body2)
	}
	if ids := pagerButtonIDs(t, page2.msg); len(ids) != 1 || ids[0] != ".remind list 1" {
		t.Fatalf("page 2 buttons = %v, want [.remind list 1]", ids)
	}

	beforePagers := len(h.pagers)
	if got := h.dispatch("audit-rem-page3", "remind", "list 3", false); got != dispatch.ResultOK {
		t.Fatalf("empty page = %v, want a served UsageError", got)
	}
	if last := h.msgr.last(); !strings.Contains(last.Text, "halaman 3 kosong") {
		t.Fatalf("empty page hint = %q", last.Text)
	}
	if len(h.pagers) != beforePagers {
		t.Fatal("empty page sent an interactive message")
	}
}

// TestAuditPersonalChecklistPaginationAndDetail proves a checklist page is
// bounded per checklist while .checklist show keeps every item reachable.
func TestAuditPersonalChecklistPaginationAndDetail(t *testing.T) {
	h := newPersonalDispatchHarness(t, true)
	ctx := context.Background()
	base := time.Now().UnixMilli()
	for i := 1; i <= 12; i++ {
		if _, err := h.db.CreateChecklist(ctx, userJID, fmt.Sprintf("list-%02d", i), []string{"satu"}, base+int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	items := make([]string, 10)
	for i := range items {
		items[i] = fmt.Sprintf("barang-%02d", i+1)
	}
	big, err := h.db.CreateChecklist(ctx, userJID, "Besar", items, base+100)
	if err != nil {
		t.Fatal(err)
	}

	if got := h.dispatch("audit-chk-page1", "checklist", "list", false); got != dispatch.ResultOK {
		t.Fatalf("page 1 = %v", got)
	}
	page1 := h.lastPager(t)
	body1 := nativeBody(t, page1.msg)
	if strings.Contains(body1, "barang-10") {
		t.Fatalf("list body embedded item detail: %q", body1)
	}
	if !strings.Contains(body1, "Halaman: 1") {
		t.Fatalf("page 1 body missing the page fact: %q", body1)
	}
	rows1 := nativeListRowIDs(t, page1.msg)
	if len(rows1) != 10 {
		t.Fatalf("page 1 picker rows = %d, want 10", len(rows1))
	}
	if !slices.Contains(rows1, ".checklist show "+big.ChecklistID) {
		t.Fatalf("page 1 has no show row for the big checklist: %v", rows1)
	}
	if ids := pagerButtonIDs(t, page1.msg); len(ids) != 1 || ids[0] != ".checklist list 2" {
		t.Fatalf("page 1 buttons = %v, want [.checklist list 2]", ids)
	}

	if got := h.dispatch("audit-chk-page2", "checklist", "list 2", false); got != dispatch.ResultOK {
		t.Fatalf("page 2 = %v", got)
	}
	page2 := h.lastPager(t)
	body2 := nativeBody(t, page2.msg)
	rows2 := nativeListRowIDs(t, page2.msg)
	if len(rows2) != 3 {
		t.Fatalf("page 2 rows = %d, want 3", len(rows2))
	}
	if !strings.Contains(body2, "Halaman: 2") {
		t.Fatalf("page 2 missing the page fact: %q", body2)
	}
	if ids := pagerButtonIDs(t, page2.msg); len(ids) != 1 || ids[0] != ".checklist list 1" {
		t.Fatalf("page 2 buttons = %v, want [.checklist list 1]", ids)
	}

	if got := h.dispatch("audit-chk-show", "checklist", "show "+big.ChecklistID, false); got != dispatch.ResultOK {
		t.Fatalf("show = %v", got)
	}
	detail := nativeBody(t, h.lastPager(t).msg)
	for _, want := range []string{"Besar", "barang-01", "barang-10", "Progres: 0/10"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail missing %q: %q", want, detail)
		}
	}
	drows := nativeListRowIDs(t, h.lastPager(t).msg)
	for _, want := range []string{
		".checklist done " + big.ChecklistID + " 1",
		".checklist deleteitem " + big.ChecklistID + " 10",
	} {
		if !slices.Contains(drows, want) {
			t.Fatalf("detail rows missing %q: %v", want, drows)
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
