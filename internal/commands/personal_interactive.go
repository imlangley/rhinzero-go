// personal_interactive.go — one-complete-message native builders for the
// personal reminder/checklist pages, plus their action ids.
//
// v1 printed the list as text and (in this port) a second native pager followed
// it. W2 delivers ONE native message per request: the body carries the status,
// details and navigation, and the same payload carries the actionable rows.
// Every row id is a plain registered command (no raw JID, no opaque token), so
// the normal inbound router parses a tap exactly like typed text.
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

func personalShowPageID(prefix, id string, page int) string {
	return fmt.Sprintf("%schecklist show %s %d", personalPrefix(prefix), id, page)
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

// personalReceiptPage maps a mutated stable position to the detail page that
// shows it. Pages slice by ordinal, not by position, so a checklist with deleted
// gaps must map the item's ordinal index instead of dividing the stable position:
// a done item maps to its own ordinal, and a just-deleted item maps to the
// nearest surviving item that shifted into its old slot (clamped to the last).
func personalReceiptPage(items []store.ChecklistItem, position int) int {
	idx := 0
	for _, it := range items {
		if it.Position == position {
			return idx/personalChecklistPageSize + 1
		}
		if it.Position < position {
			idx++
		}
	}
	if idx >= len(items) {
		idx = len(items) - 1
	}
	if idx < 0 {
		idx = 0
	}
	return idx/personalChecklistPageSize + 1
}

// pageReplies returns the native prev/next quick replies for one list page.
func personalPageReplies(page int, hasNext bool, prefix, command string) []interactive.QuickReply {
	var buttons []interactive.QuickReply
	if page > 1 {
		buttons = append(buttons, interactive.QuickReply{
			Title: "Sebelumnya",
			ID:    fmt.Sprintf("%s%s list %d", personalPrefix(prefix), command, page-1),
		})
	}
	if hasNext {
		buttons = append(buttons, interactive.QuickReply{
			Title: "Berikutnya",
			ID:    fmt.Sprintf("%s%s list %d", personalPrefix(prefix), command, page+1),
		})
	}
	return buttons
}

// detailReplies returns the native prev/next quick replies for one detail page.
func personalDetailReplies(prefix, id string, page int, hasNext bool) []interactive.QuickReply {
	var buttons []interactive.QuickReply
	if page > 1 {
		buttons = append(buttons, interactive.QuickReply{Title: "Sebelumnya", ID: personalShowPageID(prefix, id, page-1)})
	}
	if hasNext {
		buttons = append(buttons, interactive.QuickReply{Title: "Berikutnya", ID: personalShowPageID(prefix, id, page+1)})
	}
	return buttons
}

// buildReminderPageMessage packs the full reminder page (same body text as the
// v1 parity list) into one native message with prev/next actions. With no
// navigation there is nothing to make interactive, so the caller keeps the text
// fallback; the list is never split into a separate pager message.
func buildReminderPageMessage(rems []store.Reminder, start, page int, hasNext bool, prefix string) (*waE2E.Message, error) {
	buttons := personalPageReplies(page, hasNext, prefix, "remind")
	if len(buttons) == 0 {
		return nil, fmt.Errorf("reminder page has no navigation")
	}
	body := formatReminderList(rems, start, page, hasNext, prefix)
	return interactive.BuildNativeFlowQuickReplies("PERSONAL", body, fmt.Sprintf("Halaman %d", page), buttons)
}

// checklistPageBody is the status/navigation body of one checklist list page.
// The checklists themselves live in the picker rows, so a 10-list page stays a
// single native message instead of a long text card plus a separate pager.
func checklistPageBody(count, page int, hasNext bool, prefix string) string {
	rows := []string{
		uiFact("Halaman", fmt.Sprint(page)),
		uiFact("Jumlah", fmt.Sprint(count)),
		uiNote("Ketuk daftar buat buka detail item."),
	}
	var nav []string
	if page > 1 {
		nav = append(nav, uiCommand(fmt.Sprintf("%schecklist list %d", personalPrefix(prefix), page-1)))
	}
	if hasNext {
		nav = append(nav, uiCommand(fmt.Sprintf("%schecklist list %d", personalPrefix(prefix), page+1)))
	}
	if len(nav) > 0 {
		rows = append(rows, uiFact("Navigasi", strings.Join(nav, " · ")))
	}
	return uiCard("PERSONAL CHECKLIST", rows...)
}

// buildChecklistListMessage builds one native list whose rows select a stable
// checklist by role-free id; selecting a row routes to `.checklist show <id>`.
func buildChecklistListMessage(lists []store.Checklist, page int, hasNext bool, prefix string) (*waE2E.Message, error) {
	rows := make([]interactive.ListRow, 0, len(lists))
	for _, c := range lists {
		done := 0
		for _, it := range c.Items {
			if it.Done {
				done++
			}
		}
		rows = append(rows, interactive.ListRow{
			Title: clampRunes(fmt.Sprintf("%s (%d/%d)", c.Title, done, len(c.Items)), 24),
			RowID: personalShowID(prefix, c.ChecklistID),
		})
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("checklist page has no rows")
	}
	body := checklistPageBody(len(lists), page, hasNext, prefix)
	sections := []interactive.ListSection{{Title: "Checklist", Rows: rows}}
	return interactive.BuildListMessageWithActions(
		"PERSONAL CHECKLIST", body, "Pilih checklist", "",
		sections, personalPageReplies(page, hasNext, prefix, "checklist"), nil)
}

// formatChecklistDetailPage renders one bounded detail page: an optional
// mutation receipt first, then the status facts, the page's items and text
// navigation. The same string is the interactive body and the text fallback.
func formatChecklistDetailPage(c store.Checklist, page int, pageItems []store.ChecklistItem, hasNext bool, prefix, receipt string) string {
	done := 0
	for _, it := range c.Items {
		if it.Done {
			done++
		}
	}
	totalPages := (len(c.Items) + personalChecklistPageSize - 1) / personalChecklistPageSize
	if totalPages < 1 {
		totalPages = 1
	}
	var rows []string
	if receipt != "" {
		rows = append(rows, receipt)
	}
	rows = append(rows,
		uiFact("Judul", c.Title),
		uiFact("ID", c.ChecklistID),
		uiFact("Progres", fmt.Sprintf("%d/%d", done, len(c.Items))),
		uiFact("Halaman", fmt.Sprintf("%d/%d", page, totalPages)),
	)
	for _, it := range pageItems {
		rows = append(rows, personalChecklistItemRow(it))
	}
	var nav []string
	if page > 1 {
		nav = append(nav, uiCommand(personalShowPageID(prefix, c.ChecklistID, page-1)))
	}
	if hasNext {
		nav = append(nav, uiCommand(personalShowPageID(prefix, c.ChecklistID, page+1)))
	}
	if len(nav) > 0 {
		rows = append(rows, uiFact("Navigasi", strings.Join(nav, " · ")))
	}
	return uiCard("CHECKLIST", rows...)
}

// buildChecklistDetailMessage builds one native detail page: the body above plus
// per-item actions. Open items offer "+Selesai <n>"; every item offers
// "Hapus <n>" so a done item can still be removed without an undo path.
func buildChecklistDetailMessage(c store.Checklist, page int, pageItems []store.ChecklistItem, hasNext bool, prefix, receipt string) (*waE2E.Message, error) {
	var markRows, deleteRows []interactive.ListRow
	for _, it := range pageItems {
		if !it.Done {
			markRows = append(markRows, interactive.ListRow{
				Title: fmt.Sprintf("+Selesai %d", it.Position),
				RowID: personalDoneItemID(prefix, c.ChecklistID, it.Position),
			})
		}
		deleteRows = append(deleteRows, interactive.ListRow{
			Title: fmt.Sprintf("Hapus %d", it.Position),
			RowID: personalDeleteItemID(prefix, c.ChecklistID, it.Position),
		})
	}
	var sections []interactive.ListSection
	if len(markRows) > 0 {
		sections = append(sections, interactive.ListSection{Title: "Tandai selesai", Rows: markRows})
	}
	if len(deleteRows) > 0 {
		sections = append(sections, interactive.ListSection{Title: "Hapus item", Rows: deleteRows})
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("checklist detail has no actions")
	}
	body := formatChecklistDetailPage(c, page, pageItems, hasNext, prefix, receipt)
	return interactive.BuildListMessageWithActions(
		"CHECKLIST", body, "Aksi item", "",
		sections, personalDetailReplies(prefix, c.ChecklistID, page, hasNext), nil)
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

// deliverChecklistDetail renders one bounded detail page for a show or a
// mutation receipt. A user-typed page beyond the last is a UsageError; a
// mutation receipt clamps to the last page so a delete that shrinks the list
// still answers instead of refunding a durable change.
func (d *Deps) deliverChecklistDetail(ctx context.Context, cc *dispatch.CommandContext, c store.Checklist, page int, receipt string) error {
	totalPages := (len(c.Items) + personalChecklistPageSize - 1) / personalChecklistPageSize
	if totalPages < 1 {
		totalPages = 1
	}
	if page < 1 {
		return &dispatch.UsageError{Message: "nomor halaman harus angka mulai dari 1."}
	}
	if page > totalPages {
		if receipt == "" {
			return &dispatch.UsageError{Message: fmt.Sprintf("halaman %d kosong.", page)}
		}
		page = totalPages
	}
	offset := (page - 1) * personalChecklistPageSize
	end := min(offset+personalChecklistPageSize, len(c.Items))
	pageItems := c.Items[offset:end]
	hasNext := end < len(c.Items)
	prefix := cc.Envelope.Prefix
	fallback := formatChecklistDetailPage(c, page, pageItems, hasNext, prefix, receipt)
	return d.replyPersonalComplete(ctx, cc,
		func() (*waE2E.Message, error) {
			return buildChecklistDetailMessage(c, page, pageItems, hasNext, prefix, receipt)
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
	return uiCard("PERSONAL REMINDER",
		"seri reminder jadi.",
		uiFact("ID", s.SeriesID),
		uiFact("Isi", s.Text),
		uiFact("Jumlah", fmt.Sprintf("%d kali", s.TotalCount)),
		uiFact("Jadwal", s.Schedule),
		uiFact("Mulai", formatPersonalTime(s.FirstDueAt)),
		uiFact("Terakhir", formatPersonalTime(s.LastDueAt)),
		uiFact("Status", s.Status))
}

// replyRemindSeriesCreated sends ONE complete creation message (status + id +
// count + WIB first/last + schedule + a Batalkan seri action), or its text
// fallback before any send, with a generic group ack.
func (d *Deps) replyRemindSeriesCreated(ctx context.Context, cc *dispatch.CommandContext, s store.ReminderSeries) error {
	body := formatReminderSeriesCreated(s)
	fallback := body + "\n" + uiCommand(personalCancelSeriesID(cc.Envelope.Prefix, s.SeriesID))
	return d.replyPersonalComplete(ctx, cc,
		func() (*waE2E.Message, error) {
			return interactive.BuildNativeFlowQuickReplies("PERSONAL REMINDER", body, "Seri",
				[]interactive.QuickReply{{Title: "Batalkan seri", ID: personalCancelSeriesID(cc.Envelope.Prefix, s.SeriesID)}})
		},
		fallback, "seri reminder lu udah gua set. detail-nya udah gua kirim ke DM lu.")
}

// formatReminderShow is the owner-only reminder detail body.
func formatReminderShow(r store.Reminder, series *store.ReminderSeries) string {
	rows := []string{
		uiFact("ID", r.ReminderID),
		uiFact("Isi", r.Text),
		uiFact("Status", r.Status),
		uiFact("Waktu", formatPersonalTime(r.DueAt)),
	}
	if r.SeriesID != "" {
		rows = append(rows,
			uiFact("Seri", r.SeriesID),
			uiFact("Kejadian", fmt.Sprint(r.OccurrenceIndex)),
			uiFact("Versi", fmt.Sprint(r.OccurrenceVersion)))
	}
	if r.CancelReason != "" {
		rows = append(rows, uiFact("Alasan", r.CancelReason))
	}
	if series != nil {
		rows = append(rows,
			uiFact("Jadwal", series.Schedule),
			uiFact("Jumlah", fmt.Sprintf("%d kali", series.TotalCount)),
			uiFact("Seri status", series.Status))
	}
	return uiCard("PERSONAL REMINDER", rows...)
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
		buttons = append(buttons, interactive.QuickReply{Title: "Tunda 15m", ID: personalSnoozeID(prefix, r.ReminderID, r.OccurrenceVersion)})
	}
	switch r.Status {
	case store.ReminderPending, store.ReminderSending, store.ReminderSent, store.ReminderFailed:
		buttons = append(buttons, interactive.QuickReply{Title: "Selesai", ID: personalDoneVersionID(prefix, r.ReminderID, r.OccurrenceVersion)})
	}
	if r.SeriesID != "" && series != nil && series.Status != store.ReminderSeriesCancelled {
		buttons = append(buttons, interactive.QuickReply{Title: "Batalkan seri", ID: personalCancelSeriesID(prefix, r.SeriesID)})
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
			return buildReminderActionsMessage(body, "Aksi", buttons)
		},
		personalActionFallback(body, buttons), "detail reminder-nya udah gua kirim ke DM lu.")
}

// formatReminderSeriesShow is the owner-only series detail body.
func formatReminderSeriesShow(s store.ReminderSeries) string {
	return uiCard("PERSONAL REMINDER",
		uiFact("ID", s.SeriesID),
		uiFact("Isi", s.Text),
		uiFact("Status", s.Status),
		uiFact("Jadwal", s.Schedule),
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
		buttons = append(buttons, interactive.QuickReply{Title: "Batalkan seri", ID: personalCancelSeriesID(cc.Envelope.Prefix, s.SeriesID)})
	}
	return d.replyPersonalComplete(ctx, cc,
		func() (*waE2E.Message, error) {
			return buildReminderActionsMessage(body, "Aksi", buttons)
		},
		personalActionFallback(body, buttons), "detail seri reminder-nya udah gua kirim ke DM lu.")
}

// buildReminderActionsMessage builds one bare native-flow message; an empty
// action set is an error so replyPersonalComplete falls back to the text card.
func buildReminderActionsMessage(body, footer string, buttons []interactive.QuickReply) (*waE2E.Message, error) {
	if len(buttons) == 0 {
		return nil, fmt.Errorf("reminder has no available action")
	}
	return interactive.BuildNativeFlowQuickReplies("PERSONAL REMINDER", body, footer, buttons)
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
