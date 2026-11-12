// scheduler.go — fixed bounded lanes for admitted inbound frames, so a slow
// media job or a long AI turn never blocks control commands, and AI work in one
// chat stays FIFO while other chats keep progressing. No per-chat goroutines and
// no generic lane framework: two single-worker channels plus one small fixed AI
// worker pool backed by a chat→FIFO map and a single nudge channel.
package app

import (
	"context"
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

	control  chan func(context.Context)
	ordinary chan func(context.Context)

	// AI state: a chat appears at most once in flight; queued jobs per chat run
	// in FIFO order. aiBusy marks the chat a worker is currently running.
	mu       sync.Mutex
	aiQ      map[string][]func(context.Context)
	aiBusy   map[string]bool
	aiQueued int
	aiNudge  chan struct{}

	wg     sync.WaitGroup
	closed bool
}

// newScheduler starts the fixed worker pools. parent bounds every worker's
// lifetime; cancelling it (or close) stops admissions and joins all workers.
func newScheduler(parent context.Context) *scheduler {
	ctx, cancel := context.WithCancel(parent)
	s := &scheduler{
		ctx:      ctx,
		cancel:   cancel,
		control:  make(chan func(context.Context), schedControlCap),
		ordinary: make(chan func(context.Context), schedOrdinaryCap),
		aiQ:      make(map[string][]func(context.Context)),
		aiBusy:   make(map[string]bool),
		aiNudge:  make(chan struct{}, 1),
	}
	s.wg.Add(2 + schedAIWorkers)
	go func() { defer s.wg.Done(); s.runLane(s.control) }()
	go func() { defer s.wg.Done(); s.runLane(s.ordinary) }()
	for i := 0; i < schedAIWorkers; i++ {
		go func() { defer s.wg.Done(); s.runAI() }()
	}
	return s
}

// runLane drains a single-worker bounded lane until the context ends.
func (s *scheduler) runLane(ch chan func(context.Context)) {
	for {
		select {
		case <-s.ctx.Done():
			return
		case job := <-ch:
			job(s.ctx)
		}
	}
}

// runAI runs one job per nudge, choosing any chat with queued work that no
// worker is currently running. One job per wake keeps both workers useful.
func (s *scheduler) runAI() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.aiNudge:
		}
		chat, job, ok := s.takeAI()
		if !ok {
			continue
		}
		job(s.ctx)
		s.doneAI(chat)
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
	case s.aiNudge <- struct{}{}:
	default:
	}
}

// tryAI enqueues on the AI lane, returning false when the lane is at its total
// bound (the caller must then send a busy reply on the control lane instead of
// dropping the frame silently).
func (s *scheduler) tryAI(chat string, job func(context.Context)) bool {
	s.mu.Lock()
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
// reservation) when the AI lane is saturated.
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
	select {
	case <-s.ctx.Done():
		return
	default:
	}
	select {
	case s.control <- job:
	case <-s.ctx.Done():
	}
}

// submitOrdinary enqueues on the ordinary (media) lane with the same
// cancellation-aware backpressure.
func (s *scheduler) submitOrdinary(job func(context.Context)) {
	select {
	case <-s.ctx.Done():
		return
	default:
	}
	select {
	case s.ordinary <- job:
	case <-s.ctx.Done():
	}
}

// close cancels every admission and in-flight job, then joins all workers. It
// returns ctx.Err() if the workers do not stop in time, so the caller can keep
// the store open rather than closing it underneath live work.
func (s *scheduler) close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	s.cancel()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
