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
// capacity (v1 YtDlpQueueFullError / gallery-dl queue-full shape).
var ErrQueueFull = errors.New("download: queue full")

// ErrURLRejected is returned by Submit when the URL fails SSRF validation.
var ErrURLRejected = errors.New("download: url rejected")

// DefaultConcurrency and DefaultMaxQueue mirror the v1 env defaults
// (YTDLP_CONCURRENCY=2; the submit-side queue bound this port enforces).
const (
	DefaultConcurrency = 2
	DefaultMaxQueue    = 20
)

// Queue is a bounded worker pool for download jobs: `concurrency` workers
// drain a wait queue of capacity `maxQueue`. Submit rejects with ErrQueueFull
// once every worker slot is busy and the wait queue is full.
type Queue struct {
	name        string
	concurrency int
	maxQueue    int
	jobs        chan func(context.Context)
	active      atomic.Int64
	mu          sync.RWMutex
	closed      bool
}

// NewQueue builds a queue and starts its workers. concurrency <= 0 falls back
// to DefaultConcurrency, maxQueue <= 0 to DefaultMaxQueue. The queue lives for
// the process lifetime; jobs keep running until the channel is closed via Close.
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
		jobs:        make(chan func(context.Context), maxQueue),
	}
	for i := 0; i < concurrency; i++ {
		go q.worker()
	}
	return q
}

func (q *Queue) worker() {
	for job := range q.jobs {
		q.active.Add(1)
		job(context.Background())
		q.active.Add(-1)
	}
}

// Submit validates the URL (SSRF: only public http/https targets are allowed,
// v1 getPublicHttpUrl) and enqueues fn. When all worker slots are busy and the
// wait queue is at maxQueue, ErrQueueFull is returned immediately.
func (q *Queue) Submit(ctx context.Context, rawURL string, fn func(context.Context) error) error {
	if err := ValidatePublicURL(rawURL); err != nil {
		return err
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	if q.closed {
		return fmt.Errorf("%w: %s queue shut down", ErrQueueFull, q.name)
	}
	job := func(c context.Context) { _ = fn(c) }
	select {
	case q.jobs <- job:
		return nil
	default:
		queued := len(q.jobs)
		return fmt.Errorf("%w (%d/%d)", ErrQueueFull, queued, q.maxQueue)
	}
}

// Close shuts the queue down: the queue rejects further submits, workers drain
// remaining jobs and exit. Idempotent.
func (q *Queue) Close() {
	if q.Closed() {
		return
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.closed = true
	close(q.jobs)
	q.mu.Unlock()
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
