// scheduler_diag_test.go — the lock-guarded aggregate AI queue snapshot behind
// the owner WA diagnostic.
package app

import (
	"context"
	"testing"
)

// TestSchedulerStatusCounts proves status() reports only aggregate counts,
// under the same mutex the live path uses, and never chat identities.
func TestSchedulerStatusCounts(t *testing.T) {
	s := newScheduler(context.Background(), nil)
	defer s.close(context.Background())

	got := s.status()
	if got.Queued != 0 || got.Busy != 0 || got.Dropped != 0 {
		t.Fatalf("fresh scheduler status = %+v, want zero counts", got)
	}
	if got.Workers != schedAIWorkers || got.Limit != schedAILimit {
		t.Fatalf("workers/limit = %d/%d, want %d/%d", got.Workers, got.Limit, schedAIWorkers, schedAILimit)
	}

	// Seed the exact fields the live AI path writes, under the same lock.
	s.mu.Lock()
	s.aiQueued = 3
	s.aiBusy["chat-a"] = true
	s.aiBusy["chat-b"] = true
	s.dropped = 7
	s.mu.Unlock()

	got = s.status()
	if got.Queued != 3 || got.Busy != 2 || got.Dropped != 7 {
		t.Fatalf("status = %+v, want queued=3 busy=2 dropped=7", got)
	}
	if got.Workers != schedAIWorkers || got.Limit != schedAILimit {
		t.Fatalf("workers/limit changed: %+v", got)
	}
}
