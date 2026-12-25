package health

import (
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/buildinfo"
)

// Readiness status values (v1 readiness-check contract).
const (
	StatusLive     = "live"
	StatusHealthy  = "healthy"
	StatusReady    = "ready"
	StatusDegraded = "degraded"
	StatusNotReady = "not_ready"
	StatusNotFound = "not_found"
)

// Readiness codes (v1 health/readiness codes).
const (
	CodeShutdownActive   = "SHUTDOWN_ACTIVE"
	CodePreflightFailed  = "PREFLIGHT_FAILED"
	CodePreflightWarn    = "PREFLIGHT_WARN"
	CodePreflightNotRun  = "PREFLIGHT_NOT_RUN"
	CodeQueueNear        = "QUEUE_NEAR_CAPACITY"
	CodeQueueSaturated   = "QUEUE_SATURATED"
	CodeWhatsAppPairing  = "WHATSAPP_PAIRING"
	CodeWhatsAppDown     = "WHATSAPP_DISCONNECTED"
	CodeStoreUnavailable = "STORE_UNAVAILABLE"
)

// WhatsApp connection states reported by the provider hook.
const (
	WAConnected    = "connected"
	WAPairing      = "pairing"
	WADisconnected = "disconnected"
)

// DefaultReadinessTTL bounds how often /health?details=1 recomputes readiness
// (matches v1 HEALTH_READINESS_CACHE_MS=30000), so rapid detail polling cannot
// DoS subprocess probes.
const DefaultReadinessTTL = 30 * time.Second

// Dependencies carries the optional provider hooks the handler consults.
type Dependencies struct {
	// IsShuttingDown reports whether shutdown/drain is active.
	IsShuttingDown func() bool
	// WhatsAppState returns "" | connected | pairing | disconnected.
	WhatsAppState func() string
	// StorePing pings the DB; a non-nil error marks the store check failed.
	StorePing func() error
	// PreflightSnapshot returns the last preflight report (nil = not run).
	PreflightSnapshot func() *PreflightReport
	// QueueStatuses reports per-queue load.
	QueueStatuses func() []QueueStatus
	// ReadinessTTL overrides DefaultReadinessTTL.
	ReadinessTTL time.Duration
}

// QueueStatus is one queue's load snapshot.
type QueueStatus struct {
	Name         string `json:"name"`
	Active       int    `json:"active"`
	Queued       int    `json:"queued"`
	Max          int    `json:"max"`
	Saturated    bool   `json:"saturated"`    // 100% -> fail/503
	NearCapacity bool   `json:"nearCapacity"` // >=80% -> warn/degraded
}

// Handler serves /health, /livez and /readyz.
type Handler struct {
	startedAt time.Time
	version   string
	commit    string
	ttl       time.Duration
	deps      Dependencies

	mu       sync.Mutex
	cached   *ReadinessSnapshot
	cachedAt time.Time
}

// NewHandler builds the health handler. startedAt anchors the uptime field.
func NewHandler(startedAt time.Time, deps Dependencies) *Handler {
	ver, commit, _ := buildinfo.Summary()
	ttl := deps.ReadinessTTL
	if ttl <= 0 {
		ttl = DefaultReadinessTTL
	}
	return &Handler{startedAt: startedAt, version: ver, commit: commit, ttl: ttl, deps: deps}
}

// CachedSnapshot returns the last computed readiness snapshot without forcing a
// recompute: cached metadata and summary only, never probe details. It returns
// nil until /health?details=1 or /readyz has produced one. Checks (and their
// Details maps, which may hold error text or paths) are omitted, and
// FailingChecks is copied, so callers cannot read or mutate cached probe data.
func (h *Handler) CachedSnapshot() *ReadinessSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cached == nil {
		return nil
	}
	src := h.cached
	out := &ReadinessSnapshot{
		Status:      src.Status,
		Ready:       src.Ready,
		Uptime:      src.Uptime,
		GeneratedAt: src.GeneratedAt,
		Version:     src.Version,
		Commit:      src.Commit,
	}
	out.Summary.Checks = src.Summary.Checks
	out.Summary.Failed = src.Summary.Failed
	out.Summary.Warnings = src.Summary.Warnings
	if len(src.Summary.FailingChecks) > 0 {
		out.Summary.FailingChecks = append([]string(nil), src.Summary.FailingChecks...)
	}
	return out
}

// ReadinessSnapshot is the /readyz body (v1 contract + v2 version/commit).
type ReadinessSnapshot struct {
	Status      string `json:"status"` // ready | degraded | not_ready
	Ready       bool   `json:"ready"`
	Uptime      int64  `json:"uptime"`
	GeneratedAt string `json:"generatedAt"`
	Version     string `json:"version"`
	Commit      string `json:"commit"`
	Summary     struct {
		Checks        int      `json:"checks"`
		Failed        int      `json:"failed"`
		Warnings      int      `json:"warnings"`
		FailingChecks []string `json:"failingChecks"`
	} `json:"summary"`
	Checks []ReadinessCheck `json:"checks"`
}

// ReadinessCheck is one readiness result (v1 makeReadinessCheck shape).
type ReadinessCheck struct {
	Name    string         `json:"name"`
	Status  string         `json:"status"` // pass | warn | fail
	OK      bool           `json:"ok"`
	Code    string         `json:"code,omitempty"`
	Message string         `json:"message,omitempty"`
	Details map[string]any `json:"details"`
}

// MemorySnapshot is the /health?details=1 memory block.
type MemorySnapshot struct {
	AllocBytes     uint64 `json:"allocBytes"`
	HeapInuseBytes uint64 `json:"heapInuseBytes"`
	SysBytes       uint64 `json:"sysBytes"`
	AllocMiB       int    `json:"allocMiB"`
	HeapInuseMiB   int    `json:"heapInuseMiB"`
	SysMiB         int    `json:"sysMiB"`
	NumGoroutine   int    `json:"numGoroutine"`
	NumGC          uint32 `json:"numGC"`
}

// HealthResponse is the /health body (v1 contract + v2 detail block).
type HealthResponse struct {
	Status    string             `json:"status"`
	Uptime    int64              `json:"uptime"`
	Version   string             `json:"version,omitempty"`
	Commit    string             `json:"commit,omitempty"`
	Memory    *MemorySnapshot    `json:"memory,omitempty"`
	Readiness *ReadinessSnapshot `json:"readiness,omitempty"`
}

// LivezResponse is the /livez body (v1 contract + v2 goroutines).
type LivezResponse struct {
	Status      string           `json:"status"`
	Uptime      int64            `json:"uptime"`
	GeneratedAt string           `json:"generatedAt"`
	Checks      []ReadinessCheck `json:"checks"`
}

// ServeHTTP implements the exact v1 HTTP contract: GET-only, anything else is
// 404 {"status":"not_found"} so existing probes behave identically.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"status": StatusNotFound})
		return
	}
	switch r.URL.Path {
	case "/health":
		h.serveHealth(w, r)
	case "/livez":
		h.serveLivez(w, r)
	case "/readyz":
		// Compute once: the status code and body must describe the same snapshot.
		body := h.readyz()
		status := http.StatusServiceUnavailable
		if body.Ready {
			status = http.StatusOK
		}
		writeJSONStatus(w, status, body)
	default:
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"status": StatusNotFound})
	}
}

func (h *Handler) uptime() int64 {
	return int64(time.Since(h.startedAt).Seconds())
}

func (h *Handler) serveHealth(w http.ResponseWriter, r *http.Request) {
	resp := HealthResponse{Status: StatusHealthy, Uptime: h.uptime()}
	q := r.URL.Query()
	if q.Get("details") == "1" || q.Get("details") == "true" {
		resp.Version = h.version
		resp.Commit = h.commit
		resp.Memory = memorySnapshot()
		resp.Readiness = h.readinessSnapshot(false)
	}
	writeJSONStatus(w, http.StatusOK, resp)
}

func (h *Handler) serveLivez(w http.ResponseWriter, _ *http.Request) {
	resp := LivezResponse{
		Status:      StatusLive,
		Uptime:      h.uptime(),
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Checks: []ReadinessCheck{{
			Name:   "process",
			Status: StatusPass,
			OK:     true,
			Details: map[string]any{
				"pid":        os.Getpid(),
				"uptime":     h.uptime(),
				"goroutines": runtime.NumGoroutine(),
			},
		}},
	}
	writeJSONStatus(w, http.StatusOK, resp)
}

func (h *Handler) readyz() *ReadinessSnapshot {
	return h.readinessSnapshot(true) // v1: /readyz forces recompute
}

// readinessSnapshot computes (force) or returns the TTL-cached readiness body.
func (h *Handler) readinessSnapshot(force bool) *ReadinessSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !force && h.cached != nil && time.Since(h.cachedAt) < h.ttl {
		return h.cached
	}

	// Serialize a cold refresh so concurrent detail requests share one snapshot.
	snap := h.computeReadiness()
	h.cached, h.cachedAt = snap, time.Now()
	return snap
}

func (h *Handler) computeReadiness() *ReadinessSnapshot {
	var checks []ReadinessCheck

	// shutdown — fail -> 503
	shuttingDown := h.deps.IsShuttingDown != nil && h.deps.IsShuttingDown()
	if shuttingDown {
		checks = append(checks, ReadinessCheck{
			Name: "shutdown", Status: StatusFail, OK: false,
			Code:    CodeShutdownActive,
			Message: "Runtime shutdown or drain is active.",
			Details: map[string]any{"isShuttingDown": true},
		})
	} else {
		checks = append(checks, ReadinessCheck{
			Name: "shutdown", Status: StatusPass, OK: true,
			Details: map[string]any{"isShuttingDown": false},
		})
	}

	// preflight
	checks = append(checks, h.preflightCheck())

	// whatsapp (optional provider hook)
	if h.deps.WhatsAppState != nil {
		checks = append(checks, whatsAppCheck(h.deps.WhatsAppState()))
	}

	// store (optional DB ping hook)
	if h.deps.StorePing != nil {
		if err := h.deps.StorePing(); err != nil {
			checks = append(checks, ReadinessCheck{
				Name: "store", Status: StatusFail, OK: false,
				Code:    CodeStoreUnavailable,
				Message: "Store ping failed.",
				Details: map[string]any{"err": err.Error()},
			})
		} else {
			checks = append(checks, ReadinessCheck{Name: "store", Status: StatusPass, OK: true})
		}
	}

	// queues
	if h.deps.QueueStatuses != nil {
		for _, q := range h.deps.QueueStatuses() {
			checks = append(checks, queueCheck(q))
		}
	}

	body := &ReadinessSnapshot{
		Uptime:      h.uptime(),
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Version:     h.version,
		Commit:      h.commit,
		Checks:      checks,
	}
	for _, c := range checks {
		body.Summary.Checks++
		switch c.Status {
		case StatusFail:
			body.Summary.Failed++
			body.Summary.FailingChecks = append(body.Summary.FailingChecks, c.Name)
		case StatusWarn:
			body.Summary.Warnings++
		}
	}
	body.Ready = body.Summary.Failed == 0
	body.Status = StatusNotReady
	if body.Ready {
		body.Status = StatusReady
		if body.Summary.Warnings > 0 {
			body.Status = StatusDegraded
		}
	}
	return body
}

func (h *Handler) preflightCheck() ReadinessCheck {
	if h.deps.PreflightSnapshot == nil {
		return ReadinessCheck{
			Name: "preflight", Status: StatusWarn, OK: true,
			Code:    CodePreflightNotRun,
			Message: "Runtime preflight snapshot is not available yet.",
			Details: map[string]any{"available": false},
		}
	}
	snap := h.deps.PreflightSnapshot()
	if snap == nil {
		return ReadinessCheck{
			Name: "preflight", Status: StatusWarn, OK: true,
			Code:    CodePreflightNotRun,
			Message: "Runtime preflight snapshot is not available yet.",
			Details: map[string]any{"available": false},
		}
	}
	if preflightHasRequiredFailure(snap) {
		return ReadinessCheck{
			Name: "preflight", Status: StatusFail, OK: false,
			Code:    CodePreflightFailed,
			Message: "Runtime preflight has required failures.",
			Details: map[string]any{"status": snap.Status, "checks": len(snap.Checks)},
		}
	}
	if snap.Status == StatusWarn {
		return ReadinessCheck{
			Name: "preflight", Status: StatusWarn, OK: true,
			Code:    CodePreflightWarn,
			Message: "Runtime preflight has warnings.",
			Details: map[string]any{"status": snap.Status},
		}
	}
	return ReadinessCheck{
		Name: "preflight", Status: StatusPass, OK: true,
		Details: map[string]any{"status": snap.Status},
	}
}

func preflightHasRequiredFailure(r *PreflightReport) bool {
	if r.Status == StatusFail {
		return true
	}
	for _, c := range r.Checks {
		if c.Required && c.Status == StatusFail {
			return true
		}
	}
	return false
}

func whatsAppCheck(state string) ReadinessCheck {
	switch state {
	case "", WAConnected:
		return ReadinessCheck{
			Name: "whatsapp", Status: StatusPass, OK: true,
			Details: map[string]any{"state": state},
		}
	case WAPairing:
		return ReadinessCheck{
			Name: "whatsapp", Status: StatusWarn, OK: true,
			Code: CodeWhatsAppPairing, Message: "WhatsApp is pairing.",
			Details: map[string]any{"state": state},
		}
	default: // disconnected
		return ReadinessCheck{
			Name: "whatsapp", Status: StatusFail, OK: false,
			Code: CodeWhatsAppDown, Message: "WhatsApp is disconnected.",
			Details: map[string]any{"state": state},
		}
	}
}

func queueCheck(q QueueStatus) ReadinessCheck {
	details := map[string]any{
		"active": q.Active,
		"queued": q.Queued,
		"max":    q.Max,
		"state":  "available",
	}
	if q.Saturated {
		details["state"] = "full"
		return ReadinessCheck{
			Name: q.Name, Status: StatusFail, OK: false,
			Code: CodeQueueSaturated, Message: q.Name + " is saturated.",
			Details: details,
		}
	}
	if q.NearCapacity {
		details["state"] = "near_capacity"
		return ReadinessCheck{
			Name: q.Name, Status: StatusWarn, OK: true,
			Code: CodeQueueNear, Message: q.Name + " is near capacity.",
			Details: details,
		}
	}
	return ReadinessCheck{Name: q.Name, Status: StatusPass, OK: true, Details: details}
}

func memorySnapshot() *MemorySnapshot {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	const mib = 1 << 20
	return &MemorySnapshot{
		AllocBytes:     ms.Alloc,
		HeapInuseBytes: ms.HeapInuse,
		SysBytes:       ms.Sys,
		AllocMiB:       int(ms.Alloc / mib),
		HeapInuseMiB:   int(ms.HeapInuse / mib),
		SysMiB:         int(ms.Sys / mib),
		NumGoroutine:   runtime.NumGoroutine(),
		NumGC:          ms.NumGC,
	}
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
