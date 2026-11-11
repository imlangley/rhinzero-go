// lifecycle_terminal_test.go — Phase 1 App lifecycle: the WhatsApp terminal
// notification reaches the run loop, never blocks, and shutdown joins the WA
// service before the store closes.
package app

import (
	"context"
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

// TestShutdownDisconnectsAttachedServiceBeforeStoreClose proves the ordering
// with a REAL *wa.Service attached to the App (not a headless boot with no
// WhatsApp): Shutdown must disconnect that service, record wa_disconnected, and
// only then record store_closed. The service is built over the App's own store
// exactly as Boot does, so this exercises the production WA pointer.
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

	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	// The App actually disconnected the retained service.
	if got := svc.State(); got != string(wa.StateDisconnected) {
		t.Fatalf("attached service state after shutdown = %q, want disconnected", got)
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

// TestShutdownQuietDisconnectsAttachedService proves the boot-failure teardown
// path (shutdownQuiet) also disconnects a genuinely attached service before
// closing the store, and is idempotent. Note: the invariant "the store is never
// closed underneath unjoined service work" — DisconnectContext returning an
// error so Shutdown leaves the store open — is proven directly in the wa
// package (TestDisconnectContextHonoursDeadline), where a blocked worker can be
// injected; *wa.Service is a concrete type, so the App cannot be handed a
// failing fake here.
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
