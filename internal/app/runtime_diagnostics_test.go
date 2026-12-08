// runtime_diagnostics_test.go — the aggregate owner WA diagnostic snapshot:
// tool ring + AI queue + cached readiness, no DB probe, no provider call.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/health"
)

type diagFakeTool struct {
	spec ai.ToolSpec
	out  string
}

func (f diagFakeTool) Spec() ai.ToolSpec { return f.spec }
func (f diagFakeTool) Execute(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
	return ai.ToolResult{Content: f.out}, nil
}

// TestRuntimeDiagnosticsAggregatesInRAM proves the snapshot combines the live
// tool ring, scheduler counts and readiness subset, with copies and no secrets.
func TestRuntimeDiagnosticsAggregatesInRAM(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	started := now.Add(-90 * time.Minute)

	sched := newScheduler(context.Background(), nil)
	defer sched.close(context.Background())
	sched.mu.Lock()
	sched.aiQueued = 3
	sched.aiBusy["chat-a"] = true
	sched.aiBusy["chat-b"] = true
	sched.dropped = 7
	sched.mu.Unlock()

	cat := tools.NewCatalog([]ai.Tool{diagFakeTool{spec: ai.ToolSpec{Name: "diag_ok"}, out: "SECRET_RESULT"}}, tools.CatalogOptions{})
	if _, err := cat.ExecuteCall(context.Background(), ai.ToolContext{}, tools.NewTurnState(), ai.ToolCall{
		Name:      "diag_ok",
		Arguments: json.RawMessage(`{"q":"SECRET_ARG|628123@s.whatsapp.net"}`),
	}); err != nil {
		t.Fatalf("seed tool call: %v", err)
	}

	ready := &health.ReadinessSnapshot{
		Status:      health.StatusDegraded,
		GeneratedAt: "2026-12-08T09:59:00Z",
		Version:     "v9.9.9",
		Commit:      "abc123",
		Uptime:      42, // seconds, as health.ReadinessSnapshot reports it
	}
	ready.Summary.FailingChecks = []string{"store"}

	got := buildRuntimeDiagnostics(now, started, sched, cat, ready)

	if !got.GeneratedAt.Equal(now) {
		t.Fatalf("generatedAt = %v, want %v", got.GeneratedAt, now)
	}
	if got.Version != "v9.9.9" || got.Commit != "abc123" {
		t.Fatalf("version/commit = %q/%q, want readiness values", got.Version, got.Commit)
	}
	// Uptime is current, not the cached readiness value: a stale snapshot must
	// not freeze the owner's uptime.
	if got.Uptime != 90*time.Minute {
		t.Fatalf("uptime = %v, want current 90m (not cached 42s)", got.Uptime)
	}
	if !got.SchedulerAvailable {
		t.Fatal("scheduler reported unavailable")
	}
	if got.AIQueued != 3 || got.AIBusy != 2 || got.AIDropped != 7 {
		t.Fatalf("ai counts = %d/%d/%d, want 3/2/7", got.AIQueued, got.AIBusy, got.AIDropped)
	}
	if got.AIWorkers != schedAIWorkers || got.AILimit != schedAILimit {
		t.Fatalf("workers/limit = %d/%d, want %d/%d", got.AIWorkers, got.AILimit, schedAIWorkers, schedAILimit)
	}
	if len(got.Tools) != 1 || got.Tools[0].Name != "diag_ok" || got.Tools[0].Status != "ok" {
		t.Fatalf("tools = %+v", got.Tools)
	}
	if got.ReadinessStatus != health.StatusDegraded || got.ReadinessAt != ready.GeneratedAt {
		t.Fatalf("readiness = %q at %q", got.ReadinessStatus, got.ReadinessAt)
	}
	if len(got.FailingChecks) != 1 || got.FailingChecks[0] != "store" {
		t.Fatalf("failing checks = %v", got.FailingChecks)
	}

	// Snapshots are copies: mutating one must not change the source or a later read.
	got.Tools[0].Name = "mutated"
	got.FailingChecks[0] = "mutated"
	again := buildRuntimeDiagnostics(now, started, sched, cat, ready)
	if again.Tools[0].Name != "diag_ok" || again.FailingChecks[0] != "store" {
		t.Fatalf("snapshot mutated its sources: %+v %v", again.Tools, again.FailingChecks)
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal diagnostics: %v", err)
	}
	for _, marker := range []string{"SECRET", "628123", "@s.whatsapp.net", "chat-a"} {
		if strings.Contains(string(raw), marker) {
			t.Fatalf("diagnostics leaked %q: %s", marker, raw)
		}
	}
}

// TestRuntimeDiagnosticsNilSafe proves missing components report unavailable
// honestly instead of invented healthy values.
func TestRuntimeDiagnosticsNilSafe(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	started := now.Add(-90 * time.Minute)

	got := buildRuntimeDiagnostics(now, started, nil, nil, nil)
	if got.SchedulerAvailable {
		t.Fatal("nil scheduler reported available")
	}
	if got.AIQueued != 0 || got.AIBusy != 0 || got.AIDropped != 0 || got.AIWorkers != 0 || got.AILimit != 0 {
		t.Fatalf("ai counts = %+v, want zeros", got)
	}
	if len(got.Tools) != 0 {
		t.Fatalf("tools = %+v, want empty", got.Tools)
	}
	if got.ReadinessStatus != "" || got.ReadinessAt != "" || len(got.FailingChecks) != 0 {
		t.Fatalf("readiness = %q at %q checks=%v, want unobserved", got.ReadinessStatus, got.ReadinessAt, got.FailingChecks)
	}
	if got.Uptime != 90*time.Minute {
		t.Fatalf("uptime = %v, want fallback 90m", got.Uptime)
	}
	if got.Version == "" || got.Commit == "" {
		t.Fatalf("version/commit = %q/%q, want buildinfo fallback", got.Version, got.Commit)
	}
}

// TestRuntimeDiagnosticsReadinessUsesCachedSnapshot proves the diagnostic reads
// the TTL-cached readiness snapshot only: it never forces a compute or DB probe.
func TestRuntimeDiagnosticsReadinessUsesCachedSnapshot(t *testing.T) {
	started := time.Now().Add(-time.Hour)
	now := time.Now()

	var pings int
	h := health.NewHandler(started, health.Dependencies{
		StorePing: func() error {
			pings++
			return nil
		},
	})
	if snap := h.CachedSnapshot(); snap != nil {
		t.Fatalf("cold cache returned a snapshot: %+v", snap)
	}
	if pings != 0 {
		t.Fatalf("cold CachedSnapshot probed the store %d times", pings)
	}

	// Force one real readiness computation, the only place a store ping is allowed.
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if pings != 1 {
		t.Fatalf("store pings after /readyz = %d, want 1", pings)
	}
	snap := h.CachedSnapshot()
	if snap == nil {
		t.Fatal("warm cache returned nil")
	}

	got := buildRuntimeDiagnostics(now, started, nil, nil, snap)
	if pings != 1 {
		t.Fatalf("diagnostics probed the store again: pings = %d", pings)
	}
	if got.ReadinessStatus != health.StatusDegraded {
		t.Fatalf("readiness status = %q, want %q", got.ReadinessStatus, health.StatusDegraded)
	}
	if got.ReadinessAt != snap.GeneratedAt || got.ReadinessAt == "" {
		t.Fatalf("readiness at = %q, want cached %q", got.ReadinessAt, snap.GeneratedAt)
	}
	if got.Version != snap.Version {
		t.Fatalf("version = %q, want cached %q", got.Version, snap.Version)
	}
}

// TestHealthCachedSnapshotOmitsProbeDetails proves the accessor exposes cached
// metadata/summary only: probe Checks (with error Details) are omitted and the
// failing-check list is a copy.
func TestHealthCachedSnapshotOmitsProbeDetails(t *testing.T) {
	var pings int
	h := health.NewHandler(time.Now().Add(-time.Hour), health.Dependencies{
		StorePing: func() error {
			pings++
			return errors.New("SECRET_DB_PATH")
		},
	})
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if pings != 1 {
		t.Fatalf("store pings = %d, want 1", pings)
	}

	snap := h.CachedSnapshot()
	if snap == nil {
		t.Fatal("warm cache returned nil")
	}
	if snap.Status != health.StatusNotReady {
		t.Fatalf("status = %q, want %q", snap.Status, health.StatusNotReady)
	}
	if len(snap.Checks) != 0 {
		t.Fatalf("probe checks exposed: %+v", snap.Checks)
	}
	if len(snap.Summary.FailingChecks) != 1 || snap.Summary.FailingChecks[0] != "store" {
		t.Fatalf("failing checks = %v, want [store]", snap.Summary.FailingChecks)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if strings.Contains(string(raw), "SECRET_DB_PATH") {
		t.Fatalf("cached snapshot leaked probe detail: %s", raw)
	}

	snap.Summary.FailingChecks[0] = "mutated"
	if again := h.CachedSnapshot(); again.Summary.FailingChecks[0] != "store" {
		t.Fatalf("cached failing checks mutated through snapshot: %v", again.Summary.FailingChecks)
	}
}

// TestRuntimeDiagnosticsWiring exercises the real headless Boot wiring: the
// callback is set before dispatch, honestly reports no scheduler under
// SkipWhatsApp, and reads the live tool catalog.
func TestRuntimeDiagnosticsWiring(t *testing.T) {
	a, _ := e2eApp(t)
	deps := a.pending.cmdDeps
	if deps == nil || deps.Diagnostics == nil {
		t.Fatal("Boot did not wire Deps.Diagnostics")
	}

	got := deps.Diagnostics()
	if got.SchedulerAvailable {
		t.Fatal("headless boot reported a scheduler")
	}
	if got.AIQueued != 0 || got.AIBusy != 0 || got.AIDropped != 0 || got.AIWorkers != 0 || got.AILimit != 0 {
		t.Fatalf("headless ai counts = %+v, want zeros", got)
	}
	if got.Version == "" || got.Commit == "" {
		t.Fatalf("version/commit = %q/%q, want non-empty", got.Version, got.Commit)
	}
	// Boot and the first snapshot can share a clock tick on Windows.
	if want := got.GeneratedAt.Sub(deps.StartedAt); got.Uptime != want || got.Uptime < 0 {
		t.Fatalf("uptime = %v, want elapsed %v", got.Uptime, want)
	}
	// No /readyz request happens during headless Boot, so readiness is honestly
	// unobserved rather than invented.
	if got.ReadinessStatus != "" {
		t.Fatalf("readiness status = %q, want unobserved", got.ReadinessStatus)
	}
	if deps.AI == nil || deps.AI.Tools == nil {
		t.Fatal("Boot did not build the tool catalog")
	}
	if len(got.Tools) != 0 {
		t.Fatalf("tools = %+v, want empty before any call", got.Tools)
	}
}
