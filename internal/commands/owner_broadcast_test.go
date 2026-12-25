package commands

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
	"go.mau.fi/whatsmeow"
)

// The panel and .bc share one send loop, so its history must tell a refused
// message from one that may have arrived.
func TestBroadcastHistoryTellsFailedFromUnknown(t *testing.T) {
	h := newBroadcastHarness(t)
	db, err := store.Open(t.Context(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "bc.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h.deps.DB, h.deps.broadcasts = db, h.state
	h.seedGroups(4)
	h.msgr.sendErr[broadcastTestGroupJID(1)] = whatsmeow.ErrServerReturnedError
	h.msgr.sendErr[broadcastTestGroupJID(2)] = context.DeadlineExceeded
	h.reachConfirm("halo semua")
	if err := h.runArgs("confirm y"); err == nil {
		t.Fatal("a partial broadcast reported success")
	}
	latest := func() (store.BroadcastRun, map[string]string) {
		t.Helper()
		runs, err := db.ListBroadcastRuns(t.Context(), 1)
		if err != nil || len(runs) != 1 {
			t.Fatalf("runs = %+v, %v", runs, err)
		}
		_, targets, err := db.GetBroadcastRun(t.Context(), runs[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, x := range targets {
			got[x.JID] = x.Status
		}
		return runs[0], got
	}
	run, got := latest()
	if run.Origin != store.OriginWhatsApp || run.Status != store.BroadcastDone || run.Sent != 2 || run.Failed != 1 || run.Unknown != 1 ||
		got[broadcastTestGroupJID(1)] != store.TargetFailed || got[broadcastTestGroupJID(2)] != store.TargetUnknown {
		t.Fatalf("run = %+v, %v", run, got)
	}
	if h.msgr.attempts(broadcastTestGroupJID(2)) != 1 {
		t.Fatal("an unclear send was repeated")
	}

	// Stop lets the group being sent to finish and leaves the rest alone.
	h.now = h.now.Add(2 * time.Hour)
	h.msgr.sendErr = map[string]error{}
	h.state.sleep = func(ctx context.Context, _ time.Duration) error {
		for _, id := range h.deps.BroadcastRunning() {
			h.deps.StopBroadcast(id)
		}
		return ctx.Err()
	}
	h.reachConfirm("halo lagi")
	if err := h.runArgs("confirm y"); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped broadcast = %v", err)
	}
	if run, _ := latest(); run.Status != store.BroadcastStopped || run.Sent != 1 || run.Failed+run.Unknown != 0 {
		t.Fatalf("stopped run = %+v", run)
	}
	if used, _ := h.deps.BroadcastQuota(); used != 1 {
		t.Fatalf("quota used = %d, want 1", used)
	}
	if len(h.deps.BroadcastRunning()) != 0 {
		t.Fatal("a finished broadcast still counts as running")
	}
}

// One request must reach a group with the same words from both places.
func TestPanelBroadcastEqualsTheCommand(t *testing.T) {
	text := "Halo @628123456789\nbaris dua"
	h := newBroadcastHarness(t)
	h.deps.broadcasts = h.state
	h.seedGroups(1)
	h.reachConfirm(text)
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatal(err)
	}
	b, err := h.deps.PlanBroadcast(t.Context(), BroadcastRequest{Text: text, Targets: []string{broadcastTestGroupJID(0)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := b.Send(t.Context()); err != nil {
		t.Fatal(err)
	}
	sent := h.msgr.sent()
	if len(sent) != 2 || sent[0].msg.String() != sent[1].msg.String() || !strings.Contains(sent[0].msg.GetExtendedTextMessage().GetText(), "baris dua") {
		t.Fatalf("sent = %+v", sent)
	}
	if _, err := h.deps.PlanBroadcast(t.Context(), BroadcastRequest{Text: strings.Repeat("a", broadcastMaxDraftBytes+1)}); err == nil {
		t.Fatal("an oversized text was accepted")
	}
}
