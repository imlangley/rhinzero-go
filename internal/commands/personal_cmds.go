// personal_cmds.go — .remind/.checklist personal commands (v1
// helpers/Events/personal.js + services/personal/{reminders,checklists}.js).
//
// v1 stored reminders/checklists as JSON documents in the app-data collection
// facade and replied in the current chat. v2 keeps the v1 subcommands, argument
// grammar, caps and reply strings, adds the operator shorthand
// (".remind 1m tes" = one-shot without the "add"/pipe form), and persists
// through normalized, owner-scoped tables (store/personal_repo.go). The one
// deliberate privacy deviation: a list/private-detail output is never printed
// into a group room; it is delivered to the owner's canonical DM and the group
// sees only an acknowledgement (v1 printed it in the group).
package commands

import (
	"context"
	"errors"
	"fmt"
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

	// Reminder list rows are collected from the paged query into one full list;
	// this is the hard safety bound before an explicit too-large error (no silent
	// omission). A list previews this many items per checklist; .checklist show
	// prints one checklist in full.
	personalReminderListFetchMax = 1000
	personalChecklistPreview     = 5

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
			Description: "Reminder personal (1m/absolut/seri; add/list/done/delete)",
			Usage: []string{
				"{c}remind 1m tes",
				"{c}remind besok jam 7 pagi rapat",
				"{c}remind tiap senin jam 7 pagi 4 kali rapat",
				"{c}remind add 10 menit|minum obat",
				"{c}remind list",
			},
			Handler: deps.remindCmd()},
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

// personalPrefix returns the invoking prefix exactly: an explicit empty prefix
// is no-prefix mode, so hints render "remind ...", never ".remind ...".
func personalPrefix(prefix string) string {
	return strings.TrimSpace(prefix)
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
			return &dispatch.UsageError{Message: "data pengingatnya belum siap nih, coba bentar lagi ya"}
		}
		args := cc.Envelope.RawArgs
		switch personalSubcommand(args) {
		case "add":
			return d.remindAdd(ctx, cc, args)
		case "list":
			return d.remindList(ctx, cc)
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
			now := time.Now()
			if durationText, text, ok := splitPersonalRemindShorthand(args, now); ok {
				return d.remindSchedule(ctx, cc, durationText, text, now)
			}
			// A recurrence-looking arg that did not split is a malformed series
			// (or missing text), never a silent one-shot or help.
			if recurrenceWordRe.MatchString(args) {
				return d.remindSchedule(ctx, cc, strings.TrimSpace(args), "", now)
			}
			return replyText(ctx, cc, remindHelp(cc.Envelope.Prefix))
		}
	}
}

// personalRecurrenceTailRe matches a recurrence end modifier at the start of
// reminder text, so a malformed series (e.g. "31 kali" over cap or an invalid
// "sampai" date) is an error instead of a shorter default-horizon series.
var personalRecurrenceTailRe = regexp.MustCompile(`(?i)^(?:\d{1,3}\s+kali\b|sampai\b)`)

// splitPersonalRemindShorthand splits ".remind 1m tes", ".remind 10 menit|tes"
// or an absolute/series expression without the "add" prefix into a parseable
// time expression and its exact reminder text. An explicit "|" always wins and
// its full left side must parse. Without "|", the longest parseable prefix wins
// so multi-word expressions like "besok jam 7 pagi" stay intact, but text that
// starts with a recurrence end modifier is never split off a shorter prefix.
func splitPersonalRemindShorthand(args string, now time.Time) (string, string, bool) {
	args = strings.TrimSpace(args)
	if durationText, text, hasPipe := strings.Cut(args, "|"); hasPipe {
		durationText, text = strings.TrimSpace(durationText), strings.TrimSpace(text)
		if durationText == "" {
			return "", "", false
		}
		if recurrenceWordRe.MatchString(durationText) {
			if _, _, ok := parsePersonalReminderSeries(durationText, now); ok {
				return durationText, text, true
			}
			return "", "", false
		}
		if _, ok := parsePersonalReminderTime(durationText, now); ok {
			return durationText, text, true
		}
		return "", "", false
	}
	fields := strings.Fields(args)
	if len(fields) < 2 {
		return "", "", false
	}
	for i := len(fields) - 1; i >= 1; i-- {
		durationText := strings.Join(fields[:i], " ")
		text := strings.Join(fields[i:], " ")
		if recurrenceWordRe.MatchString(durationText) {
			if personalRecurrenceTailRe.MatchString(text) {
				continue
			}
			if _, _, ok := parsePersonalReminderSeries(durationText, now); ok {
				return durationText, text, true
			}
			continue
		}
		if _, ok := parsePersonalReminderTime(durationText, now); ok {
			return durationText, text, true
		}
	}
	return "", "", false
}

// collectReminders reads every reminder row across the store pages into one full
// list. The hard fetch bound makes an oversized account an explicit too-large
// error instead of a silent truncation.
func (d *Deps) collectReminders(ctx context.Context, owner string) ([]store.Reminder, bool, error) {
	const pageSize = 20
	var all []store.Reminder
	for offset := 0; offset < personalReminderListFetchMax; {
		limit := min(pageSize, personalReminderListFetchMax-offset)
		page, err := d.DB.ListRemindersPage(ctx, owner, limit, offset)
		if err != nil {
			return nil, false, err
		}
		all = append(all, page...)
		if len(page) < limit {
			return all, false, nil
		}
		offset += len(page)
	}
	more, err := d.DB.ListRemindersPage(ctx, owner, 1, personalReminderListFetchMax)
	if err != nil {
		return nil, false, err
	}
	return all, len(more) > 0, nil
}

// remindList renders every active reminder as ONE full native list (no pages).
// The body keeps the full text and IDs for clients without a native list.
func (d *Deps) remindList(ctx context.Context, cc *dispatch.CommandContext) error {
	rems, tooMany, err := d.collectReminders(ctx, personalOwner(cc))
	if err != nil {
		return fmt.Errorf("remind list: %w", err)
	}
	if tooMany {
		return &dispatch.UsageError{Message: fmt.Sprintf("daftar reminder terlalu banyak untuk ditampilkan (lebih dari %d). selesaikan atau hapus beberapa dulu.", personalReminderListFetchMax)}
	}
	if len(rems) == 0 {
		return replyText(ctx, cc, "belum ada reminder aktif nih.")
	}
	detail := formatReminderList(rems)
	return d.replyPersonalComplete(ctx, cc,
		func() (*waE2E.Message, error) {
			return buildReminderListMessage(rems, cc.Envelope.Prefix)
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
		p := personalPrefix(cc.Envelope.Prefix)
		return &dispatch.UsageError{Message: "formatnya: " + p + "remind 1m minum obat atau " + p + "remind add 1m|minum obat. tulis durasi dulu lalu isi reminder-nya."}
	}
	return d.remindSchedule(ctx, cc, strings.TrimSpace(body[:sep]), strings.TrimSpace(body[sep+1:]), time.Now())
}

// remindSchedule validates one parsed duration/time expression plus its text and
// persists exactly one reminder or bounded series. Both "add" and the shorthand
// route share this path so cost, caps and exactly-once behavior stay identical.
func (d *Deps) remindSchedule(ctx context.Context, cc *dispatch.CommandContext, durationText, text string, now time.Time) error {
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
		rows = append(rows, uiFact("Kejadian lanjutan", formatPersonalTime(next)))
	}
	return uiCard("Pengingat Personal", rows...), nil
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

func formatReminderList(rems []store.Reminder) string {
	rows := make([]string, 0, 1+len(rems)*4)
	for i, r := range rems {
		rows = append(rows,
			fmt.Sprintf("%d. *%s*", i+1, r.Text),
			uiFact("ID", r.ReminderID),
			uiFact("Waktu", formatPersonalTime(r.DueAt)),
			uiFact("Status", r.Status))
	}
	return uiCard("Pengingat Personal", rows...)
}

func remindHelp(prefix string) string {
	p := personalPrefix(prefix)
	return uiJoin(
		uiCard("Pengingat Personal",
			uiFact("Simpan", uiCommand(p+"remind 1m tes")),
			uiFact("Absolut (WIB)", uiCommand(p+"remind besok jam 7 pagi rapat")),
			uiFact("Berulang", uiCommand(p+"remind tiap senin jam 7 pagi 4 kali rapat")),
			uiFact("Daftar", uiCommand(p+"remind list")),
			uiFact("Detail", uiCommand(p+"remind show <id>")),
			uiFact("Selesai", uiCommand(p+"remind done <id> [versi]")),
			uiFact("Tunda", uiCommand(p+"remind snooze <id> <versi>")),
			uiFact("Batalkan", uiCommand(p+"remind delete <id>")),
			uiFact("Batalkan seri", uiCommand(p+"remind cancelseries <seri>"))),
		uiSteps(
			"Tulis durasi lalu isi, contoh "+uiCommand(p+"remind 1m tes")+".",
			"Reminder dikirim ke DM kamu, bukan ke grup.",
			"Waktu absolut memakai WIB; seri dibatasi 30 kali atau 90 hari."),
		uiNote("Format lama "+uiCommand(p+"remind add 10 menit|minum obat")+" tetap bisa dipakai."),
	)
}

// ── .checklist ─────────────────────────────────────────────────────────────

func (d *Deps) checklistCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("checklist: %w", err)
		}
		if d.DB == nil {
			return &dispatch.UsageError{Message: "data checklist-nya belum siap nih, coba bentar lagi ya"}
		}
		args := cc.Envelope.RawArgs
		switch personalSubcommand(args) {
		case "add":
			return d.checklistAdd(ctx, cc, args)
		case "list":
			return d.checklistList(ctx, cc)
		case "show", "lihat":
			return d.checklistShow(ctx, cc, personalArg(args, 1))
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

// checklistList renders every active checklist as ONE full native list (no
// pages). Active checklists are capped at MaxActiveChecklists, so a single
// bounded read covers the complete set; an impossible over-cap result is an
// explicit too-large error, never a silent omission.
func (d *Deps) checklistList(ctx context.Context, cc *dispatch.CommandContext) error {
	lists, err := d.DB.ListChecklists(ctx, personalOwner(cc), store.MaxActiveChecklists+1)
	if err != nil {
		return fmt.Errorf("checklist list: %w", err)
	}
	if len(lists) > store.MaxActiveChecklists {
		return &dispatch.UsageError{Message: fmt.Sprintf("daftar checklist terlalu banyak untuk ditampilkan (lebih dari %d). arsipkan beberapa dulu.", store.MaxActiveChecklists)}
	}
	if len(lists) == 0 {
		return replyText(ctx, cc, "belum ada checklist aktif nih.")
	}
	detail := formatChecklistList(lists, cc.Envelope.Prefix)
	return d.replyPersonalComplete(ctx, cc,
		func() (*waE2E.Message, error) {
			return buildChecklistListMessage(lists, cc.Envelope.Prefix)
		},
		detail, "list-nya udah gua kirim ke DM lu ya.")
}

// checklistShow prints one checklist in full through the owner-scoped
// single-row getter (no detail pages).
func (d *Deps) checklistShow(ctx context.Context, cc *dispatch.CommandContext, id string) error {
	if !store.ValidChecklistID(id) {
		return &dispatch.UsageError{Message: "id checklist ga valid."}
	}
	c, err := d.DB.GetChecklist(ctx, personalOwner(cc), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &dispatch.UsageError{Message: "checklist ga ketemu."}
		}
		return fmt.Errorf("checklist show: %w", err)
	}
	return d.deliverChecklistDetail(ctx, cc, c, "")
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
	// One complete interactive detail replaces the old 30-item text truncation:
	// the body carries the creation receipt plus every item and all actions.
	return d.deliverChecklistDetail(ctx, cc, list,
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
	return d.deliverChecklistDetail(ctx, cc, list, receipt)
}

// checklistDeleteItem removes one item, keeping the other positions stable.
// Removing the last item archives the checklist, so the receipt becomes a plain
// text stating the real final status instead of a detail that no longer exists.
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
	return d.deliverChecklistDetail(ctx, cc, list, receipt)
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

func formatChecklistList(lists []store.Checklist, prefix string) string {
	rows := make([]string, 0, 1+len(lists)*5)
	for i, c := range lists {
		done := 0
		for _, it := range c.Items {
			if it.Done {
				done++
			}
		}
		rows = append(rows,
			fmt.Sprintf("%d. *%s*", i+1, c.Title),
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
	return uiCard("Checklist Personal", rows...)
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
	return uiJoin(
		uiCard("Checklist Personal",
			uiFact("Tambah", uiCommand(p+"checklist add Belanja|beras, telur, susu")),
			uiFact("Daftar", uiCommand(p+"checklist list")),
			uiFact("Detail", uiCommand(p+"checklist show <id>")),
			uiFact("Selesai item", uiCommand(p+"checklist done <id> <nomor>")),
			uiFact("Hapus item", uiCommand(p+"checklist deleteitem <id> <nomor>")),
			uiFact("Arsipkan", uiCommand(p+"checklist delete <id>"))),
		uiSteps(
			"Tulis judul lalu item dipisah koma setelah "+uiCommand("|")+".",
			"Ketuk baris checklist atau aksi item untuk membuka detail."),
		uiNote("Daftar dan detail menampilkan semua data."),
	)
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
