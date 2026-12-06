// Package jobs hosts centralized background workers. The janitor replaces v1's
// scattered timers (credit expiry sweeps, map sweepers, memory trend logging).
package jobs

import (
	"context"
	"log/slog"
	"runtime"
	"runtime/debug"
	"sync"
	"time"
)

// SweepInterval is how often expired credit reservations are swept (v1 parity:
// reserve TTL is 30 minutes, a 1-minute sweep bounds over-draft to ≤1 min).
const SweepInterval = time.Minute

// DefaultMemLogInterval is the floor for memory trend logging (v1
// MEMORY_LOG_INTERVAL_MS default 30m, min 5m).
const DefaultMemLogInterval = 30 * time.Minute

// DefaultMemLogMinDeltaMB is the heap delta that forces a memory log line
// between interval ticks (v1 MEMORY_LOG_MIN_DELTA_MB default 25).
const DefaultMemLogMinDeltaMB = 25

// DefaultMemLimitBytes is the GOMEMLIMIT default: 120 MiB = 80% of the 150 MB
// hard budget (Blueprint §7b).
const DefaultMemLimitBytes int64 = 120 << 20

// CleanupFn is one registered periodic cleanup callback (dedupe/session caches).
type CleanupFn func(ctx context.Context)

// Janitor is the single centralized background janitor.
type Janitor struct {
	store    Store
	logger   *slog.Logger
	memLog   *memLogger
	cleanups map[string]CleanupFn
	mu       sync.Mutex

	cancel context.CancelFunc
	done   chan struct{}
}

// Store is the persistence surface the janitor needs (satisfied by *store.DB).
type Store interface {
	// ExpireStaleReservations sweeps expired credit reservations; returns the
	// number of expired transactions.
	ExpireStaleReservations(ctx context.Context, nowMS int64) (int64, error)
	// PruneExpiredRateLimits deletes ended per-route rate-limit windows.
	PruneExpiredRateLimits(ctx context.Context, nowMS int64) (int64, error)
}

// Options configures New.
type Options struct {
	Store Store
	// MemLogInterval bounds memory trend ticks; 0 → DefaultMemLogInterval.
	MemLogInterval time.Duration
	// MemLogMinDeltaMB is the heap delta forcing a log; 0 → 25 MB.
	MemLogMinDeltaMB int
	Logger           *slog.Logger
}

type memLogger struct {
	interval   time.Duration
	minDeltaMB int

	// snapshot is injectable for tests (defaults to runtime.MemStats).
	snapshot func() (heapMiB, sysMiB int)

	mu         sync.Mutex
	lastRSSMiB int
	lastAt     time.Time
}

// New builds a janitor (not yet running).
func New(opts Options) *Janitor {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	interval := opts.MemLogInterval
	if interval <= 0 {
		interval = DefaultMemLogInterval
	}
	delta := opts.MemLogMinDeltaMB
	if delta <= 0 {
		delta = DefaultMemLogMinDeltaMB
	}
	return &Janitor{
		store:    opts.Store,
		logger:   opts.Logger,
		memLog:   &memLogger{interval: interval, minDeltaMB: delta},
		cleanups: make(map[string]CleanupFn),
	}
}

// Register adds a named periodic cleanup callback. Registering twice with the
// same name replaces the previous callback.
func (j *Janitor) Register(name string, fn CleanupFn) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.cleanups[name] = fn
}

// Start launches the background loop; it stops when ctx is cancelled or Stop
// is called. Start is idempotent.
func (j *Janitor) Start(ctx context.Context) {
	j.mu.Lock()
	if j.cancel != nil {
		j.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	j.cancel = cancel
	done := make(chan struct{})
	j.done = done
	j.mu.Unlock()

	go j.loop(runCtx, done)
}

// Stop cancels the loop and waits for goroutine exit (shutdown step 2).
func (j *Janitor) Stop() { _ = j.StopContext(context.Background()) }

// StopContext cancels the loop and joins it within ctx. A timeout retains the
// completion signal so a later stop cannot mistake a live callback for done.
func (j *Janitor) StopContext(ctx context.Context) error {
	j.mu.Lock()
	cancel, done := j.cancel, j.done
	j.mu.Unlock()
	if done == nil {
		return nil
	}
	if cancel != nil {
		cancel()
	}
	select {
	case <-done:
		j.mu.Lock()
		if j.done == done {
			j.cancel = nil
		}
		j.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// loop runs sweeps + cleanups on the sweep interval and memory ticks on the
// memory-log interval.
func (j *Janitor) loop(ctx context.Context, done chan struct{}) {
	defer close(done)

	sweepTick := time.NewTicker(SweepInterval)
	defer sweepTick.Stop()
	memTick := time.NewTicker(j.memLog.interval)
	defer memTick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-sweepTick.C:
			j.sweepReservations(ctx)
			j.pruneRateLimits(ctx)
			j.runCleanups(ctx)
		case <-memTick.C:
			j.memLog.tick(ctx, j.logger, false)
		}
	}
}

// sweepReservations expires stale credit reservations (v1
// expireStaleReservedTransactions, now one indexed UPDATE pair).
func (j *Janitor) sweepReservations(ctx context.Context) {
	if j.store == nil {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	expired, err := j.store.ExpireStaleReservations(sctx, time.Now().UnixMilli())
	if err != nil {
		if ctx.Err() != nil {
			return // shutting down
		}
		j.logger.Error("janitor_sweep_failed", "err", err)
		return
	}
	if expired > 0 {
		j.logger.Info("janitor_swept_reservations", "expired", expired)
	}
}

// pruneRateLimits removes ended rate-limit windows so idle sender+route scopes
// do not accumulate rows forever.
func (j *Janitor) pruneRateLimits(ctx context.Context) {
	if j.store == nil {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	deleted, err := j.store.PruneExpiredRateLimits(sctx, time.Now().UnixMilli())
	if err != nil {
		if ctx.Err() != nil {
			return // shutting down
		}
		j.logger.Error("janitor_rate_limit_prune_failed", "err", err)
		return
	}
	if deleted > 0 {
		j.logger.Info("janitor_pruned_rate_limits", "deleted", deleted)
	}
}

// runCleanups invokes registered periodic callbacks. One callback panicking
// must not kill the janitor.
func (j *Janitor) runCleanups(ctx context.Context) {
	j.mu.Lock()
	fns := make([]CleanupFn, 0, len(j.cleanups))
	for _, fn := range j.cleanups {
		fns = append(fns, fn)
	}
	j.mu.Unlock()
	for _, fn := range fns {
		if ctx.Err() != nil {
			return
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					j.logger.Error("janitor_cleanup_panic", "panic", r)
				}
			}()
			fn(ctx)
		}()
	}
}

// tick logs a memory snapshot line only when meaningful: either the interval
// boundary carries a delta ≥ minDeltaMB, or heap grew by minDeltaMB since the
// last log. This mirrors v1 healthCheckInterval's shouldLogMemory gate and
// keeps quiet processes log-spam-free.
func (m *memLogger) tick(ctx context.Context, log *slog.Logger, force bool) {
	heapMiB, rssMiB := 0, 0
	if m.snapshot != nil {
		heapMiB, rssMiB = m.snapshot()
	} else {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		heapMiB = int(ms.HeapInuse >> 20)
		rssMiB = int(ms.Sys >> 20)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	intervalDue := now.Sub(m.lastAt) >= m.interval
	delta := 0
	if m.lastRSSMiB > 0 {
		delta = heapMiB - m.lastRSSMiB
		if delta < 0 {
			delta = -delta
		}
	}
	if !force && !intervalDue && delta < m.minDeltaMB {
		return
	}
	m.lastAt = now
	m.lastRSSMiB = heapMiB
	log.Info("memory_tick",
		"heap_mib", heapMiB, "sys_mib", rssMiB,
		"delta_mib", delta, "goroutines", runtime.NumGoroutine())
}

// ApplyMemoryLimit sets the Go soft memory limit. limitBytes <= 0 (or when the
// GOMEMLIMIT env is unset by the caller) defaults to 120 MiB — 80% of the
// 150 MB hard budget. Returns the limit actually applied.
func ApplyMemoryLimit(limitBytes int64) int64 {
	if limitBytes <= 0 {
		limitBytes = DefaultMemLimitBytes
	}
	debug.SetMemoryLimit(limitBytes)
	return limitBytes
}
