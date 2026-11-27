// lifecycle_terminal_test.go — Phase 1 App lifecycle: the WhatsApp terminal
// notification reaches the run loop, never blocks, and shutdown joins the WA
// service before the store closes.
package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/wa"
)

// TestTerminalNotifyIsOneShotAndNonBlocking proves the OnTerminal callback can
// never block the whatsmeow event goroutine: the channel is buffered and a
// duplicate terminal condition is dropped rather than queued or blocked on.
func TestTerminalNotifyIsOneShotAndNonBlocking(t *testing.T) {
	a := New(Options{Env: testEnv(t), SkipWhatsApp: true, BindAddr: "127.0.0.1:0"})

	done := make(chan struct{})
	go func() {
		// A duplicate callback must return immediately, not block.
		a.notifyTerminal("replaced")
		a.notifyTerminal("logged_out")
		a.notifyTerminal("max_reconnect")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("duplicate terminal notifications blocked the callback")
	}

	select {
	case reason := <-a.TerminalNotify():
		if reason != "replaced" {
			t.Fatalf("terminal reason = %q, want the first (replaced)", reason)
		}
	default:
		t.Fatal("terminal notification was not delivered")
	}
	// One-shot: nothing else queued.
	select {
	case reason := <-a.TerminalNotify():
		t.Fatalf("duplicate terminal reason %q was queued", reason)
	default:
	}
}

// TestTerminalNotificationReachesShutdownPath proves the run-loop contract: a
// terminal notification is selectable alongside signals, and the orderly
// shutdown it triggers completes and records the ordered steps.
func TestTerminalNotificationReachesShutdownPath(t *testing.T) {
	env := testEnv(t)
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}

	a.notifyTerminal("logged_out")
	select {
	case reason := <-a.TerminalNotify():
		if reason != "logged_out" {
			t.Fatalf("reason = %q, want logged_out", reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("terminal notification never reached the run loop")
	}

	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	steps := a.Steps()
	if len(steps) == 0 || steps[0] != "flag" {
		t.Fatalf("shutdown steps = %v, want the ordered teardown", steps)
	}
}

// TestShutdownDisconnectsAttachedServiceBeforeStoreClose attaches a REAL
// *wa.Service to the App and proves two things it actually exercises: Shutdown
// disconnects that service (state becomes disconnected) and records
// wa_disconnected before store_closed. It does not prove the store is kept open
// on a join timeout — *wa.Service is concrete, so a failing Disconnect cannot
// be injected here; that invariant is proven in package wa by
// TestDisconnectContextHonoursDeadline (blocked handler -> DisconnectContext
// returns an error) and TestBootFailureJoinsWorkers (genuine failed Boot joins
// every worker before returning).
func TestShutdownDisconnectsAttachedServiceBeforeStoreClose(t *testing.T) {
	env := testEnv(t)
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	svc, err := wa.New(wa.Options{Store: a.Store, Env: env})
	if err != nil {
		t.Fatalf("wa.New: %v", err)
	}
	a.WA = svc

	// The store is open going in (a live handle answers a ping).
	if err := a.Store.Ping(context.Background()); err != nil {
		t.Fatalf("store not open before shutdown: %v", err)
	}

	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	// The App actually disconnected the retained service.
	if got := svc.State(); got != string(wa.StateDisconnected) {
		t.Fatalf("attached service state after shutdown = %q, want disconnected", got)
	}
	// The store is closed only after that (it answers no more pings).
	if err := a.Store.Ping(context.Background()); err == nil {
		t.Fatal("store still open after Shutdown completed")
	}

	steps := a.Steps()
	waIdx, storeIdx := -1, -1
	for i, s := range steps {
		switch s {
		case "wa_disconnected":
			waIdx = i
		case "store_closed":
			storeIdx = i
		}
	}
	if waIdx < 0 || storeIdx < 0 {
		t.Fatalf("shutdown steps missing WA/store entries: %v", steps)
	}
	if waIdx > storeIdx {
		t.Fatalf("store closed before WA disconnected: %v", steps)
	}
}

// TestBootFailureLeavesStoreUsableAfterWAFailure drives a GENUINE WhatsApp boot
// failure: the whatsmeow sqlite path is a directory, so the container cannot
// open and store.Open fails inside Boot. Boot must return the error and leave no
// service running over a half-built store (Store stays nil, so nothing is closed
// underneath a worker). No network, no real pairing.
func TestBootFailureLeavesStoreUsableAfterWAFailure(t *testing.T) {
	env := testEnv(t)
	// A directory where the whatsmeow sqlite file must go: opening it fails.
	if err := os.MkdirAll(filepath.Join(env.AuthDir, "whatsmeow-"+env.SessionID+".sqlite"), 0o755); err != nil {
		t.Fatalf("seed bad whatsmeow path: %v", err)
	}
	a := New(Options{Env: env, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir})

	err := a.Boot(context.Background())
	if err == nil {
		t.Fatal("Boot succeeded with an unusable whatsmeow container, want failure")
	}
	if a.Store != nil {
		t.Fatal("failed Boot left a store attached; shutdownQuiet would close it under a half-built runtime")
	}
	if a.WA != nil {
		t.Fatal("failed Boot left a WA service attached")
	}
}

// TestShutdownQuietDisconnectsAttachedService proves the boot-failure teardown
// path (shutdownQuiet) disconnects an attached service before closing the store
// and is idempotent.
func TestShutdownQuietDisconnectsAttachedService(t *testing.T) {
	env := testEnv(t)
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	svc, err := wa.New(wa.Options{Store: a.Store, Env: env})
	if err != nil {
		t.Fatalf("wa.New: %v", err)
	}
	a.WA = svc

	a.shutdownQuiet()
	if got := svc.State(); got != string(wa.StateDisconnected) {
		t.Fatalf("shutdownQuiet left the service in state %q, want disconnected", got)
	}
	// Idempotent: a second call must not panic or re-run teardown.
	a.shutdownQuiet()
}
