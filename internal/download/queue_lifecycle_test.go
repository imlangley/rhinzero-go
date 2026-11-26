package download

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestSubmitCanceledContextDoesNotInvokeWork proves a context canceled before
// Submit is rejected up front and the job body never runs — a dead chat must
// not start a download.
func TestSubmitCanceledContextDoesNotInvokeWork(t *testing.T) {
	q := NewQueue("test", 2, 5)
	defer q.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	ran := make(chan struct{}, 1)
	err := q.Submit(ctx, "https://example.com/f", func(context.Context) error {
		ran <- struct{}{}
		return nil
	})
	if err == nil {
		t.Fatal("Submit with a canceled ctx succeeded; want rejection")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Submit error = %v, want context.Canceled", err)
	}
	select {
	case <-ran:
		t.Fatal("canceled submit still ran the job")
	case <-time.After(150 * time.Millisecond):
	}
}

// TestCancellationReachesActiveWork proves a job that is already running sees
// its context canceled when the submitting handler gives up, and the worker
// slot is released afterwards.
func TestCancellationReachesActiveWork(t *testing.T) {
	q := NewQueue("test", 1, 5)
	defer q.Close()

	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	observed := make(chan error, 1)
	if err := q.Submit(ctx, "https://example.com/f", func(jobCtx context.Context) error {
		close(started)
		<-jobCtx.Done() // the handler's cancel must reach here
		observed <- jobCtx.Err()
		return jobCtx.Err()
	}); err != nil {
		t.Fatalf("submit: %v", err)
	}
	<-started
	cancel()

	select {
	case err := <-observed:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("job ctx err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation never reached the active job")
	}
}

// TestContextValuesReachJob proves Submit derives the job context from the
// caller's (values retained) rather than replacing it with Background.
func TestContextValuesReachJob(t *testing.T) {
	q := NewQueue("test", 1, 5)
	defer q.Close()

	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "chat-42")
	got := make(chan any, 1)
	if err := q.Submit(ctx, "https://example.com/f", func(jobCtx context.Context) error {
		got <- jobCtx.Value(key{})
		return nil
	}); err != nil {
		t.Fatalf("submit: %v", err)
	}
	select {
	case v := <-got:
		if v != "chat-42" {
			t.Fatalf("job ctx value = %v, want chat-42", v)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("job never ran")
	}
}

// TestCloseCancelsQueuedAndIsIdempotent replaces the old drain-and-run
// assertion in download_test.go: after Close, a queued job is invoked with an
// already-canceled context (it must NOT run to completion/send), Close is safe
// to call twice (Shutdown + shutdownQuiet both fire), and Submit after Close
// rejects instead of panicking on a closed channel.
func TestCloseCancelsQueuedAndIsIdempotent(t *testing.T) {
	q := NewQueue("test", 1, 5)
	started := make(chan struct{})
	if err := q.Submit(context.Background(), "https://example.com/a", func(jobCtx context.Context) error {
		close(started)
		<-jobCtx.Done()
		return nil
	}); err != nil {
		t.Fatalf("submit: %v", err)
	}
	<-started
	queuedErr := make(chan error, 1)
	if err := q.Submit(context.Background(), "https://example.com/b", func(jobCtx context.Context) error {
		queuedErr <- jobCtx.Err()
		return nil
	}); err != nil {
		t.Fatalf("submit: %v", err)
	}
	q.Close()
	q.Close() // idempotent

	select {
	case err := <-queuedErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("queued job ctx err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued job was never invoked")
	}
	if !q.Closed() {
		t.Fatal("Closed() = false after Close")
	}
	if err := q.Submit(context.Background(), "https://example.com/f", func(context.Context) error { return nil }); err == nil {
		t.Fatal("Submit after Close succeeded; want rejection")
	}
}

// TestCloseJoinsInFlightWork proves Close does not return until running work
// has observed cancellation and returned: the shutdown order (queue → WA →
// store) is only safe if no job is still sending after Close returns.
func TestCloseJoinsInFlightWork(t *testing.T) {
	q := NewQueue("test", 1, 5)
	started := make(chan struct{})
	released := make(chan struct{})
	if err := q.Submit(context.Background(), "https://example.com/f", func(jobCtx context.Context) error {
		close(started)
		<-jobCtx.Done() // wait for Close's cancellation
		close(released)
		return nil
	}); err != nil {
		t.Fatalf("submit: %v", err)
	}
	<-started

	done := make(chan struct{})
	go func() {
		q.Close()
		close(done)
	}()

	select {
	case <-released:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not cancel the in-flight job")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not join the worker")
	}
}

func TestCloseContextTimeoutThenJoin(t *testing.T) {
	q := NewQueue("test", 1, 1)
	started, release := make(chan struct{}), make(chan struct{})
	if err := q.Submit(context.Background(), "https://example.com/f", func(context.Context) error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := q.CloseContext(ctx); !errors.Is(err, context.DeadlineExceeded) {
		close(release)
		t.Fatalf("close blocked worker = %v", err)
	}
	close(release)
	if err := q.CloseContext(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestCloseRacedWithSubmit spins many concurrent Submits against Close across
// several fresh queues. It must never panic (send on a closed channel) and
// every Submit must return a definite outcome; no job may run after Close.
func TestCloseRacedWithSubmit(t *testing.T) {
	for round := 0; round < 50; round++ {
		q := NewQueue("test", 2, 8)
		var (
			wg         sync.WaitGroup
			mu         sync.Mutex
			afterClose bool
			accepted   atomic.Int64
			completed  atomic.Int64
		)
		closed := make(chan struct{})

		// Closer.
		wg.Add(1)
		go func() {
			defer wg.Done()
			q.Close()
			close(closed)
		}()

		// Submitters.
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// Job body: if it ever runs, it must be before Close returned.
				err := q.Submit(context.Background(), "https://example.com/f", func(context.Context) error {
					completed.Add(1)
					select {
					case <-closed:
						mu.Lock()
						afterClose = true
						mu.Unlock()
					default:
					}
					return nil
				})
				if err == nil {
					accepted.Add(1)
				} else if !errors.Is(err, ErrQueueFull) && !errors.Is(err, context.Canceled) {
					t.Errorf("unexpected submit error: %v", err)
				}
			}()
		}
		wg.Wait()
		if completed.Load() != accepted.Load() {
			t.Fatalf("round %d: completed %d callbacks for %d accepted submits", round, completed.Load(), accepted.Load())
		}
		mu.Lock()
		bad := afterClose
		mu.Unlock()
		if bad {
			t.Fatalf("round %d: a job ran after Close returned", round)
		}
	}
}

// TestCloseUnblocksQueuedNotStarted proves a job that waited in the queue is
// invoked with an already-canceled context at shutdown (so its caller unblocks
// without starting a subprocess or sending).
func TestCloseUnblocksQueuedNotStarted(t *testing.T) {
	q := NewQueue("test", 1, 5)
	started := make(chan struct{})
	if err := q.Submit(context.Background(), "https://example.com/a", func(jobCtx context.Context) error {
		close(started)
		<-jobCtx.Done() // held until Close cancels it
		return nil
	}); err != nil {
		t.Fatalf("submit a: %v", err)
	}
	<-started

	queuedErr := make(chan error, 1)
	if err := q.Submit(context.Background(), "https://example.com/b", func(jobCtx context.Context) error {
		queuedErr <- jobCtx.Err()
		return nil
	}); err != nil {
		t.Fatalf("submit b: %v", err)
	}

	done := make(chan struct{})
	go func() { q.Close(); close(done) }()

	// The queued job still runs (it must unblock its caller) but with a
	// canceled context, so it does no work.
	select {
	case err := <-queuedErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("queued job ctx err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued job was never invoked to unblock its caller")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close hung")
	}
}

func TestCanceledQueuedJobInvokedOnceWithoutClosingQueue(t *testing.T) {
	q := NewQueue("queued-cancel", 1, 1)
	t.Cleanup(q.Close)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	if err := q.Submit(context.Background(), "https://example.com/blocker", func(context.Context) error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("blocker never started")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int64
	completed := make(chan error, 1)
	if err := q.Submit(ctx, "https://example.com/queued", func(jobCtx context.Context) error {
		calls.Add(1)
		completed <- jobCtx.Err()
		return jobCtx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	cancel()
	unblock()
	select {
	case err := <-completed:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("queued context = %v, want canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled queued callback was skipped")
	}
	if q.Closed() {
		t.Fatal("request cancellation closed the shared queue")
	}
	q.Close()
	if got := calls.Load(); got != 1 {
		t.Fatalf("queued callback invoked %d times, want once", got)
	}
}
