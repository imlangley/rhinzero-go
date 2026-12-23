package commands

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// ── harness ────────────────────────────────────────────────────────────────

// sentText is one captured outbound text message with its target chat.
type sentText struct {
	ChatJID string
	Text    string
}

// personalMessenger captures (chat, text) pairs so tests can assert both the
// reply body and where it was delivered.
type personalMessenger struct {
	sent []sentText
}

func (m *personalMessenger) ReplyText(_ context.Context, chatJID, _, _, text string) error {
	m.sent = append(m.sent, sentText{ChatJID: chatJID, Text: text})
	return nil
}

func (m *personalMessenger) React(context.Context, string, string, string) error { return nil }
func (m *personalMessenger) Send(context.Context, string, *waE2E.Message) error  { return nil }
func (m *personalMessenger) RevokeMessage(context.Context, string, string, string) error {
	return nil
}

func (m *personalMessenger) last() sentText {
	if len(m.sent) == 0 {
		return sentText{}
	}
	return m.sent[len(m.sent)-1]
}

type personalHarness struct {
	db   *store.DB
	msgr *personalMessenger
	deps *Deps
}

func newPersonalHarness(t *testing.T) *personalHarness {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath: filepath.Join(t.TempDir(), "app-data.sqlite"),
	})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return &personalHarness{db: db, msgr: &personalMessenger{}, deps: &Deps{DB: db}}
}

// run dispatches one .remind/.checklist invocation with a raw argument string.
func (h *personalHarness) run(t *testing.T, cmd, rawArgs string, group bool) {
	t.Helper()
	h.runAs(t, cmd, rawArgs, group, userJID)
}

// runAs is run with an explicit raw sender JID (e.g. a device-suffixed form).
func (h *personalHarness) runAs(t *testing.T, cmd, rawArgs string, group bool, sender string) {
	t.Helper()
	if err := h.call(cmd, rawArgs, group, sender); err != nil {
		t.Fatalf("%s handler: %v", cmd, err)
	}
}

// call invokes the handler and returns its error so no-work branches can be
// asserted as *dispatch.UsageError (the dispatcher owns their one hint).
func (h *personalHarness) call(cmd, rawArgs string, group bool, sender string) error {
	chat := userJID
	if group {
		chat = "120363000000000000@g.us"
	}
	env := ingest.Envelope{
		MessageID: "m-" + cmd, ChatJID: chat, SenderJID: sender,
		Timestamp: time.Now(), Kind: ingest.KindMessage, IsGroup: group,
		Prefix: ".", Command: cmd, RawArgs: rawArgs,
	}
	var handler dispatch.HandlerFunc
	switch cmd {
	case "remind":
		handler = h.deps.remindCmd()
	case "checklist":
		handler = h.deps.checklistCmd()
	default:
		return fmt.Errorf("unknown cmd %q", cmd)
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming(cmd, observability.ChatDM),
		Reply:    h.msgr,
	}
	return handler(context.Background(), cc)
}

// requirePersonalUsage asserts a no-work branch returns the one dispatcher-owned
// hint instead of replying itself.
func requirePersonalUsage(t *testing.T, err error, want string) {
	t.Helper()
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("error = %v, want *dispatch.UsageError", err)
	}
	if !strings.Contains(usage.Message, want) {
		t.Fatalf("usage message = %q, want %q", usage.Message, want)
	}
}

// ── registration ───────────────────────────────────────────────────────────

func TestPersonalRegistrationNoCollisions(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterPersonalCommands(reg, &Deps{}); err != nil {
		t.Fatalf("register personal: %v", err)
	}
	router := reg.Freeze()
	for _, name := range []string{"remind", "reminder", "ingatkan", "checklist", "todo"} {
		if _, ok := router.Lookup(name); !ok {
			t.Fatalf("%q not registered", name)
		}
	}
	if _, ok := router.Lookup("remind"); !ok {
		t.Fatal("remind missing")
	}
	// Registering the family twice must fail loudly (alias collision), never
	// silently overwrite.
	if err := RegisterPersonalCommands(reg, &Deps{}); err == nil {
		t.Fatal("second registration should fail on a frozen registry")
	}
}

// ── .remind add ────────────────────────────────────────────────────────────

// TestPersonalOwnerCanonicalizationBindsOneRow proves a device-suffixed sender
// (`6281...:14@s.whatsapp.net`) and the bare phone form share one owner row and
// the DM target is the canonical bare JID — never the raw device-suffixed form.
func TestPersonalOwnerCanonicalizationBindsOneRow(t *testing.T) {
	h := newPersonalHarness(t)
	const deviceSender = "628111111111:14@s.whatsapp.net"

	h.runAs(t, "remind", "add 10 menit|minum obat", false, deviceSender)
	// The reply was delivered to the bare owner JID, not the device form.
	if got := h.msgr.last().ChatJID; got != userJID {
		t.Fatalf("reply chat = %q, want canonical %q", got, userJID)
	}
	// The stored row is keyed and targeted canonically.
	list, err := h.db.ListReminders(context.Background(), userJID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].OwnerJID != userJID || list[0].ChatJID != userJID {
		t.Fatalf("reminder row not canonicalized: %+v", list)
	}

	// A checklist add through the same device-suffixed sender lands under the
	// same canonical owner (no second owner row).
	h.runAs(t, "checklist", "add Belanja|beras", false, deviceSender)
	chks, err := h.db.ListChecklists(context.Background(), userJID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(chks) != 1 || chks[0].OwnerJID != userJID {
		t.Fatalf("checklist not canonicalized: %+v", chks)
	}
}

func TestRemindAddPersistsOwnerBoundReminder(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "remind", "add 10 menit|minum obat", false)

	out := h.msgr.last()
	if !strings.Contains(out.Text, "udah gua jadwalkan") || !strings.Contains(out.Text, "remind show rmd_") {
		t.Fatalf("unexpected add reply: %q", out.Text)
	}
	if out.ChatJID != userJID {
		t.Fatalf("reply chat = %q, want the DM", out.ChatJID)
	}

	list, err := h.db.ListReminders(context.Background(), userJID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("reminders = %d, want 1", len(list))
	}
	r := list[0]
	if r.OwnerJID != userJID || r.ChatJID != userJID {
		t.Fatalf("owner/chat not owner-bound: %+v", r)
	}
	if r.Status != store.ReminderPending || r.Attempts != 0 {
		t.Fatalf("initial state wrong: %+v", r)
	}
	if r.Text != "minum obat" {
		t.Fatalf("text = %q", r.Text)
	}
	// 10 menit from now, within a second of tolerance.
	delta := r.DueAt - time.Now().UnixMilli()
	if delta < 9*60*1000 || delta > 11*60*1000 {
		t.Fatalf("dueAt delta = %dms, want ~10m", delta)
	}
}

func TestRemindAddInGroupTargetsOwnerDM(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "remind", "add 2 jam|telepon ibu", true)

	list, err := h.db.ListReminders(context.Background(), userJID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("reminders = %d, want 1", len(list))
	}
	if list[0].ChatJID != userJID {
		t.Fatalf("chat target = %q, want owner DM (privacy)", list[0].ChatJID)
	}
	if list[0].SourceChatJID != "120363000000000000@g.us" {
		t.Fatalf("source chat = %q, want the group", list[0].SourceChatJID)
	}
}

func TestRemindAddArgumentErrors(t *testing.T) {
	h := newPersonalHarness(t)
	cases := []struct {
		args string
		want string
	}{
		{"add 10 menit minum", "formatnya"},
		{"add nanti|minum", "durasi reminder ga kebaca"},
		{"add 10 menit|", "isi reminder kosong."},
		{"add 0 detik|minum", "durasi reminder ga kebaca"},
		{"add 10 detik|minum", "minimal reminder 30 detik"},
		{"add 400 hari|minum", "maksimal reminder 365 hari"},
	}
	for _, tc := range cases {
		requirePersonalUsage(t, h.call("remind", tc.args, false, userJID), tc.want)
	}
	if len(h.msgr.sent) != 0 {
		t.Fatalf("invalid adds sent %d replies; dispatcher owns usage reply", len(h.msgr.sent))
	}
	if list, err := h.db.ListReminders(context.Background(), userJID, 20); err != nil || len(list) != 0 {
		t.Fatalf("invalid adds persisted rows: %v %v", list, err)
	}
}

func TestRemindAddRejectsOverlongText(t *testing.T) {
	h := newPersonalHarness(t)
	requirePersonalUsage(t, h.call("remind", "add 10 menit|"+strings.Repeat("a", 501), false, userJID), "kepanjangan")
}

func TestParsePersonalDurationV1Parity(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"10 menit", 10 * 60 * 1000, true},
		{"2 jam", 2 * 60 * 60 * 1000, true},
		{"1 hari", 24 * 60 * 60 * 1000, true},
		{"30 detik", 30 * 1000, true},
		{"1 minggu", 7 * 24 * 60 * 60 * 1000, true},
		{"1 bulan", 30 * 24 * 60 * 60 * 1000, true},
		{"1 tahun", 365 * 24 * 60 * 60 * 1000, true},
		{"1 jam 30 menit", 90 * 60 * 1000, true},
		{"1mo", 30 * 24 * 60 * 60 * 1000, true}, // "mo" must win over "m"
		{"nanti", 0, false},
		{"0 menit", 0, false},
		{"", 0, false},
	}
	for _, tc := range cases {
		got, ok := parsePersonalDuration(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("parsePersonalDuration(%q) = %d,%v want %d,%v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

// ── .remind list / done / delete ───────────────────────────────────────────

func TestRemindListDMSendsInPlace(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "remind", "add 10 menit|minum obat", false)
	h.run(t, "remind", "list", false)

	out := h.msgr.last()
	if out.ChatJID != userJID {
		t.Fatalf("list chat = %q, want the DM", out.ChatJID)
	}
	if !strings.Contains(out.Text, "minum obat") || strings.Contains(out.Text, "rmd_") || !strings.Contains(out.Text, "WIB") {
		t.Fatalf("list body = %q", out.Text)
	}
	for _, banned := range []string{"Halaman", "Sebelumnya", "Berikutnya", ".remind list 2"} {
		if strings.Contains(out.Text, banned) {
			t.Fatalf("list body kept pager copy %q: %q", banned, out.Text)
		}
	}
}

func TestRemindListInGroupDMsOwnerNotGroup(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "remind", "add 10 menit|minum obat", false)
	before := len(h.msgr.sent)
	h.run(t, "remind", "list", true)

	sent := h.msgr.sent[before:]
	if len(sent) != 2 {
		t.Fatalf("group list sent %d messages, want 2 (DM + ack)", len(sent))
	}
	if sent[0].ChatJID != userJID || !strings.Contains(sent[0].Text, "minum obat") {
		t.Fatalf("private list not DM'd to owner: %+v", sent[0])
	}
	if sent[1].ChatJID != "120363000000000000@g.us" {
		t.Fatalf("ack chat = %q, want the group", sent[1].ChatJID)
	}
	if strings.Contains(sent[1].Text, "minum obat") {
		t.Fatalf("group ack leaked reminder text: %q", sent[1].Text)
	}
}

func TestRemindListEmpty(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "remind", "list", false)
	if got := h.msgr.last().Text; got != "belum ada reminder aktif nih." {
		t.Fatalf("empty list = %q", got)
	}
}

func TestRemindDoneAndDelete(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "remind", "add 10 menit|a", false)
	h.run(t, "remind", "add 20 menit|b", false)
	list, err := h.db.ListReminders(context.Background(), userJID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("setup reminders = %d", len(list))
	}
	idA, idB := list[0].ReminderID, list[1].ReminderID

	h.run(t, "remind", "done "+idA, false)
	if got := h.msgr.last().Text; !strings.Contains(got, "selesai") {
		t.Fatalf("done reply = %q", got)
	}
	h.run(t, "remind", "selesai "+idB, false)
	if got := h.msgr.last().Text; !strings.Contains(got, "selesai") {
		t.Fatalf("selesai alias reply = %q", got)
	}

	h.run(t, "remind", "add 30 menit|c", false)
	list, err = h.db.ListReminders(context.Background(), userJID, 20)
	if err != nil {
		t.Fatal(err)
	}
	idC := list[0].ReminderID
	for _, sub := range []string{"delete", "del", "hapus", "cancel", "batal"} {
		h.run(t, "remind", "add 10 menit|x-"+sub, false)
		list, err = h.db.ListReminders(context.Background(), userJID, 20)
		if err != nil {
			t.Fatal(err)
		}
		target := list[0].ReminderID
		h.run(t, "remind", sub+" "+target, false)
		if got := h.msgr.last().Text; !strings.Contains(got, "udah gua batalin") {
			t.Fatalf("%s reply = %q", sub, got)
		}
	}
	_ = idC
}

func TestRemindDoneRejectsForeignAndMalformedIDs(t *testing.T) {
	h := newPersonalHarness(t)
	// Another owner's reminder.
	other, err := h.db.CreateReminder(context.Background(), store.CreateReminderInput{
		OwnerJID: "628222222222@s.whatsapp.net", ChatJID: "628222222222@s.whatsapp.net",
		Text: "rahasia", DueAt: time.Now().Add(time.Hour).UnixMilli(),
	}, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}

	requirePersonalUsage(t, h.call("remind", "done "+other.ReminderID, false, userJID), "ga ketemu")
	// The row must be untouched.
	list, err := h.db.ListReminders(context.Background(), "628222222222@s.whatsapp.net", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Status != store.ReminderPending {
		t.Fatalf("foreign reminder mutated: %+v", list)
	}

	// Malformed / hostile ids never reach a row. A shape-invalid id is rejected
	// up front ("ga valid."); a well-formed but unknown id reads "ga ketemu.".
	for _, tc := range []struct{ id, want string }{
		{"", "id reminder ga valid."},
		{"rmd_", "id reminder ga valid."},
		{"'; DROP TABLE personal_reminders; --", "id reminder ga valid."},
		{"rmd_ZZZZZZZZ", "id reminder ga valid."},
		{"1", "id reminder ga valid."},
		{"rmd_deadbeef", "ga ketemu"},
	} {
		requirePersonalUsage(t, h.call("remind", "delete "+tc.id, false, userJID), tc.want)
	}
	// Table still intact.
	if _, err := h.db.ListReminders(context.Background(), "628222222222@s.whatsapp.net", 20); err != nil {
		t.Fatalf("table damaged: %v", err)
	}
}

func TestRemindHelpFallbacks(t *testing.T) {
	h := newPersonalHarness(t)
	for _, args := range []string{"", "help", "ngawur"} {
		h.run(t, "remind", args, false)
		got := h.msgr.last().Text
		for _, want := range []string{"Cara Pakai", ".remind 10 menit minum obat", ".remind list", "Jam mengikuti WIB"} {
			if !strings.Contains(got, want) {
				t.Fatalf("args %q help missing %q: %q", args, want, got)
			}
		}
		for _, banned := range []string{"halaman", "Halaman", "Sebelumnya", "Berikutnya"} {
			if strings.Contains(got, banned) {
				t.Fatalf("args %q help kept pager copy %q: %q", args, banned, got)
			}
		}
	}
}

func TestRemindCapMessage(t *testing.T) {
	h := newPersonalHarness(t)
	for i := 0; i < store.MaxActiveReminders; i++ {
		h.run(t, "remind", "add 10 menit|r", false)
	}
	requirePersonalUsage(t, h.call("remind", "add 10 menit|over", false, userJID), "mentok")
}

// ── .checklist ─────────────────────────────────────────────────────────────

func TestChecklistAddAndList(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "checklist", "add Belanja|beras, telur, susu", false)
	out := h.msgr.last().Text
	if !strings.Contains(out, "udah gua simpan") || !strings.Contains(out, "0 dari 3 selesai") {
		t.Fatalf("add reply = %q", out)
	}

	h.run(t, "checklist", "list", false)
	listOut := h.msgr.last().Text
	for _, want := range []string{"Belanja", "1. [ ] beras", "2. [ ] telur", "3. [ ] susu"} {
		if !strings.Contains(listOut, want) {
			t.Fatalf("list missing %q:\n%s", want, listOut)
		}
	}
}

func TestChecklistAddReplyPreviewBoundaries(t *testing.T) {
	for _, count := range []int{1, 30, 31, 50} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			h := newPersonalHarness(t)
			items := make([]string, count)
			for i := range items {
				items[i] = fmt.Sprintf("barang %02d", i+1)
			}
			h.run(t, "checklist", "add  Belanja  | "+strings.Join(items, " , ")+" ", false)
			lists, err := h.db.ListChecklists(context.Background(), userJID, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(lists) != 1 || len(lists[0].Items) != count {
				t.Fatalf("stored checklist = %+v, want all %d items", lists, count)
			}
			list := lists[0]
			if !store.ValidChecklistID(list.ChecklistID) || list.Title != "Belanja" {
				t.Fatalf("stored id/title = %q/%q", list.ChecklistID, list.Title)
			}
			for i, item := range list.Items {
				if item.Text != items[i] || item.Position != i+1 || item.Done || item.DoneAt != 0 {
					t.Fatalf("stored item %d = %+v", i+1, item)
				}
			}
			// The creation reply is ONE complete detail: receipt + facts + every
			// item, with no pages or next-page command.
			got := h.msgr.last()
			if got.ChatJID != userJID || len(h.msgr.sent) != 1 {
				t.Fatalf("creation reply = %+v, want one owner DM", got)
			}
			for _, want := range []string{
				"checklist-nya udah gua simpan ya.",
				"Belanja",
				fmt.Sprintf("0 dari %d selesai", count),
			} {
				if !strings.Contains(got.Text, want) {
					t.Fatalf("creation reply missing %q:\n%s", want, got.Text)
				}
			}
			for i := 0; i < count; i++ {
				if want := fmt.Sprintf("%d. [ ] %s", i+1, items[i]); !strings.Contains(got.Text, want) {
					t.Fatalf("creation reply missing item %q:\n%s", want, got.Text)
				}
			}
			for _, banned := range []string{"Halaman", "Navigasi", "Berikutnya", "Sebelumnya", "... dan", list.ChecklistID} {
				if strings.Contains(got.Text, banned) {
					t.Fatalf("creation reply kept pager copy %q:\n%s", banned, got.Text)
				}
			}
		})
	}
}

func TestChecklistAddGroupDMsPreview(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "checklist", "add Belanja|beras", true)
	if len(h.msgr.sent) != 2 {
		t.Fatalf("creation sent %d replies, want DM + group ack", len(h.msgr.sent))
	}
	if detail := h.msgr.sent[0]; detail.ChatJID != userJID || !strings.Contains(detail.Text, "Belanja") || !strings.Contains(detail.Text, "1. [ ] beras") {
		t.Fatalf("creation preview not DM'd: %+v", detail)
	}
	if ack := h.msgr.sent[1]; ack.ChatJID != "120363000000000000@g.us" || ack.Text != "detail checklist-nya udah gua kirim ke DM lu." {
		t.Fatalf("group ack = %+v", ack)
	}
}

func TestChecklistAddReplyFailurePropagates(t *testing.T) {
	h := newPersonalHarness(t)
	sendErr := errors.New("reply failed")
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: userJID, SenderJID: userJID, Prefix: ".", RawArgs: "add Belanja|beras"},
		Reply:    &errMessenger{err: sendErr},
	}
	if err := h.deps.checklistCmd()(context.Background(), cc); !errors.Is(err, sendErr) {
		t.Fatalf("send error = %v, want %v", err, sendErr)
	}
	lists, err := h.db.ListChecklists(context.Background(), userJID, 10)
	if err != nil || len(lists) != 1 || len(lists[0].Items) != 1 || lists[0].Items[0].Text != "beras" {
		t.Fatalf("send failure lost stored checklist: %+v, %v", lists, err)
	}
}

func TestChecklistAddDBFailureDoesNotReplySuccess(t *testing.T) {
	h := newPersonalHarness(t)
	if err := h.db.Close(); err != nil {
		t.Fatal(err)
	}
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: userJID, SenderJID: userJID, Prefix: ".", RawArgs: "add Belanja|beras"},
		Reply:    h.msgr,
	}
	err := h.deps.checklistCmd()(context.Background(), cc)
	var usage *dispatch.UsageError
	if err == nil || errors.As(err, &usage) || !strings.HasPrefix(err.Error(), "checklist add: ") {
		t.Fatalf("DB failure error = %v, want wrapped operational error", err)
	}
	if len(h.msgr.sent) != 0 {
		t.Fatalf("DB failure sent replies: %+v", h.msgr.sent)
	}
}

func TestChecklistAddSplitsOnNewlines(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "checklist", "add Belanja|beras, telur\nsusu", false)
	lists, err := h.db.ListChecklists(context.Background(), userJID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(lists) != 1 || len(lists[0].Items) != 3 {
		t.Fatalf("items = %+v, want 3", lists)
	}
}

func TestChecklistAddValidation(t *testing.T) {
	h := newPersonalHarness(t)
	cases := []struct {
		args string
		want string
	}{
		{"add Belanja beras", "formatnya: .checklist add Judul|item 1, item 2"},
		{"add |beras", "judul checklist kosong."},
		{"add Belanja|", "item checklist kosong."},
		{"add Belanja| , \n , ", "item checklist kosong."},
		{"add Belanja|" + strings.Repeat("x", 201), "ada item checklist yang kepanjangan."},
		{"add Big|" + strings.Repeat("x,", 50) + "x", "maksimal 50 item per checklist."},
	}
	for _, tc := range cases {
		cc := &dispatch.CommandContext{
			Envelope: ingest.Envelope{ChatJID: userJID, SenderJID: userJID, Prefix: ".", RawArgs: tc.args},
			Reply:    h.msgr,
		}
		err := h.deps.checklistCmd()(context.Background(), cc)
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) || usage.Message != tc.want {
			t.Fatalf("args %q error = %v, want usage %q", tc.args, err, tc.want)
		}
	}
	if len(h.msgr.sent) != 0 {
		t.Fatalf("invalid creation sent %d replies; dispatcher owns usage reply", len(h.msgr.sent))
	}
	if lists, err := h.db.ListChecklists(context.Background(), userJID, 10); err != nil || len(lists) != 0 {
		t.Fatalf("invalid adds persisted rows: %v %v", lists, err)
	}
}

func TestChecklistDoneMarksItemAndCompletes(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "checklist", "add Belanja|beras, telur", false)
	lists, err := h.db.ListChecklists(context.Background(), userJID, 10)
	if err != nil {
		t.Fatal(err)
	}
	id := lists[0].ChecklistID

	h.run(t, "checklist", "done "+id+" 1", false)
	if got := h.msgr.last().Text; !strings.Contains(got, "item 1") || !strings.Contains(got, "udah beres") {
		t.Fatalf("done reply = %q", got)
	}
	h.run(t, "checklist", "cek "+id+" 2", false) // "cek" alias
	if got := h.msgr.last().Text; !strings.Contains(got, "udah beres") {
		t.Fatalf("cek alias reply = %q", got)
	}
	// Fully done checklist leaves the active list.
	h.run(t, "checklist", "list", false)
	if got := h.msgr.last().Text; got != "belum ada checklist aktif nih." {
		t.Fatalf("list after completion = %q", got)
	}
}

func TestChecklistDoneRejectsBadSelectors(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "checklist", "add Belanja|beras", false)
	lists, err := h.db.ListChecklists(context.Background(), userJID, 10)
	if err != nil {
		t.Fatal(err)
	}
	id := lists[0].ChecklistID

	for _, tc := range []struct{ id, sel, want string }{
		{id, "9", "nomor item ga valid."},
		{id, "0", "nomor item ga valid."},
		{id, "abc", "nomor item ga valid."},
		{id, "-1", "nomor item ga valid."},
		{id, "1.5", "nomor item ga valid."},
		{id, "100", "nomor item ga valid."},
		{"chk_deadbeef", "1", "checklist ga ketemu."},
		{"nope", "1", "id checklist ga valid."},
	} {
		requirePersonalUsage(t, h.call("checklist", "done "+tc.id+" "+tc.sel, false, userJID), tc.want)
	}
	// The item stayed unchecked.
	lists, err = h.db.ListChecklists(context.Background(), userJID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if lists[0].Items[0].Done {
		t.Fatal("invalid selector still ticked the item")
	}
}

func TestChecklistArchiveAliases(t *testing.T) {
	h := newPersonalHarness(t)
	for _, sub := range []string{"delete", "del", "hapus", "archive", "arsip"} {
		h.run(t, "checklist", "add "+sub+"|x", false)
		lists, err := h.db.ListChecklists(context.Background(), userJID, 10)
		if err != nil {
			t.Fatal(err)
		}
		var target string
		for _, c := range lists {
			if c.Title == sub {
				target = c.ChecklistID
			}
		}
		if target == "" {
			t.Fatalf("%s checklist not created", sub)
		}
		h.run(t, "checklist", sub+" "+target, false)
		if got := h.msgr.last().Text; !strings.Contains(got, "arsipin") {
			t.Fatalf("%s reply = %q", sub, got)
		}
	}
}

func TestChecklistGroupListDMsOwner(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "checklist", "add Belanja|beras", false)
	before := len(h.msgr.sent)
	h.run(t, "checklist", "list", true)

	sent := h.msgr.sent[before:]
	if len(sent) != 2 {
		t.Fatalf("group checklist list sent %d, want 2", len(sent))
	}
	if sent[0].ChatJID != userJID || !strings.Contains(sent[0].Text, "Belanja") {
		t.Fatalf("private checklist not DM'd: %+v", sent[0])
	}
	if strings.Contains(sent[1].Text, "Belanja") {
		t.Fatalf("group ack leaked checklist title: %q", sent[1].Text)
	}
}

func TestChecklistGroupDoneHidesTitle(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "checklist", "add Belanja|beras", false)
	lists, err := h.db.ListChecklists(context.Background(), userJID, 10)
	if err != nil {
		t.Fatal(err)
	}
	h.run(t, "checklist", "done "+lists[0].ChecklistID+" 1", true)
	if got := h.msgr.last().Text; strings.Contains(got, "Belanja") {
		t.Fatalf("group done reply leaked title: %q", got)
	}
}

func TestChecklistHelpFallbacks(t *testing.T) {
	h := newPersonalHarness(t)
	for _, args := range []string{"", "help", "ngawur"} {
		h.run(t, "checklist", args, false)
		got := h.msgr.last().Text
		for _, want := range []string{"Cara Pakai", ".checklist add Belanja|beras, telur, susu", ".checklist list", "dipisah koma"} {
			if !strings.Contains(got, want) {
				t.Fatalf("args %q help missing %q: %q", args, want, got)
			}
		}
		for _, banned := range []string{"halaman", "Halaman", "Sebelumnya", "Berikutnya"} {
			if strings.Contains(got, banned) {
				t.Fatalf("args %q help kept pager copy %q: %q", args, banned, got)
			}
		}
	}
}

// ── validation helpers ─────────────────────────────────────────────────────

func TestValidateChecklistInputParity(t *testing.T) {
	if msg := validateChecklistInput("Belanja", []string{"beras"}); msg != "" {
		t.Fatalf("valid input rejected: %q", msg)
	}
	if msg := validateChecklistInput("", []string{"beras"}); msg != "judul checklist kosong." {
		t.Fatalf("empty title = %q", msg)
	}
	if msg := validateChecklistInput(strings.Repeat("x", 121), []string{"a"}); msg != "judul checklist kepanjangan." {
		t.Fatalf("long title = %q", msg)
	}
	if msg := validateChecklistInput("a", nil); msg != "item checklist kosong." {
		t.Fatalf("empty items = %q", msg)
	}
	if msg := validateChecklistInput("a", []string{strings.Repeat("x", 201)}); msg != "ada item checklist yang kepanjangan." {
		t.Fatalf("long item = %q", msg)
	}
}

func TestValidateReminderTextParity(t *testing.T) {
	now := int64(1_000_000)
	if msg := validateReminderText("x", now+30_000, now); msg != "" {
		t.Fatalf("30s boundary rejected: %q", msg)
	}
	if msg := validateReminderText("x", now+29_999, now); msg != "minimal reminder 30 detik dari sekarang." {
		t.Fatalf("29.999s = %q", msg)
	}
	if msg := validateReminderText("x", now+365*24*60*60*1000, now); msg != "" {
		t.Fatalf("365d boundary rejected: %q", msg)
	}
	if msg := validateReminderText("x", now+366*24*60*60*1000, now); msg != "maksimal reminder 365 hari dari sekarang." {
		t.Fatalf("366d = %q", msg)
	}
}

// ── formatting ─────────────────────────────────────────────────────────────

func TestValidateReminderTextUsesJSLength(t *testing.T) {
	now := int64(1_000_000)
	// 250 emoji = 500 UTF-16 units: exactly at v1's cap.
	atCap := strings.Repeat("\U0001F600", 250)
	if msg := validateReminderText(atCap, now+60_000, now); msg != "" {
		t.Fatalf("500 UTF-16 units rejected: %q", msg)
	}
	over := strings.Repeat("\U0001F600", 251) // 502 units
	if msg := validateReminderText(over, now+60_000, now); msg != "isi reminder kepanjangan." {
		t.Fatalf("502 UTF-16 units = %q, want length error", msg)
	}
	// 500 ASCII chars stay valid (no off-by-one from the code-unit count).
	if msg := validateReminderText(strings.Repeat("a", 500), now+60_000, now); msg != "" {
		t.Fatalf("500 ASCII rejected: %q", msg)
	}
}

func TestFormatPersonalTimeWIB(t *testing.T) {
	// 2026-01-01T00:00:00Z == 07:00:00 WIB.
	got := formatPersonalTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli())
	if got != "1 Januari 2026 · 07.00 WIB" {
		t.Fatalf("formatPersonalTime = %q, want localized WIB", got)
	}
}
