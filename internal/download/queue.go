package download

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/imlangley/rhinzero-go/internal/health"
)

// Reaction emoji lifecycle reported back to the requesting chat
// (v1 helpers/Events/downloader.js: ⏳ while queued/running, ✅ on success,
// ❌ on failure).
const (
	ReactPending = "⏳"
	ReactSuccess = "✅"
	ReactError   = "❌"
)

// ErrQueueFull is returned by Submit when the bounded wait queue is at 100%
// capacity (v1 YtDlpQueueFullError / gallery-dl queue-full shape) or when the
// queue has been shut down.
var ErrQueueFull = errors.New("download: queue full")

// ErrURLRejected is returned by Submit when the URL fails SSRF validation.
var ErrURLRejected = errors.New("download: url rejected")

// DefaultConcurrency and DefaultMaxQueue mirror the v1 env defaults
// (YTDLP_CONCURRENCY=2; the submit-side queue bound this port enforces).
const (
	DefaultConcurrency = 2
	DefaultMaxQueue    = 20
)

// job is one queued download task. Its context derives from the submitting
// handler's context — so a canceled handler cancels the work instead of
// letting it run to completion against a dead chat — and is additionally
// canceled when the queue shuts down, so queued work never starts after Close.
type job struct {
	ctx    context.Context
	run    func(context.Context) error
	cancel context.CancelFunc
}

// Queue is a bounded worker pool for download jobs: `concurrency` workers
// drain a wait queue of capacity `maxQueue`. Submit rejects with ErrQueueFull
// once every worker slot is busy and the wait queue is full.
//
// Lifecycle contract: Close cancels queued and in-flight job contexts and
// joins the workers before returning, so no job can still be sending media
// after shutdown has moved on to the WhatsApp socket or the store.
type Queue struct {
	name        string
	concurrency int
	maxQueue    int
	jobs        chan *job
	active      atomic.Int64

	// live tracks jobs that have not finished yet (queued + running) so Close
	// can cancel each one synchronously before it joins the workers. A plain
	// AfterFunc watcher would be asynchronous and could let a worker pick up a
	// queued job with a still-live context.
	liveMu sync.Mutex
	live   map[*job]struct{}

	wg sync.WaitGroup

	closeOnce sync.Once
	mu        sync.RWMutex
	closed    bool
}

// NewQueue builds a queue and starts its workers. concurrency <= 0 falls back
// to DefaultConcurrency, maxQueue <= 0 to DefaultMaxQueue. The queue lives for
// the process lifetime; Close cancels remaining work and joins the workers.
func NewQueue(name string, concurrency, maxQueue int) *Queue {
	if concurrency <= 0 {
		concurrency = DefaultConcurrency
	}
	if maxQueue <= 0 {
		maxQueue = DefaultMaxQueue
	}
	q := &Queue{
		name:        name,
		concurrency: concurrency,
		maxQueue:    maxQueue,
		jobs:        make(chan *job, maxQueue),
		live:        make(map[*job]struct{}),
	}
	q.wg.Add(concurrency)
	for i := 0; i < concurrency; i++ {
		go q.worker()
	}
	return q
}

func (q *Queue) worker() {
	defer q.wg.Done()
	for j := range q.jobs {
		if j == nil {
			continue
		}
		q.runJob(j)
	}
}

// runJob executes one job. The job function is always invoked exactly once
// with the job context. A job that was still queued when Close ran is invoked
// with an already-canceled context — Close sets the closed flag before the
// workers can pick the job up, and this check turns that into cancellation —
// so it cannot start a subprocess or send into a dead chat. Invocation is what
// unblocks the caller waiting on its done channel; in-flight work is canceled
// by Close's cancelLive. Close joins these calls.
func (q *Queue) runJob(j *job) {
	if q.Closed() {
		j.cancel()
	}
	q.active.Add(1)
	defer func() {
		// A panicking job must not kill the worker or wedge Close's join.
		_ = recover()
		q.active.Add(-1)
		q.untrack(j)
		j.cancel()
	}()
	_ = j.run(j.ctx)
}

// Submit validates the URL (SSRF: only public http/https targets are allowed,
// v1 getPublicHttpUrl) and enqueues fn. When all worker slots are busy and the
// wait queue is at maxQueue, ErrQueueFull is returned immediately.
//
// fn runs with a context derived from ctx (its values are retained and its
// cancellation propagates) plus queue-shutdown cancellation. A ctx that is
// already canceled is rejected up front so no work is ever started for it.
func (q *Queue) Submit(ctx context.Context, rawURL string, fn func(context.Context) error) error {
	if err := ValidatePublicURL(rawURL); err != nil {
		return err
	}
	if fn == nil {
		return errors.New("download: submit needs a job function")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("download: %s submit canceled: %w", q.name, err)
	}

	jobCtx, cancel := context.WithCancel(ctx)
	j := &job{ctx: jobCtx, run: fn, cancel: cancel}

	// The RLock is held across the send: Close takes the write lock before
	// closing the channel, so a concurrent Submit can never send on a closed
	// channel (no send-on-closed panic), and the closed flag is checked under
	// the same lock that Close flips it.
	q.mu.RLock()
	if q.closed {
		q.mu.RUnlock()
		cancel()
		return fmt.Errorf("%w: %s queue shut down", ErrQueueFull, q.name)
	}
	q.track(j)
	select {
	case q.jobs <- j:
		q.mu.RUnlock()
		return nil
	default:
		queued := len(q.jobs)
		q.mu.RUnlock()
		q.untrack(j)
		cancel()
		return fmt.Errorf("%w (%d/%d)", ErrQueueFull, queued, q.maxQueue)
	}
}

// track/untrack keep the live set that Close walks to cancel every outstanding
// job context synchronously.
func (q *Queue) track(j *job) {
	q.liveMu.Lock()
	q.live[j] = struct{}{}
	q.liveMu.Unlock()
}

func (q *Queue) untrack(j *job) {
	q.liveMu.Lock()
	delete(q.live, j)
	q.liveMu.Unlock()
}

// cancelLive cancels the context of every not-yet-finished job.
func (q *Queue) cancelLive() {
	q.liveMu.Lock()
	for j := range q.live {
		j.cancel()
	}
	q.liveMu.Unlock()
}

// Close shuts the queue down: further submits are rejected, queued and
// in-flight job contexts are canceled, workers exit, and Close joins them
// before returning. Idempotent and safe to call concurrently.
//
// Callers must not call Close from inside a job (it waits on that job).
func (q *Queue) Close() {
	q.closeOnce.Do(func() {
		q.mu.Lock()
		q.closed = true
		// Cancel every outstanding job BEFORE closing the channel: a job still
		// sitting in the channel is then invoked with an already-canceled
		// context, so it cannot start a subprocess or send after shutdown.
		// Order matters — cancel first, then release the workers.
		q.cancelLive()
		close(q.jobs)
		q.mu.Unlock()
	})
	q.wg.Wait()
}

// Closed reports whether Close has run (shutdown test seam).
func (q *Queue) Closed() bool {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.closed
}

// Status snapshots the queue load for /readyz (health.QueueStatus). A wait
// queue at >= 80% capacity sets NearCapacity; 100% full sets Saturated.
func (q *Queue) Status() health.QueueStatus {
	queued := len(q.jobs)
	status := health.QueueStatus{
		Name:   q.name,
		Active: int(q.active.Load()),
		Queued: queued,
		Max:    q.maxQueue,
	}
	ratio := float64(queued) / float64(q.maxQueue)
	status.NearCapacity = ratio >= 0.8
	status.Saturated = queued >= q.maxQueue
	return status
}

// ValidatePublicURL accepts only public http/https URLs: loopback, private,
// link-local, and unspecified hosts are rejected (v1 fetchGuards isPrivateHostname).
func ValidatePublicURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("%w: empty url", ErrURLRejected)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrURLRejected, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("%w: scheme %q not http/https", ErrURLRejected, scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%w: missing host", ErrURLRejected)
	}
	if isPrivateHost(host) {
		return fmt.Errorf("%w: private host %s", ErrURLRejected, host)
	}
	return nil
}

func isPrivateHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" {
		return true
	}
	// Only literal IPs and obvious local suffixes are judged here; hostname
	// DNS re-resolution at fetch time is the fetch layer's job (v1 fetchGuards
	// also re-verifies resolved records before each request).
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()
	}
	return strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal")
}
