// bench_test.go — performance budget (Blueprint §7b): profile point lookups
// must stay O(log N) with p99 < 10 ms at 10,000 profiles.
package store

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"
)

// seedProfiles inserts n rows directly through the pool.
func seedProfiles(tb testing.TB, db *DB, n int) {
	tb.Helper()
	ctx := context.Background()
	for i := 0; i < n; i++ {
		jid := fmt.Sprintf("bench%07d@s.whatsapp.net", i)
		if _, err := db.GetOrCreateProfile(ctx, jid, fmt.Sprintf("user-%d", i)); err != nil {
			tb.Fatalf("seed %d: %v", i, err)
		}
	}
}

func BenchmarkGetProfile_10kRows(b *testing.B) {
	db, err := Open(context.Background(), Options{AppDataPath: ":memory:"})
	if err != nil {
		b.Fatalf("open: %v", err)
	}
	defer db.Close()
	seedProfiles(b, db, 10_000)
	ctx := context.Background()

	// Warm the page cache so the benchmark measures steady state.
	if _, err := db.GetProfile(ctx, "bench0000000@s.whatsapp.net"); err != nil {
		b.Fatalf("warmup: %v", err)
	}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			jid := fmt.Sprintf("bench%07d@s.whatsapp.net", i%10_000)
			if _, err := db.GetProfile(ctx, jid); err != nil {
				b.Fatalf("lookup %s: %v", jid, err)
			}
			i++
		}
	})
}

// TestPointLookupBudget10kProfiles asserts the Blueprint §7b budget: p99 of a
// profile point lookup at 10k rows must be < 10 ms.
func TestPointLookupBudget10kProfiles(t *testing.T) {
	if testing.Short() {
		t.Skip("budget test skipped in -short mode")
	}
	ctx := context.Background()
	db, err := Open(ctx, Options{AppDataPath: ":memory:"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	seedProfiles(t, db, 10_000)

	const samples = 2000
	latencies := make([]float64, 0, samples)
	for i := 0; i < samples; i++ {
		jid := fmt.Sprintf("bench%07d@s.whatsapp.net", i%10_000)
		start := time.Now()
		if _, err := db.GetProfile(ctx, jid); err != nil {
			t.Fatalf("lookup: %v", err)
		}
		latencies = append(latencies, float64(time.Since(start).Microseconds())/1000.0)
	}
	sort.Float64s(latencies)
	p50 := latencies[len(latencies)*50/100]
	p99 := latencies[len(latencies)*99/100]
	t.Logf("point lookup @10k rows: p50=%.3fms p99=%.3fms (budget p99 < 10ms)", p50, p99)
	if p99 >= 10 {
		t.Errorf("p99=%.3fms violates Blueprint §7b budget (< 10ms @ 10k profiles)", p99)
	}
}
