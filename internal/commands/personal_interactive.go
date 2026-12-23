// personal_interactive.go — one-complete-message native builders for the
// personal reminder/checklist lists, plus their action ids.
//
// Each request delivers ONE full native message (no pages or navigation rows):
// the body carries the full status/details and the same payload carries every
// actionable row. Every row id is a plain registered command (no raw JID, no
// opaque token), so the normal inbound router parses a tap exactly like typed text.
package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// Action ids. Each is a stable, copy-pasteable command: the checklist id and
// the 1-based item position are the only variables, never a sender JID.
func personalShowID(prefix, id string) string {
	return personalPrefix(prefix) + "checklist show " + id
}

func personalReminderShowID(prefix, id string) string {
	return personalPrefix(prefix) + "remind show " + id
}

func personalDoneItemID(prefix, id string, position int) string {
	return fmt.Sprintf("%schecklist done %s %d", personalPrefix(prefix), id, position)
}

func personalDeleteItemID(prefix, id string, position int) string {
	return fmt.Sprintf("%schecklist deleteitem %s %d", personalPrefix(prefix), id, position)
}

// personalItemPosition parses v1's 1-2 digit item selector ("1".."99").
func personalItemPosition(selector string) (int, bool) {
	if !personalItemIndexRe.MatchString(selector) {
		return 0, false
	}
	position := 0
	for _, ch := range selector {
		position = position*10 + int(ch-'0')
	}
	return position, true
}

// personalListSection wraps one row in its own purpose+index section. The
// heading never echoes user text, so emoji/newlines stay in the row fields.
func personalListSection(title string, row interactive.ListRow) interactive.ListSection {
	return interactive.ListSection{Title: title, Rows: []interactive.ListRow{row}}
}

// personalRowTitle bounds the visible row title; the full original text stays
// in the row description.
func personalRowTitle(text string) string {
	oneLine := strings.Join(strings.Fields(text), " ")
	if oneLine == "" {
		oneLine = strings.TrimSpace(text)
	}
	short, _ := listRowTitleDescription(oneLine)
	return short
}

// buildReminderListMessage builds ONE full native list (no pages) whose rows
// select a reminder by stable role-free id; tapping routes to `.remind show`.
func buildReminderListMessage(rems []store.Reminder, prefix string) (*waE2E.Message, error) {
	sections := make([]interactive.ListSection, 0, len(rems))
	facts := make([]string, len(rems))
	for i, r := range rems {
		facts[i] = strings.ReplaceAll(formatPersonalTime(r.DueAt), " · ", ", ")
	}
	headings, leftovers := listFactHeadings("Pengingat", facts)
	for i, r := range rems {
		row := interactive.ListRow{
			Title:       personalRowTitle(r.Text),
			Description: listDescription(r.Text, leftovers[i]),
			RowID:       personalReminderShowID(prefix, r.ReminderID),
		}
		sections = append(sections, personalListSection(headings[i], row))
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("reminder list has no rows")
	}
	body := fmt.Sprintf("%d pengingat tersedia. Pilih pengingat untuk melihat waktu dan aksinya.", len(rems))
	return interactive.BuildListMessageWithActions(
		"Pengingat Personal", body, "Pilih Pengingat", "",
		sections, nil, nil)
}

// checklistListBody is the status body of the full checklist picker. The
// checklists themselves live in the rows, so one message holds the whole set.
func checklistListBody(count int) string {
	return fmt.Sprintf("%d checklist tersedia. Pilih satu untuk membuka itemnya.", count)
}

// buildChecklistListMessage builds ONE full native list whose rows select a
// stable checklist by role-free id; selecting a row routes to `.checklist show`.
func buildChecklistListMessage(lists []store.Checklist, prefix string) (*waE2E.Message, error) {
	sections := make([]interactive.ListSection, 0, len(lists))
	facts := make([]string, len(lists))
	for i, c := range lists {
		done := 0
		for _, it := range c.Items {
			if it.Done {
				done++
			}
		}
		facts[i] = fmt.Sprintf("%d dari %d selesai", done, len(c.Items))
	}
	headings, leftovers := listFactHeadings("Checklist", facts)
	for i, c := range lists {
		title := personalRowTitle(c.Title)
		desc := ""
		if full := strings.TrimSpace(c.Title); !strings.Contains(title, full) {
			desc = full
		}
		row := interactive.ListRow{
			Title:       title,
			Description: listDescription(desc, leftovers[i]),
			RowID:       personalShowID(prefix, c.ChecklistID),
		}
		sections = append(sections, personalListSection(headings[i], row))
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("checklist list has no rows")
	}
	body := checklistListBody(len(lists))
	return interactive.BuildListMessageWithActions(
		"Checklist Personal", body, "Pilih Checklist", "",
		sections, nil, nil)
}

// formatChecklistDetail renders one complete detail (no pages): an optional
// mutation receipt first, then the status facts and every item. The same string
// is the interactive body and the text fallback.
func formatChecklistDetail(c store.Checklist, receipt string) string {
	done := 0
	for _, it := range c.Items {
		if it.Done {
			done++
		}
	}
	rows := make([]string, 0, len(c.Items))
	for _, it := range c.Items {
		rows = append(rows, personalChecklistItemRow(it))
	}
	return uiJoin(receipt,
		uiBold(c.Title)+"\n"+fmt.Sprintf("%d dari %d selesai", done, len(c.Items)),
		strings.Join(rows, "\n"))
}

// buildChecklistDetailMessage builds ONE complete detail: the body above plus
// every item's actions. Open items offer "Selesaikan item <n>"; every item offers
// "Hapus item <n>" so a done item can still be removed without an undo path.
func buildChecklistDetailMessage(c store.Checklist, prefix, receipt string) (*waE2E.Message, error) {
	sections := make([]interactive.ListSection, 0, len(c.Items)*2)
	for _, it := range c.Items {
		if !it.Done {
			row := interactive.ListRow{
				Title:       fmt.Sprintf("Selesaikan item %d", it.Position),
				Description: it.Text,
				RowID:       personalDoneItemID(prefix, c.ChecklistID, it.Position),
			}
			sections = append(sections, personalListSection(fmt.Sprintf("Item %d belum selesai", it.Position), row))
		}
		row := interactive.ListRow{
			Title:       fmt.Sprintf("Hapus item %d", it.Position),
			Description: it.Text,
			RowID:       personalDeleteItemID(prefix, c.ChecklistID, it.Position),
		}
		sections = append(sections, personalListSection(fmt.Sprintf("Keluarkan item %d dari daftar", it.Position), row))
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("checklist detail has no actions")
	}
	body := formatChecklistDetail(c, receipt)
	return interactive.BuildListMessageWithActions(
		"Checklist", body, "Aksi Item", "",
		sections, nil, nil)
}

// sendPersonalInteractive sends ONE native message. A group target goes to the
// owner's canonical DM and the group only sees the generic ack; a failed DM is a
// truthful failure note, never a group detail fallback. The send is marked
// no-retry first so an ambiguous native failure is not replayed as text.
func (d *Deps) sendPersonalInteractive(ctx context.Context, cc *dispatch.CommandContext, msg *waE2E.Message, groupAck string) error {
	// A cancelled request must not send even when the store already returned
	// rows; the cause travels up unchanged.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("personal interactive: %w", err)
	}
	target := cc.Envelope.ChatJID
	if cc.Envelope.IsGroup {
		target = personalOwner(cc)
	}
	cc.MarkNoRetry()
	if err := d.InteractiveSender.SendInteractive(ctx, target, msg); err != nil {
		wrapped := fmt.Errorf("personal interactive: %w", err)
		if cc.Envelope.IsGroup {
			return &dispatch.FailureNote{Note: personalDMFailureNote, Err: wrapped}
		}
		return wrapped
	}
	cc.MarkEffect()
	if cc.Envelope.IsGroup {
		return replyText(ctx, cc, groupAck)
	}
	return nil
}

// replyPersonalComplete builds and sends one complete interactive message, or
// its text fallback when the builder/sender is unavailable. The fallback runs
// only before any send, so no request is answered twice.
func (d *Deps) replyPersonalComplete(ctx context.Context, cc *dispatch.CommandContext, build func() (*waE2E.Message, error), fallback, groupAck string) error {
	if d.InteractiveSender == nil {
		return replyPersonalPrivate(ctx, cc, fallback, groupAck)
	}
	msg, err := build()
	if err != nil {
		return replyPersonalPrivate(ctx, cc, fallback, groupAck)
	}
	return d.sendPersonalInteractive(ctx, cc, msg, groupAck)
}

// deliverChecklistDetail renders the full checklist detail for a show or a
// mutation receipt as ONE complete message (no pages).
func (d *Deps) deliverChecklistDetail(ctx context.Context, cc *dispatch.CommandContext, c store.Checklist, receipt string) error {
	prefix := cc.Envelope.Prefix
	fallback := formatChecklistDetail(c, receipt)
	return d.replyPersonalComplete(ctx, cc,
		func() (*waE2E.Message, error) {
			return buildChecklistDetailMessage(c, prefix, receipt)
		},
		fallback, "detail checklist-nya udah gua kirim ke DM lu.")
}

// ── reminder series: action ids and one-complete create/show surfaces ───────

// The notification/series action ids. The occurrence id and its version (or the
// series id) are the only variables, never a sender JID, so a tap parses exactly
// like typed text.
func personalSnoozeID(prefix, id string, version int64) string {
	return fmt.Sprintf("%sremind snooze %s %d", personalPrefix(prefix), id, version)
}

func personalDoneVersionID(prefix, id string, version int64) string {
	return fmt.Sprintf("%sremind done %s %d", personalPrefix(prefix), id, version)
}

func personalCancelSeriesID(prefix, seriesID string) string {
	return personalPrefix(prefix) + "remind cancelseries " + seriesID
}

// formatReminderSeriesCreated is the one-message series receipt body.
func formatReminderSeriesCreated(s store.ReminderSeries) string {
	return uiJoin("pengingat berulangnya udah gua simpan ya.", uiCard("",
		uiFact("Isi", s.Text),
		uiFact("Jadwal", resultCardLabel(s.Schedule)),
		uiFact("Jumlah", fmt.Sprintf("%d kali", s.TotalCount)),
		uiFact("Mulai", formatPersonalTime(s.FirstDueAt)),
		uiFact("Terakhir", formatPersonalTime(s.LastDueAt)),
		uiFact("Status", personalStatus(s.Status))))
}

// replyRemindSeriesCreated sends ONE complete creation message (status + id +
// count + WIB first/last + schedule + a Batalkan seri action), or its text
// fallback before any send, with a generic group ack.
func (d *Deps) replyRemindSeriesCreated(ctx context.Context, cc *dispatch.CommandContext, s store.ReminderSeries) error {
	body := formatReminderSeriesCreated(s)
	fallback := body + "\n" + uiCommand(personalCancelSeriesID(cc.Envelope.Prefix, s.SeriesID))
	return d.replyPersonalComplete(ctx, cc,
		func() (*waE2E.Message, error) {
			return interactive.BuildNativeFlowQuickReplies("Pengingat Personal", body, "",
				[]interactive.QuickReply{{Title: "Batalkan Seri", ID: personalCancelSeriesID(cc.Envelope.Prefix, s.SeriesID)}})
		},
		fallback, "seri reminder lu udah gua set. detail-nya udah gua kirim ke DM lu.")
}

// formatReminderShow is the owner-only reminder detail body.
func formatReminderShow(r store.Reminder, series *store.ReminderSeries) string {
	rows := []string{
		uiFact("Isi", r.Text),
		uiFact("Status", personalStatus(r.Status)),
		uiFact("Waktu", formatPersonalTime(r.DueAt)),
	}
	if r.SeriesID != "" {
		rows = append(rows,
			uiFact("Pengulangan", fmt.Sprintf("ke-%d", r.OccurrenceIndex)))
	}
	if r.CancelReason != "" {
		rows = append(rows, uiFact("Alasan", r.CancelReason))
	}
	if series != nil {
		rows = append(rows,
			uiFact("Jadwal", resultCardLabel(series.Schedule)),
			uiFact("Jumlah", fmt.Sprintf("%d kali", series.TotalCount)),
			uiFact("Status seri", personalStatus(series.Status)))
	}
	return uiCard("Pengingat Personal", rows...)
}

// reminderShowButtons returns the action set valid for r's current state. A
// legacy one-shot only offers Selesai; a series occurrence also offers Tunda
// only for the states the store accepts — a delivered/failed occurrence of a
// known, non-cancelled series — and Batalkan seri while the series is not
// cancelled. A done occurrence is never reschedulable (Selesai closes it for
// good), so it is never offered a Tunda button.
func reminderShowButtons(prefix string, r store.Reminder, series *store.ReminderSeries) []interactive.QuickReply {
	var buttons []interactive.QuickReply
	if r.SeriesID != "" && series != nil && series.Status != store.ReminderSeriesCancelled &&
		(r.Status == store.ReminderSent || r.Status == store.ReminderFailed) {
		buttons = append(buttons, interactive.QuickReply{Title: "Tunda 15 Menit", ID: personalSnoozeID(prefix, r.ReminderID, r.OccurrenceVersion)})
	}
	switch r.Status {
	case store.ReminderPending, store.ReminderSending, store.ReminderSent, store.ReminderFailed:
		buttons = append(buttons, interactive.QuickReply{Title: "Selesai", ID: personalDoneVersionID(prefix, r.ReminderID, r.OccurrenceVersion)})
	}
	if r.SeriesID == "" && r.Status == store.ReminderPending {
		buttons = append(buttons, interactive.QuickReply{Title: "Batalkan", ID: personalPrefix(prefix) + "remind delete " + r.ReminderID})
	}
	if r.SeriesID != "" && series != nil && series.Status != store.ReminderSeriesCancelled {
		buttons = append(buttons, interactive.QuickReply{Title: "Batalkan Seri", ID: personalCancelSeriesID(prefix, r.SeriesID)})
	}
	return buttons
}

// replyReminderShow delivers ONE owner-only reminder detail with its live
// actions; the text fallback lists every command (and its expected version).
func (d *Deps) replyReminderShow(ctx context.Context, cc *dispatch.CommandContext, r store.Reminder, series *store.ReminderSeries) error {
	body := formatReminderShow(r, series)
	buttons := reminderShowButtons(cc.Envelope.Prefix, r, series)
	return d.replyPersonalComplete(ctx, cc,
		func() (*waE2E.Message, error) {
			return buildReminderActionsMessage(body, "", buttons)
		},
		personalActionFallback(body, buttons), "detail reminder-nya udah gua kirim ke DM lu.")
}

// formatReminderSeriesShow is the owner-only series detail body.
func formatReminderSeriesShow(s store.ReminderSeries) string {
	return uiCard("Pengingat Personal",
		uiFact("Isi", s.Text),
		uiFact("Status", personalStatus(s.Status)),
		uiFact("Jadwal", resultCardLabel(s.Schedule)),
		uiFact("Jumlah", fmt.Sprintf("%d kali", s.TotalCount)),
		uiFact("Mulai", formatPersonalTime(s.FirstDueAt)),
		uiFact("Terakhir", formatPersonalTime(s.LastDueAt)))
}

// replyReminderSeriesShow delivers ONE owner-only series detail; a cancelled
// series has no action, so its complete text card is the one message.
func (d *Deps) replyReminderSeriesShow(ctx context.Context, cc *dispatch.CommandContext, s store.ReminderSeries) error {
	body := formatReminderSeriesShow(s)
	var buttons []interactive.QuickReply
	if s.Status != store.ReminderSeriesCancelled {
		buttons = append(buttons, interactive.QuickReply{Title: "Batalkan Seri", ID: personalCancelSeriesID(cc.Envelope.Prefix, s.SeriesID)})
	}
	return d.replyPersonalComplete(ctx, cc,
		func() (*waE2E.Message, error) {
			return buildReminderActionsMessage(body, "", buttons)
		},
		personalActionFallback(body, buttons), "detail seri reminder-nya udah gua kirim ke DM lu.")
}

// buildReminderActionsMessage builds one bare native-flow message; an empty
// action set is an error so replyPersonalComplete falls back to the text card.
func buildReminderActionsMessage(body, footer string, buttons []interactive.QuickReply) (*waE2E.Message, error) {
	if len(buttons) == 0 {
		return nil, fmt.Errorf("reminder has no available action")
	}
	return interactive.BuildNativeFlowQuickReplies("Pengingat Personal", body, footer, buttons)
}

// personalActionFallback appends every available command (with its expected
// version) to the text body so a client without native buttons can still act.
func personalActionFallback(body string, buttons []interactive.QuickReply) string {
	if len(buttons) == 0 {
		return body
	}
	cmds := make([]string, 0, len(buttons))
	for _, b := range buttons {
		cmds = append(cmds, uiCommand(b.ID))
	}
	return body + "\n" + strings.Join(cmds, "\n")
}
