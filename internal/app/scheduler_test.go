// scheduler_test.go — Phase 2 inbound scheduler: fixed bounded lanes, per-chat
// AI FIFO, control responsiveness under blocked media, saturated-AI busy reply
// without a credit reservation, cancellation-aware admission, and a join that
// keeps the store open on timeout. Deterministic: channels + bounded deadlines,
// no sleeps for ordering.
package app

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ── scheduler unit tests (no App/DB) ───────────────────────────────────────

// TestSchedulerControlRunsWhileOrdinarySaturated proves the control lane keeps
// running while EVERY ordinary (media) worker is blocked — the core reason the
// lanes exist.
func TestSchedulerControlRunsWhileOrdinarySaturated(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())

	ordinaryStarted := make(chan struct{}, schedOrdinaryWorkers)
	release := make(chan struct{})
	for i := 0; i < schedOrdinaryWorkers; i++ {
		s.enqueue(s.ordinary, func(context.Context) {
			ordinaryStarted <- struct{}{}
			<-release // block every ordinary worker
		})
	}
	for i := 0; i < schedOrdinaryWorkers; i++ {
		select {
		case <-ordinaryStarted:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatalf("only %d of %d ordinary workers started", i, schedOrdinaryWorkers)
		}
	}

	control := make(chan struct{})
	s.enqueue(s.control, func(context.Context) { close(control) })
	select {
	case <-control:
	case <-time.After(2 * time.Second):
		t.Fatal("control lane blocked while ordinary media workers were saturated")
	}
	close(release)
}

// TestSchedulerOrdinaryWorkersOverlap proves the ordinary (media) pool runs two
// jobs at once: one slow ffmpeg/provider call no longer serializes every later
// media command. The pool stays bounded at schedOrdinaryWorkers.
func TestSchedulerOrdinaryWorkersOverlap(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())

	started := make(chan int, schedOrdinaryWorkers)
	release := make(chan struct{})
	for i := 0; i < schedOrdinaryWorkers; i++ {
		i := i
		s.enqueue(s.ordinary, func(context.Context) {
			started <- i
			<-release
		})
	}
	for i := 0; i < schedOrdinaryWorkers; i++ {
		select {
		case <-started: // every worker picked up a job concurrently
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatalf("only %d of %d ordinary jobs ran concurrently", i, schedOrdinaryWorkers)
		}
	}
	close(release)
}

// TestSchedulerJobTimeoutFreesWorker proves a control/ordinary job that ignores
// completion is cancelled at jobTimeout and its worker serves later work. Both
// ordinary workers are held, so the queued job can only run once a timeout frees
// one.
func TestSchedulerJobTimeoutFreesWorker(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())
	s.jobTimeout = 50 * time.Millisecond

	started := make(chan struct{}, schedOrdinaryWorkers)
	hung := func(ctx context.Context) {
		started <- struct{}{}
		<-ctx.Done() // a cooperative hung job returns on the lane deadline
	}
	for i := 0; i < schedOrdinaryWorkers; i++ {
		s.enqueue(s.ordinary, hung)
	}
	for i := 0; i < schedOrdinaryWorkers; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("ordinary workers never started the hung jobs")
		}
	}

	next := make(chan struct{})
	s.enqueue(s.ordinary, func(context.Context) { close(next) })
	select {
	case <-next:
	case <-time.After(2 * time.Second):
		t.Fatal("timed-out ordinary jobs kept their workers; queued job never ran")
	}
}

// TestSchedulerDefaultJobsHaveNoAddedDeadline proves production adds no job
// deadline: a default scheduler passes a deadline-free context to control and
// ordinary jobs, so long downloader/video jobs keep their own bounds.
func TestSchedulerDefaultJobsHaveNoAddedDeadline(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())
	if s.jobTimeout != 0 {
		t.Fatalf("production jobTimeout = %v, want 0 (no added cap)", s.jobTimeout)
	}

	check := func(ctx context.Context, name string) {
		if _, ok := ctx.Deadline(); ok {
			t.Errorf("%s job got an added deadline; production must add no cap", name)
		}
	}
	control := make(chan struct{})
	s.enqueue(s.control, func(ctx context.Context) { check(ctx, "control"); close(control) })
	select {
	case <-control:
	case <-time.After(2 * time.Second):
		t.Fatal("control job never ran")
	}
	ordinary := make(chan struct{})
	s.enqueue(s.ordinary, func(ctx context.Context) { check(ctx, "ordinary"); close(ordinary) })
	select {
	case <-ordinary:
	case <-time.After(2 * time.Second):
		t.Fatal("ordinary job never ran")
	}
}

// TestSchedulerAIJobsNotTimed proves even an injected control/ordinary cap does
// not apply to AI turns: an AI job outliving jobTimeout still finishes, keeping
// the existing provider turn semantics.
func TestSchedulerAIJobsNotTimed(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())
	s.jobTimeout = 20 * time.Millisecond

	done := make(chan struct{})
	if !s.tryAI("chatTimed", func(context.Context) {
		time.Sleep(100 * time.Millisecond)
		close(done)
	}) {
		t.Fatal("tryAI rejected")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("AI job was cut by the control/ordinary lane timeout")
	}
}
func TestSchedulerSameChatAIFIFO(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())

	var mu sync.Mutex
	var order []int
	done := make(chan struct{})
	for i := 0; i < 5; i++ {
		i := i
		if !s.tryAI("chatA", func(context.Context) {
			mu.Lock()
			order = append(order, i)
			mu.Unlock()
		}) {
			t.Fatalf("tryAI(%d) rejected on an empty lane", i)
		}
	}
	go func() {
		for {
			mu.Lock()
			n := len(order)
			mu.Unlock()
			if n == 5 {
				close(done)
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("same-chat AI did not run: order=%v", order)
	}
	mu.Lock()
	defer mu.Unlock()
	for i, v := range order {
		if v != i {
			t.Fatalf("same-chat FIFO order[%d]=%d, want %d", i, v, i)
		}
	}
}

// TestSchedulerSecondChatProgressesWhileFirstBusy proves a second chat's AI job
// runs while the first chat is blocked: per-chat FIFO must not serialize chats.
func TestSchedulerSecondChatProgressesWhileFirstBusy(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())

	aStarted := make(chan struct{})
	releaseA := make(chan struct{})
	if !s.tryAI("chatA", func(context.Context) {
		close(aStarted)
		<-releaseA // chat A's turn is slow
	}) {
		t.Fatal("tryAI(chatA) rejected")
	}
	<-aStarted

	bRan := make(chan struct{})
	if !s.tryAI("chatB", func(context.Context) { close(bRan) }) {
		t.Fatal("tryAI(chatB) rejected")
	}
	select {
	case <-bRan:
	case <-time.After(2 * time.Second):
		t.Fatal("chat B did not progress while chat A was busy (per-chat FIFO serialized chats)")
	}
	close(releaseA)
}

// TestSchedulerSaturatedAIReportsBusyNoReserve proves that when the AI lane is
// at its total bound, submit falls back to the busy callback on the control
// lane (no AI job enqueued). The busy callback here stands in for the
// no-reservation notice.
func TestSchedulerSaturatedAIReportsBusyNoReserve(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())

	// Occupy the AI lane to its total cap with chatA jobs, blocking execution
	// by holding the takeAI lock is unnecessary: fill aiQueued directly.
	s.mu.Lock()
	s.aiQueued = schedAILimit
	s.mu.Unlock()

	busy := make(chan struct{})
	s.submit(laneAI, "chatX",
		func(context.Context) { t.Error("AI job ran while saturated") },
		func(context.Context) { close(busy) })
	select {
	case <-busy:
	case <-time.After(2 * time.Second):
		t.Fatal("saturated AI did not fall back to the busy control path")
	}
}

// TestSchedulerSaturatedOrdinaryServesBusyWithoutBlocking pins the live-path
// fix: with both ordinary workers held and the queue at capacity, submit must
// return at once and run the busy fallback on the control lane, instead of
// blocking the serial whatsmeow stream (the old backpressure).
func TestSchedulerSaturatedOrdinaryServesBusyWithoutBlocking(t *testing.T) {
	s := newScheduler(context.Background(), slog.New(slog.DiscardHandler))
	release := make(chan struct{})
	defer func() {
		close(release)
		if err := s.close(context.Background()); err != nil {
			t.Fatalf("join: %v", err)
		}
	}()

	started := make(chan struct{}, schedOrdinaryWorkers)
	block := func(context.Context) { started <- struct{}{}; <-release }
	for i := 0; i < schedOrdinaryWorkers; i++ {
		s.enqueue(s.ordinary, block)
	}
	for i := 0; i < schedOrdinaryWorkers; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("an ordinary worker never started; cannot saturate the lane")
		}
	}
	for i := 0; i < schedOrdinaryCap; i++ {
		s.enqueue(s.ordinary, func(context.Context) {})
	}

	jobRan := make(chan struct{}, 1)
	busyRan := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.submit(laneOrdinary, "chat",
			func(context.Context) { jobRan <- struct{}{} },
			func(context.Context) { busyRan <- struct{}{} })
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("submit blocked the WA pump on a saturated ordinary lane")
	}
	select {
	case <-busyRan:
	case <-time.After(2 * time.Second):
		t.Fatal("saturated ordinary lane did not fall back to the busy control path")
	}
	select {
	case <-jobRan:
		t.Fatal("a job rejected by a full ordinary lane still ran")
	default:
	}
}

// TestSchedulerOrdinaryNilBusyKeepsBackpressure pins the defensive half: a
// submit without a busy fallback (no live caller passes nil now) keeps the
// bounded backpressure instead of dropping the frame, so its dedupe entry is
// never stranded without a journal.
func TestSchedulerOrdinaryNilBusyKeepsBackpressure(t *testing.T) {
	s := newScheduler(context.Background(), slog.New(slog.DiscardHandler))
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer func() {
		unblock()
		if err := s.close(context.Background()); err != nil {
			t.Fatalf("join: %v", err)
		}
	}()

	started := make(chan struct{}, schedOrdinaryWorkers)
	block := func(context.Context) { started <- struct{}{}; <-release }
	for i := 0; i < schedOrdinaryWorkers; i++ {
		s.enqueue(s.ordinary, block)
	}
	for i := 0; i < schedOrdinaryWorkers; i++ {
		<-started
	}
	for i := 0; i < schedOrdinaryCap; i++ {
		s.enqueue(s.ordinary, func(context.Context) {})
	}

	ran := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.submit(laneOrdinary, "chat", func(context.Context) { ran <- struct{}{} }, nil)
	}()
	select {
	case <-done:
		t.Fatal("nil-busy submit did not backpressure a full ordinary lane")
	case <-time.After(100 * time.Millisecond):
	}
	unblock()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("backpressured submit never admitted after the lane drained")
	}
	select {
	case <-ran:
	case <-time.After(2 * time.Second):
		t.Fatal("admitted job never ran")
	}
}

// TestSchedulerSubmitAfterCloseIsDropped proves no admission after close and no
// queued work runs: submit is a no-op once the scheduler is stopped.
func TestSchedulerSubmitAfterCloseIsDropped(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	if err := s.close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}

	ran := make(chan struct{}, 1)
	s.enqueue(s.control, func(context.Context) { ran <- struct{}{} })
	s.enqueue(s.ordinary, func(context.Context) { ran <- struct{}{} })
	if s.tryAI("chat", func(context.Context) { ran <- struct{}{} }) {
		t.Fatal("tryAI admitted work after close")
	}
	if s.try(s.ordinary, func(context.Context) { ran <- struct{}{} }) {
		t.Fatal("tryOrdinary admitted work after close")
	}
	select {
	case <-ran:
		t.Fatal("a job ran after close")
	case <-time.After(100 * time.Millisecond):
	}
}

// TestSchedulerDoubleCloseSharesOutcome proves a second close after a healthy
// join reports success (the completion channel is shared, one join).
func TestSchedulerDoubleCloseSharesOutcome(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	if err := s.close(context.Background()); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := s.close(context.Background()); err != nil {
		t.Fatalf("second close after a completed join: %v", err)
	}
}

// TestSchedulerPanicDoesNotStrandChat proves a panicking AI job still clears the
// chat's busy mark and lets the next same-chat job run (panic-safe completion).
func TestSchedulerPanicDoesNotStrandChat(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())

	next := make(chan struct{})
	if !s.tryAI("chatP", func(context.Context) { panic("boom") }) {
		t.Fatal("tryAI(panic) rejected")
	}
	if !s.tryAI("chatP", func(context.Context) { close(next) }) {
		t.Fatal("tryAI(next) rejected")
	}
	select {
	case <-next:
	case <-time.After(3 * time.Second):
		t.Fatal("a panicking AI job stranded its chat's FIFO")
	}
}

// TestSchedulerResetWaitsQueuedChatWork proves a reset (also an AI-lane job in
// the same chat) cannot overtake earlier same-chat AI work: FIFO ordering is the
// barrier, so the reset job runs only after the turn before it.
func TestSchedulerResetWaitsQueuedChatWork(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())

	releaseTurn := make(chan struct{})
	turnDone := make(chan struct{})
	if !s.tryAI("chatR", func(context.Context) {
		<-releaseTurn
		close(turnDone)
	}) {
		t.Fatal("tryAI(turn) rejected")
	}
	resetRan := make(chan struct{})
	if !s.tryAI("chatR", func(context.Context) { close(resetRan) }) {
		t.Fatal("tryAI(reset) rejected")
	}

	// The reset must NOT run while the earlier turn is still in flight.
	select {
	case <-resetRan:
		t.Fatal("reset overtook the still-running same-chat AI turn")
	case <-time.After(100 * time.Millisecond):
	}

	close(releaseTurn)
	select {
	case <-turnDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the blocked AI turn never finished")
	}
	select {
	case <-resetRan:
	case <-time.After(2 * time.Second):
		t.Fatal("reset never ran after the earlier same-chat work drained")
	}
}

// TestSchedulerQueuedJobsNeverRunAfterCancel proves the gate: with a worker
// blocked, other jobs queued behind and then the context cancelled, releasing
// the running worker must NOT start any queued job.
func TestSchedulerQueuedJobsNeverRunAfterCancel(t *testing.T) {
	s := newScheduler(context.Background(), nil)

	running := make(chan struct{})
	release := make(chan struct{})
	s.enqueue(s.control, func(context.Context) {
		close(running)
		<-release // hold the single control worker
	})
	<-running

	var ranMu sync.Mutex
	ran := 0
	for i := 0; i < 5; i++ {
		s.enqueue(s.control, func(context.Context) {
			ranMu.Lock()
			ran++
			ranMu.Unlock()
		})
	}
	// Cancel WITHOUT waiting (cancel is what the gate checks), then let the
	// running worker finish and only then join.
	s.cancel()
	close(release)
	if err := s.close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	ranMu.Lock()
	defer ranMu.Unlock()
	if ran != 0 {
		t.Fatalf("%d queued jobs ran after cancel; want 0", ran)
	}
}

// TestSchedulerPanicIsLoggedAndLaneSurvives proves a panicking job is recovered
// (logged) and the lane worker keeps serving later work.
func TestSchedulerPanicIsLoggedAndLaneSurvives(t *testing.T) {
	var buf lockedBuffer
	s := newScheduler(context.Background(), slog.New(slog.NewTextHandler(&buf, nil)))
	defer s.close(context.Background())

	s.enqueue(s.control, func(context.Context) { panic("kaboom") })
	next := make(chan struct{})
	s.enqueue(s.control, func(context.Context) { close(next) })
	select {
	case <-next:
	case <-time.After(2 * time.Second):
		t.Fatal("lane worker did not survive a panicking job")
	}
	if !strings.Contains(buf.String(), "scheduler_job_panic") {
		t.Fatalf("panic was not logged; log = %q", buf.String())
	}
}

// TestSchedulerCancelDropsEveryQueuedJob proves the cancellation accounting:
// with all five lane workers blocked, nine queued jobs (3 control + 2 ordinary +
// 4 AI) are ALL counted as dropped and released on join, and NONE runs. This is
// the regression for countDrop only counting the one job a worker happened to
// select after ctxDone.
func TestSchedulerCancelDropsEveryQueuedJob(t *testing.T) {
	s := newScheduler(context.Background(), slog.New(slog.DiscardHandler))
	started := make(chan struct{}, 1+schedOrdinaryWorkers+schedAIWorkers)
	release := make(chan struct{})
	block := func(context.Context) { started <- struct{}{}; <-release }
	s.enqueue(s.control, block)
	for i := 0; i < schedOrdinaryWorkers; i++ {
		s.enqueue(s.ordinary, block)
	}
	if !s.tryAI("recovery-a", block) || !s.tryAI("recovery-b", block) {
		t.Fatal("initial AI jobs rejected")
	}
	for i := 0; i < 1+schedOrdinaryWorkers+schedAIWorkers; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			s.cancel()
			close(release)
			t.Fatal("all five workers must be occupied before queueing")
		}
	}

	var ran atomic.Int32
	queued := func(context.Context) { ran.Add(1) }
	for i := 0; i < 3; i++ {
		s.enqueue(s.control, queued)
	}
	for i := 0; i < 2; i++ {
		s.enqueue(s.ordinary, queued)
	}
	for i := 0; i < 4; i++ {
		if !s.tryAI("recovery-a", queued) {
			t.Fatal("queued AI job rejected before cancellation")
		}
	}

	s.cancel()
	close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.close(ctx); err != nil {
		t.Fatalf("join: %v", err)
	}
	if got := ran.Load(); got != 0 {
		t.Errorf("%d queued jobs executed after cancel", got)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dropped != 9 {
		t.Errorf("drop count=%d, want all nine queued jobs", s.dropped)
	}
	if left := len(s.control) + len(s.ordinary) + s.aiQueued; left != 0 {
		t.Errorf("joined scheduler still retains %d queued jobs", left)
	}
}

// TestSchedulerNoPostCancelInvocation pins the ctx-order hazard directly: with a
// queued job already waiting in each lane, cancelling while a worker is about to
// select must never invoke the queued callback. The worker checks ctx BEFORE
// popping and BEFORE running, so a select that returns the job while ctx.Done()
// is also ready still cannot execute it. Deterministic: cancel happens before
// the blocked workers are released, and join proves the final state.
func TestSchedulerNoPostCancelInvocation(t *testing.T) {
	var ran atomic.Int32
	queued := func(context.Context) { ran.Add(1) }

	// (a) single control worker blocked; one control job queued behind it.
	sControl := newScheduler(context.Background(), slog.New(slog.DiscardHandler))
	releaseC := make(chan struct{})
	startedC := make(chan struct{})
	sControl.enqueue(sControl.control, func(context.Context) { close(startedC); <-releaseC })
	<-startedC
	sControl.enqueue(sControl.control, queued) // queued, not yet started
	sControl.cancel()
	close(releaseC)
	if err := sControl.close(context.Background()); err != nil {
		t.Fatalf("control join: %v", err)
	}

	// (b) both AI workers blocked; queued AI jobs behind them on two chats.
	sAI := newScheduler(context.Background(), slog.New(slog.DiscardHandler))
	releaseAI := make(chan struct{})
	startedAI := make(chan struct{}, 2)
	block := func(context.Context) { startedAI <- struct{}{}; <-releaseAI }
	if !sAI.tryAI("no-post-a", block) || !sAI.tryAI("no-post-b", block) {
		t.Fatal("AI block jobs rejected")
	}
	for i := 0; i < 2; i++ {
		<-startedAI
	}
	if !sAI.tryAI("no-post-a", queued) {
		t.Fatal("queued AI job rejected")
	}
	if !sAI.tryAI("no-post-b", queued) {
		t.Fatal("queued AI job rejected")
	}
	sAI.cancel()
	close(releaseAI)
	if err := sAI.close(context.Background()); err != nil {
		t.Fatalf("AI join: %v", err)
	}

	if got := ran.Load(); got != 0 {
		t.Fatalf("%d queued jobs invoked after cancel; want 0 (ctx must gate before execution)", got)
	}
}

// TestSchedulerConcurrentSubmitCancelDoesNotStrand proves a submit racing cancel
// never strands a closure or blocks the join: every accepted callback is either
// run before cancel or counted as dropped, and the join completes.
func TestSchedulerConcurrentSubmitCancelDoesNotStrand(t *testing.T) {
	s := newScheduler(context.Background(), slog.New(slog.DiscardHandler))
	var submitted atomic.Int32
	var ran atomic.Int32
	job := func(context.Context) { ran.Add(1) }

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				s.enqueue(s.control, job)
				s.enqueue(s.ordinary, job)
				s.tryAI("race", job)
				submitted.Add(3)
			}
		}()
	}
	// Cancel while the submitters are still hammering the lanes.
	time.Sleep(2 * time.Millisecond)
	s.cancel()
	wg.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.close(ctx); err != nil {
		t.Fatalf("join after racing submit/cancel: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if left := len(s.control) + len(s.ordinary) + s.aiQueued; left != 0 {
		t.Fatalf("join left %d callbacks stranded after racing cancel", left)
	}
	// Every callback that ran was accepted; nothing is unaccounted for. (A job
	// may be rejected after cancel, so ran+dropped need not equal submitted.)
	if ran.Load() > submitted.Load() {
		t.Fatalf("ran=%d exceeds submitted=%d", ran.Load(), submitted.Load())
	}
}

// lockedBuffer is a goroutine-safe slog sink.
func TestSchedulerCompletionJoinsPendingAdmission(t *testing.T) {
	s := newScheduler(context.Background(), slog.New(slog.DiscardHandler))
	s.mu.Lock()
	s.enqueueWG.Add(1) // an already-admitted backpressure sender owns this slot
	s.mu.Unlock()
	s.cancel()
	s.wg.Wait()
	select {
	case <-s.done:
		t.Fatal("scheduler completed before its admitted sender joined")
	default:
	}
	// Model a select whose send won while cancellation was also ready. Final
	// drain must happen AFTER this sender finishes, not merely after workers.
	s.control <- func(context.Context) { t.Error("canceled callback ran") }
	s.enqueueWG.Done()
	if err := s.close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.control) != 0 || s.dropped != 1 {
		t.Fatalf("late admission not drained: queued=%d dropped=%d", len(s.control), s.dropped)
	}
}

func TestSchedulerFullLaneCancelDoesNotStrand(t *testing.T) {
	for attempt := 0; attempt < 100; attempt++ {
		s := newScheduler(context.Background(), slog.New(slog.DiscardHandler))
		started := make(chan struct{})
		release := make(chan struct{})
		s.enqueue(s.control, func(context.Context) { close(started); <-release })
		<-started
		for i := 0; i < schedControlCap; i++ {
			s.enqueue(s.control, func(context.Context) { t.Error("queued callback ran after cancel") })
		}
		submitted := make(chan struct{})
		go func() {
			s.enqueue(s.control, func(context.Context) { t.Error("late callback ran after cancel") })
			close(submitted)
		}()
		s.cancel()
		close(release)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := s.close(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		<-submitted
		if len(s.control) != 0 {
			t.Fatalf("attempt %d: full-lane submit stranded a callback after join", attempt)
		}
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestSchedulerHeavyJobsLeaveOrdinaryFree proves two stuck downloads no longer
// hold up group, game or search commands.
func TestSchedulerHeavyJobsLeaveOrdinaryFree(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	release := make(chan struct{})
	defer func() {
		close(release)
		_ = s.close(context.Background())
	}()
	for i := 0; i < schedHeavyWorkers+schedHeavyCap; i++ {
		s.enqueue(s.heavy, func(context.Context) { <-release })
	}
	ran := make(chan struct{})
	s.submit(laneOrdinary, "chat", func(context.Context) { close(ran) }, nil)
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("an ordinary command waited behind blocked downloads")
	}
	busy := make(chan struct{})
	s.submit(laneHeavy, "chat", func(context.Context) {}, func(context.Context) { close(busy) })
	select {
	case <-busy:
	case <-time.After(5 * time.Second):
		t.Fatal("a full heavy lane must answer busy")
	}
}
