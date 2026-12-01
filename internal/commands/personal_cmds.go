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
	"regexp"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// v1 parser/validation bounds (services/personal/*.js).
const (
	personalMinDelayMS      = 30 * 1000
	personalMaxDelayMS      = 365 * 24 * 60 * 60 * 1000
	personalMaxReminderChar = 500
	personalMaxTitleChar    = 120
	personalMaxItemChar     = 200
	personalMaxItems        = 50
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

// replyPersonalPrivate renders private detail output without leaking it into a
// group: in a DM it replies in place (v1 exact); in a group it DM-delivers the
// detail to the owner's canonical sender and sends groupAck to the group. When
// the DM itself fails the group gets a "chat gua di DM" hint instead of the
// detail, so a broken DM path never degrades into a leak.
func replyPersonalPrivate(ctx context.Context, cc *dispatch.CommandContext, detail, groupAck string) error {
	if !cc.Envelope.IsGroup {
		return replyPersonal(ctx, cc, detail)
	}
	if err := cc.Reply.ReplyText(ctx, personalOwner(cc), "", "", detail); err != nil {
		return replyPersonal(ctx, cc, " data personal ga gua tampilin di grup. chat gua di DM, nanti detailnya gua kirim ke situ.")
	}
	return replyPersonal(ctx, cc, groupAck)
}

// ── .remind ────────────────────────────────────────────────────────────────

func (d *Deps) remindCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if d.DB == nil {
			return replyPersonal(ctx, cc, "database belum siap, reminder ga bisa disimpan.")
		}
		args := cc.Envelope.RawArgs
		switch personalSubcommand(args) {
		case "add":
			return d.remindAdd(ctx, cc, args)
		case "list":
			rems, err := d.DB.ListReminders(ctx, personalOwner(cc), 20)
			if err != nil {
				return fmt.Errorf("remind list: %w", err)
			}
			return replyPersonalPrivate(ctx, cc, formatReminderList(rems),
				" list-nya udah gua kirim ke DM lu ya.")
		case "done", "selesai":
			id := personalArg(args, 1)
			if !store.ValidReminderID(id) {
				return replyPersonal(ctx, cc, "id reminder ga valid.")
			}
			if err := d.DB.MarkReminderDone(ctx, personalOwner(cc), id, time.Now().UnixMilli()); err != nil {
				if !errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("remind done: %w", err)
				}
				return replyPersonal(ctx, cc, "reminder ga ketemu.")
			}
			return replyPersonal(ctx, cc, " reminder"+id+" selesai")
		case "delete", "del", "hapus", "cancel", "batal":
			id := personalArg(args, 1)
			if !store.ValidReminderID(id) {
				return replyPersonal(ctx, cc, "id reminder ga valid.")
			}
			if err := d.DB.CancelReminder(ctx, personalOwner(cc), id, time.Now().UnixMilli()); err != nil {
				if !errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("remind delete: %w", err)
				}
				return replyPersonal(ctx, cc, "reminder ga ketemu atau udah kekirim.")
			}
			return replyPersonal(ctx, cc, " reminder"+id+" dibatalin")
		default:
			return replyPersonal(ctx, cc, remindHelp(cc.Envelope.Prefix))
		}
	}
}

// ── .remind add ────────────────────────────────────────────────────────────

func (d *Deps) remindAdd(ctx context.Context, cc *dispatch.CommandContext, args string) error {
	body := strings.TrimSpace(args)
	body = personalAddRe.ReplaceAllString(body, "")
	body = strings.TrimSpace(body)
	sep := strings.Index(body, "|")
	if sep < 0 {
		return replyPersonal(ctx, cc, "formatnya: "+cc.Envelope.Prefix+"remind add 10 menit|minum obat")
	}
	durationText := strings.TrimSpace(body[:sep])
	text := strings.TrimSpace(body[sep+1:])
	durationMS, ok := parsePersonalDuration(durationText)
	if !ok || durationMS <= 0 {
		return replyPersonal(ctx, cc, "durasi reminder ga kebaca. contoh: 10 menit, 2 jam, 1 hari")
	}

	now := time.Now()
	if msg := validateReminderText(text, now.UnixMilli()+durationMS, now.UnixMilli()); msg != "" {
		return replyPersonal(ctx, cc, msg)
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
			return replyPersonal(ctx, cc, fmt.Sprintf("reminder aktif lu udah mentok (%d). hapus dulu yang lama.", store.MaxActiveReminders))
		}
		if errors.Is(err, store.ErrInvalidOwner) {
			return replyPersonal(ctx, cc, "target reminder ga valid.")
		}
		return fmt.Errorf("remind add: %w", err)
	}
	// The row is durable: a failed receipt below must not replay this frame
	// into a second reminder.
	cc.MarkEffect()
	cc.MarkNoRetry()
	return replyPersonalPrivate(ctx, cc,
		" reminder diset.\nid: "+rem.ReminderID+"\nwaktu: "+formatPersonalTime(rem.DueAt),
		" reminder lu udah gua set. detail-nya udah gua kirim ke DM lu.")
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

func formatReminderList(rems []store.Reminder) string {
	if len(rems) == 0 {
		return "Belum ada reminder aktif."
	}
	var b strings.Builder
	for i, r := range rems {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "%d. *%s*\nID: %s\nWaktu: %s\nStatus: %s",
			i+1, r.Text, r.ReminderID, formatPersonalTime(r.DueAt), r.Status)
	}
	return b.String()
}

func remindHelp(prefix string) string {
	if prefix == "" {
		prefix = "."
	}
	return strings.Join([]string{
		"*personal reminder*",
		fmt.Sprintf(" %sremind add 10 menit|minum obat", prefix),
		fmt.Sprintf(" %sremind list", prefix),
		fmt.Sprintf(" %sremind done <id>", prefix),
		fmt.Sprintf(" %sremind delete <id>", prefix),
	}, "\n")
}

// ── .checklist ─────────────────────────────────────────────────────────────

func (d *Deps) checklistCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if d.DB == nil {
			return replyPersonal(ctx, cc, "database belum siap, checklist ga bisa disimpan.")
		}
		args := cc.Envelope.RawArgs
		switch personalSubcommand(args) {
		case "add":
			return d.checklistAdd(ctx, cc, args)
		case "list":
			lists, err := d.DB.ListChecklists(ctx, personalOwner(cc), 10)
			if err != nil {
				return fmt.Errorf("checklist list: %w", err)
			}
			return replyPersonalPrivate(ctx, cc, formatChecklistList(lists),
				" list-nya udah gua kirim ke DM lu ya.")
		case "done", "selesai", "cek":
			id := personalArg(args, 1)
			sel := personalArg(args, 2)
			return d.checklistDone(ctx, cc, id, sel)
		case "delete", "del", "hapus", "archive", "arsip":
			id := personalArg(args, 1)
			if !store.ValidChecklistID(id) {
				return replyPersonal(ctx, cc, "id checklist ga valid.")
			}
			if err := d.DB.ArchiveChecklist(ctx, personalOwner(cc), id, time.Now().UnixMilli()); err != nil {
				if !errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("checklist archive: %w", err)
				}
				return replyPersonal(ctx, cc, "checklist ga ketemu.")
			}
			return replyPersonal(ctx, cc, "oke, checklist"+id+" gua arsipin.")
		default:
			return replyPersonal(ctx, cc, checklistHelp(cc.Envelope.Prefix))
		}
	}
}

func (d *Deps) checklistAdd(ctx context.Context, cc *dispatch.CommandContext, args string) error {
	body := strings.TrimSpace(args)
	body = personalAddRe.ReplaceAllString(body, "")
	body = strings.TrimSpace(body)
	sep := strings.Index(body, "|")
	if sep < 0 {
		return &dispatch.UsageError{Message: "formatnya: " + cc.Envelope.Prefix + "checklist add Judul|item 1, item 2"}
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
			return replyPersonal(ctx, cc, fmt.Sprintf("checklist aktif lu udah mentok (%d). hapus dulu yang lama.", store.MaxActiveChecklists))
		}
		if errors.Is(err, store.ErrInvalidOwner) {
			return replyPersonal(ctx, cc, "owner checklist ga valid.")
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
		"checklist lu udah jadi. detail-nya gua kirim ke DM lu ya.")
}

func (d *Deps) checklistDone(ctx context.Context, cc *dispatch.CommandContext, id, selector string) error {
	if !store.ValidChecklistID(id) {
		return replyPersonal(ctx, cc, "id checklist ga valid.")
	}
	if !personalItemIndexRe.MatchString(selector) {
		return replyPersonal(ctx, cc, "nomor item ga valid.")
	}
	position := 0
	for _, ch := range selector {
		position = position*10 + int(ch-'0')
	}
	list, err := d.DB.MarkChecklistItemDone(ctx, personalOwner(cc), id, position, time.Now().UnixMilli())
	if err != nil {
		if errors.Is(err, store.ErrItemOutOfRange) {
			return replyPersonal(ctx, cc, "nomor item ga valid.")
		}
		if !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("checklist done: %w", err)
		}
		return replyPersonal(ctx, cc, "checklist ga ketemu.")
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

func formatChecklistList(lists []store.Checklist) string {
	if len(lists) == 0 {
		return "belum ada checklist aktif."
	}
	const box = "[ ]" // unchecked marker; checked items render as "[x]"
	var b strings.Builder
	for i, c := range lists {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "%d. *%s*\nID: %s\n", i+1, c.Title, c.ChecklistID)
		for j, it := range c.Items {
			mark := box
			if it.Done {
				mark = "[x]"
			}
			fmt.Fprintf(&b, "- %s %d. %s\n", mark, j+1, it.Text)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func checklistHelp(prefix string) string {
	if prefix == "" {
		prefix = "."
	}
	return strings.Join([]string{
		"*personal checklist*",
		fmt.Sprintf(" %schecklist add Belanja|beras, telur, susu", prefix),
		fmt.Sprintf(" %schecklist list", prefix),
		fmt.Sprintf(" %schecklist done <checklistId> <nomor>", prefix),
		fmt.Sprintf(" %schecklist delete <checklistId>", prefix),
	}, "\n")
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
