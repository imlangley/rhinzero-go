// diagnostics.go — the bounded in-RAM recent-tool-call sample behind the owner
// WA diagnostic. Fixed 16-slot ring, no history, no arguments/results/errors.
package tools

import (
	"sync"
	"time"
)

// toolDiagnosticRing bounds the retained sample. The owner card displays 8;
// the backend keeps 16 so a small burst does not erase the last useful rows.
const toolDiagnosticRing = 16

// ToolDiagnostic is one safe tool-call outcome: catalog name (or "unknown"),
// fixed status, duration, truncation flag and completion time. It never holds
// arguments, results, errors, URLs or JIDs. A web_fetch failure may add its
// fixed class and, when one was observed, the HTTP status.
type ToolDiagnostic struct {
	Name       string
	Status     string
	FetchClass string `json:",omitempty"` // fixed web_fetch failure class
	HTTPStatus int    `json:",omitempty"` // observed HTTP status, 100-599
	DurationMS int64
	Truncated  bool
	At         time.Time
}

// diagRing is a fixed newest-first ring. Its own mutex keeps tool execution
// independent of any other Catalog state.
type diagRing struct {
	mu    sync.Mutex
	items [toolDiagnosticRing]ToolDiagnostic
	count int
	next  int // slot for the next write
}

func (r *diagRing) record(d ToolDiagnostic) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items[r.next] = d
	r.next = (r.next + 1) % toolDiagnosticRing
	if r.count < toolDiagnosticRing {
		r.count++
	}
}

// snapshot returns a newest-first copy so callers cannot mutate the ring.
func (r *diagRing) snapshot() []ToolDiagnostic {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]ToolDiagnostic, 0, r.count)
	for i := 0; i < r.count; i++ {
		idx := (r.next - 1 - i + toolDiagnosticRing) % toolDiagnosticRing
		out = append(out, r.items[idx])
	}
	return out
}
