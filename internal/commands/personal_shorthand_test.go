package commands

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// TestRemindShorthandSchedulesOneMinuteOnce proves the operator shorthand
// `.remind 1m tes` schedules exactly one reminder instead of falling to help.
func TestRemindShorthandSchedulesOneMinuteOnce(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "remind", "1m tes", false)
	if len(h.msgr.sent) != 1 {
		t.Fatalf("shorthand sent %d replies, want one", len(h.msgr.sent))
	}
	if out := h.msgr.last().Text; !strings.Contains(out, "udah gua jadwalkan") || !strings.Contains(out, "remind show rmd_") {
		t.Fatalf("shorthand reply fell back to help or another copy: %q", out)
	}
	list, err := h.db.ListReminders(context.Background(), userJID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Text != "tes" || list[0].OwnerJID != userJID || list[0].ChatJID != userJID {
		t.Fatalf("stored shorthand reminders = %+v, want one owner DM reminder 'tes'", list)
	}
	delta := list[0].DueAt - time.Now().UnixMilli()
	if delta < 50*1000 || delta > 70*1000 {
		t.Fatalf("shorthand due offset = %dms, want ~1m", delta)
	}
}

// TestRemindShorthandKeepsExplicitGrammars proves shorthand does not replace
// add/absolute/recurrence forms or turn invalid input into a reminder.
func TestRemindShorthandKeepsExplicitGrammars(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "remind", "add 10 menit|minum obat", false)
	h.run(t, "remind", "besok jam 07:00 rapat", false)
	h.run(t, "remind", "tiap senin jam 7 pagi 4 kali|rutin", false)
	list, err := h.db.ListReminders(context.Background(), userJID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1+1+4 {
		t.Fatalf("stored reminders = %d, want add + absolute + 4 series rows", len(list))
	}
	texts := make(map[string]int)
	for _, r := range list {
		texts[r.Text]++
	}
	for _, want := range []string{"minum obat", "rapat", "rutin"} {
		if texts[want] == 0 {
			t.Fatalf("missing reminder text %q in %+v", want, list)
		}
	}

	// Garbage and duration-only input stay help, never a stored reminder.
	for _, args := range []string{"nanti tes", "1m", "10 menit"} {
		if err := h.call("remind", args, false, userJID); err != nil {
			t.Fatalf("args %q returned %v, want help reply", args, err)
		}
		if got := h.msgr.last().Text; !strings.Contains(got, "Cara Pakai") {
			t.Fatalf("args %q reply = %q, want help", args, got)
		}
	}
	// Too-short shorthand is a no-work UsageError, with no row stored.
	requirePersonalUsage(t, h.call("remind", "10 detik tes", false, userJID), "minimal reminder 30 detik")
	if list, err := h.db.ListReminders(context.Background(), userJID, 50); err != nil || len(list) != 6 {
		t.Fatalf("invalid shorthand changed rows: %d %v", len(list), err)
	}
}

// TestRemindShorthandRecurrenceExactCounts proves an explicit pipe wins before
// greedy splitting, recurrence text stays exact, and malformed count/date
// series are no-work UsageErrors (never a shorter default-horizon series).
func TestRemindShorthandRecurrenceExactCounts(t *testing.T) {
	h := newPersonalHarness(t)
	h.run(t, "remind", "tiap senin jam 7 pagi 4 kali|rutin", false)
	h.run(t, "remind", "tiap senin jam 7 pagi 4 kali jalan", false)
	list, err := h.db.ListReminders(context.Background(), userJID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 8 {
		t.Fatalf("stored series occurrences = %d, want 8 (4+4)", len(list))
	}
	counts := make(map[string]int)
	for _, r := range list {
		counts[r.Text]++
	}
	if counts["rutin"] != 4 || counts["jalan"] != 4 || len(counts) != 2 {
		t.Fatalf("series texts = %v, want 4 rutin + 4 jalan exact", counts)
	}
	for _, args := range []string{
		"tiap senin jam 7 pagi 31 kali|salah",
		"tiap senin jam 7 pagi 31 kali salah",
		"tiap senin jam 7 pagi 4 kali sampai 2027-01-01|salah",
	} {
		requirePersonalUsage(t, h.call("remind", args, false, userJID), "berulang ga kebaca")
	}
	if list, err := h.db.ListReminders(context.Background(), userJID, 50); err != nil || len(list) != 8 {
		t.Fatalf("malformed recurrence changed rows: %d %v", len(list), err)
	}
}

// TestAuditPersonalRemindShorthandLedgerOnce proves the shorthand runs through
// the real dispatcher: one charge, one row, duplicate frame free, group target
// stays the owner DM, and the group ack leaks nothing.
func TestAuditPersonalRemindShorthandLedgerOnce(t *testing.T) {
	h := newPersonalDispatchHarness(t, true)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	if got := h.dispatch("sh-1", "remind", "1m tes", false); got != dispatch.ResultOK {
		t.Fatalf("shorthand = %v", got)
	}
	if got := h.committed(t, userJID); got != 1 {
		t.Fatalf("committed = %d, want 1", got)
	}
	if got := h.daily(t, userJID); got != 39 {
		t.Fatalf("daily = %d, want 39", got)
	}
	list, err := h.db.ListReminders(ctx, userJID, 20)
	if err != nil || len(list) != 1 || list[0].Text != "tes" {
		t.Fatalf("reminders = %+v, %v, want exactly one 'tes'", list, err)
	}
	if got := h.dispatch("sh-1", "remind", "1m tes", false); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want duplicate", got)
	}
	if list, err = h.db.ListReminders(ctx, userJID, 20); err != nil || len(list) != 1 {
		t.Fatalf("redelivery duplicated reminders: %+v, %v", list, err)
	}
	if got := h.committed(t, userJID); got != 1 {
		t.Fatalf("redelivery billed: committed = %d", got)
	}

	if got := h.dispatch("sh-2", "remind", "2m dari grup", true); got != dispatch.ResultOK {
		t.Fatalf("group shorthand = %v", got)
	}
	list, err = h.db.ListReminders(ctx, userJID, 20)
	if err != nil || len(list) != 2 {
		t.Fatalf("group shorthand reminders = %+v, %v", list, err)
	}
	for _, r := range list {
		if r.ChatJID != userJID {
			t.Fatalf("reminder %s target = %q, want owner DM", r.ReminderID, r.ChatJID)
		}
		if r.Text == "dari grup" && r.SourceChatJID != personalTestGroup {
			t.Fatalf("group source chat = %q, want %q", r.SourceChatJID, personalTestGroup)
		}
	}
	group := h.msgr.toChat(personalTestGroup)
	if len(group) != 1 || strings.Contains(group[0].Text, "dari grup") {
		t.Fatalf("group ack = %+v, want one message without the reminder text", group)
	}

	// A malformed shorthand is a served no-work hint: no row and no extra charge.
	beforeCommitted := h.committed(t, userJID)
	if got := h.dispatch("sh-bad", "remind", "10 detik salah", false); got != dispatch.ResultOK {
		t.Fatalf("bad shorthand = %v, want served UsageError", got)
	}
	if !strings.Contains(h.msgr.last().Text, "minimal reminder 30 detik") {
		t.Fatalf("bad shorthand hint = %q", h.msgr.last().Text)
	}
	if list, err = h.db.ListReminders(ctx, userJID, 20); err != nil || len(list) != 2 {
		t.Fatalf("bad shorthand changed rows: %+v, %v", list, err)
	}
	if got := h.committed(t, userJID); got != beforeCommitted {
		t.Fatalf("bad shorthand billed: committed = %d, want %d", got, beforeCommitted)
	}
}

// TestPersonalReminderListLongTextFullBody proves a cap-length reminder text is
// shown in full in the body/fallback while the tapped row title stays bounded
// and unique (ordinal prefix) with the stable show id.
func TestPersonalReminderListLongTextFullBody(t *testing.T) {
	h := newPersonalHarness(t)
	long := strings.TrimSpace(strings.Repeat("panjang ", 60))
	if personalLen(long) > personalMaxReminderChar {
		long = string([]rune(long)[:personalMaxReminderChar])
	}
	h.run(t, "remind", "1m "+long, false)
	h.run(t, "remind", "list", false)
	body := h.msgr.last().Text
	if !strings.Contains(body, long) {
		t.Fatalf("long reminder text was omitted from list body: %q", body)
	}

	d := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := d.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	rem, err := d.db.CreateReminder(ctx, store.CreateReminderInput{
		OwnerJID: userJID, ChatJID: userJID, SourceChatJID: userJID,
		Text: long, DueAt: time.Now().Add(time.Minute).UnixMilli(),
	}, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if got := d.dispatch("long-list", "remind", "list", false); got != dispatch.ResultOK {
		t.Fatalf("long list = %v", got)
	}
	msg := d.lastPager(t).msg
	rows := pickerListRows(t, msg)
	if len(rows) != 1 || !strings.Contains(rows[0].Title+rows[0].Description, long) || strings.Contains(nativeBody(t, msg), long) {
		t.Fatal("expected full reminder text in sheet only")
	}
	ids := nativeListRowIDs(t, msg)
	if len(ids) != 1 || ids[0] != ".remind show "+rem.ReminderID {
		t.Fatalf("long list rows = %v, want stable show id", ids)
	}
	title := nativeListRowTitles(t, msg)[0]
	if utf8.RuneCountInString(title) > listMaxTitleRunes || strings.HasPrefix(title, "1. ") {
		t.Fatalf("long row title = %q (runes=%d), want a bounded title without its own number", title, utf8.RuneCountInString(title))
	}
}

// TestPersonalNoPrefixUsesInvokingPrefix proves an explicit empty prefix is
// no-prefix mode (Batch 4): help, fallback hints and row ids render commands
// as "remind ..."/"checklist ...", never with a hardcoded ".".
func TestPersonalNoPrefixUsesInvokingPrefix(t *testing.T) {
	h := newPersonalHarness(t)
	ctx := context.Background()

	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: userJID, SenderJID: userJID, Prefix: "", Command: "remind", RawArgs: "help"},
		Reply:    h.msgr,
	}
	if err := h.deps.remindCmd()(ctx, cc); err != nil {
		t.Fatalf("no-prefix remind help: %v", err)
	}
	got := h.msgr.last().Text
	if !strings.Contains(got, "`remind 10 menit minum obat`") || strings.Contains(got, ".remind") {
		t.Fatalf("no-prefix remind help = %q, want unprefixed commands", got)
	}

	c, err := h.db.CreateChecklist(ctx, userJID, "Belanja", []string{"a", "b", "c", "d", "e", "f"}, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	chkCC := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: userJID, SenderJID: userJID, Prefix: "", Command: "checklist", RawArgs: "list"},
		Reply:    h.msgr,
	}
	// Text fallback hint keeps the invoking (empty) prefix.
	if err := h.deps.checklistCmd()(ctx, chkCC); err != nil {
		t.Fatalf("no-prefix checklist list fallback: %v", err)
	}
	if got := h.msgr.last().Text; !strings.Contains(got, "item lagi: `checklist show "+c.ChecklistID) || strings.Contains(got, ".checklist") {
		t.Fatalf("no-prefix checklist fallback = %q, want unprefixed show hint", got)
	}
	// Native row ids are unprefixed registered commands too.
	var sent *waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = msg
		return nil
	})
	if err := h.deps.checklistCmd()(ctx, chkCC); err != nil {
		t.Fatalf("no-prefix checklist list native: %v", err)
	}
	if sent == nil {
		t.Fatal("no-prefix checklist list sent no interactive message")
	}
	if ids := nativeListRowIDs(t, sent); len(ids) != 1 || ids[0] != "checklist show "+c.ChecklistID {
		t.Fatalf("no-prefix list rows = %v, want unprefixed show id", ids)
	}
}

// nativeListRowTitles extracts every single_select row title from a list payload.
func nativeListRowTitles(t *testing.T, msg *waE2E.Message) []string {
	t.Helper()
	var titles []string
	for _, b := range nativeButtons(t, msg) {
		if b.GetName() != "single_select" {
			continue
		}
		var params struct {
			Sections []struct {
				Rows []struct {
					Title string `json:"title"`
				} `json:"rows"`
			} `json:"sections"`
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("list params: %v", err)
		}
		for _, s := range params.Sections {
			for _, r := range s.Rows {
				titles = append(titles, r.Title)
			}
		}
	}
	return titles
}
