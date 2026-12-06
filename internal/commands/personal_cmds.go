// personal_cmds.go — .remind/.checklist personal commands (v1
// helpers/Events/personal.js + services/personal/{reminders,checklists}.js).
//
// v1 stored reminders/checklists as JSON documents in the app-data collection
// facade and replied in the current chat. v2 keeps the exact subcommands,
// argument grammar, caps and reply strings but persists through normalized,
// owner-scoped tables (store/personal_repo.go). The one deliberate privacy
// deviation: a list/private-detail output is never printed into a group room;
// it is delivered to the owner's canonical DM and the group sees only an
// acknowledgement (v1 printed it in the group).
package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

// v1 parser/validation bounds (services/personal/*.js).
const (
	personalMinDelayMS      = 30 * 1000
	personalMaxDelayMS      = 365 * 24 * 60 * 60 * 1000
	personalMaxReminderChar = 500
	personalMaxTitleChar    = 120
	personalMaxItemChar     = 200
	personalMaxItems        = 50

	// One list page is bounded like v1's default limits. Reminders page through
	// the store by offset because failed rows are not bounded by the active cap.
	personalReminderPageSize  = 20
	personalChecklistPageSize = 10
	// A list previews this many items per checklist; .checklist show prints one
	// checklist in full.
	personalChecklistPreview = 5

	personalDMFailureNote = "detail personal gagal gua kirim ke DM lu. coba command-nya dari DM gua ya."
)

// personalWIB renders reminder times in Asia/Jakarta (v1 dateFormatter default).
var personalWIB = time.FixedZone("WIB", 7*60*60)

var (
	personalAddRe       = regexp.MustCompile(`(?i)^add\s+`)
	personalItemSplitRe = regexp.MustCompile("[,\n]")
	personalItemIndexRe = regexp.MustCompile(`^\d{1,2}$`)
)

// RegisterPersonalCommands wires .remind/.checklist into reg (v1
// helpers/Events/personal.js registration). The boot shell calls it from
// RegisterAll alongside the other domain families; registration is boot-phase
// only and never fails on a missing adapter, only on alias collisions.
func RegisterPersonalCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "remind", Aliases: []string{"reminder", "ingatkan"}, Category: "personal",
			Description: "Reminder personal (add/list/done/delete)", Handler: deps.remindCmd()},
		{Name: "checklist", Aliases: []string{"todo"}, Category: "personal",
			Description: "Checklist/todo personal (add/list/done/delete)", Handler: deps.checklistCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// personalSubcommand is v1 getSubcommand: first whitespace word, lowercased,
// defaulting to "help".
func personalSubcommand(args string) string {
	fields := strings.Fields(strings.TrimSpace(args))
	if len(fields) == 0 {
		return "help"
	}
	return strings.ToLower(fields[0])
}

// personalArg returns the n-th (1-based) whitespace token of args, or "".
func personalArg(args string, n int) string {
	fields := strings.Fields(strings.TrimSpace(args))
	if n < len(fields) {
		return fields[n]
	}
	return ""
}

// personalOwner canonicalizes the sender to the stable owner key the rest of
// the codebase persists (guards.go rate-limit scope, credit ledger, profiles):
// a device-suffixed or formatted JID must not fork a second owner row or
// mis-target the DM. Same idiom as credits.CanonicalUserJID callers elsewhere.
func personalOwner(cc *dispatch.CommandContext) string {
	return credits.CanonicalUserJID(cc.Envelope.SenderJID)
}

// replyPersonal sends plain text to the current chat.
func replyPersonal(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text)
}

// personalPrefix returns the invoking prefix, defaulting to "." like v1.
func personalPrefix(prefix string) string {
	if prefix == "" {
		return "."
	}
	return prefix
}

// personalListPage reads the optional 1-based page after "list". There is no
// arbitrary page ceiling: the store query pages by offset, so a big page simply
// returns an empty page. personalPageOffset refuses only pages whose row offset
// cannot be represented as an int.
func personalListPage(args string) (int, error) {
	raw := personalArg(args, 1)
	if raw == "" {
		return 1, nil
	}
	page, err := strconv.Atoi(raw)
	if err != nil || page < 1 {
		return 0, &dispatch.UsageError{Message: "nomor halaman harus angka mulai dari 1."}
	}
	return page, nil
}

// personalPageOffset converts a 1-based page to a row offset, rejecting a page
// whose (page-1)*size would overflow int before it reaches the query.
func personalPageOffset(page, size int) (int, error) {
	if page-1 > math.MaxInt/size {
		return 0, &dispatch.UsageError{Message: "nomor halaman kegedean."}
	}
	return (page - 1) * size, nil
}

// replyPersonalPrivate renders private detail output without leaking it into a
// group: in a DM it replies in place (v1 exact); in a group it DM-delivers the
// detail to the owner's canonical sender and sends groupAck to the group. A
// failed DM keeps its cause and sends no private fallback into the group: the
// dispatcher's one failure bubble (with the truthful refund line) is the only
// group message, and no replay can duplicate the attempt.
func replyPersonalPrivate(ctx context.Context, cc *dispatch.CommandContext, detail, groupAck string) error {
	if !cc.Envelope.IsGroup {
		return replyPersonal(ctx, cc, detail)
	}
	if err := cc.Reply.ReplyText(ctx, personalOwner(cc), "", "", detail); err != nil {
		cc.MarkNoRetry()
		return &dispatch.FailureNote{Note: personalDMFailureNote, Err: err}
	}
	return replyPersonal(ctx, cc, groupAck)
}

// personalPager is the next/previous state of one list page.
type personalPager struct {
	command string // canonical route name: "remind" | "checklist"
	page    int
	hasPrev bool
	hasNext bool
}

// sendPersonalPager adds native next/previous buttons to a delivered list. The
// text already carries the same commands, so a build/send failure here loses
// nothing and is only logged (the list itself was delivered).
func (d *Deps) sendPersonalPager(ctx context.Context, cc *dispatch.CommandContext, chat string, p personalPager) {
	if d.InteractiveSender == nil || (!p.hasPrev && !p.hasNext) {
		return
	}
	prefix := personalPrefix(cc.Envelope.Prefix)
	pageID := func(n int) string {
		return fmt.Sprintf("%s%s list %d", prefix, p.command, n)
	}
	var buttons []interactive.QuickReply
	if p.hasPrev {
		buttons = append(buttons, interactive.QuickReply{Title: "Sebelumnya", ID: pageID(p.page - 1)})
	}
	if p.hasNext {
		buttons = append(buttons, interactive.QuickReply{Title: "Berikutnya", ID: pageID(p.page + 1)})
	}
	msg, err := interactive.BuildNativeFlowQuickReplies("PERSONAL", fmt.Sprintf("Halaman %d", p.page), d.botDisplayName(), buttons)
	if err != nil {
		return
	}
	if err := d.InteractiveSender.SendInteractive(ctx, chat, msg); err != nil {
		slog.Warn("personal_pager_send_failed", "err", err.Error())
	}
}

// replyPersonalList delivers one bounded page plus the optional pager. A failed
// group DM stays a failure with its cause instead of being swallowed by the
// group acknowledgement.
func (d *Deps) replyPersonalList(ctx context.Context, cc *dispatch.CommandContext, detail, groupAck string, pager personalPager) error {
	if !cc.Envelope.IsGroup {
		if err := replyPersonal(ctx, cc, detail); err != nil {
			return err
		}
		d.sendPersonalPager(ctx, cc, cc.Envelope.ChatJID, pager)
		return nil
	}
	if err := cc.Reply.ReplyText(ctx, personalOwner(cc), "", "", detail); err != nil {
		cc.MarkNoRetry()
		return &dispatch.FailureNote{Note: personalDMFailureNote, Err: err}
	}
	d.sendPersonalPager(ctx, cc, personalOwner(cc), pager)
	return replyPersonal(ctx, cc, groupAck)
}

// ── .remind ────────────────────────────────────────────────────────────────

func (d *Deps) remindCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if d.DB == nil {
			return &dispatch.UsageError{Message: "database belum siap, reminder ga bisa disimpan."}
		}
		args := cc.Envelope.RawArgs
		switch personalSubcommand(args) {
		case "add":
			return d.remindAdd(ctx, cc, args)
		case "list":
			return d.remindList(ctx, cc, args)
		case "done", "selesai":
			id := personalArg(args, 1)
			if !store.ValidReminderID(id) {
				return &dispatch.UsageError{Message: "id reminder ga valid."}
			}
			if err := d.DB.MarkReminderDone(ctx, personalOwner(cc), id, time.Now().UnixMilli()); err != nil {
				if !errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("remind done: %w", err)
				}
				return &dispatch.UsageError{Message: "reminder ga ketemu."}
			}
			return replyPersonal(ctx, cc, "reminder "+id+" selesai")
		case "delete", "del", "hapus", "cancel", "batal":
			id := personalArg(args, 1)
			if !store.ValidReminderID(id) {
				return &dispatch.UsageError{Message: "id reminder ga valid."}
			}
			if err := d.DB.CancelReminder(ctx, personalOwner(cc), id, time.Now().UnixMilli()); err != nil {
				if !errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("remind delete: %w", err)
				}
				return &dispatch.UsageError{Message: "reminder ga ketemu atau udah kekirim."}
			}
			return replyPersonal(ctx, cc, "reminder "+id+" dibatalin")
		default:
			return replyPersonal(ctx, cc, remindHelp(cc.Envelope.Prefix))
		}
	}
}

// remindList renders one bounded page. The offset query plus a lookahead row
// proves has-more without a count query; the text always carries the page
// commands so a missing interactive sender never strands the user.
func (d *Deps) remindList(ctx context.Context, cc *dispatch.CommandContext, args string) error {
	page, err := personalListPage(args)
	if err != nil {
		return err
	}
	offset, err := personalPageOffset(page, personalReminderPageSize)
	if err != nil {
		return err
	}
	rems, err := d.DB.ListRemindersPage(ctx, personalOwner(cc), personalReminderPageSize+1, offset)
	if err != nil {
		return fmt.Errorf("remind list: %w", err)
	}
	if len(rems) == 0 {
		if page > 1 {
			return &dispatch.UsageError{Message: fmt.Sprintf("halaman %d kosong.", page)}
		}
		return replyPersonal(ctx, cc, "Belum ada reminder aktif.")
	}
	end := min(personalReminderPageSize, len(rems))
	hasNext := len(rems) > end
	detail := formatReminderList(rems[:end], offset, page, hasNext, cc.Envelope.Prefix)
	return d.replyPersonalList(ctx, cc, detail, "list-nya udah gua kirim ke DM lu ya.", personalPager{
		command: "remind", page: page, hasPrev: page > 1, hasNext: hasNext,
	})
}

// ── .remind add ────────────────────────────────────────────────────────────

func (d *Deps) remindAdd(ctx context.Context, cc *dispatch.CommandContext, args string) error {
	body := strings.TrimSpace(args)
	body = personalAddRe.ReplaceAllString(body, "")
	body = strings.TrimSpace(body)
	sep := strings.Index(body, "|")
	if sep < 0 {
		return &dispatch.UsageError{Message: "formatnya: " + personalPrefix(cc.Envelope.Prefix) + "remind add 10 menit|minum obat"}
	}
	durationText := strings.TrimSpace(body[:sep])
	text := strings.TrimSpace(body[sep+1:])
	durationMS, ok := parsePersonalDuration(durationText)
	if !ok || durationMS <= 0 {
		return &dispatch.UsageError{Message: "durasi reminder ga kebaca. contoh: 10 menit, 2 jam, 1 hari"}
	}

	now := time.Now()
	if msg := validateReminderText(text, now.UnixMilli()+durationMS, now.UnixMilli()); msg != "" {
		return &dispatch.UsageError{Message: msg}
	}
	chatJID := personalOwner(cc) // private target: the owner's own DM
	rem, err := d.DB.CreateReminder(ctx, store.CreateReminderInput{
		OwnerJID:      personalOwner(cc),
		ChatJID:       chatJID,
		SourceChatJID: cc.Envelope.ChatJID,
		Text:          text,
		DueAt:         now.UnixMilli() + durationMS,
	}, now.UnixMilli())
	if err != nil {
		if errors.Is(err, store.ErrPersonalCapReached) {
			return &dispatch.UsageError{Message: fmt.Sprintf("reminder aktif lu udah mentok (%d). hapus dulu yang lama.", store.MaxActiveReminders)}
		}
		if errors.Is(err, store.ErrInvalidOwner) {
			return &dispatch.UsageError{Message: "target reminder ga valid."}
		}
		return fmt.Errorf("remind add: %w", err)
	}
	// The row is durable: a failed receipt below must not replay this frame
	// into a second reminder.
	cc.MarkEffect()
	cc.MarkNoRetry()
	return replyPersonalPrivate(ctx, cc,
		"reminder diset.\nid: "+rem.ReminderID+"\nwaktu: "+formatPersonalTime(rem.DueAt),
		"reminder lu udah gua set. detail-nya udah gua kirim ke DM lu.")
}

// personalLen is JavaScript's String#length: UTF-16 code units, so an emoji
// counts as 2. v1 compared raw `.length`, and using runes here would let an
// emoji-only reminder of 500 chars (JS length 1000) slip past the cap.
func personalLen(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// validateReminderText applies v1 validateReminderInput (text + delay window).
// It returns the v1 user-facing message, or "" when the input is valid: these
// are UI strings that must match v1 byte-for-byte (trailing period included),
// not sentinel errors.
func validateReminderText(text string, dueAtMS, nowMS int64) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return "isi reminder kosong."
	}
	if personalLen(text) > personalMaxReminderChar {
		return "isi reminder kepanjangan."
	}
	delta := dueAtMS - nowMS
	if delta < personalMinDelayMS {
		return "minimal reminder 30 detik dari sekarang."
	}
	if delta > personalMaxDelayMS {
		return "maksimal reminder 365 hari dari sekarang."
	}
	return ""
}

func formatReminderList(rems []store.Reminder, start, page int, hasNext bool, prefix string) string {
	rows := []string{uiFact("Halaman", fmt.Sprint(page))}
	for i, r := range rems {
		rows = append(rows,
			fmt.Sprintf("%d. *%s*", start+i+1, r.Text),
			uiFact("ID", r.ReminderID),
			uiFact("Waktu", formatPersonalTime(r.DueAt)),
			uiFact("Status", r.Status))
	}
	if hasNext {
		rows = append(rows, uiFact("Berikutnya", uiCommand(fmt.Sprintf("%sremind list %d", personalPrefix(prefix), page+1))))
	}
	if page > 1 {
		rows = append(rows, uiFact("Sebelumnya", uiCommand(fmt.Sprintf("%sremind list %d", personalPrefix(prefix), page-1))))
	}
	return uiCard("PERSONAL REMINDER", rows...)
}

func remindHelp(prefix string) string {
	p := personalPrefix(prefix)
	return uiCard("personal reminder",
		uiCommand(p+"remind add 10 menit|minum obat"),
		uiCommand(p+"remind list [halaman]"),
		uiCommand(p+"remind done <id>"),
		uiCommand(p+"remind delete <id>"))
}

// ── .checklist ─────────────────────────────────────────────────────────────

func (d *Deps) checklistCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if d.DB == nil {
			return &dispatch.UsageError{Message: "database belum siap, checklist ga bisa disimpan."}
		}
		args := cc.Envelope.RawArgs
		switch personalSubcommand(args) {
		case "add":
			return d.checklistAdd(ctx, cc, args)
		case "list":
			return d.checklistList(ctx, cc, args)
		case "show", "lihat":
			return d.checklistShow(ctx, cc, personalArg(args, 1))
		case "done", "selesai", "cek":
			id := personalArg(args, 1)
			sel := personalArg(args, 2)
			return d.checklistDone(ctx, cc, id, sel)
		case "delete", "del", "hapus", "archive", "arsip":
			id := personalArg(args, 1)
			if !store.ValidChecklistID(id) {
				return &dispatch.UsageError{Message: "id checklist ga valid."}
			}
			if err := d.DB.ArchiveChecklist(ctx, personalOwner(cc), id, time.Now().UnixMilli()); err != nil {
				if !errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("checklist archive: %w", err)
				}
				return &dispatch.UsageError{Message: "checklist ga ketemu."}
			}
			return replyPersonal(ctx, cc, "oke, checklist "+id+" gua arsipin.")
		default:
			return replyPersonal(ctx, cc, checklistHelp(cc.Envelope.Prefix))
		}
	}
}

// checklistList renders one bounded page: five preview items per checklist, the
// rest through .checklist show so a 50x200-char checklist never becomes a giant
// message. Active checklists are capped at MaxActiveChecklists, so one bounded
// read covers every page and the page number only slices in memory.
func (d *Deps) checklistList(ctx context.Context, cc *dispatch.CommandContext, args string) error {
	page, err := personalListPage(args)
	if err != nil {
		return err
	}
	offset, err := personalPageOffset(page, personalChecklistPageSize)
	if err != nil {
		return err
	}
	lists, err := d.DB.ListChecklists(ctx, personalOwner(cc), store.MaxActiveChecklists+1)
	if err != nil {
		return fmt.Errorf("checklist list: %w", err)
	}
	if offset >= len(lists) {
		if len(lists) == 0 && page == 1 {
			return replyPersonal(ctx, cc, "belum ada checklist aktif.")
		}
		return &dispatch.UsageError{Message: fmt.Sprintf("halaman %d kosong.", page)}
	}
	end := min(offset+personalChecklistPageSize, len(lists))
	hasNext := len(lists) > end
	detail := formatChecklistList(lists[offset:end], offset, page, hasNext, cc.Envelope.Prefix)
	return d.replyPersonalList(ctx, cc, detail, "list-nya udah gua kirim ke DM lu ya.", personalPager{
		command: "checklist", page: page, hasPrev: page > 1, hasNext: hasNext,
	})
}

// checklistShow prints one checklist in full. It reads through the existing
// bounded active list (the store has no single-row getter), so a detail never
// needs a new query or exposes another owner's row.
func (d *Deps) checklistShow(ctx context.Context, cc *dispatch.CommandContext, id string) error {
	if !store.ValidChecklistID(id) {
		return &dispatch.UsageError{Message: "id checklist ga valid."}
	}
	lists, err := d.DB.ListChecklists(ctx, personalOwner(cc), store.MaxActiveChecklists)
	if err != nil {
		return fmt.Errorf("checklist show: %w", err)
	}
	for _, c := range lists {
		if c.ChecklistID == id {
			return replyPersonalPrivate(ctx, cc, formatChecklistDetail(c), "detail checklist-nya udah gua kirim ke DM lu.")
		}
	}
	return &dispatch.UsageError{Message: "checklist ga ketemu."}
}

func (d *Deps) checklistAdd(ctx context.Context, cc *dispatch.CommandContext, args string) error {
	body := strings.TrimSpace(args)
	body = personalAddRe.ReplaceAllString(body, "")
	body = strings.TrimSpace(body)
	sep := strings.Index(body, "|")
	if sep < 0 {
		return &dispatch.UsageError{Message: "formatnya: " + personalPrefix(cc.Envelope.Prefix) + "checklist add Judul|item 1, item 2"}
	}
	title := strings.TrimSpace(body[:sep])
	var items []string
	for _, raw := range personalItemSplitRe.Split(body[sep+1:], -1) {
		if item := strings.TrimSpace(raw); item != "" {
			items = append(items, item)
		}
	}
	if msg := validateChecklistInput(title, items); msg != "" {
		return &dispatch.UsageError{Message: msg}
	}
	list, err := d.DB.CreateChecklist(ctx, personalOwner(cc), title, items, time.Now().UnixMilli())
	if err != nil {
		if errors.Is(err, store.ErrPersonalCapReached) {
			return &dispatch.UsageError{Message: fmt.Sprintf("checklist aktif lu udah mentok (%d). hapus dulu yang lama.", store.MaxActiveChecklists)}
		}
		if errors.Is(err, store.ErrInvalidOwner) {
			return &dispatch.UsageError{Message: "owner checklist ga valid."}
		}
		return fmt.Errorf("checklist add: %w", err)
	}
	// The row is durable: a failed receipt below must not replay this frame
	// into a second checklist.
	cc.MarkEffect()
	cc.MarkNoRetry()
	var reply strings.Builder
	fmt.Fprintf(&reply, "checklist jadi.\nid: %s\nitem: %d\n\n*%s*", list.ChecklistID, len(list.Items), list.Title)
	for _, item := range list.Items[:min(len(list.Items), 30)] {
		fmt.Fprintf(&reply, "\n- [ ] %d. %s", item.Position, item.Text)
	}
	if len(list.Items) > 30 {
		fmt.Fprintf(&reply, "\n... dan %d item lagi", len(list.Items)-30)
	}
	return replyPersonalPrivate(ctx, cc, reply.String(),
		"checklist lu udah jadi. detail-nya udah gua kirim ke DM lu.")
}

func (d *Deps) checklistDone(ctx context.Context, cc *dispatch.CommandContext, id, selector string) error {
	if !store.ValidChecklistID(id) {
		return &dispatch.UsageError{Message: "id checklist ga valid."}
	}
	if !personalItemIndexRe.MatchString(selector) {
		return &dispatch.UsageError{Message: "nomor item ga valid."}
	}
	position := 0
	for _, ch := range selector {
		position = position*10 + int(ch-'0')
	}
	list, err := d.DB.MarkChecklistItemDone(ctx, personalOwner(cc), id, position, time.Now().UnixMilli())
	if err != nil {
		if errors.Is(err, store.ErrItemOutOfRange) {
			return &dispatch.UsageError{Message: "nomor item ga valid."}
		}
		if !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("checklist done: %w", err)
		}
		return &dispatch.UsageError{Message: "checklist ga ketemu."}
	}
	if cc.Envelope.IsGroup {
		// The v1 reply carried the checklist title; keep that out of the group.
		return replyPersonal(ctx, cc, fmt.Sprintf("sip, item %s udah beres.", selector))
	}
	return replyPersonal(ctx, cc, fmt.Sprintf("sip, item %s di %s udah beres.", selector, list.Title))
}

// validateChecklistInput applies v1 validateChecklistInput (title/items caps).
// It returns the v1 user-facing message, or "" when the input is valid.
func validateChecklistInput(title string, items []string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return "judul checklist kosong."
	}
	if personalLen(title) > personalMaxTitleChar {
		return "judul checklist kepanjangan."
	}
	if len(items) == 0 {
		return "item checklist kosong."
	}
	if len(items) > personalMaxItems {
		return fmt.Sprintf("maksimal %d item per checklist.", personalMaxItems)
	}
	for _, item := range items {
		if personalLen(item) > personalMaxItemChar {
			return "ada item checklist yang kepanjangan."
		}
	}
	return ""
}

func formatChecklistList(lists []store.Checklist, start, page int, hasNext bool, prefix string) string {
	rows := []string{uiFact("Halaman", fmt.Sprint(page))}
	for i, c := range lists {
		done := 0
		for _, it := range c.Items {
			if it.Done {
				done++
			}
		}
		rows = append(rows,
			fmt.Sprintf("%d. *%s*", start+i+1, c.Title),
			uiFact("ID", c.ChecklistID),
			uiFact("Progres", fmt.Sprintf("%d/%d", done, len(c.Items))))
		shown := min(len(c.Items), personalChecklistPreview)
		for _, it := range c.Items[:shown] {
			rows = append(rows, personalChecklistItemRow(it))
		}
		if len(c.Items) > shown {
			rows = append(rows, fmt.Sprintf("... dan %d item lagi (pakai %schecklist show %s)",
				len(c.Items)-shown, personalPrefix(prefix), c.ChecklistID))
		}
	}
	if hasNext {
		rows = append(rows, uiFact("Berikutnya", uiCommand(fmt.Sprintf("%schecklist list %d", personalPrefix(prefix), page+1))))
	}
	if page > 1 {
		rows = append(rows, uiFact("Sebelumnya", uiCommand(fmt.Sprintf("%schecklist list %d", personalPrefix(prefix), page-1))))
	}
	return uiCard("PERSONAL CHECKLIST", rows...)
}

// personalChecklistItemRow renders one checkbox row; unchecked stays "[ ]".
func personalChecklistItemRow(it store.ChecklistItem) string {
	mark := "[ ]"
	if it.Done {
		mark = "[x]"
	}
	return fmt.Sprintf("- %s %d. %s", mark, it.Position, it.Text)
}

func formatChecklistDetail(c store.Checklist) string {
	done := 0
	for _, it := range c.Items {
		if it.Done {
			done++
		}
	}
	rows := []string{
		uiFact("Judul", c.Title),
		uiFact("ID", c.ChecklistID),
		uiFact("Progres", fmt.Sprintf("%d/%d", done, len(c.Items))),
	}
	for _, it := range c.Items {
		rows = append(rows, personalChecklistItemRow(it))
	}
	return uiCard("CHECKLIST", rows...)
}

func checklistHelp(prefix string) string {
	p := personalPrefix(prefix)
	return uiCard("personal checklist",
		uiCommand(p+"checklist add Belanja|beras, telur, susu"),
		uiCommand(p+"checklist list [halaman]"),
		uiCommand(p+"checklist show <id>"),
		uiCommand(p+"checklist done <checklistId> <nomor>"),
		uiCommand(p+"checklist delete <checklistId>"))
}

// ── time helpers ───────────────────────────────────────────────────────────

// formatPersonalTime renders Unix millis as v1 dateFormatter did:
// "DD/MM/YYYY HH:mm:ss" in Asia/Jakarta.
func formatPersonalTime(ms int64) string {
	return time.UnixMilli(ms).In(personalWIB).Format("02/01/2006 15:04:05")
}

// personalDurationUnits is v1 parseTimeString's unit table (ms per unit).
var personalDurationUnits = map[string]int64{
	"s": 1000, "second": 1000, "seconds": 1000, "detik": 1000,
	"m": 60000, "minute": 60000, "minutes": 60000, "menit": 60000,
	"h": 3600000, "hour": 3600000, "hours": 3600000, "jam": 3600000,
	"d": 86400000, "day": 86400000, "days": 86400000, "hari": 86400000,
	"w": 604800000, "week": 604800000, "weeks": 604800000, "minggu": 604800000,
	"mo": 2592000000, "month": 2592000000, "bulan": 2592000000,
	"y": 31536000000, "year": 31536000000, "tahun": 31536000000,
}

// personalDurationRe mirrors v1 parseTimeString's alternation order so "mo"
// wins over "m" and "month" over "mo" (leftmost-first, as in the JS regexp).
var personalDurationRe = regexp.MustCompile(`(?i)(\d+)\s*(second|seconds|detik|minute|minutes|menit|hour|hours|jam|day|days|hari|week|weeks|minggu|month|mo|bulan|year|years|tahun|s|m|h|d|w|y)`)

// parsePersonalDuration sums every "<number><unit>" pair in text, matching v1
// parseTimeString (returns ok=false when nothing matches or the total is 0).
func parsePersonalDuration(text string) (int64, bool) {
	matches := personalDurationRe.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return 0, false
	}
	var total int64
	for _, m := range matches {
		var value int64
		for _, ch := range m[1] {
			value = value*10 + int64(ch-'0')
		}
		total += value * personalDurationUnits[strings.ToLower(m[2])]
	}
	if total == 0 {
		return 0, false
	}
	return total, true
}
