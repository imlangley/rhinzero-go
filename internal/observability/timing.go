package observability

import (
	"sync"
	"time"
)

// Well-known pipeline stages, in expected execution order.
const (
	StageIngest  = "ingest"
	StageGuard   = "guard"
	StageReserve = "reserve"
	StageHandler = "handler"
	StageSend    = "send"
	StageTotal   = "total"
)

// Stage microsecond deltas keyed by stage name.
type TimingReport map[string]int64

// CommandTimer records monotonic deltas for command pipeline stages.
// First-write wins per stage (matching v1 markTiming semantics); Mark and
// Snapshot are safe for concurrent use.
type CommandTimer struct {
	mu     sync.Mutex
	cmd    string
	chat   string
	origin time.Time
	marks  map[string]int64 // stage -> microsecond delta from origin
}

// StartTiming begins a timer for cmd on a chat of chatKind ("dm"|"group").
func StartTiming(cmd, chatKind string) *CommandTimer {
	return &CommandTimer{
		cmd:    cmd,
		chat:   chatKind,
		origin: time.Now(),
		marks:  make(map[string]int64, 6),
	}
}

// Mark records the elapsed time since StartTiming for stage. The first mark
// for a stage wins; later marks are ignored. Returns the recorded delta in
// microseconds, or -1 when stage was already marked.
func (t *CommandTimer) Mark(stage string) int64 {
	if t == nil {
		return -1
	}
	delta := time.Since(t.origin).Microseconds()
	t.mu.Lock()
	if _, dup := t.marks[stage]; dup {
		t.mu.Unlock()
		return -1
	}
	t.marks[stage] = delta
	t.mu.Unlock()
	return delta
}

// Snapshot returns stage timings plus "total" (time since origin). Returns
// nil for a zero-value timer. The returned map is a fresh copy.
func (t *CommandTimer) Snapshot() TimingReport {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	out := make(TimingReport, len(t.marks)+1)
	for k, v := range t.marks {
		out[k] = v
	}
	t.mu.Unlock()
	out[StageTotal] = time.Since(t.origin).Microseconds()
	return out
}
