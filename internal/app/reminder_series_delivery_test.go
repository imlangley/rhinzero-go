package app

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/jobs"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

const reminderSeriesOwner = "6281111111111@s.whatsapp.net"

func quickReplyIDs(t *testing.T, msg *waE2E.Message) []string {
	t.Helper()
	native := msg.GetInteractiveMessage().GetNativeFlowMessage()
	if native == nil {
		t.Fatal("message is not a bare native-flow interactive message")
	}
	var ids []string
	for _, b := range native.GetButtons() {
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &p); err != nil {
			t.Fatalf("button params %q: %v", b.GetButtonParamsJSON(), err)
		}
		ids = append(ids, p.ID)
	}
	return ids
}

// TestReminderOccurrenceDeliveryBuildsStructuredNotification proves a series
// occurrence becomes a native-flow card: REMINDER header, truthful body, the
// exact snooze/done/cancel-series button IDs, real biz nodes and the passed
// transport ID. It also proves a baked "." prefix is used and that the button
// version tracks OccurrenceVersion.
func TestReminderOccurrenceDeliveryBuildsStructuredNotification(t *testing.T) {
	a, _ := e2eApp(t)
	ctx := context.Background()
	now := time.Now()
	base := now.UnixMilli()
	if _, err := a.Store.CreateReminderSeries(ctx, store.CreateReminderSeriesInput{
		OwnerJID: reminderSeriesOwner, ChatJID: reminderSeriesOwner, SourceChatJID: reminderSeriesOwner,
		Text: "minum obat", Schedule: "fixture", DueTimes: []int64{base + 60_000, base + 120_000},
	}, base); err != nil {
		t.Fatal(err)
	}
	rems, err := a.Store.ListReminders(ctx, reminderSeriesOwner, 20)
	if err != nil || len(rems) != 2 {
		t.Fatalf("list = %d err=%v, want 2 occurrences", len(rems), err)
	}
	occ := rems[0]

	var got *waE2E.Message
	var gotExtra *whatsmeow.SendRequestExtra
	send := func(_ context.Context, to types.JID, msg *waE2E.Message, ex *whatsmeow.SendRequestExtra) (wa.SendResult, error) {
		if to.String() != reminderSeriesOwner {
			t.Fatalf("target = %s, want owner DM", to)
		}
		got, gotExtra = msg, ex
		return wa.SendResult{ID: ex.ID}, nil
	}
	deliver := reminderOccurrenceDelivery(send, ".")
	if err := deliver(ctx, jobs.ReminderDelivery{
		Reminder: occ, MessageID: "RMD" + occ.ReminderID, Text: jobs.ReminderMessagePrefix + occ.Text,
	}); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if got == nil || gotExtra == nil {
		t.Fatal("series delivery did not send")
	}

	if title := got.GetInteractiveMessage().GetHeader().GetTitle(); title != "Pengingat" {
		t.Fatalf("header = %q, want Pengingat", title)
	}
	body := got.GetInteractiveMessage().GetBody().GetText()
	if !strings.Contains(body, occ.Text) || strings.Contains(body, occ.SeriesID) || !strings.Contains(body, "ke-1") {
		t.Fatalf("body = %q, want reminder text + occurrence index without IDs", body)
	}

	wantIDs := []string{
		".remind snooze " + occ.ReminderID + " " + strconv.FormatInt(occ.OccurrenceVersion, 10),
		".remind done " + occ.ReminderID + " " + strconv.FormatInt(occ.OccurrenceVersion, 10),
		".remind cancelseries " + occ.SeriesID,
	}
	if ids := quickReplyIDs(t, got); !equalStrings(ids, wantIDs) {
		t.Fatalf("button ids = %v, want %v", ids, wantIDs)
	}
	if gotExtra.AdditionalNodes == nil || len(*gotExtra.AdditionalNodes) == 0 {
		t.Fatal("series notification sent without additional nodes (biz stanza missing)")
	}
	if (*gotExtra.AdditionalNodes)[0].Tag != "biz" {
		t.Fatalf("first additional node = %q, want biz", (*gotExtra.AdditionalNodes)[0].Tag)
	}
	if id := string(gotExtra.ID); id != "RMD"+occ.ReminderID {
		t.Fatalf("transport id = %q, want RMD%s", id, occ.ReminderID)
	}

	// A snoozed occurrence carries the bumped version in both its transport ID
	// and its snooze/done buttons, so a new send is not deduped into the old one.
	snoozed := occ
	snoozed.OccurrenceVersion = 1
	send2 := func(_ context.Context, _ types.JID, _ *waE2E.Message, ex *whatsmeow.SendRequestExtra) (wa.SendResult, error) {
		got, gotExtra = nil, ex
		return wa.SendResult{ID: ex.ID}, nil
	}
	if err := reminderOccurrenceDelivery(send2, ".")(ctx, jobs.ReminderDelivery{
		Reminder: snoozed, MessageID: "RMD" + snoozed.ReminderID + "v1", Text: snoozed.Text,
	}); err != nil {
		t.Fatalf("deliver snoozed: %v", err)
	}
	if id := string(gotExtra.ID); id != "RMD"+snoozed.ReminderID+"v1" {
		t.Fatalf("snoozed transport id = %q, want versioned", id)
	}
}

// TestReminderOccurrenceDeliveryPrefixModes proves reminder action buttons use
// the live "." default, and stay prefix-less when the config explicitly selects
// no-prefix mode.
func TestReminderOccurrenceDeliveryPrefixModes(t *testing.T) {
	tests := []struct {
		name       string
		configure  func(*config.FileConfig) error
		wantPrefix string
	}{
		{name: "default dot", wantPrefix: "."},
		{
			name: "explicit no-prefix",
			configure: func(fc *config.FileConfig) error {
				fc.Cfg.Prefixes = []string{}
				return nil
			},
			wantPrefix: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := e2eApp(t)
			if tc.configure != nil {
				if err := a.ConfigMgr.Update(tc.configure); err != nil {
					t.Fatalf("update config: %v", err)
				}
			}
			prefix := personalReminderPrefix(a)
			if prefix != tc.wantPrefix {
				t.Fatalf("personalReminderPrefix = %q, want %q", prefix, tc.wantPrefix)
			}
			occ := store.Reminder{
				ChatJID: reminderSeriesOwner, SourceChatJID: reminderSeriesOwner,
				ReminderID: "rmd_prefix", SeriesID: "rms_prefix",
				OccurrenceIndex: 1, OccurrenceVersion: 3,
			}
			var got *waE2E.Message
			send := func(_ context.Context, _ types.JID, msg *waE2E.Message, ex *whatsmeow.SendRequestExtra) (wa.SendResult, error) {
				got = msg
				return wa.SendResult{ID: ex.ID}, nil
			}
			if err := reminderOccurrenceDelivery(send, prefix)(context.Background(), jobs.ReminderDelivery{
				Reminder: occ, MessageID: "RMD" + occ.ReminderID, Text: jobs.ReminderMessagePrefix + "minum obat",
			}); err != nil {
				t.Fatalf("deliver: %v", err)
			}
			wantIDs := []string{
				tc.wantPrefix + "remind snooze " + occ.ReminderID + " 3",
				tc.wantPrefix + "remind done " + occ.ReminderID + " 3",
				tc.wantPrefix + "remind cancelseries " + occ.SeriesID,
			}
			if ids := quickReplyIDs(t, got); !equalStrings(ids, wantIDs) {
				t.Fatalf("button ids = %v, want %v", ids, wantIDs)
			}
		})
	}
}

// TestReminderOccurrenceDeliveryLegacyUsesPlainConversation proves a legacy
// one-shot keeps the plain conversation payload (no interactive envelope).
func TestReminderOccurrenceDeliveryLegacyUsesPlainConversation(t *testing.T) {
	var got *waE2E.Message
	var gotID string
	deliver := reminderOccurrenceDelivery(func(_ context.Context, _ types.JID, msg *waE2E.Message, ex *whatsmeow.SendRequestExtra) (wa.SendResult, error) {
		got, gotID = msg, string(ex.ID)
		return wa.SendResult{ID: ex.ID}, nil
	}, ".")
	err := deliver(context.Background(), jobs.ReminderDelivery{
		Reminder:  store.Reminder{ChatJID: reminderSeriesOwner, ReminderID: "rmd_abcd1234"},
		MessageID: "RMDrmd_abcd1234", Text: "reminder lu nih:\n\nhi",
	})
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if got.GetInteractiveMessage() != nil || got.GetConversation() != "reminder lu nih:\n\nhi" {
		t.Fatalf("legacy payload = %+v, want plain conversation", got)
	}
	if gotID != "RMDrmd_abcd1234" {
		t.Fatalf("legacy id = %q", gotID)
	}
}

// TestReminderOccurrenceDeliveryRejectsInvalidTargetsAndCanceledCtx proves the
// target guard runs before any send and a cancelled context never sends.
func TestReminderOccurrenceDeliveryRejectsInvalidTargetsAndCanceledCtx(t *testing.T) {
	calls := 0
	deliver := reminderOccurrenceDelivery(func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wa.SendResult, error) {
		calls++
		return wa.SendResult{}, nil
	}, ".")
	for _, target := range []string{"invalid", "120363000000@g.us", "status@broadcast", "@lid"} {
		err := deliver(context.Background(), jobs.ReminderDelivery{
			Reminder:  store.Reminder{ChatJID: target, SeriesID: "rms_abcd1234", ReminderID: "rmd_abcd1234"},
			MessageID: "RMDrmd_abcd1234", Text: "x",
		})
		if err == nil {
			t.Fatalf("invalid target accepted: %s", target)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := deliver(ctx, jobs.ReminderDelivery{
		Reminder:  store.Reminder{ChatJID: reminderSeriesOwner, SeriesID: "rms_abcd1234", ReminderID: "rmd_abcd1234"},
		MessageID: "RMDrmd_abcd1234", Text: "x",
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel = %v, want context.Canceled", err)
	}
	if calls != 0 {
		t.Fatalf("invalid/canceled delivery reached transport %d times", calls)
	}
}

// TestReminderOccurrenceDeliverySeriesSendErrorCause proves an ambiguous series
// send keeps both the sentinel and the underlying cause, while an ordinary
// failure keeps only its cause.
func TestReminderOccurrenceDeliverySeriesSendErrorCause(t *testing.T) {
	rem := store.Reminder{ChatJID: reminderSeriesOwner, SeriesID: "rms_abcd1234", ReminderID: "rmd_abcd1234"}
	delivery := jobs.ReminderDelivery{Reminder: rem, MessageID: "RMDrmd_abcd1234", Text: "x"}

	cause := errors.New("socket timeout")
	amb := reminderOccurrenceDelivery(func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wa.SendResult, error) {
		return wa.SendResult{}, &wa.SendAmbiguousError{Err: cause}
	}, ".")
	err := amb(context.Background(), delivery)
	if !errors.Is(err, jobs.ErrAmbiguousReminderDelivery) {
		t.Fatalf("ambiguous err = %v, want sentinel", err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("ambiguous err = %v, lost cause", err)
	}

	plain := errors.New("server rejected")
	ordinary := reminderOccurrenceDelivery(func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wa.SendResult, error) {
		return wa.SendResult{}, plain
	}, ".")
	if err := ordinary(context.Background(), delivery); !errors.Is(err, plain) {
		t.Fatalf("ordinary err = %v, want cause preserved", err)
	} else if errors.Is(err, jobs.ErrAmbiguousReminderDelivery) {
		t.Fatalf("ordinary failure wrongly marked ambiguous: %v", err)
	}
}

// TestReminderSeriesDispatchCreatesNoCreditRows proves the notification path
// runs through the real dispatcher without reserving or committing any credit.
func TestReminderSeriesDispatchCreatesNoCreditRows(t *testing.T) {
	a, _ := e2eApp(t)
	ctx := context.Background()
	now := time.Now()
	base := now.UnixMilli()
	if _, err := a.Store.CreateReminderSeries(ctx, store.CreateReminderSeriesInput{
		OwnerJID: reminderSeriesOwner, ChatJID: reminderSeriesOwner, SourceChatJID: reminderSeriesOwner,
		Text: "minum obat", Schedule: "fixture", DueTimes: []int64{base + 60_000},
	}, base); err != nil {
		t.Fatal(err)
	}
	countCredit := func() int {
		var n int
		if err := a.Store.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_transactions`).Scan(&n); err != nil {
			t.Fatalf("count credit: %v", err)
		}
		return n
	}
	if before := countCredit(); before != 0 {
		t.Fatalf("pre-dispatch credit rows = %d, want 0", before)
	}
	deliver := reminderOccurrenceDelivery(func(_ context.Context, _ types.JID, _ *waE2E.Message, ex *whatsmeow.SendRequestExtra) (wa.SendResult, error) {
		return wa.SendResult{ID: ex.ID}, nil
	}, ".")
	rep, err := jobs.DispatchDueReminderOccurrences(ctx, a.Store, deliver, time.UnixMilli(base+120_000))
	if err != nil || rep.Sent != 1 {
		t.Fatalf("dispatch = %+v err=%v, want one send", rep, err)
	}
	if after := countCredit(); after != 0 {
		t.Fatalf("post-dispatch credit rows = %d, want 0 (no billing)", after)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
