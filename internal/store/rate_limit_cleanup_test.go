package store

import (
	"context"
	"testing"
	"time"
)

// TestPruneExpiredRateLimits pins the cleanup contract: ended windows are
// removed, live windows survive, and the boundary is inclusive because
// CheckAndIncrementRateLimit already treats window_end_ms <= now as expired.
func TestPruneExpiredRateLimits(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	now := time.Now().UnixMilli()

	// Ends exactly at now: expired by the dispatcher's own reset rule.
	if _, _, _, err := db.CheckAndIncrementRateLimit(ctx, "rl:expired", 5, 2_000, now-2_000); err != nil {
		t.Fatalf("seed expired: %v", err)
	}
	// Live window.
	if _, _, _, err := db.CheckAndIncrementRateLimit(ctx, "rl:live", 5, 60_000, now); err != nil {
		t.Fatalf("seed live: %v", err)
	}

	deleted, err := db.PruneExpiredRateLimits(ctx, now)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("deleted = %d, want 1", deleted)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM rate_limits WHERE scope_key = ?`, "rl:expired").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expired row survived: %d", count)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM rate_limits WHERE scope_key = ?`, "rl:live").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("live row removed: %d", count)
	}

	// Idempotent: a second pass has nothing left to remove.
	if deleted, err = db.PruneExpiredRateLimits(ctx, now); err != nil || deleted != 0 {
		t.Fatalf("second prune = %d, %v; want 0, nil", deleted, err)
	}
}
