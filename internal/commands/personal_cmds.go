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
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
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

// personalPrefix returns the invoking prefix, defaulting to "." like v1.
func personalPrefix(prefix string) string {
	if prefix == "" {
		return "."
	}
	return prefix
}

// personalPageArg parses an optional 1-based page token. There is no arbitrary
// page ceiling: the store query pages by offset, so a big page simply returns an
// empty page. personalPageOffset refuses only pages whose row offset cannot be
// represented as an int.
func personalPageArg(raw string) (int, error) {
	if raw == "" {
		return 1, nil
	}
	page, err := strconv.Atoi(raw)
	if err != nil || page < 1 {
		return 0, &dispatch.UsageError{Message: "nomor halaman harus angka mulai dari 1."}
	}
	return page, nil
}

// personalListPage reads the optional 1-based page after "list".
func personalListPage(args string) (int, error) {
	return personalPageArg(personalArg(args, 1))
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
		return replyText(ctx, cc, detail)
	}
	if err := cc.Reply.ReplyText(ctx, personalOwner(cc), "", "", detail); err != nil {
		cc.MarkNoRetry()
		return &dispatch.FailureNote{Note: personalDMFailureNote, Err: err}
	}
	return replyText(ctx, cc, groupAck)
}

// ── .remind ────────────────────────────────────────────────────────────────

func (d *Deps) remindCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("remind: %w", err)
		}
		if d.DB == nil {
			return &dispatch.UsageError{Message: "database-nya belum siap nih, reminder ga bisa disimpan."}
		}
		args := cc.Envelope.RawArgs
		switch personalSubcommand(args) {
		case "add":
			return d.remindAdd(ctx, cc, args)
		case "list":
			return d.remindList(ctx, cc, args)
		case "show", "lihat":
			return d.remindShow(ctx, cc, personalArg(args, 1))
		case "done", "selesai":
			return d.remindDone(ctx, cc, personalArg(args, 1), personalArg(args, 2))
		case "snooze", "tunda":
			return d.remindSnooze(ctx, cc, personalArg(args, 1), personalArg(args, 2))
		case "cancelseries", "batalseri":
			return d.remindCancelSeries(ctx, cc, personalArg(args, 1))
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
			// The cancel is durable: a failed receipt must not replay it.
			cc.MarkEffect()
			cc.MarkNoRetry()
			return replyText(ctx, cc, "reminder "+id+" dibatalin")
		default:
			return replyText(ctx, cc, remindHelp(cc.Envelope.Prefix))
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
		return replyText(ctx, cc, "belum ada reminder aktif nih.")
	}
	end := min(personalReminderPageSize, len(rems))
	hasNext := len(rems) > end
	pageReminders := rems[:end]
	detail := formatReminderList(pageReminders, offset, page, hasNext, cc.Envelope.Prefix)
	return d.replyPersonalComplete(ctx, cc,
		func() (*waE2E.Message, error) {
			return buildReminderPageMessage(pageReminders, offset, page, hasNext, cc.Envelope.Prefix)
		},
		detail, "list-nya udah gua kirim ke DM lu ya.")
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
	now := time.Now()
	// Recurrence is decided BEFORE the one-shot parse: an explicit "tiap/setiap"
	// is a series, and a malformed series is a UsageError, never silently read as
	// a single near-future reminder.
	if recurrenceWordRe.MatchString(durationText) {
		return d.remindAddSeries(ctx, cc, durationText, text, now)
	}
	due, ok := parsePersonalReminderTime(durationText, now)
	if !ok {
		return &dispatch.UsageError{Message: "durasi reminder ga kebaca. contoh: 10 menit, 2 jam, 1 hari"}
	}
	if msg := validateReminderText(text, due.UnixMilli(), now.UnixMilli()); msg != "" {
		return &dispatch.UsageError{Message: msg}
	}
	chatJID := personalOwner(cc) // private target: the owner's own DM
	rem, err := d.DB.CreateReminder(ctx, store.CreateReminderInput{
		OwnerJID:      personalOwner(cc),
		ChatJID:       chatJID,
		SourceChatJID: cc.Envelope.ChatJID,
		Text:          text,
		DueAt:         due.UnixMilli(),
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

// remindAddSeries validates one approved bounded recurrence and persists it as a
// prematerialized series. The schedule/occurrences grammar lives in
// parsePersonalReminderSeries; a malformed recurrence is a UsageError here, never
// a silent one-shot.
func (d *Deps) remindAddSeries(ctx context.Context, cc *dispatch.CommandContext, durationText, text string, now time.Time) error {
	schedule, dueTimes, ok := parsePersonalReminderSeries(durationText, now)
	if !ok {
		return &dispatch.UsageError{Message: "jadwal reminder berulang ga kebaca. contoh: " + personalPrefix(cc.Envelope.Prefix) + "remind add tiap senin jam 7 pagi 4 kali|rapat"}
	}
	if msg := validateReminderText(text, dueTimes[0], now.UnixMilli()); msg != "" {
		return &dispatch.UsageError{Message: msg}
	}
	series, err := d.DB.CreateReminderSeries(ctx, store.CreateReminderSeriesInput{
		OwnerJID:      personalOwner(cc),
		ChatJID:       personalOwner(cc), // private target: the owner's own DM
		SourceChatJID: cc.Envelope.ChatJID,
		Text:          text,
		Schedule:      schedule,
		DueTimes:      dueTimes,
	}, now.UnixMilli())
	if err != nil {
		switch {
		case errors.Is(err, store.ErrPersonalCapReached):
			return &dispatch.UsageError{Message: fmt.Sprintf("reminder aktif lu udah mentok (%d). hapus dulu yang lama.", store.MaxActiveReminders)}
		case errors.Is(err, store.ErrInvalidOwner):
			return &dispatch.UsageError{Message: "target reminder ga valid."}
		case errors.Is(err, store.ErrInvalidReminderSeries):
			return &dispatch.UsageError{Message: "jadwal reminder berulang ga muat (maksimal 30 kali atau 90 hari)."}
		default:
			return fmt.Errorf("remind add series: %w", err)
		}
	}
	// The series and its occurrences are durable: a failed receipt must not
	// replay this frame into a second series.
	cc.MarkEffect()
	cc.MarkNoRetry()
	return d.replyRemindSeriesCreated(ctx, cc, series)
}

// personalVersionArg parses an optional occurrence-version token. An absent
// token returns (0,false,nil); any present token must be a non-negative int64 or
// the caller gets a UsageError, never a guess.
func personalVersionArg(raw string) (int64, bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0, false, &dispatch.UsageError{Message: "versi reminder ga valid."}
	}
	return v, true, nil
}

// remindDone closes one reminder: a series occurrence when the row belongs to a
// series, else the legacy one-shot flip. An optional version is strictly parsed;
// a stale/mismatched version is a no-charge UsageError, and every no-change path
// explains the row's real state instead of claiming it was completed.
func (d *Deps) remindDone(ctx context.Context, cc *dispatch.CommandContext, id, versionRaw string) error {
	if !store.ValidReminderID(id) {
		return &dispatch.UsageError{Message: "id reminder ga valid."}
	}
	expected, provided, err := personalVersionArg(versionRaw)
	if err != nil {
		return err
	}
	owner := personalOwner(cc)
	now := time.Now().UnixMilli()
	r, err := d.DB.GetReminder(ctx, owner, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &dispatch.UsageError{Message: "reminder ga ketemu."}
		}
		return fmt.Errorf("remind done: %w", err)
	}
	if provided && expected != r.OccurrenceVersion {
		return &dispatch.UsageError{Message: "tombol reminder-nya udah kedaluwarsa, pakai yang terbaru."}
	}
	if r.SeriesID == "" {
		if err := d.DB.MarkReminderDone(ctx, owner, id, now); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return d.remindNoChangeHint(ctx, owner, id)
			}
			return fmt.Errorf("remind done: %w", err)
		}
		cc.MarkEffect()
		cc.MarkNoRetry()
		return replyText(ctx, cc, "reminder "+id+" selesai")
	}
	if err := d.DB.MarkReminderOccurrenceDone(ctx, owner, id, r.OccurrenceVersion, now); err != nil {
		switch {
		case errors.Is(err, store.ErrPersonalNoChange):
			return d.remindNoChangeHint(ctx, owner, id)
		case errors.Is(err, store.ErrInvalidReminderSeries):
			return &dispatch.UsageError{Message: "reminder ini bukan bagian dari seri aktif."}
		case errors.Is(err, store.ErrNotFound):
			return &dispatch.UsageError{Message: "reminder ga ketemu."}
		default:
			return fmt.Errorf("remind done: %w", err)
		}
	}
	cc.MarkEffect()
	cc.MarkNoRetry()
	return replyText(ctx, cc, fmt.Sprintf("reminder %s (kejadian %d) selesai.", id, r.OccurrenceIndex))
}

// remindNoChangeHint reads the row back and explains its real state. It is used
// only when nothing changed (no durable mutation), so a UsageError here is a
// true full refund, and it never claims a cancelled/unknown row was completed.
func (d *Deps) remindNoChangeHint(ctx context.Context, owner, id string) error {
	r, err := d.DB.GetReminder(ctx, owner, id)
	if err != nil {
		return &dispatch.UsageError{Message: "reminder ini ga bisa ditandai selesai."}
	}
	return &dispatch.UsageError{Message: "reminder " + id + " " + personalReminderStateText(r) + ". ga ada yang gua ubah."}
}

// personalReminderStateText renders one reminder's true state for a no-change
// receipt, including an ambiguous/unknown delivery outcome (never "selesai").
func personalReminderStateText(r store.Reminder) string {
	switch r.Status {
	case store.ReminderPending, store.ReminderSending:
		return "masih aktif"
	case store.ReminderSent:
		return "udah kekirim"
	case store.ReminderFailed:
		if r.CancelReason == store.ReminderCancelDeliveryUnknown || r.CancelReason == store.ReminderCancelCrashUnknown {
			return "status kirimnya ga bisa dipastiin"
		}
		return "gagal kekirim"
	case store.ReminderCancelled:
		switch r.CancelReason {
		case store.ReminderCancelSeriesCancelled:
			return "udah dibatalin bareng serinya"
		case store.ReminderCancelMissedWhileOffline:
			return "kelewat pas bot offline"
		default:
			return "udah dibatalin"
		}
	case store.ReminderDone:
		return "udah beres"
	default:
		return "statusnya " + r.Status
	}
}

// remindSnooze re-arms one delivered/failed series occurrence for a single +15m
// retry. The version is required (the notification always carries it) so a stale
// tap is a no-charge UsageError; the receipt shows the real new time, version and
// the unchanged next occurrence.
func (d *Deps) remindSnooze(ctx context.Context, cc *dispatch.CommandContext, id, versionRaw string) error {
	if !store.ValidReminderID(id) {
		return &dispatch.UsageError{Message: "id reminder ga valid."}
	}
	version, provided, err := personalVersionArg(versionRaw)
	if err != nil {
		return err
	}
	if !provided {
		return &dispatch.UsageError{Message: "versi reminder ga valid."}
	}
	owner := personalOwner(cc)
	r, err := d.DB.SnoozeReminderOccurrence(ctx, owner, id, version, time.Now().UnixMilli())
	if err != nil {
		switch {
		case errors.Is(err, store.ErrPersonalNoChange):
			return &dispatch.UsageError{Message: "reminder ini ga bisa ditunda lagi (udah ditangani atau versinya berubah)."}
		case errors.Is(err, store.ErrPersonalCapReached):
			return &dispatch.UsageError{Message: fmt.Sprintf("reminder aktif lu udah mentok (%d).", store.MaxActiveReminders)}
		case errors.Is(err, store.ErrInvalidReminderSeries):
			return &dispatch.UsageError{Message: "reminder ini ga bisa ditunda."}
		case errors.Is(err, store.ErrNotFound):
			return &dispatch.UsageError{Message: "reminder ga ketemu."}
		default:
			return fmt.Errorf("remind snooze: %w", err)
		}
	}
	// The snooze is durable: a later receipt-data read failure must surface as a
	// real failure (cause preserved), never a UsageError refund over the effect.
	cc.MarkEffect()
	cc.MarkNoRetry()
	receipt, err := d.remindSnoozeReceipt(ctx, owner, r)
	if err != nil {
		return fmt.Errorf("remind snooze: %w", err)
	}
	return replyText(ctx, cc, receipt)
}

// remindSnoozeReceipt renders the truthful snooze receipt: the actual moved time,
// the new version and the unchanged next occurrence.
func (d *Deps) remindSnoozeReceipt(ctx context.Context, owner string, r store.Reminder) (string, error) {
	s, err := d.DB.GetReminderSeries(ctx, owner, r.SeriesID)
	if err != nil {
		return "", err
	}
	rows := []string{
		"reminder " + r.ReminderID + " ditunda +15 menit.",
		uiFact("Waktu", formatPersonalTime(r.DueAt)),
		uiFact("Versi", fmt.Sprint(r.OccurrenceVersion)),
		uiFact("Jadwal", s.Schedule),
	}
	next, err := d.remindNextOccurrence(ctx, owner, r)
	if err != nil {
		return "", err
	}
	if next > 0 {
		rows = append(rows, uiFact("Berikutnya tetap", formatPersonalTime(next)))
	}
	return uiCard("PERSONAL REMINDER", rows...), nil
}

// remindNextOccurrence returns the due time of the occurrence right after r in
// the same series, or 0 when there is none live.
func (d *Deps) remindNextOccurrence(ctx context.Context, owner string, r store.Reminder) (int64, error) {
	live, err := d.DB.ListReminders(ctx, owner, store.MaxActiveReminders)
	if err != nil {
		return 0, err
	}
	for _, it := range live {
		if it.SeriesID == r.SeriesID && it.OccurrenceIndex == r.OccurrenceIndex+1 {
			return it.DueAt, nil
		}
	}
	return 0, nil
}

// remindCancelSeries cancels a whole series and every not-yet-delivered
// occurrence (never the legacy per-occurrence batal path).
func (d *Deps) remindCancelSeries(ctx context.Context, cc *dispatch.CommandContext, seriesID string) error {
	if !store.ValidReminderSeriesID(seriesID) {
		return &dispatch.UsageError{Message: "id seri reminder ga valid."}
	}
	if err := d.DB.CancelReminderSeries(ctx, personalOwner(cc), seriesID, time.Now().UnixMilli()); err != nil {
		switch {
		case errors.Is(err, store.ErrPersonalNoChange):
			return &dispatch.UsageError{Message: "seri reminder ini udah dibatalin."}
		case errors.Is(err, store.ErrNotFound):
			return &dispatch.UsageError{Message: "seri reminder ga ketemu."}
		default:
			return fmt.Errorf("remind cancelseries: %w", err)
		}
	}
	// The whole-series cancel is durable: a failed receipt must not replay it.
	cc.MarkEffect()
	cc.MarkNoRetry()
	return replyText(ctx, cc, "seri reminder "+seriesID+" dibatalin. kejadian yang belum kekirim udah gua batalin.")
}

// remindShow renders one owner-only detail card with the actions valid for its
// current state (snooze/done/cancelseries), delivered as ONE complete message.
func (d *Deps) remindShow(ctx context.Context, cc *dispatch.CommandContext, id string) error {
	owner := personalOwner(cc)
	switch {
	case store.ValidReminderID(id):
		r, err := d.DB.GetReminder(ctx, owner, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return &dispatch.UsageError{Message: "reminder ga ketemu."}
			}
			return fmt.Errorf("remind show: %w", err)
		}
		var series *store.ReminderSeries
		if r.SeriesID != "" {
			s, err := d.DB.GetReminderSeries(ctx, owner, r.SeriesID)
			if err != nil {
				if !errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("remind show: %w", err)
				}
			} else {
				series = &s
			}
		}
		return d.replyReminderShow(ctx, cc, r, series)
	case store.ValidReminderSeriesID(id):
		s, err := d.DB.GetReminderSeries(ctx, owner, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return &dispatch.UsageError{Message: "seri reminder ga ketemu."}
			}
			return fmt.Errorf("remind show: %w", err)
		}
		return d.replyReminderSeriesShow(ctx, cc, s)
	default:
		return &dispatch.UsageError{Message: "id reminder ga valid."}
	}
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
		uiCommand(p+"remind add tiap senin jam 7 pagi 4 kali|rapat"),
		uiCommand(p+"remind list [halaman]"),
		uiCommand(p+"remind show <id>"),
		uiCommand(p+"remind done <id> [versi]"),
		uiCommand(p+"remind snooze <id> <versi>"),
		uiCommand(p+"remind cancelseries <seri>"),
		uiCommand(p+"remind delete <id>"))
}

// ── .checklist ─────────────────────────────────────────────────────────────

func (d *Deps) checklistCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("checklist: %w", err)
		}
		if d.DB == nil {
			return &dispatch.UsageError{Message: "database-nya belum siap nih, checklist ga bisa disimpan."}
		}
		args := cc.Envelope.RawArgs
		switch personalSubcommand(args) {
		case "add":
			return d.checklistAdd(ctx, cc, args)
		case "list":
			return d.checklistList(ctx, cc, args)
		case "show", "lihat":
			return d.checklistShow(ctx, cc, personalArg(args, 1), personalArg(args, 2))
		case "done", "selesai", "cek":
			id := personalArg(args, 1)
			sel := personalArg(args, 2)
			return d.checklistDone(ctx, cc, id, sel)
		case "deleteitem":
			id := personalArg(args, 1)
			sel := personalArg(args, 2)
			return d.checklistDeleteItem(ctx, cc, id, sel)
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
			// The archive is durable: a failed receipt must not replay it.
			cc.MarkEffect()
			cc.MarkNoRetry()
			return replyText(ctx, cc, "oke, checklist "+id+" gua arsipin.")
		default:
			return replyText(ctx, cc, checklistHelp(cc.Envelope.Prefix))
		}
	}
}

// checklistList renders one bounded page as ONE native message: the body carries
// the page status/navigation and the picker rows select `.checklist show <id>`.
// Active checklists are capped at MaxActiveChecklists, so one bounded read covers
// every page and the page number only slices in memory.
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
			return replyText(ctx, cc, "belum ada checklist aktif nih.")
		}
		return &dispatch.UsageError{Message: fmt.Sprintf("halaman %d kosong.", page)}
	}
	end := min(offset+personalChecklistPageSize, len(lists))
	hasNext := len(lists) > end
	pageLists := lists[offset:end]
	detail := formatChecklistList(pageLists, offset, page, hasNext, cc.Envelope.Prefix)
	return d.replyPersonalComplete(ctx, cc,
		func() (*waE2E.Message, error) {
			return buildChecklistListMessage(pageLists, page, hasNext, cc.Envelope.Prefix)
		},
		detail, "list-nya udah gua kirim ke DM lu ya.")
}

// checklistShow prints one bounded detail page for an active OR completed
// (not-archived) checklist through the owner-scoped single-row getter. A typed
// page beyond the last is a no-work hint, never a truncated list.
func (d *Deps) checklistShow(ctx context.Context, cc *dispatch.CommandContext, id, pageRaw string) error {
	if !store.ValidChecklistID(id) {
		return &dispatch.UsageError{Message: "id checklist ga valid."}
	}
	page, err := personalPageArg(pageRaw)
	if err != nil {
		return err
	}
	c, err := d.DB.GetChecklist(ctx, personalOwner(cc), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &dispatch.UsageError{Message: "checklist ga ketemu."}
		}
		return fmt.Errorf("checklist show: %w", err)
	}
	return d.deliverChecklistDetail(ctx, cc, c, page, "")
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
	// One complete interactive page replaces the old 30-item text truncation:
	// the body carries the creation receipt plus page 1 and its navigation.
	return d.deliverChecklistDetail(ctx, cc, list, 1,
		fmt.Sprintf("checklist jadi. %d item.", len(list.Items)))
}

func (d *Deps) checklistDone(ctx context.Context, cc *dispatch.CommandContext, id, selector string) error {
	if !store.ValidChecklistID(id) {
		return &dispatch.UsageError{Message: "id checklist ga valid."}
	}
	position, ok := personalItemPosition(selector)
	if !ok {
		return &dispatch.UsageError{Message: "nomor item ga valid."}
	}
	list, err := d.DB.MarkChecklistItemDone(ctx, personalOwner(cc), id, position, time.Now().UnixMilli())
	if err != nil {
		switch {
		case errors.Is(err, store.ErrPersonalNoChange):
			return &dispatch.UsageError{Message: fmt.Sprintf("item %s emang udah beres.", selector)}
		case errors.Is(err, store.ErrItemOutOfRange):
			return &dispatch.UsageError{Message: "nomor item ga valid."}
		case errors.Is(err, store.ErrNotFound):
			return &dispatch.UsageError{Message: "checklist ga ketemu."}
		default:
			return fmt.Errorf("checklist done: %w", err)
		}
	}
	// The tick is durable: a failed receipt must not replay it.
	cc.MarkEffect()
	cc.MarkNoRetry()
	receipt := fmt.Sprintf("sip, item %s udah beres.", selector)
	return d.deliverChecklistDetail(ctx, cc, list, personalReceiptPage(list.Items, position), receipt)
}

// checklistDeleteItem removes one item, keeping the other positions stable.
// Removing the last item archives the checklist, so the receipt becomes a plain
// text stating the real final status instead of a page that no longer exists.
func (d *Deps) checklistDeleteItem(ctx context.Context, cc *dispatch.CommandContext, id, selector string) error {
	if !store.ValidChecklistID(id) {
		return &dispatch.UsageError{Message: "id checklist ga valid."}
	}
	position, ok := personalItemPosition(selector)
	if !ok {
		return &dispatch.UsageError{Message: "nomor item ga valid."}
	}
	list, err := d.DB.DeleteChecklistItem(ctx, personalOwner(cc), id, position, time.Now().UnixMilli())
	if err != nil {
		switch {
		case errors.Is(err, store.ErrPersonalNoChange):
			return &dispatch.UsageError{Message: fmt.Sprintf("item %s ga bisa dihapus.", selector)}
		case errors.Is(err, store.ErrItemOutOfRange):
			return &dispatch.UsageError{Message: "nomor item ga valid."}
		case errors.Is(err, store.ErrNotFound):
			return &dispatch.UsageError{Message: "checklist ga ketemu."}
		default:
			return fmt.Errorf("checklist deleteitem: %w", err)
		}
	}
	// The delete is durable: a failed receipt must not replay it.
	cc.MarkEffect()
	cc.MarkNoRetry()
	if len(list.Items) == 0 || list.Status == store.ChecklistArchived {
		return replyPersonalPrivate(ctx, cc,
			fmt.Sprintf("item %s dihapus. checklist %s udah kosong jadi gua arsipin.", selector, id),
			fmt.Sprintf("item %s udah gua hapus. checklist-nya kosong jadi diarsipin.", selector))
	}
	receipt := fmt.Sprintf("item %s udah dihapus.", selector)
	return d.deliverChecklistDetail(ctx, cc, list, personalReceiptPage(list.Items, position), receipt)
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

func checklistHelp(prefix string) string {
	p := personalPrefix(prefix)
	return uiCard("personal checklist",
		uiCommand(p+"checklist add Belanja|beras, telur, susu"),
		uiCommand(p+"checklist list [halaman]"),
		uiCommand(p+"checklist show <id> [halaman]"),
		uiCommand(p+"checklist done <checklistId> <nomor>"),
		uiCommand(p+"checklist deleteitem <checklistId> <nomor>"),
		uiCommand(p+"checklist delete <checklistId>"))
}

// ── time helpers ───────────────────────────────────────────────────────────

// formatPersonalTime renders Unix millis as v1 dateFormatter did:
// "DD/MM/YYYY HH:mm:ss" in Asia/Jakarta.
func formatPersonalTime(ms int64) string {
	return time.UnixMilli(ms).In(wibZone).Format("02/01/2006 15:04:05")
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
