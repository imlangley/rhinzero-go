package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// ---------- fakes ----------

type fakeMessenger struct {
	replies []string
	reacts  [][3]string // chat, target, emoji
	revoked [][3]string // chat, sender, msgID
	sends   []*waE2E.Message
}

func (f *fakeMessenger) ReplyText(_ context.Context, _, _, _, text string) error {
	f.replies = append(f.replies, text)
	return nil
}

func (f *fakeMessenger) React(_ context.Context, chat, target, emoji string) error {
	f.reacts = append(f.reacts, [3]string{chat, target, emoji})
	return nil
}

func (f *fakeMessenger) RevokeMessage(_ context.Context, chat, sender, msgID string) error {
	f.revoked = append(f.revoked, [3]string{chat, sender, msgID})
	return nil
}

func (f *fakeMessenger) Send(_ context.Context, _ string, msg *waE2E.Message) error {
	f.sends = append(f.sends, msg)
	return nil
}

type fakeGroups struct {
	banned map[string]bool
}

func (f *fakeGroups) IsGroupAdmin(context.Context, string, string) (bool, bool, error) {
	return false, false, nil
}

func (f *fakeGroups) IsCommandBanned(_ context.Context, _, cmd string) (bool, error) {
	return f.banned[cmd], nil
}

// ---------- fixtures ----------

const (
	userJID   = "628111111111@s.whatsapp.net"
	ownerJID  = "628999999999@s.whatsapp.net"
	groupJID  = "1203630212223333@g.us"
	ownPrefix = "628999"
)

func dmEnv(msgID, cmd string, args ...string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: msgID, ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: cmd, RawArgs: strings.Join(args, " "), Args: args,
	}
}

func buildRouter(specs ...RouteSpec) *Router {
	reg := NewRegistry()
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			panic(err)
		}
	}
	return reg.Freeze()
}

// pipeline is a fully wired Dispatcher against a real temp store.DB.
type pipeline struct {
	d      *Dispatcher
	db     *store.DB
	msgr   *fakeMessenger
	groups *fakeGroups
	aborts int
}

func newPipeline(t *testing.T, specs ...RouteSpec) *pipeline {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: t.TempDir() + "/app-data.sqlite"})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.GetOrCreateProfile(context.Background(), userJID, "Tester"); err != nil {
		t.Fatalf("profile setup: %v", err)
	}
	p := &pipeline{
		db:     db,
		msgr:   &fakeMessenger{},
		groups: &fakeGroups{banned: map[string]bool{}},
	}
	p.d = &Dispatcher{
		Router:  buildRouter(specs...),
		Credits: credits.NewService(db),
		DB:      db,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   p.msgr,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Owner:   func(senderJID, senderLID string) bool { return strings.HasPrefix(senderJID, ownPrefix) },
		Config:  func() bool { return true },
		Groups:  p.groups,
		AbortReaction: func(ctx context.Context, cc *CommandContext, reason string) {
			p.aborts++
			_ = p.msgr.React(ctx, cc.Envelope.ChatJID, cc.Envelope.ReactionTargetID, "❌")
		},
	}
	return p
}

// grantCredits tops the permanent bucket so reservations succeed.
func (p *pipeline) grantCredits(t *testing.T, amount int64) {
	t.Helper()
	if err := p.db.AddCredits(context.Background(), userJID, amount); err != nil {
		t.Fatalf("add credits: %v", err)
	}
}

// drainDaily forces the daily bucket to 0 for the CURRENT window so only the
// permanent bucket can pay.
func (p *pipeline) drainDaily(t *testing.T) {
	t.Helper()
	w := credits.WIBWindow(time.Now())
	if err := p.db.SetDailyCredits(context.Background(), userJID, 0, w.Key); err != nil {
		t.Fatalf("drain daily: %v", err)
	}
}

func (p *pipeline) txStatus(t *testing.T) string {
	t.Helper()
	var status string
	if err := p.db.QueryRow(`SELECT status FROM credit_transactions`).Scan(&status); err != nil {
		t.Fatalf("load tx: %v", err)
	}
	return status
}

func (p *pipeline) txCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := p.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// paidRoute is a costed command (not in the zero-cost table → default cost 1).
func paidRoute(handler HandlerFunc) RouteSpec {
	return RouteSpec{Name: "paid", Category: "umum", Description: "costs one credit", Handler: handler}
}

// ---------- registry ----------

func TestRegistryRejectsDuplicateCommandAndAlias(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Register(RouteSpec{Name: "menu", Aliases: []string{"m"}, Handler: func(context.Context, *CommandContext) error { return nil }}); err != nil {
		t.Fatalf("register menu: %v", err)
	}
	if err := reg.Register(RouteSpec{Name: "menu", Handler: func(context.Context, *CommandContext) error { return nil }}); err == nil {
		t.Fatal("duplicate canonical name accepted")
	}
	// "m" is already an alias of menu — a later spec claiming it must fail at
	// boot instead of silently overwriting (v1 bug class).
	if err := reg.Register(RouteSpec{Name: "minfo", Aliases: []string{"m"}, Handler: func(context.Context, *CommandContext) error { return nil }}); err == nil {
		t.Fatal("alias collision accepted")
	}
	if err := reg.Register(RouteSpec{Name: "", Handler: func(context.Context, *CommandContext) error { return nil }}); err == nil {
		t.Fatal("empty name accepted")
	}
}

// ---------- router ----------

func TestLookupCaseInsensitiveAndUnknown(t *testing.T) {
	rt := buildRouter(RouteSpec{Name: "menu", Aliases: []string{"m"}, Handler: func(context.Context, *CommandContext) error { return nil }})
	if _, ok := rt.Lookup("MENU"); !ok {
		t.Fatal("uppercase lookup missed")
	}
	if _, ok := rt.Lookup("m"); !ok {
		t.Fatal("alias lookup missed")
	}
	if _, ok := rt.Lookup("nope"); ok {
		t.Fatal("unknown command matched")
	}
}

func TestLookupZeroAllocs(t *testing.T) {
	specs := make([]RouteSpec, 0, 64)
	for i := range 64 {
		specs = append(specs, RouteSpec{Name: fmt.Sprintf("cmd%02d", i), Handler: func(context.Context, *CommandContext) error { return nil }})
	}
	rt := buildRouter(specs...)
	allocs := testing.AllocsPerRun(1000, func() {
		if _, ok := rt.Lookup("cmd32"); !ok {
			t.Fatal("lookup missed")
		}
	})
	if allocs != 0 {
		t.Fatalf("lookup allocates %.1f allocs/op, want 0", allocs)
	}
}

func BenchmarkLookup(b *testing.B) {
	specs := make([]RouteSpec, 0, 64)
	for i := range 64 {
		specs = append(specs, RouteSpec{Name: fmt.Sprintf("cmd%02d", i), Handler: func(context.Context, *CommandContext) error { return nil }})
	}
	reg := NewRegistry()
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			b.Fatal(err)
		}
	}
	rt := reg.Freeze()
	keys := make([]string, 64)
	for i := range keys {
		keys[i] = fmt.Sprintf("cmd%02d", i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		if _, ok := rt.Lookup(keys[i%64]); !ok {
			b.Fatal("lookup missed")
		}
	}
}

// ---------- credit lifecycle ----------

func TestDispatchOwnerBypassesCost(t *testing.T) {
	p := newPipeline(t, paidRoute(func(_ context.Context, cc *CommandContext) error {
		cc.MarkEffect() // Simulate a completed owner operation; this test isolates billing.
		return nil
	}))
	env := dmEnv("msg-owner", "paid")
	env.SenderJID = ownerJID
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("owner dispatch = %v, want OK", got)
	}
	// Owners take the Noop lease: no ledger row exists at all.
	if n := p.txCount(t); n != 0 {
		t.Fatalf("owner reservation wrote %d ledger rows, want 0", n)
	}
}

func TestDispatchInsufficientCredits(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error { return nil }))
	p.drainDaily(t) // 0 daily, 0 permanent
	env := dmEnv("msg-broke", "paid")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultInsufficientCredits {
		t.Fatalf("dispatch = %v, want insufficient", got)
	}
	if len(p.msgr.replies) != 1 {
		t.Fatalf("replies = %d, want 1: %q", len(p.msgr.replies), p.msgr.replies)
	}
	reply := p.msgr.replies[0]
	if !strings.Contains(reply, "kurang") || !strings.Contains(reply, "WIB") {
		t.Fatalf("reply missing balance/reset label: %q", reply)
	}
}

func TestDispatchSuccessCommits(t *testing.T) {
	p := newPipeline(t, paidRoute(func(ctx context.Context, cc *CommandContext) error {
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "done")
	}))
	p.drainDaily(t)
	p.grantCredits(t, 100)
	env := dmEnv("msg-ok", "paid")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if n := p.txCount(t); n != 1 {
		t.Fatalf("%d reservation rows, want 1", n)
	}
	if status, refunded := p.txStatusAndRefunded(t); status != "committed" || refunded != 0 {
		t.Fatalf("ledger = {%s, refunded:%d}, want {committed, 0}", status, refunded)
	}
	if p.credits(t) != 99 || p.commandCount(t) != 1 {
		t.Fatalf("balance/count = %d/%d, want 99/1", p.credits(t), p.commandCount(t))
	}
	if len(p.msgr.replies) != 1 || p.msgr.replies[0] != "done" {
		t.Fatalf("replies = %q, want one delivered result", p.msgr.replies)
	}
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if p.txCount(t) != 1 || p.commandCount(t) != 1 || len(p.msgr.replies) != 1 {
		t.Fatal("redelivery charged, counted or sent again")
	}
}

func TestDispatchHandlerErrorRefundsAndRetriesOnce(t *testing.T) {
	attempts := 0
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		attempts++
		return errors.New("boom")
	}))
	p.grantCredits(t, 100)
	env := dmEnv("msg-fail", "paid")

	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
		t.Fatalf("dispatch = %v, want Failed", got)
	}
	if status := p.txStatus(t); status != "refunded" {
		t.Fatalf("tx status = %s, want refunded (failed commands never burn credits)", status)
	}

	// Redelivery of the same message id gets exactly one retry.
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
		t.Fatalf("retry dispatch = %v, want Failed", got)
	}
	// A third redelivery is a duplicate — no more retries.
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultDuplicate {
		t.Fatalf("third dispatch = %v, want Duplicate", got)
	}
	if attempts != 2 {
		t.Fatalf("handler ran %d times, want 2 (once + one retry)", attempts)
	}
}

func TestDispatchMediaFailedRefunds(t *testing.T) {
	p := newPipeline(t, paidRoute(func(ctx context.Context, cc *CommandContext) error {
		cc.MarkMediaFailed() // media plumbing reports failure through cc
		return nil
	}))
	p.grantCredits(t, 100)
	env := dmEnv("msg-media", "paid")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
		t.Fatalf("dispatch = %v, want Failed", got)
	}
	if status := p.txStatus(t); status != "refunded" {
		t.Fatalf("tx status = %s, want refunded", status)
	}
	if len(p.msgr.replies) != 1 || strings.Contains(p.msgr.replies[0], "kredit") || !strings.Contains(p.msgr.replies[0], "coba lagi") || p.txStatus(t) != "refunded" {
		t.Fatalf("media-failure feedback missing: %q", p.msgr.replies)
	}
}

func TestDispatchPanicRecoveredAndRefunded(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		panic("kaboom")
	}))
	p.grantCredits(t, 100)
	env := dmEnv("msg-panic", "paid")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
		t.Fatalf("dispatch = %v, want Failed (panic must be recovered)", got)
	}
	if status := p.txStatus(t); status != "refunded" {
		t.Fatalf("tx status = %s, want refunded", status)
	}
}

// ---------- guards ----------

func TestDispatchReactionAbortedNotSilent(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error { return nil }))
	env := dmEnv("msg-react", "paid")
	env.Kind = ingest.KindReaction
	env.ReactionEmoji = "👍"
	env.ReactionTargetID = "target-1"
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultGuardRejected {
		t.Fatalf("dispatch = %v, want GuardRejected", got)
	}
	if p.aborts != 1 {
		t.Fatalf("AbortReaction ran %d times, want explicit feedback", p.aborts)
	}
	if len(p.msgr.reacts) != 1 || p.msgr.reacts[0][1] != "target-1" {
		t.Fatalf("reaction feedback = %v, want ❌ on target-1", p.msgr.reacts)
	}
}

func TestDispatchGuardRejectionDoesNotRetry(t *testing.T) {
	p := newPipeline(t, RouteSpec{
		Name: "ownerthing", OwnerOnly: true,
		Handler: func(context.Context, *CommandContext) error { return nil },
	})
	env := dmEnv("msg-guard", "ownerthing")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultGuardRejected {
		t.Fatalf("dispatch = %v, want GuardRejected", got)
	}
	// Guard rejections journal Succeeded: redelivery is a duplicate, never a
	// retry of a command that was correctly refused.
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
}

func TestDispatchPrivateMode(t *testing.T) {
	p := newPipeline(t, paidRoute(func(_ context.Context, cc *CommandContext) error {
		cc.MarkEffect() // Simulate a completed operation after the mode guard admits it.
		return nil
	}))
	p.d.Config = func() bool { return false }

	env := dmEnv("msg-priv", "paid")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultGuardRejected {
		t.Fatalf("non-owner = %v, want GuardRejected", got)
	}
	if len(p.msgr.replies) != 1 {
		t.Fatalf("replies = %d, want polite reject", len(p.msgr.replies))
	}

	ownerEnv := dmEnv("msg-priv-owner", "paid")
	ownerEnv.SenderJID = ownerJID
	if got := p.d.Dispatch(context.Background(), ownerEnv, time.Now()); got != ResultOK {
		t.Fatalf("owner = %v, want OK (owners bypass private mode)", got)
	}
}

func TestDispatchGroupBan(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error { return nil }))
	p.groups.banned["paid"] = true
	env := dmEnv("msg-ban", "paid")
	env.IsGroup = true
	env.ChatJID = groupJID
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultGuardRejected {
		t.Fatalf("dispatch = %v, want GuardRejected", got)
	}
	if len(p.msgr.replies) != 1 || !strings.Contains(p.msgr.replies[0], "paid") {
		t.Fatalf("ban feedback missing: %q", p.msgr.replies)
	}
}

func TestDispatchRateLimited(t *testing.T) {
	p := newPipeline(t, RouteSpec{
		Name: "spammy", RateLimitPerMin: 1,
		Handler: func(_ context.Context, cc *CommandContext) error {
			cc.MarkEffect() // Simulate completed work; only the second frame is rate-limited.
			return nil
		},
	})
	now := time.Now()
	if got := p.d.Dispatch(context.Background(), dmEnv("msg-rl-1", "spammy"), now); got != ResultOK {
		t.Fatalf("first = %v, want OK", got)
	}
	if got := p.d.Dispatch(context.Background(), dmEnv("msg-rl-2", "spammy"), now); got != ResultGuardRejected {
		t.Fatalf("second = %v, want GuardRejected (rate limited)", got)
	}
}

// ---------- observability ----------

func TestDispatchTimerStages(t *testing.T) {
	var cc *CommandContext
	p := newPipeline(t, RouteSpec{
		Name: "timing", Handler: func(ctx context.Context, got *CommandContext) error {
			cc = got
			cc.MarkEffect() // Simulate completed work so timing covers the success path.
			return nil
		},
	})
	env := dmEnv("msg-time", "timing")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	snap := cc.Timer.Snapshot()
	for _, stage := range []string{observability.StageIngest, observability.StageGuard, observability.StageReserve, observability.StageHandler, observability.StageSend, observability.StageTotal} {
		if _, ok := snap[stage]; !ok {
			t.Fatalf("stage %q missing from timing snapshot %v", stage, snap)
		}
	}
}

// TestDispatchNilAbortReactionDoesNotPanic proves a wiring regression (a
// Dispatcher running with AbortReaction unset) can never crash the process:
// reaction frames return a guard verdict without a nil-func call.
func TestDispatchNilAbortReactionDoesNotPanic(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error { return nil }))
	p.d.AbortReaction = nil

	// 1) Reaction on a route without AllowReaction: guard reject, no panic.
	env := dmEnv("msg-react-nil", "paid")
	env.Kind = ingest.KindReaction
	env.ReactionEmoji = "👍"
	env.ReactionTargetID = "target-9"
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultGuardRejected {
		t.Fatalf("dispatch = %v, want GuardRejected without panicking", got)
	}

	// 2) Reaction resolving to an unknown command: unknown verdict, no panic.
	env2 := dmEnv("msg-react-nil2", "nosuchcmd")
	env2.Kind = ingest.KindReaction
	env2.ReactionTargetID = "target-10"
	if got := p.d.Dispatch(context.Background(), env2, time.Now()); got != ResultUnknownCommand {
		t.Fatalf("dispatch unknown = %v, want ResultUnknownCommand without panicking", got)
	}
}

// adminGroups answers per-JID admin state (FIX 3 seam: the wired Groups
// inspector must let group admins through AdminOnly/BotAdminRequired guards).
type adminGroups struct{ fakeGroups }

func (a *adminGroups) IsGroupAdmin(_ context.Context, _, userJID string) (bool, bool, error) {
	return userJID != "628333333333@s.whatsapp.net", true, nil
}

// TestDispatchAdminGuardPassesForGroupAdmin proves a group member whose
// IsGroupAdmin=true passes the AdminOnly+BotAdminRequired guards (the FIX 1
// Groups wiring is what makes this possible in production).
func TestDispatchAdminGuardPassesForGroupAdmin(t *testing.T) {
	ran := 0
	p := newPipeline(t, RouteSpec{
		Name: "kick", Category: "group", GroupOnly: true,
		AdminOnly: true, BotAdminRequired: true,
		Handler: func(_ context.Context, cc *CommandContext) error {
			ran++
			cc.MarkEffect() // Simulate a completed group mutation after admin admission.
			return nil
		},
	})
	ag := &adminGroups{fakeGroups{banned: map[string]bool{}}}
	p.d.Groups = ag
	env := dmEnv("msg-admin", "kick")
	env.IsGroup = true
	env.ChatJID = groupJID
	env.SenderJID = "628222222222@s.whatsapp.net" // admin per adminGroups
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("admin dispatch = %v, want OK (guards must pass for group admins)", got)
	}
	if ran != 1 {
		t.Fatalf("handler ran %d times, want 1", ran)
	}

	// Non-admin in the same group is rejected by the same guard.
	ran = 0
	env2 := dmEnv("msg-nonadmin", "kick")
	env2.IsGroup = true
	env2.ChatJID = groupJID
	env2.SenderJID = "628333333333@s.whatsapp.net" // not owner, not admin
	if got := p.d.Dispatch(context.Background(), env2, time.Now()); got != ResultGuardRejected {
		t.Fatalf("non-admin dispatch = %d, want GuardRejected (%d)", got, ResultGuardRejected)
	}
	if ran != 0 {
		t.Fatalf("handler ran %d times for non-admin, want 0", ran)
	}
}

// ---------- chat presence (v1 cfg.autotyping parity) ----------

type fakePresence struct {
	calls []bool // true = composing, false = paused
}

func (f *fakePresence) SendChatState(_ context.Context, _ string, composing bool) error {
	f.calls = append(f.calls, composing)
	return nil
}

func TestDispatchTypingPresenceComposingThenPaused(t *testing.T) {
	p := newPipeline(t, RouteSpec{Name: "ok", Category: "misc", Handler: func(_ context.Context, cc *CommandContext) error {
		cc.MarkEffect() // Simulate completed work; presence/latency are the contract under test.
		return nil
	}})
	fp := &fakePresence{}
	p.d.Presence = fp
	p.d.AutoTyping = func() bool { return true }
	if got := p.d.Dispatch(context.Background(), dmEnv("msg-typing-on", "ok"), time.Now()); got != ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if len(fp.calls) != 2 || !fp.calls[0] || fp.calls[1] {
		t.Fatalf("presence calls = %v, want [composing paused]", fp.calls)
	}
}

func TestDispatchTypingPresenceDisabledSendsNothing(t *testing.T) {
	p := newPipeline(t, RouteSpec{Name: "ok", Category: "misc", Handler: func(_ context.Context, cc *CommandContext) error {
		cc.MarkEffect() // Simulate completed work; presence/latency are the contract under test.
		return nil
	}})
	fp := &fakePresence{}
	p.d.Presence = fp
	p.d.AutoTyping = func() bool { return false }
	if got := p.d.Dispatch(context.Background(), dmEnv("msg-typing-off", "ok"), time.Now()); got != ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if len(fp.calls) != 0 {
		t.Fatalf("presence calls = %d, want 0 when autotyping off", len(fp.calls))
	}
}

// ---------- command_latency (v1 dispatcher.js:388 parity) ----------

func countLatencyLogs(t *testing.T, buf *bytes.Buffer) (count int, outcome string) {
	t.Helper()
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if !strings.Contains(line, "command_latency") {
			continue
		}
		count++
		for _, field := range strings.Fields(line) {
			if val, ok := strings.CutPrefix(field, "outcome="); ok {
				outcome = val
			}
		}
	}
	return count, outcome
}

func TestDispatchCommandLatencyLoggedOnceOnSuccess(t *testing.T) {
	var buf bytes.Buffer
	p := newPipeline(t, RouteSpec{Name: "ok", Category: "misc", Handler: func(_ context.Context, cc *CommandContext) error {
		cc.MarkEffect() // Simulate completed work; presence/latency are the contract under test.
		return nil
	}})
	p.d.Logger = slog.New(slog.NewTextHandler(&buf, nil))
	if got := p.d.Dispatch(context.Background(), dmEnv("msg-lat-ok", "ok"), time.Now()); got != ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	count, outcome := countLatencyLogs(t, &buf)
	if count != 1 {
		t.Fatalf("command_latency logged %d times, want exactly 1:\n%s", count, buf.String())
	}
	if outcome != "ok" {
		t.Fatalf("outcome = %q, want ok", outcome)
	}
	if !strings.Contains(buf.String(), "msg_id=msg-lat-ok") || !strings.Contains(buf.String(), "cmd=ok") {
		t.Fatalf("latency line missing ids/cmd:\n%s", buf.String())
	}
}

func TestDispatchCommandLatencyLoggedOnceOnHandlerError(t *testing.T) {
	var buf bytes.Buffer
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error { return errors.New("boom") }))
	p.grantCredits(t, 100)
	p.d.Logger = slog.New(slog.NewTextHandler(&buf, nil))
	if got := p.d.Dispatch(context.Background(), dmEnv("msg-lat-fail", "paid"), time.Now()); got != ResultFailed {
		t.Fatalf("dispatch = %v, want Failed", got)
	}
	count, outcome := countLatencyLogs(t, &buf)
	if count != 1 {
		t.Fatalf("command_latency logged %d times, want exactly 1:\n%s", count, buf.String())
	}
	if outcome != "failed" {
		t.Fatalf("outcome = %q, want failed", outcome)
	}
}

// TestDispatchFailedLogsCorrelation pins the safe correlation fields on
// dispatch_failed: msg_id and the hashed sender, never the raw JID.
func TestDispatchFailedLogsCorrelation(t *testing.T) {
	var buf bytes.Buffer
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error { return errors.New("boom") }))
	p.grantCredits(t, 100)
	p.d.Logger = slog.New(slog.NewTextHandler(&buf, nil))
	if got := p.d.Dispatch(context.Background(), dmEnv("msg-fail-corr", "paid"), time.Now()); got != ResultFailed {
		t.Fatalf("dispatch = %v, want Failed", got)
	}
	out := buf.String()
	var line string
	for l := range strings.SplitSeq(out, "\n") {
		if strings.Contains(l, "dispatch_failed") {
			line = l
			break
		}
	}
	if line == "" {
		t.Fatalf("no dispatch_failed line:\n%s", out)
	}
	for _, want := range []string{"msg_id=msg-fail-corr", "sender_hash=", "reason=command_failed"} {
		if !strings.Contains(line, want) {
			t.Fatalf("dispatch_failed missing %q:\n%s", want, line)
		}
	}
	if strings.Contains(line, userJID) {
		t.Fatalf("dispatch_failed leaked the raw sender JID:\n%s", line)
	}
}

func TestDispatchUnknownCommandLogsLatency(t *testing.T) {
	var buf bytes.Buffer
	p := newPipeline(t)
	p.d.Logger = slog.New(slog.NewTextHandler(&buf, nil))
	if got := p.d.Dispatch(context.Background(), dmEnv("msg-lat-unknown", "nosuch"), time.Now()); got != ResultUnknownCommand {
		t.Fatalf("dispatch = %v, want ResultUnknownCommand", got)
	}
	count, outcome := countLatencyLogs(t, &buf)
	if count != 1 || outcome != "unknown" {
		t.Fatalf("command_latency count=%d outcome=%q, want 1/unknown:\n%s", count, outcome, buf.String())
	}
}
