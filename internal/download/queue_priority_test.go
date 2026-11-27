package download

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func waitSignals(t *testing.T, done <-chan string, want int) []string {
	t.Helper()
	got := make([]string, 0, want)
	for len(got) < want {
		select {
		case name := <-done:
			got = append(got, name)
		case <-time.After(5 * time.Second):
			t.Fatalf("got %d/%d job results", len(got), want)
		}
	}
	return got
}

func releaseOnCleanup(t *testing.T, release chan struct{}) func() {
	t.Helper()
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	return unblock
}

// assertNoSignalFor polls a negative assertion on a short tick, so a loaded
// runner cannot make a single fixed sleep the precondition.
func assertNoSignalFor(t *testing.T, signal <-chan struct{}, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		select {
		case <-signal:
			t.Fatal("signal arrived before its precondition")
		case <-ticker.C:
		}
	}
}

func waitStarted(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("blocker never started")
	}
}

func TestPriorityJobStartsBeforeQueuedNormals(t *testing.T) {
	q := NewQueue("yt-dlp", 1, 5)
	t.Cleanup(q.Close)
	started, release := make(chan struct{}), make(chan struct{})
	unblock := releaseOnCleanup(t, release)
	done := make(chan string, 5)
	record := func(name string) func(context.Context) error {
		return func(context.Context) error { done <- name; return nil }
	}
	if err := q.Submit(context.Background(), "https://example.com/run", func(context.Context) error {
		close(started)
		<-release
		done <- "run"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, started)
	for i := range 3 {
		if err := q.Submit(context.Background(), fmt.Sprintf("https://example.com/n%d", i), record(fmt.Sprintf("n%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.SubmitPriority(context.Background(), "https://example.com/private", PriorityPrivate, record("private")); err != nil {
		t.Fatal(err)
	}
	unblock()
	got := waitSignals(t, done, 5)
	want := []string{"run", "private", "n0", "n1", "n2"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestSamePriorityStaysFIFO(t *testing.T) {
	q := NewQueue("yt-dlp", 1, 4)
	t.Cleanup(q.Close)
	started, release := make(chan struct{}), make(chan struct{})
	unblock := releaseOnCleanup(t, release)
	done := make(chan string, 4)
	if err := q.Submit(context.Background(), "https://example.com/run", func(context.Context) error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, started)
	for i := range 3 {
		if err := q.SubmitPriority(context.Background(), fmt.Sprintf("https://example.com/p%d", i), PriorityPrivate,
			func(context.Context) error { done <- fmt.Sprintf("p%d", i); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	unblock()
	got := waitSignals(t, done, 3)
	for i := range got {
		if got[i] != fmt.Sprintf("p%d", i) {
			t.Fatalf("same-priority order = %v, want p0,p1,p2", got)
		}
	}
}

func TestRunningJobIsNotPreempted(t *testing.T) {
	q := NewQueue("yt-dlp", 1, 2)
	t.Cleanup(q.Close)
	started, release := make(chan struct{}), make(chan struct{})
	unblock := releaseOnCleanup(t, release)
	ranPrivate := make(chan struct{}, 1)
	if err := q.Submit(context.Background(), "https://example.com/run", func(context.Context) error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, started)
	if err := q.SubmitPriority(context.Background(), "https://example.com/private", PriorityPrivate,
		func(context.Context) error { ranPrivate <- struct{}{}; return nil }); err != nil {
		t.Fatal(err)
	}
	assertNoSignalFor(t, ranPrivate, 500*time.Millisecond)
	unblock()
	select {
	case <-ranPrivate:
	case <-time.After(5 * time.Second):
		t.Fatal("priority job never started after the worker freed")
	}
}

func TestQueueFullCarriesCountsForBothPriorities(t *testing.T) {
	for _, priority := range []Priority{PriorityNormal, PriorityPrivate} {
		q := NewQueue("yt-dlp", 1, 2)
		started, release := make(chan struct{}), make(chan struct{})
		if err := q.Submit(context.Background(), "https://example.com/run", func(context.Context) error {
			close(started)
			<-release
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		waitStarted(t, started)
		for _, suffix := range []string{"a", "b"} {
			if err := q.SubmitPriority(context.Background(), "https://example.com/"+suffix, priority,
				func(context.Context) error { return nil }); err != nil {
				t.Fatal(err)
			}
		}
		for _, suffix := range []string{"c", "d"} {
			err := q.SubmitPriority(context.Background(), "https://example.com/"+suffix, priority,
				func(context.Context) error { return nil })
			var full *QueueFullError
			if !errors.As(err, &full) || !errors.Is(err, ErrQueueFull) {
				t.Fatalf("priority %d: want typed ErrQueueFull, got %v", priority, err)
			}
			if full.Queued != 2 || full.Max != 2 {
				t.Fatalf("priority %d: counts = %d/%d, want 2/2", priority, full.Queued, full.Max)
			}
			if got := err.Error(); got != "download: queue full (2/2)" {
				t.Fatalf("priority %d: error = %q", priority, got)
			}
		}
		close(release)
		q.Close()
	}
}

func TestCloseCancelsPendingPriorityJobsAndJoins(t *testing.T) {
	q := NewQueue("yt-dlp", 1, 3)
	started := make(chan struct{})
	if err := q.Submit(context.Background(), "https://example.com/run", func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, started)
	canceled := make(chan error, 2)
	for _, suffix := range []string{"private", "normal"} {
		priority := PriorityNormal
		if suffix == "private" {
			priority = PriorityPrivate
		}
		if err := q.SubmitPriority(context.Background(), "https://example.com/"+suffix, priority,
			func(ctx context.Context) error { canceled <- ctx.Err(); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	closed := make(chan struct{})
	go func() { q.Close(); close(closed) }()
	for range 2 {
		select {
		case err := <-canceled:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("pending job ctx = %v, want canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("pending priority job was not invoked with a canceled context")
		}
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not join the workers")
	}
}

func TestStatusMaxAndPriorityRule(t *testing.T) {
	q := NewQueue("gallery-dl", 3, 50)
	defer q.Close()
	if st := q.Status(); st.Max != 50 || st.Queued != 0 || st.Active != 0 {
		t.Fatalf("status = %+v, want Max 50 and empty", st)
	}
	fallback := NewQueue("fallback", 0, 0)
	defer fallback.Close()
	if st := fallback.Status(); st.Max != DefaultMaxQueue {
		t.Fatalf("clamped Max = %d, want %d", st.Max, DefaultMaxQueue)
	}
	for _, tc := range []struct {
		enabled, group bool
		want           Priority
	}{
		{false, false, PriorityNormal},
		{true, true, PriorityNormal},
		{true, false, PriorityPrivate},
	} {
		if got := PriorityFor(tc.enabled, tc.group); got != tc.want {
			t.Errorf("PriorityFor(%v,%v) = %d, want %d", tc.enabled, tc.group, got, tc.want)
		}
	}
}
