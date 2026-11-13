//go:build !race

package ingest

import "testing"

// Asserts the blueprint performance budget: normalization must stay under 5µs.
// Excluded from -race builds, where instrumentation inflates the same work to
// ~60µs; CI runs this test uninstrumented before the race suite.
func TestNormalizeUnderBudget(t *testing.T) {
	res := testing.Benchmark(BenchmarkNormalize)
	nsPerOp := float64(res.T.Nanoseconds()) / float64(res.N)
	t.Logf("BenchmarkNormalize: %d ns/op, %d allocs/op", int(nsPerOp), int(res.AllocsPerOp()))
	if nsPerOp > 5_000 {
		t.Errorf("normalize budget exceeded: %.0f ns/op (limit 5000)", nsPerOp)
	}
}
