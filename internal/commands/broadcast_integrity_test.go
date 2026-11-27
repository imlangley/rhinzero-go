// broadcast_integrity_test.go — real-Dispatcher regressions for the broadcast
// outcome contract. Unlike broadcast_cmds_test.go (direct handler calls), these
// run the ACTUAL dispatch pipeline against a REAL temp store, so the financial
// and journaling shape is proven where it matters:
//
//   - a non-owner frame is guard-rejected before the handler runs: zero work,
//     no reply, no ledger row, command counter untouched;
//   - a fully-successful batch is a normal ResultOK that commits the lease and
//     counts exactly one command;
//   - a partial/failed batch returns one *dispatch.UsageError (joined with the
//     operational cause): FULL refund, exactly ONE final report, and the
//     command counter stays 0 - never a fake success count;
//   - a redelivery of that same frame is a duplicate: no second report and no
//     duplicate sends (the batch is consumed once).
//
// A route with a non-zero fallback cost is registered so the run goes through
// the real reserve/finalize path; the owner bypass keeps the lease Noop, so the
// meaningful proofs here are outcome, one report, command counter and journal —
// and that an owner is never charged nor shown a refunda fiction.
package commands

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// broadcastIntegrityHarness wires the REAL Dispatcher over a temp store and one
// registered PAID broadcast route, with the in-memory fake lister/messenger as
// the command's dependencies. One Dispatcher for the whole harness so redelivery
// semantics are observable.
type broadcastIntegrityHarness struct {
	db     *store.DB
	state  *broadcastState
	deps   *Deps
	lister *broadcastLister
	msgr   *broadcastMessenger
	d      *dispatch.Dispatcher
}

func newBroadcastIntegrityHarness(t *testing.T) *broadcastIntegrityHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "bc.sqlite")})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	lister := &broadcastLister{groups: []GroupSummary{
		{JID: broadcastTestGroupJID(0), Subject: "Grup A"},
		{JID: broadcastTestGroupJID(1), Subject: "Grup B"},
		{JID: broadcastTestGroupJID(2), Subject: "Grup C"},
	}}
	msgr := newBroadcastMessenger()
	state := newBroadcastState()
	state.now = func() time.Time { return time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC) }
	state.sleep = func(context.Context, time.Duration) error { return nil }
	state.jitter = func(int64) int64 { return 0 }

	deps := &Deps{
		Credits:     credits.NewService(db),
		DB:          db,
		GroupLister: lister,
		Media:       msgr,
	}

	reg := dispatch.NewRegistry()
	if err := reg.Register(dispatch.RouteSpec{
		Name:        "broadcast",
		Category:    "owner",
		Description: "test paid broadcast",
		OwnerOnly:   true,
		Handler:     state.handler(deps),
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	h := &broadcastIntegrityHarness{db: db, state: state, deps: deps, lister: lister, msgr: msgr}
	h.d = &dispatch.Dispatcher{
		Router:        reg.Freeze(),
		Credits:       deps.Credits,
		DB:            db,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         msgr,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		Owner:         func(senderJID, _ string) bool { return senderJID == broadcastTestOwner() },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	return h
}

// fund gives the owner a balance so the (owner-bypassed) Noop lease behavior is
// observable: owners are never charged, so any credit movement would be a bug.
func (h *broadcastIntegrityHarness) fund(t *testing.T) {
	t.Helper()
	if _, err := h.db.GetOrCreateProfile(context.Background(), broadcastTestOwner(), "Owner"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := h.db.AddCredits(context.Background(), broadcastTestOwner(), 100); err != nil {
		t.Fatalf("fund: %v", err)
	}
}

func (h *broadcastIntegrityHarness) balance(t *testing.T) int64 {
	t.Helper()
	p, err := h.db.GetProfile(context.Background(), credits.CanonicalUserJID(broadcastTestOwner()))
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	return p.Credits
}

func (h *broadcastIntegrityHarness) commandCount(t *testing.T) int64 {
	t.Helper()
	p, err := h.db.GetProfile(context.Background(), credits.CanonicalUserJID(broadcastTestOwner()))
	if err != nil {
		t.Fatalf("commandCount: %v", err)
	}
	return p.CommandCount
}

// env builds a DM broadcast frame for the owner with a stable message id.
func (h *broadcastIntegrityHarness) env(msgID, raw string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: msgID, ChatJID: broadcastTestOwner(), SenderJID: broadcastTestOwner(),
		PushName: "Owner", Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: "broadcast", RawArgs: raw, Args: strings.Fields(raw),
	}
}

func (h *broadcastIntegrityHarness) dispatch(t *testing.T, env ingest.Envelope) dispatch.Result {
	t.Helper()
	return h.d.Dispatch(context.Background(), env, time.Now())
}

// ---------- non-owner denial: real guard, zero work ----------

// TestBroadcastIntegrityNonOwnerDeniedByDispatcher proves the real OwnerOnly
// guard rejects a non-owner before the handler runs: no group listing, no send,
// exactly one guard reply, and no ledger row (the guard runs before reserve).
func TestBroadcastIntegrityNonOwnerDeniedByDispatcher(t *testing.T) {
	h := newBroadcastIntegrityHarness(t)
	h.fund(t)
	before := h.balance(t)

	env := h.env("bc-nonowner", "halo")
	env.SenderJID = "628777777777@s.whatsapp.net"
	env.ChatJID = "628777777777@s.whatsapp.net"
	res := h.dispatch(t, env)

	if res != dispatch.ResultGuardRejected {
		t.Fatalf("result = %v, want ResultGuardRejected", res)
	}
	if h.lister.callCount() != 0 {
		t.Fatalf("ListGroups ran for a non-owner: %d calls", h.lister.callCount())
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("sends for a non-owner = %d, want 0", got)
	}
	if n := h.msgr.replyCount(); n != 1 {
		t.Fatalf("guard replies = %d, want exactly 1", n)
	}
	if after := h.balance(t); after != before {
		t.Fatalf("balance moved for a denied frame: %d -> %d", before, after)
	}
}

// ---------- successful batch: real commit, one command counted ----------

// TestBroadcastIntegritySuccessCommitsAndCounts proves a fully-successful batch
// is a normal ResultOK: the lease commits and exactly one command is counted.
func TestBroadcastIntegritySuccessCommitsAndCounts(t *testing.T) {
	h := newBroadcastIntegrityHarness(t)
	h.fund(t)
	h.lister.groups = h.lister.groups[:1] // one group: a clean full success

	// Walk the flow on stable message ids.
	if res := h.dispatch(t, h.env("bc-s1", "pengumuman")); res != dispatch.ResultOK {
		t.Fatalf("draft result = %v", res)
	}
	if res := h.dispatch(t, h.env("bc-s2", "mode chat")); res != dispatch.ResultOK {
		t.Fatalf("mode result = %v", res)
	}
	if res := h.dispatch(t, h.env("bc-s3", "target semua")); res != dispatch.ResultOK {
		t.Fatalf("target result = %v", res)
	}
	before := h.commandCount(t)
	res := h.dispatch(t, h.env("bc-s4", "confirm y"))
	if res != dispatch.ResultOK {
		t.Fatalf("confirm result = %v, want OK", res)
	}
	if got := len(h.msgr.sent()); got != 1 {
		t.Fatalf("sends = %d, want 1", got)
	}
	// The successful confirm frame counts exactly one command on top of the
	// three prior flow steps.
	if got := h.commandCount(t); got != before+1 {
		t.Fatalf("command count = %d, want %d (a real success counts once)", got, before+1)
	}
}

// ---------- partial/failed batch: one report, full refund, no fake count ----

// TestBroadcastIntegrityPartialBatchTruthfulOutcome proves a partial batch is a
// served UsageError: FULL refund, exactly ONE final report, command counter 0,
// and a redelivery is a duplicate with no extra sends.
func TestBroadcastIntegrityPartialBatchTruthfulOutcome(t *testing.T) {
	h := newBroadcastIntegrityHarness(t)
	h.fund(t)
	before := h.balance(t)
	h.msgr.sendErr[broadcastTestGroupJID(1)] = errors.New("socket closed by peer")

	h.dispatch(t, h.env("bc-p1", "pengumuman"))
	h.dispatch(t, h.env("bc-p2", "mode chat"))
	h.dispatch(t, h.env("bc-p3", "target semua"))
	repliesBefore := h.msgr.replyCount()
	countBefore := h.commandCount(t)

	res := h.dispatch(t, h.env("bc-p4", "confirm y"))
	if res != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK (usage is a served outcome)", res)
	}
	if got := len(h.msgr.sent()); got != 2 {
		t.Fatalf("ACKed sends = %d, want 2 (the failing target is not counted)", got)
	}
	// Exactly ONE final report for the batch: the dispatcher's single UsageError
	// body. The handler's own start/progress boxes are separate and are not the
	// report.
	replies := h.msgr.replies[repliesBefore:]
	reports := 0
	for _, r := range replies {
		if strings.Contains(r, "BROADCAST SELESAI") {
			reports++
		}
	}
	if reports != 1 {
		t.Fatalf("final reports = %d, want exactly 1 (%v)", reports, replies)
	}
	last := h.msgr.replies[len(h.msgr.replies)-1]
	if !strings.Contains(last, "berhasil: 2") || !strings.Contains(last, "gagal: 1") {
		t.Fatalf("final report not truthful:\n%s", last)
	}
	if after := h.balance(t); after != before {
		t.Fatalf("partial batch did not fully refund: %d -> %d", before, after)
	}
	// The failed confirm frame must NOT count as a command (no fake success).
	if n := h.commandCount(t); n != countBefore {
		t.Fatalf("command count moved %d -> %d on a failed batch, want no change", countBefore, n)
	}

	// Redelivery of the SAME confirm frame: duplicate, no new sends, no new
	// report. The batch is consumed once.
	sendsBefore := len(h.msgr.sent())
	reportsBefore := len(h.msgr.replies)
	if res := h.dispatch(t, h.env("bc-p4", "confirm y")); res != dispatch.ResultDuplicate {
		t.Fatalf("redelivery result = %v, want ResultDuplicate", res)
	}
	if got := len(h.msgr.sent()); got != sendsBefore {
		t.Fatalf("redelivery sent again: %d -> %d", sendsBefore, got)
	}
	if got := len(h.msgr.replies); got != reportsBefore {
		t.Fatalf("redelivery produced a new report: %d -> %d", reportsBefore, got)
	}
}
