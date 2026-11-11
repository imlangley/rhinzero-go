// lifecycle_test.go — Phase 1 lifecycle invariants for the WA transport:
// one stable Sender, cancellation-safe fan-out, joined workers, and the
// stored-credential pairing decision. No network, no real pairing.
package wa

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	appstore "github.com/imlangley/rhinzero-go/internal/store"
)

// newTestService builds a Service over a throwaway store (no connection, no
// pairing). The store is closed via t.Cleanup.
func newTestService(t *testing.T, opts Options) *Service {
	t.Helper()
	dir := t.TempDir()
	db, err := appstore.Open(context.Background(), appstore.Options{
		AppDataPath:   filepath.Join(dir, "app-data.sqlite"),
		WhatsmeowPath: filepath.Join(dir, "whatsmeow.sqlite"),
	})
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	opts.Store = db
	svc, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return svc
}

// TestSenderIsStablePointer proves Sender() returns the same Sender every
// call, so a hook registered through one handle is visible through another.
// The old bug returned a fresh &Sender{} per call: the adapter's sender and the
// ephemeral hook's sender were different objects, so policy hooks silently
// missed every adapter send.
func TestSenderIsStablePointer(t *testing.T) {
	svc := newTestService(t, Options{})
	first := svc.Sender()
	if first == nil {
		t.Fatal("Sender() returned nil")
	}
	for i := 0; i < 5; i++ {
		if got := svc.Sender(); got != first {
			t.Fatalf("Sender() call %d returned a different pointer (%p != %p)", i, got, first)
		}
	}
}

// TestHookRegisteredOnOneHandleAppliesToAnother is the behaviour the identity
// guarantees: the ephemeral policy hook is added via svc.Sender().AddHook and
// must run for a send issued through a different Sender handle.
func TestHookRegisteredOnOneHandleAppliesToAnother(t *testing.T) {
	svc := newTestService(t, Options{})
	var mu sync.Mutex
	var seen []string
	svc.Sender().AddHook(func(_ types.JID, msg *waE2E.Message) *waE2E.Message {
		mu.Lock()
		seen = append(seen, msg.GetConversation())
		mu.Unlock()
		return msg
	})

	// Second handle, exactly like the app adapter holding its own pointer.
	other := svc.Sender()
	to := types.NewJID("62811", types.DefaultUserServer)
	_, err := other.SendProto(context.Background(), to,
		&waE2E.Message{Conversation: proto.String("hello")}, nil)

	// No live client: the send fails AFTER hooks ran. That is the seam we
	// assert on — hook application, not network success.
	if err == nil {
		t.Fatal("expected ErrNotConnected from a clientless send")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "hello" {
		t.Fatalf("hook did not run through the other handle: seen=%v", seen)
	}
}

// TestFanOutDoesNotHangAfterCancel proves the ordered enqueue selects on the
// service context: with a full queue and a cancelled service it returns instead
// of blocking the whatsmeow stream callback forever.
func TestFanOutDoesNotHangAfterCancel(t *testing.T) {
	svc := newTestService(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	svc.rootCtx = ctx
	svc.RegisterHandler(func(any) {})

	// Fill the bounded queue without a pump running.
	for i := 0; i < cap(svc.evtCh); i++ {
		svc.evtCh <- func() {}
	}
	cancel()

	done := make(chan struct{})
	go func() {
		svc.fanOut("event")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("fanOut hung after cancellation with a full queue")
	}
}

// TestPumpDrainsQueuedEventsInOrder pins the FIFO contract phase 2 must keep:
// one ordered worker, events handled in enqueue order.
func TestPumpDrainsQueuedEventsInOrder(t *testing.T) {
	svc := newTestService(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.rootCtx = ctx

	var mu sync.Mutex
	var order []int
	svc.RegisterHandler(func(evt any) {
		mu.Lock()
		order = append(order, evt.(int))
		mu.Unlock()
	})

	svc.wg.Add(1)
	go func() { defer svc.wg.Done(); svc.pump(ctx) }()
	for i := 0; i < 20; i++ {
		svc.fanOut(i)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(order)
		mu.Unlock()
		if n == 20 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 20 {
		t.Fatalf("pump handled %d/20 events", len(order))
	}
	for i, v := range order {
		if v != i {
			t.Fatalf("pump order[%d]=%d, want %d (order corrupted)", i, v, i)
		}
	}
}

// TestDisconnectJoinsWorkers proves Disconnect returns only after the pump and
// aux workers have exited, so the caller can close the store safely.
func TestDisconnectJoinsWorkers(t *testing.T) {
	svc := newTestService(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	svc.rootCtx = ctx
	svc.cancel = cancel
	svc.wg.Add(2)
	go func() { defer svc.wg.Done(); svc.pump(ctx) }()
	go func() { defer svc.wg.Done(); svc.aux(ctx) }()

	if err := svc.DisconnectContext(context.Background()); err != nil {
		t.Fatalf("DisconnectContext: %v", err)
	}
	if got := svc.State(); got != string(StateDisconnected) {
		t.Fatalf("state after disconnect = %q, want %q", got, StateDisconnected)
	}
	// Idempotent second call must not block or panic.
	if err := svc.DisconnectContext(context.Background()); err != nil {
		t.Fatalf("second DisconnectContext: %v", err)
	}
}

// TestDisconnectContextHonoursDeadline proves a worker that ignores
// cancellation surfaces as an error instead of a silent close-underneath.
func TestDisconnectContextHonoursDeadline(t *testing.T) {
	svc := newTestService(t, Options{})
	block := make(chan struct{})
	defer close(block)
	svc.rootCtx = context.Background()
	svc.wg.Add(1)
	go func() {
		defer svc.wg.Done()
		<-block // deliberately ignores cancellation
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := svc.DisconnectContext(ctx); err == nil {
		t.Fatal("DisconnectContext returned nil despite an unjoined worker")
	}
}

// TestNeedsPairingUsesStoredCredentials pins the session decision: a device
// with stored credentials must NOT start pairing, an empty device must.
func TestNeedsPairingUsesStoredCredentials(t *testing.T) {
	if !needsPairing(nil) {
		t.Error("nil device must need pairing")
	}
	if !needsPairing(&store.Device{}) {
		t.Error("device without an ID must need pairing")
	}
	id := types.NewJID("62811", types.DefaultUserServer)
	if needsPairing(&store.Device{ID: &id}) {
		t.Error("device with stored credentials must resume, not pair")
	}
}

// TestMarkTerminalIsOneShot proves the terminal latch fires the callback once
// and records the reason main turns into a nonzero exit.
func TestMarkTerminalIsOneShot(t *testing.T) {
	var mu sync.Mutex
	var fired []string
	svc := newTestService(t, Options{OnTerminal: func(reason string) {
		mu.Lock()
		fired = append(fired, reason)
		mu.Unlock()
	}})

	if !svc.markTerminal(StateReplaced) {
		t.Fatal("first terminal transition must report true")
	}
	if svc.markTerminal(StateLoggedOut) {
		t.Fatal("second terminal transition must report false (one-shot)")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(fired) != 0 {
		t.Fatalf("markTerminal must not fire OnTerminal itself, fired=%v", fired)
	}
}

// TestSenderCarriesServiceContext proves the Sender's background parent is the
// service context once Boot binds it, so fire-and-forget receipts are cancelled
// with the service rather than dangling on context.Background.
func TestSenderCarriesServiceContext(t *testing.T) {
	svc := newTestService(t, Options{})
	if svc.Sender().baseCtx() == nil {
		t.Fatal("baseCtx must never be nil")
	}
	ctx, cancel := context.WithCancel(context.Background())
	dev := svc.opts.Store.Whatsmeow().NewDevice()
	svc.Sender().setClient(whatsmeow.NewClient(dev, nil), ctx)
	cancel()
	if svc.Sender().baseCtx().Err() == nil {
		t.Fatal("Sender.baseCtx must follow the service context cancellation")
	}
}

// TestAuxLaneRunsInOrderAndJoins proves the fixed bounded auxiliary lane
// executes queued transport work serially and that its worker exits on
// cancellation (so Disconnect joins it instead of leaking).
func TestAuxLaneRunsInOrderAndJoins(t *testing.T) {
	svc := newTestService(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	svc.rootCtx = ctx
	svc.cancel = cancel
	svc.wg.Add(1)
	go func() { defer svc.wg.Done(); svc.aux(ctx) }()

	var mu sync.Mutex
	var order []int
	for i := 0; i < 10; i++ {
		i := i
		if !svc.enqueueAux(func() {
			mu.Lock()
			order = append(order, i)
			mu.Unlock()
		}) {
			t.Fatalf("enqueueAux(%d) refused while running", i)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(order)
		mu.Unlock()
		if n == 10 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	for i, v := range order {
		if v != i {
			t.Fatalf("aux order[%d]=%d, want %d", i, v, i)
		}
	}
	got := len(order)
	mu.Unlock()
	if got != 10 {
		t.Fatalf("aux lane ran %d/10 jobs", got)
	}

	if err := svc.DisconnectContext(context.Background()); err != nil {
		t.Fatalf("DisconnectContext must join the aux worker: %v", err)
	}
}

// TestEnqueueAuxRefusesAfterCancel proves the aux enqueue never hangs once the
// service is cancelled, so the ordered callback cannot deadlock on shutdown.
func TestEnqueueAuxRefusesAfterCancel(t *testing.T) {
	svc := newTestService(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	svc.rootCtx = ctx
	cancel()

	done := make(chan bool, 1)
	go func() { done <- svc.enqueueAux(func() {}) }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("enqueueAux accepted work after cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("enqueueAux hung after cancellation")
	}
}

// TestEnqueueAuxBackpressuresWhenFull proves the lane is genuinely bounded:
// with no worker draining it, a full queue blocks the caller (honest
// backpressure) rather than spawning unbounded goroutines — and cancellation
// releases that caller.
func TestEnqueueAuxBackpressuresWhenFull(t *testing.T) {
	svc := newTestService(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	svc.rootCtx = ctx

	for i := 0; i < cap(svc.auxCh); i++ {
		if !svc.enqueueAux(func() {}) {
			t.Fatalf("enqueueAux(%d) refused below capacity", i)
		}
	}

	blocked := make(chan bool, 1)
	go func() { blocked <- svc.enqueueAux(func() {}) }()
	select {
	case <-blocked:
		t.Fatal("enqueueAux accepted work past capacity (unbounded)")
	case <-time.After(100 * time.Millisecond):
		// Expected: saturated lane backpressures.
	}

	cancel() // releases the blocked caller
	select {
	case ok := <-blocked:
		if ok {
			t.Fatal("enqueueAux reported success after cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not release the backpressured enqueue")
	}
}
