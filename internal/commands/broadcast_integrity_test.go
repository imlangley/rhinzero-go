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
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// broadcastIntegrityHarness wires the REAL Dispatcher over a temp store and one
// registered PAID broadcast route, with the in-memory fake lister/messenger as
// the command's dependencies. One Dispatcher for the whole harness so redelivery
// semantics are observable.
type broadcastIntegrityHarness struct {
	db        *store.DB
	state     *broadcastState
	deps      *Deps
	lister    *broadcastLister
	msgr      *broadcastMessenger
	packStore *pack.Store
	d         *dispatch.Dispatcher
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
	packStore, err := pack.Open(filepath.Join(dir, "sticker-pack"))
	if err != nil {
		t.Fatalf("pack open: %v", err)
	}
	t.Cleanup(func() { _ = packStore.Close() })
	deps.PackStore = packStore

	reg := dispatch.NewRegistry()
	if err := reg.Register(dispatch.RouteSpec{
		Name:        "broadcast",
		Aliases:     []string{"bc"},
		Category:    "owner",
		Description: "test paid broadcast",
		OwnerOnly:   true,
		Handler:     state.handler(deps),
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	h := &broadcastIntegrityHarness{db: db, state: state, deps: deps, lister: lister, msgr: msgr, packStore: packStore}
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
		if strings.Contains(r, "broadcast kelar") {
			reports++
		}
	}
	if reports != 1 {
		t.Fatalf("final reports = %d, want exactly 1 (%v)", reports, replies)
	}
	last := h.msgr.replies[len(h.msgr.replies)-1]
	if !strings.Contains(last, "*Udah kekirim*: 2") || !strings.Contains(last, "*Ga kekirim*: 1") {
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

// TestBroadcastSoundStickerKeepsAudio proves a chat-mode broadcast of a bot
// sound sticker re-sends the stored WebP WITH its audio track instead of the
// silent proto forward: the quoted proto hands back no re-sendable audio
// reference, so the chat's pack cache (the WebP blob is named by the leaf's
// FileSHA256) is the only source of the clip.
func TestBroadcastSoundStickerKeepsAudio(t *testing.T) {
	h := newBroadcastIntegrityHarness(t)
	h.fund(t)
	h.lister.groups = h.lister.groups[:1]

	webp := tinyWebPSticker(t)
	opus := []byte("opus-clip")
	waveform := bytes.Repeat([]byte{3}, 64)
	if err := h.packStore.CaptureSound(context.Background(), broadcastTestOwner(), webp, opus, 1200, waveform); err != nil {
		t.Fatalf("capture sound: %v", err)
	}
	sum := sha256.Sum256(webp)
	leaf := &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
		FileSHA256: sum[:],
		FileLength: proto.Uint64(uint64(len(webp))),
		Mimetype:   proto.String("image/webp"),
		IsAnimated: proto.Bool(true),
		Audio:      &waE2E.StickerMessage_AudioMessage{AudioMessage: &waE2E.AudioMessage{}},
	}}

	draft := h.env("bc-snd1", "")
	draft.Quoted = &ingest.QuotedMessage{
		Media: ingest.MediaInfo{Kind: ingest.MediaAnimatedSticker, MimeType: "image/webp", Size: uint64(len(webp))},
		// The modern wire shape: a sound sticker rides inside the
		// audioStickerMessage wrapper (Message field 134).
		RawQuoted: &waE2E.Message{AudioStickerMessage: &waE2E.FutureProofMessage{Message: leaf}},
	}
	if res := h.dispatch(t, draft); res != dispatch.ResultOK {
		t.Fatalf("draft result = %v", res)
	}
	if res := h.dispatch(t, h.env("bc-snd2", "mode chat")); res != dispatch.ResultOK {
		t.Fatalf("mode result = %v", res)
	}
	if res := h.dispatch(t, h.env("bc-snd3", "target semua")); res != dispatch.ResultOK {
		t.Fatalf("target result = %v", res)
	}
	if res := h.dispatch(t, h.env("bc-snd4", "confirm y")); res != dispatch.ResultOK {
		t.Fatalf("confirm result = %v", res)
	}

	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("proto forwards = %d, want 0 (the sound path owns the send)", got)
	}
	sounds := h.msgr.soundSent()
	if len(sounds) != 1 {
		t.Fatalf("sound sends = %d, want 1", len(sounds))
	}
	got := sounds[0]
	if got.chat != broadcastTestGroupJID(0) {
		t.Fatalf("sound send chat = %q", got.chat)
	}
	if !bytes.Equal(got.webp, webp) || !bytes.Equal(got.opus, opus) || got.duration != 1200 || !bytes.Equal(got.waveform, waveform) {
		t.Fatalf("sound payload mismatch: webp=%d opus=%q duration=%d waveform=%d",
			len(got.webp), got.opus, got.duration, len(got.waveform))
	}
}

// ---------- chat-kind matrix: the owner identity decides, not the chat ----------

// TestBroadcastIntegrityChatTypeMatrix runs the REAL Dispatcher with a
// config-backed owner matcher (the config owner list is the second argument):
// owner frames walk the whole wizard in a group and in a DM and deliver one
// send per joined group, while non-owner frames stay guard-rejected in both
// with zero session, listing, download, send and a clear hint.
func TestBroadcastIntegrityChatTypeMatrix(t *testing.T) {
	const (
		groupChat = "120363000000000001@g.us"
		nonOwner  = "628777777777@s.whatsapp.net"
	)
	owner := broadcastTestOwner()
	cases := []struct {
		name    string
		owner   bool
		group   bool
		wantKey string
	}{
		{name: "owner-group", owner: true, group: true, wantKey: owner + "|" + groupChat},
		{name: "owner-dm", owner: true, group: false, wantKey: owner + "|" + owner},
		{name: "nonowner-group", group: true},
		{name: "nonowner-dm"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newBroadcastIntegrityHarness(t)
			h.fund(t)
			before := h.balance(t)
			var downloads int
			h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
				downloads++
				return []byte("x"), "image/png", nil
			}
			// Credentials come from the config owner list, never the chat kind.
			h.d.Owner = credits.NewOwnerMatcher(nil, []string{"628999999999"}).IsOwner

			sender := owner
			if !tc.owner {
				sender = nonOwner
			}
			base := ingest.Envelope{
				ChatJID: sender, SenderJID: sender,
				PushName: "Owner", Timestamp: time.Now(), Kind: ingest.KindMessage,
				Prefix: ".", Command: "bc",
			}
			if tc.group {
				base.ChatJID = groupChat
				base.IsGroup = true
			}
			step := func(suffix, raw string) ingest.Envelope {
				env := base
				env.MessageID = "bc-matrix-" + tc.name + "-" + suffix
				env.RawArgs = raw
				env.Args = strings.Fields(raw)
				return env
			}

			if !tc.owner {
				if res := h.dispatch(t, step("draft", "pengumuman")); res != dispatch.ResultGuardRejected {
					t.Fatalf("result = %v, want ResultGuardRejected", res)
				}
				if h.lister.callCount() != 0 || downloads != 0 || len(h.msgr.sent()) != 0 {
					t.Fatalf("non-owner %s produced list/download/send work", tc.name)
				}
				if h.msgr.replyCount() != 1 {
					t.Fatalf("non-owner %s replies = %d, want exactly 1", tc.name, h.msgr.replyCount())
				}
				if reply := h.msgr.lastReply(t); !strings.Contains(reply, "khusus owner") {
					t.Fatalf("non-owner %s reply = %q", tc.name, reply)
				}
				h.state.mu.Lock()
				pending := len(h.state.sessions)
				h.state.mu.Unlock()
				if pending != 0 {
					t.Fatalf("non-owner %s opened %d drafts", tc.name, pending)
				}
				if after := h.balance(t); after != before {
					t.Fatalf("non-owner %s moved the balance: %d -> %d", tc.name, before, after)
				}
				return
			}

			for _, s := range []struct{ suffix, raw string }{
				{"draft", "pengumuman"},
				{"mode", "mode chat"},
				{"target", "target semua"},
				{"confirm", "confirm y"},
			} {
				if res := h.dispatch(t, step(s.suffix, s.raw)); res != dispatch.ResultOK {
					t.Fatalf("%s: result = %v, want OK", s.suffix, res)
				}
			}
			if _, ok := h.state.get(tc.wantKey, h.state.clock()); ok {
				t.Fatalf("owner %s left a pending draft after confirm", tc.name)
			}
			if got := h.lister.callCount(); got != 1 {
				t.Fatalf("owner %s ListGroups calls = %d, want 1", tc.name, got)
			}
			if downloads != 0 {
				t.Fatalf("owner %s downloaded media for a text draft", tc.name)
			}
			sent := h.msgr.sent()
			if len(sent) != 3 {
				t.Fatalf("owner %s sends = %d, want one per joined group", tc.name, len(sent))
			}
			want := map[string]bool{
				broadcastTestGroupJID(0): true,
				broadcastTestGroupJID(1): true,
				broadcastTestGroupJID(2): true,
			}
			seen := map[string]bool{}
			for _, s := range sent {
				if !want[s.chat] || seen[s.chat] {
					t.Fatalf("owner %s send target = %q (duplicate or not a joined group)", tc.name, s.chat)
				}
				seen[s.chat] = true
			}
			if report := h.msgr.lastReply(t); !strings.Contains(report, "*Udah kekirim*: 3") {
				t.Fatalf("owner %s final report = %q", tc.name, report)
			}
			if after := h.balance(t); after != before {
				t.Fatalf("owner %s was charged: %d -> %d", tc.name, before, after)
			}
		})
	}
}
