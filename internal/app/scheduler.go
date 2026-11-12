// scheduler.go — fixed bounded lanes for admitted inbound frames, so a slow
// media job or a long AI turn never blocks control commands, and AI work in one
// chat stays FIFO while other chats keep progressing. No per-chat goroutines and
// no generic lane framework: two single-worker channels plus a small fixed AI
// worker pool backed by a chat→FIFO map and one wake/completion signal.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
)

// lane selects which fixed worker pool an admitted frame runs on.
type lane uint8

const (
	laneOrdinary lane = iota // default: concurrency 1, so expensive media copies never pile up
	laneControl              // cheap dispatch (.menu/.about), must stay responsive under load
	laneAI                   // .rhin chat history; small fixed pool, per-chat FIFO
)

const (
	schedControlCap  = 64
	schedOrdinaryCap = 16
	schedAIWorkers   = 2
	schedAILimit     = 32 // total queued AI jobs across all chats before a busy reply
)

// scheduler runs admitted frames on fixed bounded lanes. All fields are set
// once in newScheduler; close cancels admissions and joins every worker.
type scheduler struct {
	ctx    context.Context
	cancel context.CancelFunc
	logger *slog.Logger

	control  chan func(context.Context)
	ordinary chan func(context.Context)

	// AI state: a chat appears at most once in flight; queued jobs per chat run
	// in FIFO order. aiBusy marks the chat a worker is currently running.
	mu       sync.Mutex
	aiQ      map[string][]func(context.Context)
	aiBusy   map[string]bool
	aiQueued int
	dropped  int // queued jobs abandoned because the scheduler was cancelled
	// aiWake is the single completion/wake channel, buffered to the worker count
	// so every idle worker can be woken by its own token (a size-1 channel could
	// leave a second worker asleep while another chat waited). Workers drain all
	// ready chats per wake, so a slow worker never strands a chat.
	aiWake chan struct{}

	wg        sync.WaitGroup
	closeOnce sync.Once
	done      chan struct{} // closed after every worker has exited
}

// newScheduler starts the fixed worker pools. parent bounds every worker's
// lifetime; cancelling it (or close) stops admissions and joins all workers.
// logger is used for recovered-panic evidence and the dropped-job accounting.
func newScheduler(parent context.Context, logger *slog.Logger) *scheduler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	ctx, cancel := context.WithCancel(parent)
	s := &scheduler{
		ctx:      ctx,
		cancel:   cancel,
		logger:   logger,
		control:  make(chan func(context.Context), schedControlCap),
		ordinary: make(chan func(context.Context), schedOrdinaryCap),
		aiQ:      make(map[string][]func(context.Context)),
		aiBusy:   make(map[string]bool),
		aiWake:   make(chan struct{}, schedAIWorkers),
		done:     make(chan struct{}),
	}
	s.wg.Add(2 + schedAIWorkers)
	go func() { defer s.wg.Done(); s.runLane(s.control) }()
	go func() { defer s.wg.Done(); s.runLane(s.ordinary) }()
	for i := 0; i < schedAIWorkers; i++ {
		go func() { defer s.wg.Done(); s.runAI() }()
	}
	go func() { s.wg.Wait(); close(s.done) }()
	return s
}

// runJob runs one job, recovering a panic so a bad frame can never kill a lane
// worker or strand the queue. A recovered panic is logged WITH its stack so the
// crash is never silent; the job wrapper (see App.scheduleJob) has already
// journaled the frame before re-panicking, so the terminal dedupe status is
// recorded without this function knowing the envelope.
func (s *scheduler) runJob(job func(context.Context)) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("scheduler_job_panic",
				"panic", fmt.Sprint(r), "stack", string(debug.Stack()))
		}
	}()
	job(s.ctx)
}

// cancelled reports whether the scheduler has stopped (cancel or close).
func (s *scheduler) cancelled() bool { return s.ctx.Err() != nil }

// countDrop records a queued job abandoned at cancellation and logs it. The
// dedupe journal is in-memory and cancellation only happens on shutdown, so
// dropping is safe; the log keeps the drop honest instead of an unexplained
// in-flight frame.
func (s *scheduler) countDrop() {
	s.mu.Lock()
	s.dropped++
	n := s.dropped
	s.mu.Unlock()
	s.logger.Warn("scheduler_job_dropped", "reason", "cancelled", "dropped_total", n)
}

// runLane drains a single-worker bounded lane until the context ends. A queued
// job is re-checked against cancellation immediately BEFORE it would run: once
// cancelled, no waiting job ever starts (a job already running finishes
// cooperatively on the cancelled context).
func (s *scheduler) runLane(ch chan func(context.Context)) {
	for {
		select {
		case <-s.ctx.Done():
			return
		case job := <-ch:
			if s.cancelled() {
				s.countDrop()
				return
			}
			s.runJob(job)
		}
	}
}

// runAI runs every ready chat one job at a time. On each wake it drains all
// ready chats (a chat already running is skipped), so no worker is left idle
// while another chat waits, then goes back to waiting.
func (s *scheduler) runAI() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.aiWake:
		}
		for {
			chat, job, ok := s.takeAI()
			if !ok {
				break
			}
			if s.cancelled() {
				// Do not start queued work after cancel; clear the busy mark so
				// the chat is not left "running" forever.
				s.doneAI(chat)
				s.countDrop()
				return
			}
			// runJob + doneAI in a closure so a panic still clears busy and
			// signals completion (a stranded busy chat would block its FIFO).
			func() {
				defer s.doneAI(chat)
				s.runJob(job)
			}()
		}
	}
}

// takeAI pops the next job from some ready chat and marks it busy.
func (s *scheduler) takeAI() (string, func(context.Context), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for chat, q := range s.aiQ {
		if s.aiBusy[chat] || len(q) == 0 {
			continue
		}
		job := q[0]
		if len(q) == 1 {
			delete(s.aiQ, chat) // drain cleanup: never leave an empty queue behind
		} else {
			s.aiQ[chat] = q[1:]
		}
		s.aiQueued--
		s.aiBusy[chat] = true
		return chat, job, true
	}
	return "", nil, false
}

// doneAI clears the chat's busy mark and nudges again if any chat still has
// queued work, so an idle worker can never be left without a wake-up.
func (s *scheduler) doneAI(chat string) {
	s.mu.Lock()
	delete(s.aiBusy, chat)
	ready := false
	for c, q := range s.aiQ {
		if !s.aiBusy[c] && len(q) > 0 {
			ready = true
			break
		}
	}
	s.mu.Unlock()
	if ready {
		s.nudge()
	}
}

func (s *scheduler) nudge() {
	select {
	case s.aiWake <- struct{}{}:
	default:
	}
}

// stopped reports whether admissions must be refused (cancelled or closed).
func (s *scheduler) stopped() bool {
	if s.ctx.Err() != nil {
		return true
	}
	select {
	case <-s.ctx.Done():
		return true
	default:
		return false
	}
}

// tryAI enqueues on the AI lane, returning false when the lane is stopped or at
// its total bound (the caller must then send a busy reply on the control lane
// instead of dropping the frame silently).
func (s *scheduler) tryAI(chat string, job func(context.Context)) bool {
	if s.stopped() {
		return false
	}
	s.mu.Lock()
	if s.ctx.Err() != nil { // re-check under the lock: close may have raced in
		s.mu.Unlock()
		return false
	}
	if s.aiQueued >= schedAILimit {
		s.mu.Unlock()
		return false
	}
	s.aiQ[chat] = append(s.aiQ[chat], job)
	s.aiQueued++
	s.mu.Unlock()
	s.nudge()
	return true
}

// submit runs job on the chosen lane. busy runs on the control lane (no credit
// reservation) when the AI lane is saturated. A stopped scheduler accepts
// nothing (the frame is dropped, never queued after cancellation).
func (s *scheduler) submit(l lane, chat string, job, busy func(context.Context)) {
	switch l {
	case laneAI:
		if !s.tryAI(chat, job) {
			s.submitControl(busy)
		}
	case laneControl:
		s.submitControl(job)
	default:
		s.submitOrdinary(job)
	}
}

// submitControl enqueues on the control lane, dropping the frame if the process
// is shutting down; a saturated control lane backpressures the caller (honest,
// never unbounded).
func (s *scheduler) submitControl(job func(context.Context)) {
	if job == nil || s.stopped() {
		return
	}
	select {
	case s.control <- job:
	case <-s.ctx.Done():
	}
}

// submitOrdinary enqueues on the ordinary (media) lane with the same
// cancellation-aware backpressure.
func (s *scheduler) submitOrdinary(job func(context.Context)) {
	if job == nil || s.stopped() {
		return
	}
	select {
	case s.ordinary <- job:
	case <-s.ctx.Done():
	}
}

// close cancels every admission and in-flight job, then joins all workers. All
// callers share one completion channel, so a second close never reports success
// while the first join is still timing out; it settles on the real outcome.
func (s *scheduler) close(ctx context.Context) error {
	s.closeOnce.Do(func() { s.cancel() })
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
