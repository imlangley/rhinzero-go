// scheduler.go — fixed bounded lanes for admitted inbound frames, so a slow
// download, media job or long AI turn never blocks the light commands, and AI
// work in one chat stays FIFO while other chats keep progressing. No per-chat
// goroutines and no generic lane framework: ONE control worker, small fixed
// ordinary and heavy pools and a small fixed AI pool backed by a chat→FIFO map
// and one wake/completion signal. Concurrency is SEVEN lane workers (1 control +
// 2 ordinary + 2 heavy + 2 AI) plus ONE completion goroutine that only closes
// done after the workers join.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
)

// lane selects which fixed worker pool an admitted frame runs on.
type lane uint8

const (
	laneOrdinary lane = iota // default: group, game, search and other light commands
	laneHeavy                // downloads and media work, which can hold a worker for minutes
	laneControl              // cheap dispatch (.menu/.about), must stay responsive under load
	laneAI                   // .rhin chat history; small fixed pool, per-chat FIFO
)

const (
	schedControlCap      = 64
	schedOrdinaryCap     = 16
	schedOrdinaryWorkers = 2
	schedHeavyCap        = 16
	schedHeavyWorkers    = 2 // each may run yt-dlp or ffmpeg on a 2-core/512M VPS
	schedAIWorkers       = 2
	schedAILimit         = 32 // total queued AI jobs across all chats before a busy reply
)

// scheduler runs admitted frames on fixed bounded lanes. All fields are set
// once in newScheduler; close cancels admissions and joins every worker.
type scheduler struct {
	ctx    context.Context
	cancel context.CancelFunc
	logger *slog.Logger

	// jobTimeout bounds each non-AI job when positive; 0 (production
	// default) adds no deadline. Tests inject a short value. AI turns keep their
	// provider turn semantics (no added cap).
	jobTimeout time.Duration

	control  chan func(context.Context)
	ordinary chan func(context.Context)
	heavy    chan func(context.Context)

	// AI state: a chat appears at most once in flight; queued jobs per chat run
	// in FIFO order. aiBusy marks the chat a worker is currently running.
	// The mutex also guards the FINAL cancellation drain: once ctx is cancelled a
	// worker owns the drain under the lock, so no late submit can win the race
	// and leave a closure stranded in a channel/map after join.
	mu       sync.Mutex
	aiQ      map[string][]func(context.Context)
	aiBusy   map[string]bool
	aiQueued int
	dropped  int // queued jobs abandoned because the scheduler was cancelled
	drained  bool
	// aiWake is the single completion/wake channel, buffered to the worker count
	// so every idle worker can be woken by its own token (a size-1 channel could
	// leave a second worker asleep while another chat waited). Workers drain all
	// ready chats per wake, so a slow worker never strands a chat.
	aiWake chan struct{}

	wg        sync.WaitGroup
	enqueueWG sync.WaitGroup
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
		ctx:        ctx,
		cancel:     cancel,
		logger:     logger,
		jobTimeout: 0, // no production cap: long downloader/video jobs keep their own bounds
		control:    make(chan func(context.Context), schedControlCap),
		ordinary:   make(chan func(context.Context), schedOrdinaryCap),
		heavy:      make(chan func(context.Context), schedHeavyCap),
		aiQ:        make(map[string][]func(context.Context)),
		aiBusy:     make(map[string]bool),
		aiWake:     make(chan struct{}, schedAIWorkers),
		done:       make(chan struct{}),
	}
	s.wg.Add(1 + schedOrdinaryWorkers + schedHeavyWorkers + schedAIWorkers)
	go func() { defer s.wg.Done(); s.runLane(s.control) }()
	for i := 0; i < schedOrdinaryWorkers; i++ {
		go func() { defer s.wg.Done(); s.runLane(s.ordinary) }()
	}
	for i := 0; i < schedHeavyWorkers; i++ {
		go func() { defer s.wg.Done(); s.runLane(s.heavy) }()
	}
	for i := 0; i < schedAIWorkers; i++ {
		go func() { defer s.wg.Done(); s.runAI() }()
	}
	// ONE completion goroutine: it waits for every lane worker, then drains
	// and counts every callback still queued (no worker can receive them now),
	// and only then closes done.
	go func() {
		s.wg.Wait()
		// Admissions check cancellation and register backpressure under mu.
		// Join those senders before draining so none can refill an empty lane.
		s.mu.Lock()
		s.drained = true
		s.mu.Unlock()
		s.enqueueWG.Wait()
		s.drainQueues()
		close(s.done)
	}()
	return s
}

// runJobContext runs one job with ctx, recovering a panic so a bad frame can
// never kill a lane worker or strand the queue. A recovered panic is logged WITH
// its stack so the crash is never silent. This is the envelope-less backstop: an
// admitted frame's own wrapper (App.scheduleJob → recoverAdmitted) already
// journals the failed status and swallows the panic before it reaches here.
func (s *scheduler) runJobContext(ctx context.Context, job func(context.Context)) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("scheduler_job_panic",
				"panic", fmt.Sprint(r), "stack", string(debug.Stack()))
		}
	}()
	job(ctx)
}

// runJob runs one AI job on the scheduler lifetime. AI turns keep their provider
// turn semantics (the provider call has its own bounded timeout), so no extra cap
// is added here.
func (s *scheduler) runJob(job func(context.Context)) { s.runJobContext(s.ctx, job) }

// runJobTimed runs one non-AI job. A positive jobTimeout bounds it, so
// a hung ffmpeg/provider call returns control of the worker; the zero production
// default adds no deadline, leaving each job its own bounds (downloader
// subprocess timeouts, video-enhance limits).
func (s *scheduler) runJobTimed(job func(context.Context)) {
	if s.jobTimeout <= 0 {
		s.runJobContext(s.ctx, job)
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, s.jobTimeout)
	defer cancel()
	s.runJobContext(ctx, job)
}

// cancelled reports whether the scheduler has stopped (cancel or close).
func (s *scheduler) cancelled() bool { return s.ctx.Err() != nil }

// schedulerStatus is the aggregate AI-queue view for the owner diagnostic.
// Only counts are exposed: chat keys stay private.
type schedulerStatus struct {
	Queued  int
	Busy    int
	Dropped int
	Workers int
	Limit   int
}

// status copies the AI-lane counters under the same mutex the live path uses.
func (s *scheduler) status() schedulerStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return schedulerStatus{
		Queued:  s.aiQueued,
		Busy:    len(s.aiBusy),
		Dropped: s.dropped,
		Workers: schedAIWorkers,
		Limit:   schedAILimit,
	}
}

// drainQueues abandons EVERY queued but un-run callback and releases the lanes'
// retained channels/maps, so a cancelled scheduler joins with no closure left
// behind. It is called exactly ONCE by the completion goroutine after all lane
// workers have stopped, so no worker can still be receiving from these channels;
// submits self-synchronize on s.mu so a late submit exits rather than enqueueing
// into a drained channel. No queued callback is ever executed. A dropped job's
// dedupe entry is in-memory and only dropped on shutdown, so no journal update is
// needed; one aggregate log keeps the drop count honest.
func (s *scheduler) drainQueues() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ch := range []chan func(context.Context){s.control, s.ordinary, s.heavy} {
		for len(ch) > 0 { // no worker or sender is left to race this
			<-ch
			s.dropped++
		}
	}
	s.dropped += s.aiQueued
	s.aiQ = make(map[string][]func(context.Context))
	s.aiBusy = make(map[string]bool)
	s.aiQueued = 0
	if s.dropped > 0 {
		s.logger.Warn("scheduler_jobs_dropped", "reason", "cancelled", "dropped_total", s.dropped)
	}
}

// runLane drains a bounded lane until the context ends. runJobTimed applies the
// configured cap when positive (production default 0 = no added deadline). It
// never STARTS a job on a cancelled scheduler: ctx is checked both before popping
// the channel and immediately before execution, so a select that returns a job
// while ctx.Done() is also ready cannot lead to post-cancel work (the dequeued
// job is counted dropped instead). A job already running finishes cooperatively
// on the cancelled s.ctx; the completion goroutine counts whatever stays queued.
func (s *scheduler) runLane(ch chan func(context.Context)) {
	for {
		if s.cancelled() {
			return // do not even pop once cancelled
		}
		select {
		case <-s.ctx.Done():
			return
		case job := <-ch:
			if s.cancelled() { // ctx may have fired between the check and the pop
				s.noteDrop()
				return
			}
			s.runJobTimed(job)
		}
	}
}

// runAI runs every ready chat one job at a time. On each wake it drains all
// ready chats (a chat already running is skipped), so no worker is left idle
// while another chat waits, then goes back to waiting. Like runLane it checks
// ctx BEFORE taking work and BEFORE running it, so a cancelled scheduler never
// invokes a queued callback; the completion drain releases the remaining map.
func (s *scheduler) runAI() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.aiWake:
		}
		for {
			if s.cancelled() {
				return // do not pop the queue once cancelled
			}
			chat, job, ok := s.takeAI()
			if !ok {
				break
			}
			if s.cancelled() { // ctx may have fired between the gate and the pop
				// Clear the busy mark so the chat is not left "running", count
				// this popped job as dropped, and let the drain take the rest.
				s.doneAI(chat)
				s.noteDrop()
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

// noteDrop increments the abandoned-job counter under s.mu (the same lock
// drainQueues and the submits use), so the drop total stays race-free.
func (s *scheduler) noteDrop() {
	s.mu.Lock()
	s.dropped++
	s.mu.Unlock()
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

// tryAI enqueues on the AI lane, returning false when the lane is stopped or at
// its total bound (the caller must then send a busy reply on the control lane
// instead of dropping the frame silently). The drained/ctx check and the insert
// share s.mu with drainQueues, so a late submit cannot enqueue into a drained
// map.
func (s *scheduler) tryAI(chat string, job func(context.Context)) bool {
	s.mu.Lock()
	if s.drained || s.ctx.Err() != nil {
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
// reservation) when the chosen lane is saturated. A stopped scheduler
// accepts nothing (the frame is dropped, never queued after cancellation).
func (s *scheduler) submit(l lane, chat string, job, busy func(context.Context)) {
	ch := s.ordinary
	switch l {
	case laneAI:
		if !s.tryAI(chat, job) {
			s.submitBusy(busy)
		}
		return
	case laneControl:
		ch = s.control
	case laneHeavy:
		ch = s.heavy
	}
	// A nil busy (no live caller passes one now) keeps the bounded backpressure
	// so a frame is never dropped without its dedupe journal.
	if busy == nil && l != laneControl {
		s.enqueue(ch, job)
		return
	}
	// A live frame must never block the serial whatsmeow stream on a full lane,
	// nor run the command inline: answer with the bounded busy reply instead.
	if !s.try(ch, job) {
		s.submitBusy(busy)
	}
}

// submitBusy routes the bounded busy reply through the control lane, and runs
// it inline only when that lane is also full. It never blocks the WA pump and
// never runs the dropped command itself.
func (s *scheduler) submitBusy(busy func(context.Context)) {
	if busy == nil {
		return
	}
	if s.try(s.control, busy) {
		return
	}
	if s.cancelled() {
		return
	}
	s.runJobTimed(busy)
}

// try is the non-blocking admission used by the live path: false means the lane
// is full (or the scheduler stopped) and the caller serves the frame with its
// busy fallback instead of blocking the WA stream. The drained/ctx check and the
// insert share s.mu with drainQueues.
func (s *scheduler) try(ch chan func(context.Context), job func(context.Context)) bool {
	if job == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.drained || s.ctx.Err() != nil {
		return false
	}
	select {
	case ch <- job:
		return true
	default:
		return false
	}
}

// enqueue adds job to a lane, refusing once the scheduler is cancelled or has
// already drained. The ctx/drained check and the send share s.mu with
// drainQueues, so a submit that loses the race exits instead of enqueuing into a
// channel the drain is clearing (no closure stranded after join).
func (s *scheduler) enqueue(ch chan func(context.Context), job func(context.Context)) {
	if job == nil {
		return
	}
	s.mu.Lock()
	if s.drained || s.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	select {
	case ch <- job:
		s.mu.Unlock()
		return
	default:
	}
	s.enqueueWG.Add(1)
	s.mu.Unlock()
	defer s.enqueueWG.Done()
	// Join saturated admissions before the final drain; a select may choose its
	// send even when cancellation is also ready.
	select {
	case ch <- job:
	case <-s.ctx.Done():
	}
}

// close cancels every admission and in-flight job, then joins all workers. The
// completion channel is shared, so a second close never reports success while
// the first join is still timing out; it settles on the real outcome. After a
// timeout the workers are still running: a later close waits for the real
// completion (it re-reads the same done channel), never a false success.
func (s *scheduler) close(ctx context.Context) error {
	s.closeOnce.Do(func() { s.cancel() })
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
