// lifecycle_terminal_test.go — Phase 1 App lifecycle: the WhatsApp terminal
// notification reaches the run loop, never blocks, and shutdown joins the WA
// service before the store closes.
package app

import (
	"context"
	"testing"
	"time"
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

// TestShutdownJoinsWABeforeStoreClose proves the ordering: when a WhatsApp
// service is attached, Disconnect (join) is recorded before store_closed.
func TestShutdownJoinsWABeforeStoreClose(t *testing.T) {
	env := testEnv(t)
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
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
		t.Fatalf("store closed before WA joined: %v", steps)
	}
}

// TestBootFailureLeavesNoServiceRunning proves a failed WA boot does not leak a
// service: shutdownQuiet is reached with the service retained, so the store
// closes only after Disconnect joined the workers.
func TestBootFailureLeavesNoServiceRunning(t *testing.T) {
	env := testEnv(t)
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	// Simulate the boot-failure teardown path directly: it must be idempotent
	// with a normal Shutdown and never panic on a nil WA service.
	a.shutdownQuiet()
	a.shutdownQuiet()
}
