package health

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// --- preflight ---

func TestRunPreflightEnvMissing(t *testing.T) {
	report := RunPreflight(context.Background(), PreflightInput{
		Env: map[string]string{},
	})
	if report.Status != StatusFail {
		t.Fatalf("status = %q, want fail", report.Status)
	}
	var env *Check
	for i := range report.Checks {
		if report.Checks[i].Name == "env" {
			env = &report.Checks[i]
		}
	}
	if env == nil || env.Code != CodeEnvMissing || env.Status != StatusFail {
		t.Fatalf("env check wrong: %+v", env)
	}
	if err := report.StrictError(); err == nil {
		t.Fatal("StrictError must be non-nil on required failure")
	}
}

func TestRunPreflightPass(t *testing.T) {
	report := RunPreflight(context.Background(), PreflightInput{
		Env: map[string]string{"WA_PHONE_NUMBER": "6281234567890"},
	})
	if report.Status != StatusPass && report.Status != StatusWarn {
		t.Fatalf("status = %q, want pass/warn", report.Status)
	}
	if err := report.StrictError(); err != nil {
		t.Fatalf("StrictError = %v, want nil", err)
	}
}

func TestRunPreflightConfigMissing(t *testing.T) {
	report := RunPreflight(context.Background(), PreflightInput{
		Env:    map[string]string{"WA_PHONE_NUMBER": "6281234567890"},
		Config: map[string]string{"owner": "x", "cfg": "y"}, // botname missing
	})
	if report.Status != StatusFail {
		t.Fatalf("status = %q, want fail", report.Status)
	}
	found := false
	for _, c := range report.Checks {
		if c.Code == CodeConfigMissing {
			found = true
		}
	}
	if !found {
		t.Fatal("expected PREFLIGHT_CONFIG_MISSING check")
	}
}

func TestRunPreflightTempUnwritable(t *testing.T) {
	// A file path as TempDir forces CreateTemp to fail.
	report := RunPreflight(context.Background(), PreflightInput{
		Env:     map[string]string{"WA_PHONE_NUMBER": "1"},
		TempDir: t.TempDir() + "/file-not-dir",
	})
	found := false
	for _, c := range report.Checks {
		if c.Code == CodeTempUnwritable && c.Status == StatusFail {
			found = true
		}
	}
	if !found {
		t.Fatal("expected PREFLIGHT_TEMP_UNWRITABLE fail check")
	}
}

func TestRunPreflightGoVersion(t *testing.T) {
	report := RunPreflight(context.Background(), PreflightInput{
		Env:       map[string]string{"WA_PHONE_NUMBER": "1"},
		GoVersion: "go1.21.5",
	})
	if report.Status != StatusFail {
		t.Fatalf("old Go must fail, got %q", report.Status)
	}
	found := false
	for _, c := range report.Checks {
		if c.Code == CodeGoVersionUnsupported {
			found = true
		}
	}
	if !found {
		t.Fatal("expected PREFLIGHT_GO_VERSION_UNSUPPORTED")
	}
}

func TestRunPreflightStartupModeWarn(t *testing.T) {
	report := RunPreflight(context.Background(), PreflightInput{
		Env:         map[string]string{"WA_PHONE_NUMBER": "1"},
		StartupMode: "pairing",
	})
	if report.Status != StatusWarn {
		t.Fatalf("status = %q, want warn", report.Status)
	}
	if err := report.StrictError(); err != nil {
		t.Fatalf("warnings must not trip strict mode: %v", err)
	}
}

func TestParseGoVersion(t *testing.T) {
	cases := []struct {
		in         string
		major, min int
		ok         bool
	}{
		{"go1.27.4", 1, 27, true},
		{"1.27", 1, 27, true},
		{"go1.28rc1", 1, 28, true},
		{"garbage", 0, 0, false},
	}
	for _, tc := range cases {
		major, min, ok := parseGoVersion(tc.in)
		if ok != tc.ok || major != tc.major || min != tc.min {
			t.Errorf("parseGoVersion(%q) = %d,%d,%v want %d,%d,%v", tc.in, major, min, ok, tc.major, tc.min, tc.ok)
		}
	}
}

// --- handler plumbing helpers ---

func passDeps() Dependencies {
	return Dependencies{
		PreflightSnapshot: func() *PreflightReport {
			return &PreflightReport{Status: StatusPass}
		},
	}
}

func doGet(t *testing.T, h http.Handler, path string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: body not JSON: %v (%q)", path, err, rec.Body.String())
	}
	return rec, body
}

func TestHealthEndpoint(t *testing.T) {
	h := NewHandler(time.Now(), passDeps())
	rec, body := doGet(t, h, "/health")
	if rec.Code != http.StatusOK {
		t.Fatalf("/health status = %d", rec.Code)
	}
	if body["status"] != StatusHealthy {
		t.Errorf("status = %v", body["status"])
	}
	if _, ok := body["uptime"].(float64); !ok {
		t.Errorf("uptime missing/not number: %v", body["uptime"])
	}
	if _, ok := body["memory"]; ok {
		t.Error("memory must be absent without details=1")
	}
}

func TestLivezEndpoint(t *testing.T) {
	h := NewHandler(time.Now(), passDeps())
	rec, body := doGet(t, h, "/livez")
	if rec.Code != http.StatusOK {
		t.Fatalf("/livez status = %d", rec.Code)
	}
	if body["status"] != StatusLive || body["generatedAt"] == nil {
		t.Errorf("livez body wrong: %v", body)
	}
	checks, ok := body["checks"].([]any)
	if !ok || len(checks) != 1 {
		t.Fatalf("livez checks = %v", body["checks"])
	}
	c, _ := checks[0].(map[string]any)
	details, _ := c["details"].(map[string]any)
	if c["name"] != "process" || c["status"] != "pass" || c["ok"] != true {
		t.Errorf("process check wrong: %v", c)
	}
	if details["pid"] == nil || details["goroutines"] == nil || details["uptime"] == nil {
		t.Errorf("process details missing pid/uptime/goroutines: %v", details)
	}
}
