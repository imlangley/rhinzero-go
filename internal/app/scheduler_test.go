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
	"testing"
	"time"
)

// ── scheduler unit tests (no App/DB) ───────────────────────────────────────

// TestSchedulerControlRunsWhileOrdinaryBlocked proves the control lane keeps
// running while the ordinary (media) lane is blocked on a slow job — the core
// reason the lanes exist.
func TestSchedulerControlRunsWhileOrdinaryBlocked(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())

	ordinaryStarted := make(chan struct{})
	release := make(chan struct{})
	s.submitOrdinary(func(context.Context) {
		close(ordinaryStarted)
		<-release // block the single ordinary worker
	})
	<-ordinaryStarted

	control := make(chan struct{})
	s.submitControl(func(context.Context) { close(control) })
	select {
	case <-control:
	case <-time.After(2 * time.Second):
		t.Fatal("control lane blocked while ordinary media job was running")
	}
	close(release)
}

// TestSchedulerOrdinaryLaneWorkerCountIsOne proves the ordinary (media) lane runs
// exactly ONE job at a time: a second ordinary job cannot start until the first
// returns. That is the memory bound the parent requires — a large media/transcode
// allocation is never duplicated by worker concurrency.
func TestSchedulerOrdinaryLaneWorkerCountIsOne(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())

	started := make(chan int, 2)
	release := make(chan struct{})
	for i := 0; i < 2; i++ {
		i := i
		s.submitOrdinary(func(context.Context) {
			started <- i
			<-release
		})
	}
	select {
	case <-started: // the single worker picked up the first job
	case <-time.After(2 * time.Second):
		t.Fatal("ordinary worker never started")
	}
	select {
	case n := <-started:
		t.Fatalf("ordinary lane ran job %d concurrently: worker count > 1", n)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	select {
	case <-started: // queued job runs only after the worker frees
	case <-time.After(2 * time.Second):
		t.Fatal("queued ordinary job never ran after the worker freed")
	}
}

// TestSchedulerSameChatAIFIFO proves AI jobs for one chat run in enqueue order.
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

// TestSchedulerSubmitAfterCloseIsDropped proves no admission after close and no
// queued work runs: submit is a no-op once the scheduler is stopped.
func TestSchedulerSubmitAfterCloseIsDropped(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	if err := s.close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}

	ran := make(chan struct{}, 1)
	s.submitControl(func(context.Context) { ran <- struct{}{} })
	s.submitOrdinary(func(context.Context) { ran <- struct{}{} })
	if s.tryAI("chat", func(context.Context) { ran <- struct{}{} }) {
		t.Fatal("tryAI admitted work after close")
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
	s.submitControl(func(context.Context) {
		close(running)
		<-release // hold the single control worker
	})
	<-running

	var ranMu sync.Mutex
	ran := 0
	for i := 0; i < 5; i++ {
		s.submitControl(func(context.Context) {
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

	s.submitControl(func(context.Context) { panic("kaboom") })
	next := make(chan struct{})
	s.submitControl(func(context.Context) { close(next) })
	select {
	case <-next:
	case <-time.After(2 * time.Second):
		t.Fatal("lane worker did not survive a panicking job")
	}
	if !strings.Contains(buf.String(), "scheduler_job_panic") {
		t.Fatalf("panic was not logged; log = %q", buf.String())
	}
}

// lockedBuffer is a goroutine-safe slog sink.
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
