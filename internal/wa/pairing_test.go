package wa

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/store"
)

// fakeCodeClient is a scriptable CodeClient.
type fakeCodeClient struct {
	mu       sync.Mutex
	calls    int
	script   []error // errors per call; nil = success
	codes    []string
	lastCall string
}

var errRateLimited = errors.New("companion hello iq failed (429: rate-overlimit)")

func (f *fakeCodeClient) RequestPairCode(_ context.Context, phone string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastCall = phone
	i := f.calls
	f.calls++
	if i < len(f.script) {
		return "", f.script[i]
	}
	if i < len(f.codes) {
		return f.codes[i], nil
	}
	return "ABCD1234", nil
}

func shortInterval() PairOptions {
	return PairOptions{
		Mode:          "code",
		Phone:         "628123456789",
		RetryInterval: 10 * time.Millisecond,
		RetryMax:      8,
	}
}

func TestPairCodeSuccess(t *testing.T) {
	fc := &fakeCodeClient{}
	opts := shortInterval()
	opts.CodeClient = fc
	p := NewPairManager(opts)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go p.Run(ctx)

	// Wait for the first attempt to land. A minted code is code_issued, NOT
	// paired — the phone still has to type it.
	deadline := time.Now().Add(time.Second)
	for p.Status() != "code_issued" && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if p.Status() != "code_issued" {
		t.Fatalf("status = %q, want code_issued", p.Status())
	}
	p.mu.Lock()
	code := p.code
	p.mu.Unlock()
	if code != "ABCD1234" {
		t.Fatalf("code = %q, want ABCD1234", code)
	}
	if fc.lastCall != "628123456789" {
		t.Fatalf("phone = %q", fc.lastCall)
	}
	// Only a real PairSuccess may mark the session paired.
	p.MarkPaired()
	if p.Status() != "paired" {
		t.Fatalf("status after MarkPaired = %q, want paired", p.Status())
	}
}

func TestPairCode429FallsBackToQR(t *testing.T) {
	// Rate-limited for the whole test (initial + all retries) — the QR fallback
	// stays live the entire time.
	script := make([]error, 12)
	for i := range script {
		script[i] = errRateLimited
	}
	fc := &fakeCodeClient{script: script}
	opts := shortInterval()
	opts.CodeClient = fc
	opts.QRPNGPath = filepath.Join(t.TempDir(), "auth", "wa-qr.png")
	p := NewPairManager(opts)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go p.Run(ctx)

	// Push a QR as the server would during code pairing.
	p.PushQR("2@" + "AAAA")
	deadline := time.Now().Add(time.Second)
	for qrWritten(p) == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if qrWritten(p) == 0 {
		t.Fatal("QR PNG was not written after 429 fallback")
	}
	if _, err := os.Stat(opts.QRPNGPath); err != nil {
		t.Fatalf("QR PNG missing: %v", err)
	}
	if p.Status() != "rate_limited_qr_fallback" {
		t.Fatalf("status = %q, want rate_limited_qr_fallback", p.Status())
	}
	// PNG must be a real QR bitmap with restrictive perms.
	info, _ := os.Stat(opts.QRPNGPath)
	if info.Size() == 0 {
		t.Fatal("QR PNG is empty")
	}
	// Windows does not enforce POSIX perms; on POSIX the file must be 0600.
	if os.Getenv("GOOS_TEST_POSIX") == "1" && info.Mode().Perm() != 0o600 {
		t.Fatalf("QR PNG perms = %o, want 600", info.Mode().Perm())
	}
}

func TestPairRetryCaps(t *testing.T) {
	fc := &fakeCodeClient{script: []error{
		errRateLimited, errRateLimited, errRateLimited, errRateLimited,
	}}
	opts := shortInterval()
	opts.RetryMax = 2
	opts.CodeClient = fc
	p := NewPairManager(opts)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go p.Run(ctx)

	// RetryMax=2 → 1 initial + 2 retries, then the loop stops re-polling.
	deadline := time.Now().Add(time.Second)
	for fc.callCount() < 3 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // allow any excess retry to fire
	if got := fc.callCount(); got != 3 {
		t.Fatalf("code attempts = %d, want 3 (1 initial + RetryMax=2)", got)
	}
}

func TestPairQRModeNeverRequestsCode(t *testing.T) {
	fc := &fakeCodeClient{}
	opts := shortInterval()
	opts.Mode = "qr"
	opts.CodeClient = fc
	p := NewPairManager(opts)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	go p.Run(ctx)
	time.Sleep(100 * time.Millisecond)

	if fc.callCount() != 0 {
		t.Fatalf("qr mode requested a code %d times", fc.callCount())
	}
	if p.Status() != "qr_only" {
		t.Fatalf("status = %q, want qr_only", p.Status())
	}
}

func TestPairWriteQRSequential(t *testing.T) {
	opts := shortInterval()
	opts.Mode = "qr"
	opts.QRPNGPath = filepath.Join(t.TempDir(), "wa-qr.png")
	p := NewPairManager(opts)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go p.Run(ctx)

	// Multiple rapid rotations: each must land as a fresh valid PNG.
	for i := 0; i < 3; i++ {
		p.PushQR("2@ROT" + string(rune('A'+i)))
	}
	deadline := time.Now().Add(time.Second)
	for qrWritten(p) < 3 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if got := qrWritten(p); got != 3 {
		t.Fatalf("qrWrites = %d, want 3 (no rotation dropped)", got)
	}
}

// qrWritten reads the pairing supervisor's PNG write counter.
func qrWritten(p *PairManager) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.qrWrites
}

func TestWriteQRPNGAtomicReplace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "wa-qr.png")
	if err := WriteQRPNG("2@FIRST", path); err != nil {
		t.Fatalf("first write: %v", err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read first: %v", err)
	}
	if err := WriteQRPNG("2@SECOND", path); err != nil {
		t.Fatalf("replace write: %v", err)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read second: %v", err)
	}
	if string(first) == string(second) {
		t.Fatal("replace write produced identical bytes for different payloads")
	}
	// No temp files left behind.
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("expected only the QR PNG, got %d entries", len(entries))
	}
}

func TestIsRateLimited(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("companion hello iq failed (429: rate-overlimit)"), true},
		{errors.New("rate-overlimit"), true},
		{errors.New("some other failure"), false},
	}
	for _, tc := range cases {
		if got := IsRateLimited(tc.err); got != tc.want {
			t.Fatalf("IsRateLimited(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func (f *fakeCodeClient) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// TestPairRunStopsOnRealPairSuccess proves the loop is stopped by a genuine
// PairSuccess (MarkPaired), not by a minted code: after code_issued the loop
// keeps serving QR rotations until ctx ends OR a real pairing arrives, and
// MarkPaired alone makes Run return with the context still alive.
func TestPairRunStopsOnRealPairSuccess(t *testing.T) {
	fc := &fakeCodeClient{}
	opts := shortInterval()
	opts.CodeClient = fc
	p := NewPairManager(opts)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() { defer close(runDone); p.Run(ctx) }()

	deadline := time.Now().Add(time.Second)
	for p.Status() != "code_issued" && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if p.Status() != "code_issued" {
		t.Fatalf("status = %q, want code_issued before pairing completes", p.Status())
	}

	// A minted code must NOT end the loop: it is still running.
	select {
	case <-runDone:
		t.Fatal("Run returned on code issuance, before any real PairSuccess")
	case <-time.After(50 * time.Millisecond):
	}

	p.MarkPaired() // the real PairSuccess
	select {
	case <-runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after a real PairSuccess")
	}
	if p.Status() != "paired" {
		t.Fatalf("status after PairSuccess = %q, want paired", p.Status())
	}
}

// TestPairEarlyPairSuccessSkipsCodeRequest proves a genuine PairSuccess that
// lands BEFORE Run starts makes Run return immediately: it must not overwrite
// the paired status and must not request a link code the phone no longer needs.
func TestPairEarlyPairSuccessSkipsCodeRequest(t *testing.T) {
	fc := &fakeCodeClient{}
	opts := shortInterval()
	opts.CodeClient = fc
	p := NewPairManager(opts)

	p.MarkPaired() // PairSuccess arrived before Run

	runDone := make(chan struct{})
	go func() { defer close(runDone); p.Run(context.Background()) }()
	select {
	case <-runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return early after an already-complete pairing")
	}
	if got := p.Status(); got != "paired" {
		t.Fatalf("status = %q, want paired (Run must not downgrade it)", got)
	}
	if fc.callCount() != 0 {
		t.Fatalf("Run requested %d link codes after a real PairSuccess, want 0", fc.callCount())
	}
}

// TestPairRetainsInitialQRBeforeRun proves a QR that arrives before Run starts
// is buffered (qrCh) and still written once the loop begins — the first QR is
// never discarded. This is what lets Boot install the manager before
// ConnectContext while starting Run only afterwards.
func TestPairRetainsInitialQRBeforeRun(t *testing.T) {
	opts := shortInterval()
	opts.Mode = "qr"
	opts.QRPNGPath = filepath.Join(t.TempDir(), "wa-qr.png")
	p := NewPairManager(opts)

	// Server pushes the very first QR while Run is not yet started.
	p.PushQR("2@FIRSTBEFORE")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go p.Run(ctx)

	deadline := time.Now().Add(time.Second)
	for qrWritten(p) == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if got := qrWritten(p); got == 0 {
		t.Fatal("the QR pushed before Run started was discarded")
	}
	if _, err := os.Stat(opts.QRPNGPath); err != nil {
		t.Fatalf("QR PNG missing for the pre-Run rotation: %v", err)
	}
}

func TestPairQRsTakeTurnsAndExpire(t *testing.T) {
	p := NewPairManager(PairOptions{Mode: "qr"})

	take := func() string {
		select {
		case qr := <-p.qrCh:
			return qr
		case <-time.After(2 * time.Second):
			t.Fatal("no QR came")
			return ""
		}
	}
	p.showQRs(t.Context(), []string{"one,old", "two,old"}, 300*time.Millisecond, 30*time.Millisecond)
	first := take()
	p.mu.Lock()
	p.code, p.lastQR = "ABCDEFGH", first
	p.mu.Unlock()
	p.SwapSecret("old", "new")
	if got := []string{take(), take()}; got[0] != "one,new" || got[1] != "two,new" {
		t.Fatalf("after a new secret = %v", got)
	}
	s := &Service{pairMgr: p}
	deadline := time.Now().Add(2 * time.Second)
	for code, qr, _ := s.Pairing(); code+qr != ""; code, qr, _ = s.Pairing() {
		if time.Now().After(deadline) {
			t.Fatalf("still shown: %q %q", code, qr)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if _, _, waiting := s.Pairing(); !waiting {
		t.Fatal("not waiting to be linked any more")
	}
}

func TestLinkingAsksForAllHistoryKept(t *testing.T) {
	for days, want := range map[int]uint32{0: allHistoryDays, 90: 90, 9999: allHistoryDays} {
		askFullHistory(days)
		cfg := store.DeviceProps.GetHistorySyncConfig()
		if !store.DeviceProps.GetRequireFullSync() || cfg.GetFullSyncDaysLimit() != want || cfg.GetFullSyncSizeMbLimit() == 0 || cfg.GetStorageQuotaMb() == 0 {
			t.Fatalf("%d days = %+v", days, cfg)
		}
	}
}
