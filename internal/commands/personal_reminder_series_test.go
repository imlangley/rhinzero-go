// personal_reminder_series_test.go — W2 focused regressions for recurring
// reminder series. Every command id is taken from the real outbound payload (or
// a notification-shaped string) and fed back through ingest.Normalize + the real
// Dispatcher, so a series command that renders but never routes or bills fails
// here. Tariff per operator card: create = 1, each actual snooze/done/cancel = 1,
// no-change/duplicate = 0 (full refund).
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// createSeries prematerializes one series directly through the store and returns
// its id plus the soonest occurrence, so command tests can target a real row.
func (h *personalDispatchHarness) createSeries(t *testing.T, duration string) (string, store.Reminder) {
	t.Helper()
	now := time.Now()
	schedule, dueTimes, ok := parsePersonalReminderSeries(duration, now)
	if !ok {
		t.Fatalf("parse series %q failed", duration)
	}
	s, err := h.db.CreateReminderSeries(context.Background(), store.CreateReminderSeriesInput{
		OwnerJID: userJID, ChatJID: userJID, SourceChatJID: userJID,
		Text: "rahasia seri", Schedule: schedule, DueTimes: dueTimes,
	}, now.UnixMilli())
	if err != nil {
		t.Fatalf("create series: %v", err)
	}
	live, err := h.db.ListReminders(context.Background(), userJID, store.MaxActiveReminders)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range live {
		if r.SeriesID == s.SeriesID {
			return s.SeriesID, r
		}
	}
	t.Fatal("series occurrence not found")
	return "", store.Reminder{}
}

// cancelseriesIDFromButtons extracts the rms_ id from a cancelseries action id.
func cancelseriesIDFromButtons(t *testing.T, msg *waE2E.Message) string {
	t.Helper()
	for _, id := range pagerButtonIDs(t, msg) {
		if fields := strings.Fields(id); len(fields) == 3 && fields[1] == "cancelseries" {
			return fields[2]
		}
	}
	t.Fatalf("no cancelseries button in %v", pagerButtonIDs(t, msg))
	return ""
}

// personalNativeTapEvent is the NativeFlowResponseMessage frame a phone sends
// for a native-flow button tap; ingest turns params.id back into a command.
func personalNativeTapEvent(msgID, action string) *events.Message {
	chat, _ := types.ParseJID(userJID)
	sender, _ := types.ParseJID(userJID)
	params, _ := json.Marshal(map[string]string{"id": action})
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender},
			ID:            msgID,
			Timestamp:     time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
				InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
					NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
						ParamsJSON: proto.String(string(params)),
					},
				},
			},
		},
	}
}

// tapNative routes one notification-shaped native button id through the real
// inbound parser and dispatcher.
func (h *personalDispatchHarness) tapNative(t *testing.T, msgID, action string) dispatch.Result {
	t.Helper()
	env, decision, reason := ingest.Normalize(personalNativeTapEvent(msgID, action), ingest.NormalizeOptions{})
	if decision != ingest.DecisionNext {
		t.Fatalf("native tap %q: decision=%v reason=%q", action, decision, reason)
	}
	return h.d.Dispatch(context.Background(), env, time.Now())
}

// TestPersonalRemindSeriesCreateOneCharge proves a recurrence charge is 1 (not
// one per occurrence), the create is ONE interactive owner DM, and every
// occurrence is prematerialized.
func TestPersonalRemindSeriesCreateOneCharge(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	if got := h.dispatch("rsc-1", "remind", "add tiap senin jam 7 pagi 4 kali|rapat", false); got != dispatch.ResultOK {
		t.Fatalf("create = %v", got)
	}
	if len(h.pagers) != 1 || h.pagers[0].chat != userJID {
		t.Fatalf("create interactive = %+v, want one owner DM", h.pagers)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("create also sent text: %+v", h.msgr.replies)
	}
	body := nativeBody(t, h.pagers[0].msg)
	for _, want := range []string{"pengingat berulangnya udah gua simpan", "*Jadwal*: Tiap senin 07:00 WIB", "*Jumlah*: 4 kali"} {
		if !strings.Contains(body, want) {
			t.Fatalf("create body missing %q: %q", want, body)
		}
	}
	seriesID := cancelseriesIDFromButtons(t, h.pagers[0].msg)
	if !store.ValidReminderSeriesID(seriesID) {
		t.Fatalf("series id = %q", seriesID)
	}
	if got := h.committed(t, userJID); got != 1 {
		t.Fatalf("committed = %d, want 1 (not one per occurrence)", got)
	}
	if got := h.daily(t, userJID); got != 39 {
		t.Fatalf("daily = %d, want 39", got)
	}
	live, err := h.db.ListReminders(ctx, userJID, store.MaxActiveReminders)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, r := range live {
		if r.SeriesID == seriesID {
			count++
		}
	}
	if count != 4 {
		t.Fatalf("occurrences = %d, want 4", count)
	}
}

// TestPersonalRemindSeriesCreateGroupAckOnly proves a group create DMs exactly
// one interactive to the owner and leaves only a generic ack in the group.
func TestPersonalRemindSeriesCreateGroupAckOnly(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	if got := h.dispatch("rsg-1", "remind", "add tiap jumat 19:30 2 kali|nonton", true); got != dispatch.ResultOK {
		t.Fatalf("group create = %v", got)
	}
	if len(h.pagers) != 1 || h.pagers[0].chat != userJID {
		t.Fatalf("group create not DM'd to owner: %+v", h.pagers)
	}
	group := h.msgr.toChat(personalTestGroup)
	if len(group) != 1 {
		t.Fatalf("group messages = %+v, want one ack", group)
	}
	if strings.Contains(group[0].Text, "nonton") || strings.Contains(group[0].Text, "Jadwal") {
		t.Fatalf("group ack leaked series detail: %q", group[0].Text)
	}
}

// TestPersonalRemindSeriesDoneVersionLedger proves a native notification done
// tap mutates once, duplicates and stale/no-change versions refund instead of
// billing again, and the no-change hint tells the real state.
func TestPersonalRemindSeriesDoneVersionLedger(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	_, occ := h.createSeries(t, "tiap hari jam 7 pagi 3 kali")
	doneID := fmt.Sprintf(".remind done %s 0", occ.ReminderID)

	if got := h.tapNative(t, "rsd-1", doneID); got != dispatch.ResultOK {
		t.Fatalf("native done tap = %v", got)
	}
	row, err := h.db.GetReminder(ctx, userJID, occ.ReminderID)
	if err != nil || row.Status != store.ReminderDone || row.OccurrenceVersion != 1 {
		t.Fatalf("done effect = %+v, %v", row, err)
	}
	// Same frame redelivered: duplicate, no second effect and no charge.
	if got := h.tapNative(t, "rsd-1", doneID); got != dispatch.ResultDuplicate {
		t.Fatalf("duplicate = %v", got)
	}
	// Fresh frame, stale version: served UsageError, refunded.
	if got := h.tapNative(t, "rsd-2", doneID); got != dispatch.ResultOK {
		t.Fatalf("stale done = %v", got)
	}
	if !strings.Contains(h.msgr.last().Text, "kedaluwarsa") {
		t.Fatalf("stale hint = %q", h.msgr.last().Text)
	}
	// Fresh frame, current version: true no-change explaining the state.
	current := fmt.Sprintf(".remind done %s 1", occ.ReminderID)
	if got := h.tapNative(t, "rsd-3", current); got != dispatch.ResultOK {
		t.Fatalf("no-change done = %v", got)
	}
	if !strings.Contains(h.msgr.last().Text, "udah beres") {
		t.Fatalf("no-change hint = %q", h.msgr.last().Text)
	}
	if got := h.committed(t, userJID); got != 1 {
		t.Fatalf("committed = %d, want 1", got)
	}
	if got := h.daily(t, userJID); got != 39 {
		t.Fatalf("daily = %d, want 39 (one charge)", got)
	}
}

// TestPersonalRemindSeriesSnooze proves a snooze moves only that occurrence
// +15m, bumps the version, reports the real time/version and bills once.
func TestPersonalRemindSeriesSnooze(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	_, occ := h.createSeries(t, "tiap hari jam 7 pagi 3 kali")
	now := time.Now().UnixMilli()
	if _, claimed, err := h.db.ClaimReminder(ctx, occ.ReminderID, now); err != nil || !claimed {
		t.Fatalf("claim = %v %v", claimed, err)
	}
	if err := h.db.MarkReminderSent(ctx, occ.ReminderID, now); err != nil {
		t.Fatal(err)
	}
	snoozeID := fmt.Sprintf(".remind snooze %s 0", occ.ReminderID)
	if got := h.tap(t, "rss-1", snoozeID, false); got != dispatch.ResultOK {
		t.Fatalf("snooze = %v", got)
	}
	row, err := h.db.GetReminder(ctx, userJID, occ.ReminderID)
	if err != nil || row.Status != store.ReminderPending || row.OccurrenceVersion != 1 {
		t.Fatalf("snooze effect = %+v, %v", row, err)
	}
	if d := row.DueAt - time.Now().UnixMilli(); d < 14*60*1000 || d > 16*60*1000 {
		t.Fatalf("snooze due offset = %d ms, want ~15m", d)
	}
	if last := h.msgr.last().Text; !strings.Contains(last, "gua tunda 15 menit") || strings.Contains(last, "Versi") {
		t.Fatalf("snooze receipt = %q", last)
	}
	if got := h.committed(t, userJID); got != 1 {
		t.Fatalf("committed = %d, want 1", got)
	}
	// Replaying the old version is a no-change refund.
	if got := h.tap(t, "rss-2", snoozeID, false); got != dispatch.ResultOK {
		t.Fatalf("stale snooze = %v", got)
	}
	if got := h.committed(t, userJID); got != 1 {
		t.Fatalf("stale snooze billed: committed = %d", got)
	}
}

// TestPersonalRemindSeriesCancelAllPending proves cancelseries cancels the
// series and every live occurrence, and a repeat refunds.
func TestPersonalRemindSeriesCancelAllPending(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	seriesID, _ := h.createSeries(t, "tiap hari jam 6 pagi 4 kali")
	if got := h.dispatch("rscx-1", "remind", "cancelseries "+seriesID, false); got != dispatch.ResultOK {
		t.Fatalf("cancel = %v", got)
	}
	s, err := h.db.GetReminderSeries(ctx, userJID, seriesID)
	if err != nil || s.Status != store.ReminderSeriesCancelled {
		t.Fatalf("series status = %+v, %v", s, err)
	}
	live, err := h.db.ListReminders(ctx, userJID, store.MaxActiveReminders)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range live {
		if r.SeriesID == seriesID {
			t.Fatalf("occurrence still live after cancel: %+v", r)
		}
	}
	if got := h.committed(t, userJID); got != 1 {
		t.Fatalf("committed = %d, want 1", got)
	}
	if got := h.dispatch("rscx-2", "remind", "cancelseries "+seriesID, false); got != dispatch.ResultOK {
		t.Fatalf("repeat cancel = %v", got)
	}
	if !strings.Contains(h.msgr.last().Text, "udah dibatalin") {
		t.Fatalf("repeat hint = %q", h.msgr.last().Text)
	}
	if got := h.committed(t, userJID); got != 1 {
		t.Fatalf("repeat cancel billed: committed = %d", got)
	}
}

// TestPersonalRemindSeriesBatalStaysOccurrence proves "batal" deletes one
// occurrence (never the whole series) while the explicit batalseri alias cancels
// the series.
func TestPersonalRemindSeriesBatalStaysOccurrence(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	seriesID, occ := h.createSeries(t, "tiap hari jam 9 pagi 2 kali")
	if got := h.dispatch("rsb-1", "remind", "batal "+occ.ReminderID, false); got != dispatch.ResultOK {
		t.Fatalf("batal = %v", got)
	}
	if s, err := h.db.GetReminderSeries(ctx, userJID, seriesID); err != nil || s.Status == store.ReminderSeriesCancelled {
		t.Fatalf("batal cancelled the whole series: %+v, %v", s, err)
	}
	if row, err := h.db.GetReminder(ctx, userJID, occ.ReminderID); err != nil || row.Status != store.ReminderCancelled {
		t.Fatalf("occurrence not cancelled: %+v, %v", row, err)
	}
	if got := h.dispatch("rsb-2", "remind", "batalseri "+seriesID, false); got != dispatch.ResultOK {
		t.Fatalf("batalseri = %v", got)
	}
	if s, err := h.db.GetReminderSeries(ctx, userJID, seriesID); err != nil || s.Status != store.ReminderSeriesCancelled {
		t.Fatalf("series not cancelled by alias: %+v, %v", s, err)
	}
}

// TestPersonalRemindSeriesShowPrivacy proves show offers the real per-state
// actions in the owner DM and leaks nothing but a generic ack in a group.
func TestPersonalRemindSeriesShowPrivacy(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	seriesID, occ := h.createSeries(t, "tiap senin jam 7 pagi 4 kali")
	if got := h.dispatch("rsh-1", "remind", "show "+occ.ReminderID, false); got != dispatch.ResultOK {
		t.Fatalf("show = %v", got)
	}
	ids := pagerButtonIDs(t, h.lastPager(t).msg)
	for _, want := range []string{
		".remind done " + occ.ReminderID + " 0",
		".remind cancelseries " + seriesID,
	} {
		if !slices.Contains(ids, want) {
			t.Fatalf("show buttons = %v, want %q", ids, want)
		}
	}
	if got := h.dispatch("rsh-2", "remind", "show "+occ.ReminderID, true); got != dispatch.ResultOK {
		t.Fatalf("group show = %v", got)
	}
	if h.lastPager(t).chat != userJID {
		t.Fatalf("group show not DM'd to owner: %+v", h.lastPager(t))
	}
	group := h.msgr.toChat(personalTestGroup)
	if len(group) != 1 {
		t.Fatalf("group messages = %+v, want one ack", group)
	}
	if strings.Contains(group[0].Text, "tiap senin") || strings.Contains(group[0].Text, occ.ReminderID) {
		t.Fatalf("group ack leaked detail: %q", group[0].Text)
	}
}

// TestPersonalRemindSeriesForeignOwnerDenied proves another owner (PN or LID)
// can neither complete nor cancel a series occurrence.
func TestPersonalRemindSeriesForeignOwnerDenied(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	seriesID, occ := h.createSeries(t, "tiap hari jam 5 pagi 2 kali")
	for i, foreign := range []string{"628777777777@s.whatsapp.net", "999999999999@lid"} {
		if got := h.tapAs(t, fmt.Sprintf("rsf-%d", i), ".remind done "+occ.ReminderID+" 0", foreign); got != dispatch.ResultOK {
			t.Fatalf("foreign done = %v", got)
		}
		if !strings.Contains(h.msgr.last().Text, "ga ketemu") {
			t.Fatalf("foreign done hint = %q", h.msgr.last().Text)
		}
		if got := h.tapAs(t, fmt.Sprintf("rsf-c-%d", i), ".remind cancelseries "+seriesID, foreign); got != dispatch.ResultOK {
			t.Fatalf("foreign cancel = %v", got)
		}
	}
	if row, err := h.db.GetReminder(ctx, userJID, occ.ReminderID); err != nil || row.Status != store.ReminderPending {
		t.Fatalf("foreign tap mutated occurrence: %+v, %v", row, err)
	}
	if s, err := h.db.GetReminderSeries(ctx, userJID, seriesID); err != nil || s.Status != store.ReminderSeriesActive {
		t.Fatalf("foreign tap mutated series: %+v, %v", s, err)
	}
}

// TestPersonalRemindSeriesBadRecurrence proves a malformed recurrence is a
// served UsageError, never a silent one-shot fallback.
func TestPersonalRemindSeriesBadRecurrence(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	if _, err := h.db.GetOrCreateProfile(context.Background(), userJID, "User"); err != nil {
		t.Fatal(err)
	}
	if got := h.dispatch("rsbad-1", "remind", "add tiap ngawur|halo", false); got != dispatch.ResultOK {
		t.Fatalf("bad recurrence = %v", got)
	}
	if !strings.Contains(h.msgr.last().Text, "berulang ga kebaca") {
		t.Fatalf("bad recurrence hint = %q", h.msgr.last().Text)
	}
	if len(h.pagers) != 0 {
		t.Fatal("bad recurrence sent an interactive")
	}
	if got := h.committed(t, userJID); got != 0 {
		t.Fatalf("bad recurrence committed = %d", got)
	}
}

// TestPersonalRemindLegacyDoneAlias proves the legacy one-shot done path still
// works without a version token.
func TestPersonalRemindLegacyDoneAlias(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	rem, err := h.db.CreateReminder(ctx, store.CreateReminderInput{
		OwnerJID: userJID, ChatJID: userJID, SourceChatJID: userJID,
		Text: "legacy", DueAt: time.Now().Add(time.Hour).UnixMilli(),
	}, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if got := h.dispatch("rsl-1", "remind", "done "+rem.ReminderID, false); got != dispatch.ResultOK {
		t.Fatalf("legacy done = %v", got)
	}
	if !strings.Contains(h.msgr.last().Text, "selesai") {
		t.Fatalf("legacy done reply = %q", h.msgr.last().Text)
	}
	if row, err := h.db.GetReminder(ctx, userJID, rem.ReminderID); err != nil || row.Status != store.ReminderDone {
		t.Fatalf("legacy row = %+v, %v", row, err)
	}
}

// TestPersonalRemindSeriesCreateSendFailure proves a failed native create never
// falls back to text and a redelivery cannot replay or duplicate the series.
func TestPersonalRemindSeriesCreateSendFailure(t *testing.T) {
	h := newPersonalDispatchHarness(t, false)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "User"); err != nil {
		t.Fatal(err)
	}
	h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		return errors.New("audit: native down")
	})
	if got := h.dispatch("rsf-1", "remind", "add tiap hari jam 4 pagi 2 kali|x", false); got != dispatch.ResultFailed {
		t.Fatalf("failed create = %v, want ResultFailed", got)
	}
	for _, m := range h.msgr.toChat(userJID) {
		if strings.Contains(m.Text, "seri reminder jadi") {
			t.Fatalf("failed create fell back to text: %q", m.Text)
		}
	}
	before := len(h.msgr.replies)
	if got := h.dispatch("rsf-1", "remind", "add tiap hari jam 4 pagi 2 kali|x", false); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v", got)
	}
	if len(h.msgr.replies) != before {
		t.Fatal("redelivery replayed the failed frame")
	}
}

// TestPersonalReminderShowButtonsMatchSupportedActions proves show only offers
// Tunda for the states the store accepts — a delivered/failed occurrence of a
// known, non-cancelled series — never a done occurrence (CP1 correction: Selesai
// closes an occurrence for good). The ids are read off the same native payload
// builder the reply uses, so a suggested-but-unsupported action fails here.
func TestPersonalReminderShowButtonsMatchSupportedActions(t *testing.T) {
	const rid = "rmd_deadbeef"
	const sid = "rms_cafef00d"
	seriesWith := func(status string) *store.ReminderSeries {
		return &store.ReminderSeries{SeriesID: sid, Status: status}
	}
	for _, tc := range []struct {
		name       string
		status     string
		series     *store.ReminderSeries
		snooze     bool
		done       bool
		cancelSeri bool
	}{
		{"done_parent_done", store.ReminderDone, seriesWith(store.ReminderSeriesDone), false, false, true},
		{"sent_parent_cancelled", store.ReminderSent, seriesWith(store.ReminderSeriesCancelled), false, true, false},
		{"sent_parent_active", store.ReminderSent, seriesWith(store.ReminderSeriesActive), true, true, true},
		{"failed_parent_done", store.ReminderFailed, seriesWith(store.ReminderSeriesDone), true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := store.Reminder{ReminderID: rid, SeriesID: sid, Status: tc.status, OccurrenceVersion: 2}
			msg, err := buildReminderActionsMessage(formatReminderShow(r, tc.series), "Aksi", reminderShowButtons(".", r, tc.series))
			if err != nil {
				t.Fatalf("build show payload: %v", err)
			}
			ids := pagerButtonIDs(t, msg)
			for _, check := range []struct {
				want bool
				id   string
			}{
				{tc.snooze, personalSnoozeID(".", rid, 2)},
				{tc.done, personalDoneVersionID(".", rid, 2)},
				{tc.cancelSeri, personalCancelSeriesID(".", sid)},
			} {
				if got := slices.Contains(ids, check.id); got != check.want {
					t.Fatalf("id %q present=%v, want %v (outbound ids=%v)", check.id, got, check.want, ids)
				}
			}
		})
	}
}

// TestPersonalReminderSeriesBodiesIncludeStoredText proves the complete
// owner-private create/show bodies carry the bounded stored reminder text (the
// same 500-unit limit enforced at input), without adding a second reply.
func TestPersonalReminderSeriesBodiesIncludeStoredText(t *testing.T) {
	const rid = "rmd_deadbeef"
	const sid = "rms_cafef00d"
	const text = "minum obat jam 9"
	s := store.ReminderSeries{
		SeriesID: sid, Text: text, Schedule: "tiap hari 09:00 WIB",
		TotalCount: 3, Status: store.ReminderSeriesActive,
	}
	r := store.Reminder{ReminderID: rid, SeriesID: sid, Status: store.ReminderPending, Text: text}
	for _, tc := range []struct {
		name string
		body string
	}{
		{"created", formatReminderSeriesCreated(s)},
		{"show", formatReminderShow(r, &s)},
		{"series_show", formatReminderSeriesShow(s)},
	} {
		if !strings.Contains(tc.body, "*Isi*: "+text) {
			t.Fatalf("%s body missing stored text %q: %q", tc.name, text, tc.body)
		}
	}
}
