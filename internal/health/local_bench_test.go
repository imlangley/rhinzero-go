package health

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func localHealthDeps() Dependencies {
	return Dependencies{
		IsShuttingDown: func() bool { return false },
		WhatsAppState:  func() string { return WAConnected },
		PreflightSnapshot: func() *PreflightReport {
			return &PreflightReport{Status: StatusPass, Checks: []Check{{Name: "synthetic", Status: StatusPass, Required: true}}}
		},
		DependencyStatuses: func() []DependencyStatus {
			return []DependencyStatus{{Name: "synthetic-tool", OK: true, Required: true}}
		},
		QueueStatuses: func() []QueueStatus {
			return []QueueStatus{{Name: "synthetic-ai", Active: 1, Queued: 0, Max: 4}}
		},
	}
}

func BenchmarkLocalHealthHandlers(b *testing.B) {
	h := NewHandler(time.Now().Add(-time.Hour), localHealthDeps())
	cases := []struct {
		name   string
		path   string
		status string
	}{
		{"health", "/health", StatusHealthy},
		{"health_details", "/health?details=1", StatusHealthy},
		{"livez", "/livez", StatusLive},
		{"readyz", "/readyz", StatusReady},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				req := httptest.NewRequest(http.MethodGet, tc.path, nil)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatalf("%s status: %d", tc.path, rec.Code)
				}
				var body HealthResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Status != tc.status {
					b.Fatalf("%s body: %+v, %v", tc.path, body, err)
				}
				if tc.path == "/health?details=1" && (body.Memory == nil || body.Readiness == nil || body.Uptime < 1) {
					b.Fatalf("health details missing: %+v", body)
				}
			}
		})
	}
}

func BenchmarkLocalHealthReadySnapshotCached(b *testing.B) {
	h := NewHandler(time.Now(), localHealthDeps())
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		snap := h.readinessSnapshot(false)
		if snap == nil || !snap.Ready || snap.Status != StatusReady || snap.Summary.Checks != 5 || snap.Summary.Failed != 0 {
			b.Fatalf("readiness snapshot: %+v", snap)
		}
	}
}

func BenchmarkLocalHealthPreflightSynthetic(b *testing.B) {
	dir := b.TempDir()
	input := PreflightInput{
		GoVersion:    "go1.27.4",
		Env:          map[string]string{"WA_PHONE_NUMBER": "100000000001"},
		Config:       map[string]string{"owner": "synthetic", "botname": "Synthetic", "cfg": "{}"},
		TempDir:      dir,
		OptionalDeps: []DependencyProbe{},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		report := RunPreflight(context.Background(), input)
		if report.Status != StatusPass && report.Status != StatusWarn {
			b.Fatalf("preflight status: %s", report.Status)
		}
		if err := report.StrictError(); err != nil {
			b.Fatal(err)
		}
		if len(report.Checks) < 4 {
			b.Fatalf("preflight checks: %+v", report.Checks)
		}
	}
}

func BenchmarkLocalHealthReadinessDegraded(b *testing.B) {
	deps := localHealthDeps()
	deps.QueueStatuses = func() []QueueStatus {
		return []QueueStatus{{Name: "synthetic-ai", Active: 9, Queued: 9, Max: 10, NearCapacity: true}}
	}
	h := NewHandler(time.Now(), deps)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		snap := h.readinessSnapshot(true)
		if snap == nil || !snap.Ready || snap.Status != StatusDegraded || snap.Summary.Warnings != 1 {
			b.Fatalf("degraded snapshot: %+v", snap)
		}
	}
}

func TestLocalHealthSyntheticFixture(t *testing.T) {
	h := NewHandler(time.Now(), localHealthDeps())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("readyz status: %d", rec.Code)
	}
	var snap ReadinessSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil || !snap.Ready || snap.Summary.Checks != 5 {
		t.Fatalf("readyz fixture: %+v, %v", snap, err)
	}
}
