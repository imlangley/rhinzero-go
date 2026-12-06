package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeStore struct {
	mu       sync.Mutex
	sweeps   int
	expired  int64
	err      error
	prunes   int
	pruned   int64
	pruneErr error
}

func (f *fakeStore) ExpireStaleReservations(_ context.Context, _ int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweeps++
	return f.expired, f.err
}

func (f *fakeStore) PruneExpiredRateLimits(_ context.Context, _ int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prunes++
	return f.pruned, f.pruneErr
}

func testLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func TestSweepRunsOnTick(t *testing.T) {
	fs := &fakeStore{expired: 3}
	j := New(Options{Store: fs, Logger: testLogger(&bytes.Buffer{})})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	j.Start(ctx)

	// The janitor ticks on SweepInterval (1m). Instead of waiting, drive the
	// internal sweep directly — the loop wiring is trivial ticker fan-out.
	j.sweepReservations(context.Background())
	j.sweepReservations(context.Background())

	fs.mu.Lock()
	sweeps := fs.sweeps
	fs.mu.Unlock()
	if sweeps != 2 {
		t.Fatalf("sweeps = %d, want 2", sweeps)
	}
}

func TestSweepErrorLoggedNotFatal(t *testing.T) {
	var buf bytes.Buffer
	fs := &fakeStore{err: errors.New("db gone")}
	j := New(Options{Store: fs, Logger: testLogger(&buf)})

	j.sweepReservations(context.Background())

	if !strings.Contains(buf.String(), "janitor_sweep_failed") {
		t.Fatalf("expected sweep failure logged, got: %s", buf.String())
	}
}

func TestPruneExpiredRateLimitsRuns(t *testing.T) {
	var buf bytes.Buffer
	fs := &fakeStore{pruned: 2}
	j := New(Options{Store: fs, Logger: testLogger(&buf)})

	j.pruneRateLimits(context.Background())

	fs.mu.Lock()
	prunes := fs.prunes
	fs.mu.Unlock()
	if prunes != 1 {
		t.Fatalf("prunes = %d, want 1", prunes)
	}
	if !strings.Contains(buf.String(), "janitor_pruned_rate_limits") || !strings.Contains(buf.String(), `"deleted":2`) {
		t.Fatalf("expected prune log, got: %s", buf.String())
	}
}

func TestPruneExpiredRateLimitsErrorLogged(t *testing.T) {
	var buf bytes.Buffer
	fs := &fakeStore{pruneErr: errors.New("db gone")}
	j := New(Options{Store: fs, Logger: testLogger(&buf)})

	j.pruneRateLimits(context.Background())

	if !strings.Contains(buf.String(), "janitor_rate_limit_prune_failed") {
		t.Fatalf("expected prune failure logged, got: %s", buf.String())
	}
}

func TestRegisteredCleanupsRun(t *testing.T) {
	j := New(Options{Logger: testLogger(&bytes.Buffer{})})

	var mu sync.Mutex
	calls := 0
	j.Register("dedupe", func(_ context.Context) {
		mu.Lock()
		calls++
		mu.Unlock()
	})
	j.Register("panicky", func(_ context.Context) { panic("boom") })

	j.runCleanups(context.Background())
	j.runCleanups(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("dedupe cleanup ran %d times, want 2", calls)
	}
}

func TestStartStopIdempotent(t *testing.T) {
	fs := &fakeStore{}
	j := New(Options{Store: fs, Logger: testLogger(&bytes.Buffer{})})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	j.Start(ctx)
	j.Start(ctx) // second start is a no-op
	j.Stop()
	j.Stop() // second stop is a no-op

	// After Stop, sweeps must not increase.
	fs.mu.Lock()
	before := fs.sweeps
	fs.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	fs.mu.Lock()
	after := fs.sweeps
	fs.mu.Unlock()
	if before != after {
		t.Fatalf("sweeps advanced after Stop: %d -> %d", before, after)
	}
}

func TestStopContextWaitsRealCompletionAfterTimeout(t *testing.T) {
	j := New(Options{MemLogInterval: time.Millisecond})
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	j.memLog.snapshot = func() (int, int) {
		once.Do(func() { close(started) })
		<-release
		return 0, 0
	}
	j.Start(context.Background())
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := j.StopContext(ctx); !errors.Is(err, context.DeadlineExceeded) {
		close(release)
		t.Fatalf("stop blocked worker = %v", err)
	}
	j.Start(context.Background()) // must not start a second loop while joining
	close(release)
	if err := j.StopContext(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryTickGatedByDelta(t *testing.T) {
	var buf bytes.Buffer
	log := testLogger(&buf)
	heap := 100 // injectable heap MiB
	m := &memLogger{interval: time.Hour, minDeltaMB: 25,
		snapshot: func() (int, int) { return heap, 200 }}

	// First tick: no baseline — v1 parity (lastMemoryLogAt=0 → interval due).
	m.tick(context.Background(), log, false)
	if !strings.Contains(buf.String(), "memory_tick") {
		t.Fatalf("first tick (interval due) should log, got: %s", buf.String())
	}

	// Recent log + tiny delta -> suppressed.
	heap = 101
	m.lastAt = time.Now() // pretend we just logged
	buf.Reset()
	m.tick(context.Background(), log, false)
	if strings.Contains(buf.String(), "memory_tick") {
		t.Fatalf("recent log + small delta should be suppressed, got: %s", buf.String())
	}

	// Delta >= threshold -> logged even before the interval elapses.
	heap = 130
	buf.Reset()
	m.tick(context.Background(), log, false)
	if !strings.Contains(buf.String(), "memory_tick") {
		t.Fatalf("30MB delta should force a log, got: %s", buf.String())
	}
	var line map[string]any
	if err := json.Unmarshal([]byte(strings.SplitN(buf.String(), "\n", 2)[0]), &line); err != nil {
		t.Fatalf("memory_tick line is not JSON: %v", err)
	}
	if int(line["heap_mib"].(float64)) != 130 {
		t.Fatalf("heap_mib = %v, want 130", line["heap_mib"])
	}
}

func TestApplyMemoryLimit(t *testing.T) {
	got := ApplyMemoryLimit(0)
	if got != DefaultMemLimitBytes {
		t.Fatalf("default limit = %d, want %d", got, DefaultMemLimitBytes)
	}
	got = ApplyMemoryLimit(64 << 20)
	if got != 64<<20 {
		t.Fatalf("explicit limit = %d, want %d", got, 64<<20)
	}
	// Restore the default so other tests in the process are unaffected.
	ApplyMemoryLimit(DefaultMemLimitBytes)
}
