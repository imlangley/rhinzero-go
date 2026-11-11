package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
)

// testEnv builds a hermetic Env: temp auth dir, random port, pairing off-path.
func testEnv(t *testing.T) config.Env {
	t.Helper()
	env := config.LoadEnv(func(string) (string, bool) { return "", false })
	env.AuthDir = t.TempDir()
	env.WAPhoneNumber = "628123456789"
	env.HealthReadinessCacheTTL = time.Second
	return env
}

// getJSON performs one GET and decodes the body; returns the status code.
func getJSON(t *testing.T, url string, out any) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("decode %s: %v", url, err)
		}
	}
	return resp.StatusCode
}

// TestHermeticLifecycle boots an App headless on a random port, probes all
// three endpoints, shuts down, and asserts the exact shutdown step order.
func TestHermeticLifecycle(t *testing.T) {
	env := testEnv(t)
	a := New(Options{
		Env:          env,
		SkipWhatsApp: true,
		BindAddr:     "127.0.0.1:0",
		TempRoot:     filepath.Join(env.AuthDir, "tmp"),
	})

	bootStart := time.Now()
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	bootElapsed := time.Since(bootStart)
	t.Logf("boot-to-ready: %v", bootElapsed)
	if bootElapsed >= 3*time.Second {
		t.Fatalf("boot-to-ready %v exceeds the 3s budget (Blueprint §7b)", bootElapsed)
	}

	base := fmt.Sprintf("http://%s", a.Addr)

	// /livez — 200 immediately.
	var live map[string]any
	if code := getJSON(t, base+"/livez", &live); code != 200 {
		t.Fatalf("/livez status = %d, want 200", code)
	}
	if live["status"] != "live" {
		t.Fatalf("/livez status field = %v, want live", live["status"])
	}

	// /health?details=1 — 200 with memory + readiness blocks.
	var hp struct {
		Status    string           `json:"status"`
		Version   string           `json:"version"`
		Memory    *json.RawMessage `json:"memory"`
		Readiness *json.RawMessage `json:"readiness"`
	}
	if code := getJSON(t, base+"/health?details=1", &hp); code != 200 {
		t.Fatalf("/health?details=1 status = %d, want 200", code)
	}
	if hp.Status != "healthy" || hp.Memory == nil || hp.Readiness == nil {
		t.Fatalf("/health?details=1 body incomplete: %+v", hp)
	}

	// /readyz — 200 ready or degraded (optional deps like ffmpeg may warn).
	var ready struct {
		Status string `json:"status"`
		Ready  bool   `json:"ready"`
	}
	if code := getJSON(t, base+"/readyz", &ready); code != 200 {
		t.Fatalf("/readyz status = %d (body: %+v), want 200", code, ready)
	}
	if ready.Status != "ready" && ready.Status != "degraded" {
		t.Fatalf("/readyz status = %q, want ready|degraded", ready.Status)
	}

	// Trigger shutdown asynchronously; /readyz must flip to 503 while the
	// HTTP server is still draining.
	done := make(chan error, 1)
	go func() { done <- a.Shutdown(context.Background()) }()

	// Poll until the shutdown flag shows on /readyz (flip is immediate, but
	// don't race the goroutine start).
	shutdownSeen := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(base + "/readyz")
		if err != nil {
			break // server already gone
		}
		body := map[string]any{}
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode == 503 {
			if body["status"] == "not_ready" {
				checks, _ := body["checks"].([]any)
				for _, c := range checks {
					cm, _ := c.(map[string]any)
					if cm["code"] == "SHUTDOWN_ACTIVE" {
						shutdownSeen = true
					}
				}
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !shutdownSeen {
		t.Fatal("/readyz never reported 503 SHUTDOWN_ACTIVE during shutdown")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
	case <-time.After(ShutdownBound + 5*time.Second):
		t.Fatal("Shutdown did not finish in time")
	}

	// Exact shutdown step order (v1: flag → timers → WA → store → HTTP).
	want := []string{"flag", "janitor_stopped", "wa_disconnected", "store_closed", "http_stopped"}
	got := a.Steps()
	if len(got) != len(want) {
		t.Fatalf("shutdown steps = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("shutdown step %d = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}

	// After shutdown the server is closed: new connections must fail.
	if _, err := http.Get(base + "/livez"); err == nil {
		t.Fatal("expected connection error after shutdown, got none")
	}
}

// TestBootFailsOnCorruptConfig proves ErrConfigInvalidPreserved fails fast and
// the corrupt file is never clobbered.
func TestBootFailsOnCorruptConfig(t *testing.T) {
	env := testEnv(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	corrupt := []byte(`{"owner": [broken`)
	if err := os.WriteFile(cfgPath, corrupt, 0o600); err != nil {
		t.Fatalf("write corrupt config: %v", err)
	}

	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", ConfigPath: cfgPath})
	err := a.Boot(context.Background())
	if err == nil {
		a.shutdownQuiet()
		t.Fatal("Boot should fail on corrupt config")
	}
	if !contains(err.Error(), "invalid JSON preserved") {
		t.Fatalf("error should mention preserved corrupt config, got: %v", err)
	}
	got, readErr := os.ReadFile(cfgPath)
	if readErr != nil || string(got) != string(corrupt) {
		t.Fatalf("corrupt config was modified: %q (err %v)", got, readErr)
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle ||
		len(needle) == 0 || indexOf(haystack, needle) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// TestBootIdempotent asserts a second Boot is a no-op.
func TestBootIdempotent(t *testing.T) {
	env := testEnv(t)
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("first Boot: %v", err)
	}
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("second Boot: %v", err)
	}
	defer a.Shutdown(context.Background())
	if a.HTTPServer == nil || a.Store == nil || a.Janitor == nil {
		t.Fatal("boot did not wire all subsystems")
	}
}
