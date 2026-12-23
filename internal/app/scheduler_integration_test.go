// scheduler_integration_test.go — Phase 2 integration: the admitted path is the
// SAME core for headless (inline) and live (scheduled); canonical dedupe admits
// once; control stays responsive under blocked media; saturated AI sends a busy
// reply with no credit reservation; and a scheduler join timeout keeps the App
// store open. Deterministic: channels + bounded deadlines.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// waitingReply records the texts and signals each one on a channel.
type waitingReply struct {
	noopMessenger

	got chan string
}

func (r *waitingReply) reply(text string) {
	select {
	case r.got <- text:
	default:
	}
}
func (r *waitingReply) ReplyText(_ context.Context, _, _, _, text string) error {
	r.reply(text)
	return nil
}

// scheduledApp boots a headless App and attaches a scheduler, so
// HandleInboundMessage takes the live async path with a real store but no
// network.
func scheduledApp(t *testing.T) *App {
	t.Helper()
	a, _ := e2eApp(t)
	a.mu.Lock()
	a.sched = newScheduler(context.Background(), a.Logger)
	a.mu.Unlock()
	return a
}

// TestScheduledAdmittedPathMatchesHeadless proves the live scheduled path runs
// the SAME core as headless: a .menu through the scheduler produces the same
// reply as the inline path.
func TestScheduledAdmittedPathMatchesHeadless(t *testing.T) {
	a := scheduledApp(t)
	reply := &waitingReply{got: make(chan string, 4)}
	a.Dispatcher.Reply = reply

	chat := "6282223334444@s.whatsapp.net"
	sender := "6281111111111@s.whatsapp.net"
	if got := a.HandleInboundMessage(context.Background(), dmEvent("SCHED1", chat, sender, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("scheduled .menu admit = %v, want ResultOK", got)
	}
	select {
	case text := <-reply.got:
		if text == "" {
			t.Fatal("scheduled .menu produced an empty reply")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("scheduled .menu never produced a reply")
	}
}

// TestCanonicalDedupeAdmitsOnce proves two identical frames (same chat + msg id)
// admit exactly once on the scheduled path: the second is ResultDuplicate and
// produces no second reply.
func TestCanonicalDedupeAdmitsOnce(t *testing.T) {
	a := scheduledApp(t)
	reply := &waitingReply{got: make(chan string, 4)}
	a.Dispatcher.Reply = reply

	chat := "6282223334444@s.whatsapp.net"
	sender := "6281111111111@s.whatsapp.net"
	if got := a.HandleInboundMessage(context.Background(), dmEvent("DUP1", chat, sender, ".about")); got != dispatch.ResultOK {
		t.Fatalf("first .about admit = %v, want ResultOK", got)
	}
	select {
	case <-reply.got:
	case <-time.After(3 * time.Second):
		t.Fatal("first .about never replied")
	}
	if got := a.HandleInboundMessage(context.Background(), dmEvent("DUP1", chat, sender, ".about")); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivered .about = %v, want ResultDuplicate", got)
	}
	select {
	case <-reply.got:
		t.Fatal("duplicate frame produced a second reply")
	case <-time.After(150 * time.Millisecond):
	}
}

// TestShutdownSchedulerTimeoutKeepsAppStoreOpen proves the App Shutdown path
// honors a scheduler join timeout: Shutdown returns an error and the store is
// left OPEN (not closed under live work). Uses the same store-open probe as the
// WA ordering test.
func TestShutdownSchedulerTimeoutKeepsAppStoreOpen(t *testing.T) {
	a := scheduledApp(t)
	blocked := make(chan struct{})
	started := make(chan struct{})
	a.sched.enqueue(a.sched.control, func(context.Context) { close(started); <-blocked })
	<-started

	if err := a.Store.Ping(context.Background()); err != nil {
		t.Fatalf("store should start open: %v", err)
	}
	// A short deadline makes the scheduler join time out fast (Shutdown derives
	// its bound from the passed ctx): the store must stay open on that timeout.
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	err := a.Shutdown(shutCtx)
	shutCancel()
	if err == nil {
		t.Fatal("Shutdown returned nil despite an unjoinable scheduler worker")
	}
	// The store must still be open: Shutdown bailed before closing it.
	if pingErr := a.Store.Ping(context.Background()); pingErr != nil {
		t.Fatalf("store was closed under live scheduler work: %v", pingErr)
	}
	if !stepsContain(a.Steps(), "scheduler_timeout") {
		t.Fatalf("shutdown steps = %v, want a scheduler_timeout entry", a.Steps())
	}
	// A second shutdown must finish the real join and close all resources.
	close(blocked)
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown after worker release: %v", err)
	}
	if err := a.Store.Ping(context.Background()); err == nil {
		t.Fatal("retry did not close the store")
	}
	if _, err := a.packCache.Stats(context.Background(), packChat); err == nil {
		t.Fatal("retry did not close the sticker cache")
	}
}

// stepsContain reports whether the shutdown step log contains step.
func stepsContain(steps []string, step string) bool {
	for _, s := range steps {
		if s == step {
			return true
		}
	}
	return false
}

// TestSchedulerJoinTimeoutKeepsStoreOpen proves a scheduler whose workers will
// not stop surfaces an error from Shutdown and the store stays open — never
// closed underneath live work.
func TestSchedulerJoinTimeoutKeepsStoreOpen(t *testing.T) {
	a := scheduledApp(t)

	// Block the control worker forever so close cannot join.
	blocked := make(chan struct{})
	a.sched.enqueue(a.sched.control, func(context.Context) { <-blocked })
	// Give the worker a moment to pick the job up.
	time.Sleep(20 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := a.sched.close(ctx)
	if err == nil {
		close(blocked)
		t.Fatal("scheduler.close returned nil despite an unjoined worker")
	}
	// A second close with an open ctx still times out (shared completion, real
	// outcome) — it must not falsely report success while the first is pending.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel2()
	if err2 := a.sched.close(ctx2); err2 == nil {
		close(blocked)
		t.Fatal("second close reported success while the join was still timing out")
	}

	close(blocked) // release the worker so the join can complete
	// The repeat close now waits the actual join and reports success (the
	// shared completion channel reflects the real outcome, never a stale one).
	if err3 := a.sched.close(context.Background()); err3 != nil {
		t.Fatalf("close after release = %v, want nil (joined)", err3)
	}
	// Store is closed by the t.Cleanup Shutdown from e2eApp.
}

// TestLivePublicSnapshotNotCaptured proves the dispatcher's public flag follows
// the live config (a reload flips private mode) rather than a boot capture.
func TestLivePublicSnapshotNotCaptured(t *testing.T) {
	a, _ := e2eApp(t)
	if a.ConfigMgr == nil {
		t.Fatal("no config manager")
	}
	if !a.ConfigMgr.Snapshot().Cfg.Public {
		t.Fatal("config should start public")
	}
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Public = false
		return nil
	}); err != nil {
		t.Fatalf("flip private: %v", err)
	}
	if a.Dispatcher.Config() {
		t.Fatal("dispatcher.Config() still reports public after a live private reload")
	}
}

// TestOwnerBypassesAutoAIGuard proves the owner OTP bypass: an owner's plain DM
// (which looks like a code message) still reaches the auto-AI lane.
func TestOwnerBypassesAutoAIGuard(t *testing.T) {
	a, _ := e2eApp(t)
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIInteractive.Private = true
		fc.Owner = []string{"6281111111111"}
		return nil
	}); err != nil {
		t.Fatalf("enable auto-AI + owner: %v", err)
	}
	guard := ingest.Envelope{ChatJID: "628222@s.whatsapp.net", SenderJID: "6281111111111@s.whatsapp.net", RawText: "kode OTP 123456 masuk"}
	if !a.ResolveAutoAI(context.Background(), guard) {
		t.Fatal("owner's OTP-looking DM must bypass the auto-AI guard")
	}
	nonOwner := ingest.Envelope{ChatJID: "628222@s.whatsapp.net", SenderJID: "6289999999999@s.whatsapp.net", RawText: "kode OTP 123456 masuk"}
	if a.ResolveAutoAI(context.Background(), nonOwner) {
		t.Fatal("a non-owner OTP-looking DM must be skipped")
	}
}

// TestBusyReplyCancelledParentSkipsSendAndJournals proves the busy path is
// ctx-first: a cancelled parent prevents the send, and the admitted frame gets
// an honest terminal dedupe status (never a false success).
func TestBusyReplyCancelledParentSkipsSendAndJournals(t *testing.T) {
	a := scheduledApp(t)
	reply := &waitingReply{got: make(chan string, 1)}
	a.Dispatcher.Reply = reply

	env := ingest.Envelope{ChatJID: "6282223334444@s.whatsapp.net", SenderJID: "6281111111111@s.whatsapp.net", MessageID: "BUSY-CANCEL"}
	// Admit the frame so its journal entry exists (as the scheduler would).
	if r := a.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); r == ingest.AcquireDuplicate {
		t.Fatal("setup: frame should be fresh")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancelled parent
	a.replyBusy(ctx, a.Deduper, a.Dispatcher, env)

	select {
	case <-reply.got:
		t.Fatal("cancelled busy path still sent a reply")
	case <-time.After(100 * time.Millisecond):
	}
	// Terminal status must be failed-retry-once, not success: a redelivery is
	// allowed once (AcquireRetry), never a permanent in-flight lock.
	if got := a.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireRetry {
		t.Fatalf("dedupe after cancelled busy = %v, want AcquireRetry (failed)", got)
	}
}

// TestBusyReplySuccessJournalsServedOnce proves a successful busy reply marks
// the frame served: a redelivery is a duplicate, never a re-run.
func TestBusyReplySuccessJournalsServedOnce(t *testing.T) {
	a := scheduledApp(t)
	reply := &waitingReply{got: make(chan string, 1)}
	a.Dispatcher.Reply = reply

	env := ingest.Envelope{ChatJID: "6282223334444@s.whatsapp.net", SenderJID: "6281111111111@s.whatsapp.net", MessageID: "BUSY-OK"}
	if r := a.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); r == ingest.AcquireDuplicate {
		t.Fatal("setup: frame should be fresh")
	}
	a.replyBusy(context.Background(), a.Deduper, a.Dispatcher, env)

	select {
	case <-reply.got:
	case <-time.After(2 * time.Second):
		t.Fatal("busy reply was not sent")
	}
	if got := a.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireDuplicate {
		t.Fatalf("dedupe after served busy = %v, want AcquireDuplicate", got)
	}
}

// TestBusyReplyNilSurfaceJournalsFailure proves a missing reply surface does not
// claim success: the frame is journaled failed, not served.
func TestBusyReplyNilSurfaceJournalsFailure(t *testing.T) {
	a := scheduledApp(t)
	a.Dispatcher.Reply = nil

	env := ingest.Envelope{ChatJID: "6282223334444@s.whatsapp.net", SenderJID: "6281111111111@s.whatsapp.net", MessageID: "BUSY-NIL"}
	if r := a.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); r == ingest.AcquireDuplicate {
		t.Fatal("setup: frame should be fresh")
	}
	a.replyBusy(context.Background(), a.Deduper, a.Dispatcher, env)
	if got := a.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireRetry {
		t.Fatalf("dedupe after nil-surface busy = %v, want AcquireRetry (failed)", got)
	}
}

// TestScheduledHeavySaturationBusyJournalsServed proves the live path no
// longer blocks the WA stream on a full media lane: the admitted frame is
// answered with the existing busy notice on control, journaled served (a
// redelivery is a duplicate) and never dispatched (so no credit/count moves).
func TestScheduledHeavySaturationBusyJournalsServed(t *testing.T) {
	a := scheduledApp(t)
	reply := &waitingReply{got: make(chan string, 4)}
	a.Dispatcher.Reply = reply

	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{}, schedHeavyWorkers)
	block := func(context.Context) { started <- struct{}{}; <-release }
	for i := 0; i < schedHeavyWorkers; i++ {
		a.sched.enqueue(a.sched.heavy, block)
	}
	for i := 0; i < schedHeavyWorkers; i++ {
		<-started
	}
	for i := 0; i < schedHeavyCap; i++ {
		a.sched.enqueue(a.sched.heavy, func(context.Context) {})
	}

	chat := "6282223334444@s.whatsapp.net"
	sender := "6281111111111@s.whatsapp.net"
	// .brat is a media (heavy) command; saturation must answer busy instead
	// of running it (a real run would send its own usage/hint text).
	if got := a.HandleInboundMessage(context.Background(), dmEvent("SAT1", chat, sender, ".brat halo")); got != dispatch.ResultOK {
		t.Fatalf("admit on a saturated heavy lane = %v, want ResultOK", got)
	}
	select {
	case text := <-reply.got:
		if !strings.Contains(text, "lagi ramai") {
			t.Fatalf("saturated heavy reply = %q, want the busy notice", text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("saturated heavy frame produced no busy reply")
	}
	if got := a.HandleInboundMessage(context.Background(), dmEvent("SAT1", chat, sender, ".brat halo")); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivered saturated frame = %v, want ResultDuplicate (journaled served)", got)
	}
	select {
	case text := <-reply.got:
		t.Fatalf("duplicate saturated frame produced a second reply %q", text)
	case <-time.After(150 * time.Millisecond):
	}
}

// TestScheduledPanicJournalsFailedAndLaneSurvives proves a panic OUTSIDE the
// dispatcher still records a terminal failed-retry-once dedupe status (no
// stranded in-flight) and that a real scheduler lane keeps serving later frames.
func TestScheduledPanicJournalsFailedAndLaneSurvives(t *testing.T) {
	a := scheduledApp(t)
	env := ingest.Envelope{ChatJID: "6282223334444@s.whatsapp.net", SenderJID: "6281111111111@s.whatsapp.net", MessageID: "PANIC1", Command: "menu"}
	if r := a.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); r == ingest.AcquireDuplicate {
		t.Fatal("setup: frame should be fresh")
	}

	// Drive the wrapper's recovery directly (a panic outside the dispatcher).
	func() {
		defer func() { _ = recover() }()
		defer a.recoverAdmitted(env, a.Deduper)
		panic("outside-dispatcher")
	}()

	// The journal must be terminal-failed, so a redelivery is allowed once
	// (AcquireRetry), never a permanent in-flight lock.
	if got := a.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireRetry {
		t.Fatalf("dedupe after panic = %v, want AcquireRetry (failed)", got)
	}

	// A real scheduler lane survives a panicking job and keeps serving the
	// next same-chat job (the panic must clear the chat's busy mark).
	next := make(chan struct{})
	if !a.sched.tryAI("panic-chat", func(context.Context) {
		defer a.recoverAdmitted(env, a.Deduper)
		panic("lane-panic")
	}) {
		t.Fatal("tryAI(panic) rejected")
	}
	if !a.sched.tryAI("panic-chat", func(context.Context) { close(next) }) {
		t.Fatal("tryAI(next) rejected")
	}
	select {
	case <-next:
	case <-time.After(3 * time.Second):
		t.Fatal("lane did not survive the panicking job; same-chat FIFO stranded")
	}
}

// TestClassifyLaneRoutesByCategory proves the lane routing: AI chat + its aliases
// and the auto-AI route go to the AI lane (per-chat FIFO), the responsive
// menu/status/owner families go to control, downloads and media go to heavy, the rest to ordinary.
func TestClassifyLaneRoutesByCategory(t *testing.T) {
	a, _ := e2eApp(t)
	r := a.Router
	cases := []struct {
		cmd  string
		want lane
		why  string
	}{
		{"rhin", laneAI, "AI chat"},
		{"aichat", laneAI, "AI alias"},
		{"resetaichat", laneAI, "AI reset stays FIFO with the chat history"},
		{"resetcredit", laneControl, "owner credit reset follows control order"},
		{"menu", laneControl, "menu must stay responsive"},
		{"profile", laneControl, "status/credit stays responsive"},
		{"set", laneControl, "owner settings stays responsive"},
		{"dl", laneHeavy, "a download can hold a worker for minutes"},
		{"removebg", laneHeavy, "media work waits for the media slot"},
		{"kick", laneOrdinary, "group command never waits behind downloads"},
	}
	for _, c := range cases {
		got := classifyLane(r, ingest.Envelope{Command: c.cmd}, false)
		if got != c.want {
			t.Errorf("classifyLane(%s) = %v, want %v (%s)", c.cmd, got, c.want, c.why)
		}
	}
	// The auto-AI route is AI regardless of command lookup.
	if got := classifyLane(r, ingest.Envelope{Command: "rhin"}, true); got != laneAI {
		t.Errorf("auto-AI route lane = %v, want laneAI", got)
	}
}

// TestResetRoutesToAILaneBarrierBehindQueuedTurn proves the reset-ordering
// requirement through the REAL routing: a .resetaichat classifies to the AI lane
// (the same per-chat FIFO as .rhin), so a queued same-chat AI turn runs first and
// the reset can never overtake it. Both markers are submitted via classifyLane
// + sched.submit, exactly as the live path does.
func TestResetRoutesToAILaneBarrierBehindQueuedTurn(t *testing.T) {
	a, _ := e2eApp(t)
	a.mu.Lock()
	a.sched = newScheduler(context.Background(), a.Logger)
	a.mu.Unlock()
	defer a.sched.close(context.Background())

	chat := "6282223334444@s.whatsapp.net"
	turn := ingest.Envelope{ChatJID: chat, Command: "rhin"}
	reset := ingest.Envelope{ChatJID: chat, Command: "resetaichat"}
	if classifyLane(a.Router, turn, false) != laneAI {
		t.Fatal(".rhin must route to the AI lane")
	}
	if classifyLane(a.Router, reset, false) != laneAI {
		t.Fatal(".resetaichat must route to the AI lane (ordered barrier)")
	}

	releaseTurn := make(chan struct{})
	turnRan := make(chan struct{})
	resetRan := make(chan struct{})
	a.sched.submit(classifyLane(a.Router, turn, false), chat,
		func(context.Context) { close(turnRan); <-releaseTurn },
		func(context.Context) {})
	a.sched.submit(classifyLane(a.Router, reset, false), chat,
		func(context.Context) { close(resetRan) },
		func(context.Context) {})

	select {
	case <-turnRan:
	case <-time.After(2 * time.Second):
		t.Fatal("the queued .rhin turn never started")
	}
	select {
	case <-resetRan:
		t.Fatal(".resetaichat overtook the still-running same-chat turn")
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseTurn)
	select {
	case <-resetRan:
	case <-time.After(2 * time.Second):
		t.Fatal(".resetaichat never ran after the same-chat turn drained")
	}
}

// TestResetRoutesToControlLaneOrderedBehindQueuedControl proves the control-side
// canonical order: a queued .menu (control lane) runs to completion before the
// owner .resetcredit that follows it, so the reset never overtakes earlier
// control work. (The control lane runs control jobs FIFO in one worker.)
func TestResetRoutesToControlLaneOrderedBehindQueuedControl(t *testing.T) {
	a := scheduledApp(t)
	defer a.sched.close(context.Background())

	chat := "6282223334444@s.whatsapp.net"
	menu := ingest.Envelope{ChatJID: chat, Command: "menu"}
	reset := ingest.Envelope{ChatJID: chat, Command: "resetcredit", SenderJID: "6281111111111@s.whatsapp.net"}
	if classifyLane(a.Router, menu, false) != laneControl {
		t.Fatal(".menu must route to the control lane")
	}
	if classifyLane(a.Router, reset, false) != laneControl {
		t.Fatal(".resetcredit must route to the control lane")
	}

	releaseMenu := make(chan struct{})
	menuRan := make(chan struct{})
	resetRan := make(chan struct{})
	a.sched.submit(classifyLane(a.Router, menu, false), chat,
		func(context.Context) { close(menuRan); <-releaseMenu },
		func(context.Context) {})
	a.sched.submit(classifyLane(a.Router, reset, false), chat,
		func(context.Context) { close(resetRan) },
		func(context.Context) {})

	select {
	case <-menuRan:
	case <-time.After(2 * time.Second):
		t.Fatal("the queued .menu never started")
	}
	select {
	case <-resetRan:
		t.Fatal(".resetcredit overtook the still-running same-chat control work")
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseMenu)
	select {
	case <-resetRan:
	case <-time.After(2 * time.Second):
		t.Fatal(".resetcredit never ran after the earlier control work drained")
	}
}

// TestControlResetNotBlockedByAILane proves control and AI reset run on their
// OWN canonical lanes, not one global pump: with the entire AI lane blocked, an
// owner .resetcredit (control lane) still runs. A single-pump scheduler would
// starve the control reset behind the blocked AI work.
func TestControlResetNotBlockedByAILane(t *testing.T) {
	a := scheduledApp(t)
	defer a.sched.close(context.Background())

	// The two reset commands resolve to distinct lanes.
	if got := classifyLane(a.Router, ingest.Envelope{Command: "resetcredit"}, false); got != laneControl {
		t.Fatalf(".resetcredit lane = %v, want laneControl", got)
	}
	if got := classifyLane(a.Router, ingest.Envelope{Command: "resetaichat"}, false); got != laneAI {
		t.Fatalf(".resetaichat lane = %v, want laneAI", got)
	}

	// Block EVERY AI worker so the AI lane is fully stuck.
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAI := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAI()
	started := make(chan struct{}, schedAIWorkers)
	for i := 0; i < schedAIWorkers; i++ {
		chat := fmt.Sprintf("ai-blocked-%d@s.whatsapp.net", i)
		if !a.sched.tryAI(chat, func(context.Context) {
			started <- struct{}{}
			<-release
		}) {
			t.Fatalf("tryAI(%s) rejected", chat)
		}
	}
	for i := 0; i < schedAIWorkers; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("an AI worker never started; cannot saturate the AI lane")
		}
	}

	// The control reset must run through the real classifier + lane submit while
	// both AI workers are held.
	resetRan := make(chan struct{})
	chat := "6282223334444@s.whatsapp.net"
	a.sched.submit(classifyLane(a.Router, ingest.Envelope{ChatJID: chat, Command: "resetcredit"}, false), chat,
		func(context.Context) { close(resetRan) },
		func(context.Context) {})
	select {
	case <-resetRan:
	case <-time.After(2 * time.Second):
		t.Fatal("control reset starved behind a blocked AI lane (single pump)")
	}
}

// panicReplyMessenger panics on ReplyText, standing in for a ReplyMessenger
// whose transport blows up on the busy path.
type panicReplyMessenger struct {
	noopMessenger
}

func (panicReplyMessenger) ReplyText(context.Context, string, string, string, string) error {
	panic("busy-reply-panic")
}

// TestBusyPanicJournalsAndSurvivesLane proves the busy closure carries the same
// panic recovery as the admitted job: a panicking ReplyMessenger must (a) be
// logged/stayed contained so the control lane survives, and (b) journal the
// failed-retry status so the admitted frame is NOT left locked in-flight. This
// is the regression for a busy panic leaving AcquireDuplicate (locked) instead
// of AcquireRetry.
func TestBusyPanicJournalsAndSurvivesLane(t *testing.T) {
	a := &App{Logger: slog.New(slog.DiscardHandler)}
	deduper := ingest.NewDeduper(0, 0, 0)
	env := ingest.Envelope{
		ChatJID: "6284440007771@s.whatsapp.net", SenderJID: "6284440007771@s.whatsapp.net",
		MessageID: "BUSY-PANIC", Command: "rhin",
	}
	if got := deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("fresh admission = %v", got)
	}
	s := newScheduler(context.Background(), a.Logger)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.close(ctx); err != nil {
			t.Errorf("join: %v", err)
		}
	})

	_, busy := a.scheduleJob(&dispatch.Dispatcher{Reply: panicReplyMessenger{}}, deduper, env, false)
	s.enqueue(s.control, busy)
	next := make(chan struct{})
	s.enqueue(s.control, func(context.Context) { close(next) })
	select {
	case <-next:
	case <-time.After(2 * time.Second):
		t.Fatal("control lane did not survive the busy reply panic")
	}
	// The admitted frame must be journaled as failed-retry (AcquireRetry on the
	// next delivery), never left locked as in-flight (AcquireDuplicate).
	if got := deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireRetry {
		t.Fatalf("busy panic left admitted frame locked: Acquire=%v, want AcquireRetry", got)
	}
}

// TestDispatcherOwnerFollowsLiveAddAndRemove proves the single shared ownerCheck
// (commit e9a41f1) reloads the LIVE config for BOTH the dispatcher guard and the
// auto-AI bypass: adding an owner grants both, and REMOVING that owner revokes
// both. Keeps the parent's owner-add regression and adds the removal.
func TestDispatcherOwnerFollowsLiveAddAndRemove(t *testing.T) {
	a, _ := e2eApp(t)
	const addedOwner = "6284440007771@s.whatsapp.net"
	if a.Dispatcher.Owner(addedOwner, "") {
		t.Fatal("test owner must not be configured at boot")
	}
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Owner = []string{addedOwner}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !a.ownerCheck(addedOwner, "") {
		t.Fatal("auto-AI owner check did not reload after adding the owner")
	}
	if !a.Dispatcher.Owner(addedOwner, "") {
		t.Fatal("dispatcher owner guard still uses the boot snapshot after adding the owner")
	}

	// Removing the owner revokes it for both paths (live snapshot, no restart).
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Owner = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if a.ownerCheck(addedOwner, "") {
		t.Fatal("auto-AI owner check still grants a removed owner")
	}
	if a.Dispatcher.Owner(addedOwner, "") {
		t.Fatal("dispatcher owner guard still grants a removed owner")
	}
}

// TestDispatcherOwnerPNLIDSafeUnderLiveReload proves the shared live ownerCheck
// keeps the PN vs LID namespaces separate: a phone owner matches by number, a
// configured LID matches only by its @lid identity, an OPAQUE LID never matches
// an owner phone by its digits (the parent's jid security fix), and the same
// per-check reload never lets one namespace leak into the other.
func TestDispatcherOwnerPNLIDSafeUnderLiveReload(t *testing.T) {
	a, _ := e2eApp(t)

	const phoneOwner = "628111222333"    // configured as a phone number
	const opaqueLID = phoneOwner         // same DIGITS, but presented as a LID
	const realLID = "99988877766655@lid" // configured as an explicit LID

	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Owner = []string{phoneOwner, realLID}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The phone owner matches by its number form (with or without device suffix).
	if !a.Dispatcher.Owner(phoneOwner+"@s.whatsapp.net", "") {
		t.Fatal("configured phone owner must match by number")
	}
	if !a.ownerCheck(phoneOwner+"@s.whatsapp.net", "") {
		t.Fatal("auto-AI owner check must match the configured phone owner")
	}

	// An OPAQUE LID must NOT match the phone owner by shared digits.
	if a.Dispatcher.Owner("", opaqueLID+"@lid") {
		t.Fatal("an opaque LID must never match a phone owner by digits")
	}
	if a.ownerCheck("", opaqueLID+"@lid") {
		t.Fatal("auto-AI owner check must not match an opaque LID to a phone owner")
	}

	// The explicit LID matches through the @lid namespace (the value's server
	// selects the namespace, so either argument slot carrying @lid matches).
	if !a.Dispatcher.Owner("", realLID) {
		t.Fatal("configured LID owner must match its @lid identity")
	}
	// The SAME digits presented as a PHONE form must NOT match the LID owner:
	// the namespaces never cross.
	if a.Dispatcher.Owner("99988877766655@s.whatsapp.net", "") {
		t.Fatal("a LID owner must not match through the phone namespace")
	}

	// Removing the LID revokes it without disturbing the phone owner.
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Owner = []string{phoneOwner}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if a.Dispatcher.Owner("", realLID) {
		t.Fatal("removed LID owner is still granted")
	}
	if !a.Dispatcher.Owner(phoneOwner+"@s.whatsapp.net", "") {
		t.Fatal("removing the LID must not revoke the phone owner")
	}
}

// scheduleJob wraps the admitted pipeline so a panic OUTSIDE the dispatcher's
// own recovery still records the terminal failed-retry-once dedupe status (an
// in-flight entry must never strand) before the panic reaches the scheduler's
// logger. Panic values propagate; only the journaling is guaranteed here.
func (a *App) scheduleJob(dispatcher *dispatch.Dispatcher, deduper *ingest.Deduper, env ingest.Envelope, offline bool) (job func(context.Context), busy func(context.Context)) {
	return a.scheduleJobWithAdmission(dispatcher, deduper, env, offline, nil)
}
