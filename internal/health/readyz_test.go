package health

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func readyzDeps() (Dependencies, *atomic.Bool) {
	shutdown := &atomic.Bool{}
	return Dependencies{
		IsShuttingDown:    shutdown.Load,
		PreflightSnapshot: func() *PreflightReport { return &PreflightReport{Status: StatusPass} },
	}, shutdown
}

func TestReadyzReady(t *testing.T) {
	deps, _ := readyzDeps()
	h := NewHandler(time.Now(), deps)
	rec, body := doGet(t, h, "/readyz")
	if rec.Code != http.StatusOK {
		t.Fatalf("/readyz (ready) status = %d want 200", rec.Code)
	}
	if body["status"] != StatusReady || body["ready"] != true {
		t.Errorf("ready body wrong: status=%v ready=%v", body["status"], body["ready"])
	}
	if body["version"] == nil || body["commit"] == nil || body["generatedAt"] == nil {
		t.Errorf("readyz must carry version/commit/generatedAt: %v", body)
	}
	summary := body["summary"].(map[string]any)
	if summary["checks"].(float64) < 2 || summary["failed"].(float64) != 0 {
		t.Errorf("summary wrong: %v", summary)
	}
}

func TestReadyzDegraded(t *testing.T) {
	deps, _ := readyzDeps()
	preflightWarn := &PreflightReport{Status: StatusWarn}
	deps.PreflightSnapshot = func() *PreflightReport { return preflightWarn }
	h := NewHandler(time.Now(), deps)
	rec, body := doGet(t, h, "/readyz")
	if rec.Code != http.StatusOK {
		t.Fatalf("/readyz (degraded) status = %d want 200", rec.Code)
	}
	if body["status"] != StatusDegraded {
		t.Errorf("status = %v want degraded", body["status"])
	}
	summary := body["summary"].(map[string]any)
	if summary["warnings"].(float64) < 1 { // preflight warn
		t.Errorf("expected >=1 warning, got %v", summary)
	}
}

func shutdownFailing(t *testing.T, code string, failing func(deps *Dependencies)) {
	t.Helper()
	deps, shutdown := readyzDeps()
	switch code {
	case CodeShutdownActive:
		shutdown.Store(true)
	default:
		failing(&deps)
	}
	h := NewHandler(time.Now(), deps)
	rec, body := doGet(t, h, "/readyz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%s: status = %d want 503", code, rec.Code)
	}
	if body["status"] != StatusNotReady || body["ready"] != false {
		t.Errorf("%s: body wrong: %v", code, body)
	}
	summary := body["summary"].(map[string]any)
	failed := summary["failingChecks"].([]any)
	if len(failed) == 0 {
		t.Errorf("%s: failingChecks empty", code)
	}
}

func TestReadyzShutdownActive503(t *testing.T) {
	shutdownFailing(t, CodeShutdownActive, nil)
}

func TestReadyzPreflightFailed503(t *testing.T) {
	shutdownFailing(t, CodePreflightFailed, func(deps *Dependencies) {
		deps.PreflightSnapshot = func() *PreflightReport {
			return &PreflightReport{Status: StatusFail, Checks: []Check{{
				Name: "env", Status: StatusFail, Required: true, Code: CodeEnvMissing,
			}}}
		}
	})
}

func TestReadyzPreflightNotRunWarn(t *testing.T) {
	deps, _ := readyzDeps()
	deps.PreflightSnapshot = func() *PreflightReport { return nil }
	h := NewHandler(time.Now(), deps)
	rec, body := doGet(t, h, "/readyz")
	if rec.Code != http.StatusOK {
		t.Fatalf("PREFLIGHT_NOT_RUN must stay 200, got %d", rec.Code)
	}
	if body["status"] != StatusDegraded {
		t.Errorf("status = %v want degraded", body["status"])
	}
}

func TestReadyzQueueSaturated503(t *testing.T) {
	shutdownFailing(t, CodeQueueSaturated, func(deps *Dependencies) {
		deps.QueueStatuses = func() []QueueStatus {
			return []QueueStatus{{Name: "yt_dlp_queue", Active: 4, Max: 4, Saturated: true}}
		}
	})
}

func TestReadyzQueueNearCapacity200(t *testing.T) {
	deps, _ := readyzDeps()
	deps.QueueStatuses = func() []QueueStatus {
		return []QueueStatus{{Name: "yt_dlp_queue", Active: 4, Max: 5, NearCapacity: true}}
	}
	h := NewHandler(time.Now(), deps)
	rec, body := doGet(t, h, "/readyz")
	if rec.Code != http.StatusOK {
		t.Fatalf("QUEUE_NEAR_CAPACITY must stay 200, got %d", rec.Code)
	}
	if body["status"] != StatusDegraded {
		t.Errorf("status = %v want degraded", body["status"])
	}
}

func TestReadyzWhatsAppStates(t *testing.T) {
	cases := []struct {
		state     string
		wantCode  int
		wantStamp string
	}{
		{WAConnected, http.StatusOK, StatusReady},
		{WAPairing, http.StatusOK, StatusDegraded},
		{WADisconnected, http.StatusServiceUnavailable, StatusNotReady},
	}
	for _, tc := range cases {
		deps, _ := readyzDeps()
		deps.WhatsAppState = func() string { return tc.state }
		h := NewHandler(time.Now(), deps)
		rec, body := doGet(t, h, "/readyz")
		if rec.Code != tc.wantCode || body["status"] != tc.wantStamp {
			t.Errorf("wa=%q: got %d/%v want %d/%v", tc.state, rec.Code, body["status"], tc.wantCode, tc.wantStamp)
		}
	}
}

func TestReadyzStorePingFails503(t *testing.T) {
	deps, _ := readyzDeps()
	deps.StorePing = func() error { return errors.New("db down") }
	h := NewHandler(time.Now(), deps)
	rec, body := doGet(t, h, "/readyz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("store fail must 503, got %d", rec.Code)
	}
	if body["status"] != StatusNotReady {
		t.Errorf("status = %v", body["status"])
	}
}

// TestReadyzComputesSnapshotOnce pins the status/body consistency contract: a
// second probe that flips the result must never change the code while the body
// still says ready (the old code computed the status and the body separately).
func TestReadyzComputesSnapshotOnce(t *testing.T) {
	deps, _ := readyzDeps()
	var pings atomic.Int64
	deps.StorePing = func() error {
		if pings.Add(1) == 1 {
			return nil
		}
		return errors.New("db down on second probe")
	}
	h := NewHandler(time.Now(), deps)
	rec, body := doGet(t, h, "/readyz")
	if got := pings.Load(); got != 1 {
		t.Fatalf("store pinged %d times, want 1", got)
	}
	if rec.Code != http.StatusOK || body["ready"] != true || body["status"] != StatusReady {
		t.Fatalf("code/body disagree: code=%d ready=%v status=%v", rec.Code, body["ready"], body["status"])
	}
}

func TestHealthDetailsCacheHit(t *testing.T) {
	deps, _ := readyzDeps()
	probes := &atomic.Int64{}
	deps.PreflightSnapshot = func() *PreflightReport {
		probes.Add(1)
		return &PreflightReport{Status: StatusPass}
	}
	h := NewHandler(time.Now(), deps)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health?details=1", nil))
			if rec.Code != http.StatusOK {
				t.Errorf("details status = %d", rec.Code)
			}
		}()
	}
	wg.Wait()
	if got := probes.Load(); got != 1 {
		t.Errorf("readiness computed %d times across rapid calls, want exactly 1 (cache)", got)
	}

	memory := func() map[string]any {
		rec, body := doGet(t, h, "/health?details=1")
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		mem, _ := body["memory"].(map[string]any)
		if mem == nil {
			t.Fatalf("memory snapshot missing: %v", body)
		}
		for _, k := range []string{"allocBytes", "heapInuseBytes", "sysBytes", "numGoroutine", "numGC"} {
			if _, ok := mem[k]; !ok {
				t.Errorf("memory missing %q: %v", k, mem)
			}
		}
		if body["readiness"] == nil {
			t.Error("readiness snapshot missing in details")
		}
		return mem
	}
	memory()
}

func TestNotFoundAndMethodFallback(t *testing.T) {
	h := NewHandler(time.Now(), passDeps())
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/nope"},
		{http.MethodPost, "/health"},
		{http.MethodPost, "/readyz"},
		{http.MethodPut, "/livez"},
		{http.MethodDelete, "/health"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d want 404", tc.method, tc.path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `"status":"not_found"`) {
			t.Errorf("%s %s body = %q want not_found", tc.method, tc.path, rec.Body.String())
		}
	}
}
