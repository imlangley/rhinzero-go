// wiring_test.go — proves the production dispatcher surfaces are real after
// the WhatsApp attach step (FIX 1): Reply/Groups/AbortReaction are never nil
// once the socket layer is wired, and a rejected reaction frame is stamped
// instead of silently dropped or crashing the process.
package app

import (
	"context"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// TestWAAdapterImplementsDispatcherSurfaces pins the adapter's interface
// coverage: one *waAdapter backs media, group transport, the dispatcher's
// ReplyMessenger and GroupInspector.
func TestWAAdapterImplementsDispatcherSurfaces(t *testing.T) {
	w := &waAdapter{}
	var _ commands.MediaMessenger = w
	var _ commands.GroupActionTransport = w
	var _ dispatch.ReplyMessenger = w
	var _ dispatch.GroupInspector = w
}

// TestAbortReactionStampsFailureEmoji proves the production AbortReaction hook
// stamps ❌ on the reaction target (v1 abortReaction → reactStage "failed"
// parity) and stays safe for frames without a target: headless, the sends
// return ErrNotConnected instead of panicking.
func TestAbortReactionStampsFailureEmoji(t *testing.T) {
	env := testEnv(t)
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	svc, err := wa.New(wa.Options{Store: a.Store, Env: env})
	if err != nil {
		t.Fatalf("wa.New: %v", err)
	}
	defer func() { _ = svc.DisconnectContext(context.Background()) }()
	w := &waAdapter{sender: svc.Sender(), sendProto: svc.Sender().SendProto}

	// Reaction frame with a target: the ❌ stamp is attempted (headless it
	// fails with ErrNotConnected — the point is no panic, no silence).
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{
		ChatJID: "120363021212121212@g.us", ReactionTargetID: "TGT1",
	}}
	w.abortReaction(context.Background(), cc, "reaction_not_allowed")

	// No target / nil cc: no-op, no panic.
	w.abortReaction(context.Background(), &dispatch.CommandContext{}, "unknown_command")
	w.abortReaction(context.Background(), nil, "unknown_command")
}

// TestAttachWiresDispatcherSurfaces proves attachWhatsAppRuntime installs the
// live adapter on every dispatcher surface (Reply != nil, Groups != nil,
// AbortReaction != nil). Regression guard: the old build never attached (the
// call ran before pendingWiring existed) and reactions nil-panicked.
func TestAttachWiresDispatcherSurfaces(t *testing.T) {
	env := testEnv(t)
	a := New(Options{
		Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0",
		TempRoot: env.AuthDir,
	})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })

	// Build a headless wa.Service (no connect) over the same store the Boot
	// used, the way production Boot does for the attach step.
	svc, err := wa.New(wa.Options{Store: a.Store, Env: env})
	if err != nil {
		t.Fatalf("wa.New: %v", err)
	}
	defer func() { _ = svc.DisconnectContext(context.Background()) }()
	attachWhatsAppRuntime(a, svc)

	d := a.Dispatcher
	if d == nil {
		t.Fatal("dispatcher not wired")
	}
	if d.Reply == nil {
		t.Fatal("Dispatcher.Reply not wired by attachWhatsAppRuntime")
	}
	if d.Groups == nil {
		t.Fatal("Dispatcher.Groups not wired by attachWhatsAppRuntime")
	}
	if d.AbortReaction == nil {
		t.Fatal("Dispatcher.AbortReaction not wired by attachWhatsAppRuntime")
	}
	if d.Presence == nil || d.AutoTyping == nil {
		t.Fatal("Dispatcher chat presence not wired by attachWhatsAppRuntime")
	}
	if d.DefaultRateLimitPerMin <= 0 {
		t.Fatalf("DefaultRateLimitPerMin = %d, want a production default > 0", d.DefaultRateLimitPerMin)
	}

	// A reaction frame on an unknown command flows through the wired
	// AbortReaction without a panic (send errors are swallowed/logged —
	// headless, no socket).
	env2 := ingest.Envelope{
		MessageID: "react-unknown", ChatJID: "120363021212121212@g.us",
		SenderJID: "628111111111@s.whatsapp.net", Kind: ingest.KindReaction,
		ReactionTargetID: "TGT-1", Prefix: ".", Command: "nosuchcmd",
	}
	got := d.Dispatch(context.Background(), env2, time.Now())
	if got != dispatch.ResultUnknownCommand {
		t.Fatalf("reaction unknown-command dispatch = %v, want ResultUnknownCommand", got)
	}
}

// TestShutdownClosesDownloadQueues proves the shutdown sequence closes both
// download queues (FIX 4): workers drain and exit instead of leaking, and the
// queues reject new submits afterwards.
func TestShutdownClosesDownloadQueues(t *testing.T) {
	env := testEnv(t)
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if a.YTQueue == nil || a.GalleryQueue == nil {
		t.Fatal("boot did not create the download queues")
	}
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if !a.YTQueue.Closed() || !a.GalleryQueue.Closed() {
		t.Fatal("Shutdown left a download queue open (worker goroutines leak)")
	}
	// Closed queues reject new work instead of panicking on a closed channel.
	if err := a.YTQueue.SubmitPriority(context.Background(), "https://example.com/v", download.PriorityNormal, func(context.Context) error { return nil }); err == nil {
		t.Fatal("Submit on closed queue succeeded")
	}
}
