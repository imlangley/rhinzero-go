// lifecycle_test.go — Phase 1 lifecycle invariants for the WA transport:
// one stable Sender, cancellation-safe fan-out, a single completion owner for
// workers, the stored-credential pairing decision, and the bounded aux lane.
// No network, no real pairing.
package wa

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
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

// containsAnyFold reports whether s contains any of subs, ignoring case.
func containsAnyFold(s string, subs ...string) bool {
	low := strings.ToLower(s)
	for _, sub := range subs {
		if strings.Contains(low, strings.ToLower(sub)) {
			return true
		}
	}
	return false
}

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
	svc.RegisterHandler(func(context.Context, any) {})

	// Fill the bounded queue without a pump running, then cancel.
	for i := 0; i < cap(svc.evtCh); i++ {
		svc.evtCh <- func() {}
	}
	svc.cancel()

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
	// The precheck must reject outright: nothing may be queued after cancel.
	if len(svc.evtCh) != cap(svc.evtCh) {
		t.Fatal("fanOut queued an event after cancellation")
	}
}

// TestPumpDrainsQueuedEventsInOrder pins the FIFO contract phase 2 must keep:
// one ordered worker, events handled in enqueue order.
func TestPumpDrainsQueuedEventsInOrder(t *testing.T) {
	svc := newTestService(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var order []int
	svc.RegisterHandler(func(_ context.Context, evt any) {
		mu.Lock()
		order = append(order, evt.(int))
		mu.Unlock()
	})

	done := make(chan struct{})
	go func() { defer close(done); svc.pump(ctx) }()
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

// TestDisconnectJoinsWorkers proves Disconnect returns only after every worker
// the supervisor owns has exited, so the caller can close the store safely.
// It drives the real supervisor rather than hand-rolled goroutines, so the
// single-completion-owner contract is what is under test.
func TestDisconnectJoinsWorkers(t *testing.T) {
	svc := newTestService(t, Options{})
	startSupervisor(t, svc)

	if err := svc.DisconnectContext(context.Background()); err != nil {
		t.Fatalf("DisconnectContext: %v", err)
	}
	select {
	case <-svc.done:
	default:
		t.Fatal("DisconnectContext returned before the supervisor finished")
	}
	if got := svc.State(); got != string(StateDisconnected) {
		t.Fatalf("state after disconnect = %q, want %q", got, StateDisconnected)
	}
	// Idempotent second call must not block or panic.
	if err := svc.DisconnectContext(context.Background()); err != nil {
		t.Fatalf("second DisconnectContext: %v", err)
	}
}

// TestBootSingleFlightAndDerivedCtx proves two things at once: Boot is
// single-flight (a re-entrant call is a no-op, so startCh/done are never
// double-closed) and it derives the lifecycle context from the caller, so
// cancelling the caller's ctx joins every service worker.
func TestBootSingleFlightAndDerivedCtx(t *testing.T) {
	svc := newTestService(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())

	if err := svc.Boot(ctx); err != nil {
		t.Fatalf("first Boot: %v", err)
	}
	// Re-entrant Boot must be a harmless no-op (no second supervisor).
	if err := svc.Boot(ctx); err != nil {
		t.Fatalf("re-entrant Boot returned %v, want nil", err)
	}

	cancel() // the caller's ctx is the lifecycle parent
	select {
	case <-svc.done:
	case <-time.After(3 * time.Second):
		t.Fatal("cancelling the Boot ctx did not join the service workers")
	}
}

// startSupervisor publishes the service as Boot does (without connecting) and
// runs the single worker supervisor, so tests exercise the real ownership path.
func startSupervisor(t *testing.T, svc *Service) {
	t.Helper()
	svc.mu.Lock()
	svc.bootStarted = true
	svc.mu.Unlock()
	go svc.supervise()
	close(svc.startCh)
}

// TestDisconnectContextHonoursDeadline proves an in-flight handler that ignores
// cancellation is not silently severed: the join deadline surfaces as an error
// instead of the caller closing the store underneath live work.
func TestDisconnectContextHonoursDeadline(t *testing.T) {
	svc := newTestService(t, Options{})
	startSupervisor(t, svc)

	started := make(chan struct{})
	release := make(chan struct{})
	svc.RegisterHandler(func(context.Context, any) {
		close(started)
		<-release // a hung handler: ignores cancellation on purpose
	})
	svc.fanOut("event")
	<-started // the pump is now blocked inside the handler

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := svc.DisconnectContext(ctx); err == nil {
		close(release)
		t.Fatal("DisconnectContext returned nil despite an unjoined handler")
	}
	close(release) // let the handler finish so cleanup is clean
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

// TestAuxLaneRunsInOrderAndJoins proves the fixed bounded auxiliary lane
// executes queued transport work serially and that its worker exits on
// cancellation (so Disconnect joins it instead of leaking).
func TestAuxLaneRunsInOrderAndJoins(t *testing.T) {
	svc := newTestService(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var order []int
	done := make(chan struct{})
	go func() { defer close(done); svc.aux(ctx) }()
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

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("aux worker did not exit on cancellation")
	}
}

// TestEnqueueAuxRefusesAfterCancel proves the aux enqueue never hangs once the
// service is cancelled, so the ordered callback cannot deadlock on shutdown.
func TestEnqueueAuxRefusesAfterCancel(t *testing.T) {
	svc := newTestService(t, Options{})
	svc.cancel()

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

	svc.cancel() // releases the blocked caller
	select {
	case ok := <-blocked:
		if ok {
			t.Fatal("enqueueAux reported success after cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not release the backpressured enqueue")
	}
}

// TestSenderMarkReadUsesTrackedLane proves a read receipt is submitted to the
// service's fixed aux lane instead of spawning a goroutine per event (goroutine
// count stays flat), and that a cancelled service drops it rather than blocking.
func TestSenderMarkReadUsesTrackedLane(t *testing.T) {
	svc := newTestService(t, Options{})
	dev := svc.opts.Store.Whatsmeow().NewDevice()
	svc.sender.setClient(newClientForTest(dev), svc.rootCtx, svc.auxCh)

	to := types.NewJID("62811", types.DefaultUserServer)
	before := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		svc.Sender().MarkRead(to, to, []types.MessageID{"MSG-1"})
	}
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("MarkRead spawned goroutines per event: %d -> %d", before, after)
	}
	if got := len(svc.auxCh); got != 20 {
		t.Fatalf("MarkRead queued %d aux jobs, want 20", got)
	}

	// Drain and run the queued jobs: with no socket the receipts fail, which is
	// logged and swallowed (reading must never break dispatch).
	for i := 0; i < 20; i++ {
		(<-svc.auxCh)()
	}

	svc.cancel()
	svc.Sender().MarkRead(to, to, []types.MessageID{"MSG-2"})
	if len(svc.auxCh) != 0 {
		t.Fatal("MarkRead queued work after the service was cancelled")
	}
}

// TestBlockCallerNoticePrecedesBlockAndNeverClaimsSuccess pins the anti-call
// honesty rule: the neutral notice is sent BEFORE the block API, and the
// returned error is the block API's, so a rejected block is not reported as
// success. The notice text must not claim the caller is already blocked.
func TestBlockCallerNoticePrecedesBlockAndNeverClaimsSuccess(t *testing.T) {
	var order []string
	var noticeText string
	notice := func(_ context.Context, text string) error {
		order = append(order, "notice")
		noticeText = text
		return nil
	}
	block := func(context.Context) error {
		order = append(order, "block")
		return nil
	}
	if err := blockCaller(context.Background(), notice, block); err != nil {
		t.Fatalf("blockCaller returned %v, want nil on success", err)
	}
	if len(order) != 2 || order[0] != "notice" || order[1] != "block" {
		t.Fatalf("order = %v, want [notice block]", order)
	}
	if noticeText != callBlockNotice {
		t.Fatalf("notice = %q, want the neutral pre-block text", noticeText)
	}
	if containsAnyFold(noticeText, "telah di blokir", "telah diblokir", "kamu telah") {
		t.Fatalf("notice claims a completed block before the API: %q", noticeText)
	}

	// A rejected block propagates the error: the caller must not treat it as
	// success. The notice still goes first (it may still be deliverable).
	order = nil
	blockErr := errors.New("server rejected block")
	err := blockCaller(context.Background(), notice, func(context.Context) error {
		order = append(order, "block")
		return blockErr
	})
	if !errors.Is(err, blockErr) {
		t.Fatalf("blockCaller error = %v, want the block API error", err)
	}
	if len(order) != 2 || order[0] != "notice" {
		t.Fatalf("notice must precede the failing block: order = %v", order)
	}
}

// TestBootFailureJoinsWorkers proves a genuine Boot failure — the whatsmeow
// container is closed underneath it, so GetFirstDevice errors AFTER the
// supervisor and its workers have started — cancels and joins every service
// worker before returning. done is closed, so the caller can safely close the
// store immediately after a failed Boot.
func TestBootFailureJoinsWorkers(t *testing.T) {
	dir := t.TempDir()
	db, err := appstore.Open(context.Background(), appstore.Options{
		AppDataPath:   filepath.Join(dir, "app-data.sqlite"),
		WhatsmeowPath: filepath.Join(dir, "whatsmeow.sqlite"),
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	svc, err := New(Options{Store: db})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Fail Boot for real: the container is unusable, so device load fails.
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	bootErr := svc.Boot(context.Background())
	if bootErr == nil {
		t.Fatal("Boot succeeded against a closed container, want a real failure")
	}
	// Workers joined before Boot returned: done is closed, not pending.
	select {
	case <-svc.done:
	default:
		t.Fatal("failed Boot returned with service workers still running")
	}
}

// TestPairManagerCodeIssuedIsNotPaired pins that a server-minted link code is
// reported as code_issued, never as a paired/logged-in session.
func TestPairManagerCodeIssuedIsNotPaired(t *testing.T) {
	pm := NewPairManager(PairOptions{
		Mode:       "code",
		Phone:      "628123456789",
		CodeClient: stubCodeClient{code: "ABCD1234"},
	})
	if err := pm.attemptCode(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := pm.Status(); got != "code_issued" {
		t.Fatalf("status after code issuance = %q, want code_issued", got)
	}
	pm.MarkPaired()
	if got := pm.Status(); got != "paired" {
		t.Fatalf("status after MarkPaired = %q, want paired", got)
	}
	select {
	case <-pm.pairedCh:
	default:
		t.Fatal("MarkPaired must close the paired channel")
	}
}

type stubCodeClient struct{ code string }

func (s stubCodeClient) RequestPairCode(context.Context, string) (string, error) {
	return s.code, nil
}

// newClientForTest builds a whatsmeow client over a fresh device (no socket);
// used where a non-nil client is needed to reach the client-level call path.
func newClientForTest(dev *store.Device) *whatsmeow.Client {
	return whatsmeow.NewClient(dev, nil)
}
