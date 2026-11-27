package commands

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func TestKickReceiptFailureDoesNotRepeatMutation(t *testing.T) {
	h := newGIHarness(t)
	d := &dispatch.Dispatcher{Router: h.router, Credits: h.deps.Credits, DB: h.db,
		Deduper: ingest.NewDeduper(0, 0, 0), Owner: func(string, string) bool { return true },
		Reply: &errMessenger{err: errors.New("receipt failed")}, Logger: slog.New(slog.DiscardHandler)}
	env := ingest.Envelope{MessageID: "kick-receipt", ChatJID: groupJID, SenderJID: ownerJID,
		IsGroup: true, Kind: ingest.KindMessage, Command: "kick", Args: []string{userJID}}
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("receipt failure = %v, want Failed", got)
	}
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("successful IQ redelivery = %v, want Duplicate", got)
	}
	if len(h.groups.calls) != 1 {
		t.Fatalf("group mutations = %v, want exactly one", h.groups.calls)
	}
}

func TestChecklistReceiptFailurePreservesOneSavedChecklist(t *testing.T) {
	h := newPersonalHarness(t)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.AddCredits(ctx, userJID, 100); err != nil {
		t.Fatal(err)
	}
	reg := dispatch.NewRegistry()
	if err := RegisterPersonalCommands(reg, h.deps); err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{Router: reg.Freeze(), Credits: credits.NewService(h.db), DB: h.db,
		Deduper: ingest.NewDeduper(0, 0, 0), Reply: &checklistReceiptMessenger{},
		Logger: slog.New(slog.DiscardHandler)}
	env := ingest.Envelope{MessageID: "checklist-receipt", ChatJID: groupJID, SenderJID: userJID,
		IsGroup: true, Kind: ingest.KindMessage, Command: "checklist", RawArgs: "add Belanja|beras"}
	if got := d.Dispatch(ctx, env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("receipt failure = %v, want Failed", got)
	}
	if got := d.Dispatch(ctx, env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("saved checklist redelivery = %v, want Duplicate", got)
	}
	profile, err := h.db.GetProfile(ctx, userJID)
	if err != nil || profile.Credits != 100 || profile.DailyCredits != 40 {
		t.Fatalf("receipt-refunded profile=%+v err=%v", profile, err)
	}
	lists, err := h.db.ListChecklists(ctx, userJID, 10)
	if err != nil || len(lists) != 1 || len(lists[0].Items) != 1 {
		t.Fatalf("saved lists=%+v, err=%v; want exactly one preserved checklist", lists, err)
	}
}

type checklistReceiptMessenger struct{}

func (*checklistReceiptMessenger) ReplyText(_ context.Context, chat, _, _, _ string) error {
	if chat == groupJID {
		return errors.New("receipt failed")
	}
	return nil
}
func (*checklistReceiptMessenger) React(context.Context, string, string, string) error { return nil }
func (*checklistReceiptMessenger) RevokeMessage(context.Context, string, string, string) error {
	return nil
}
func (*checklistReceiptMessenger) Send(context.Context, string, *waE2E.Message) error { return nil }
