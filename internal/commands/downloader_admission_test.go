package commands

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media"
)

// admissionProbeExec wraps an exec runner: it records a nested admission probe
// and can hold the staging phase open so the test can observe the grant. opened
// (entered staging) and gate (released by the test) have separate idempotent
// closers so opening the gate can never be swallowed by the open signal.
type admissionProbeExec struct {
	inner       download.ExecRunner
	probe       func(ctx context.Context) error
	errs        chan error
	opened      chan struct{}
	gate        chan struct{}
	openOnce    func()
	releaseOnce func()
}

func newAdmissionProbeExec(inner download.ExecRunner, probe func(context.Context) error) *admissionProbeExec {
	e := &admissionProbeExec{
		inner:  inner,
		probe:  probe,
		errs:   make(chan error, 1),
		opened: make(chan struct{}),
		gate:   make(chan struct{}),
	}
	e.openOnce = sync.OnceFunc(func() { close(e.opened) })
	e.releaseOnce = sync.OnceFunc(func() { close(e.gate) })
	return e
}

func (e *admissionProbeExec) releaseGate() { e.releaseOnce() }

func (e *admissionProbeExec) Run(ctx context.Context, opts download.ExecOptions) (string, string, error) {
	if hasArg(opts.Args, "--dump-single-json") {
		return e.inner.Run(ctx, opts)
	}
	if err := e.probe(ctx); err != nil {
		select {
		case e.errs <- err:
		default:
		}
		return "", "", err
	}
	select {
	case e.errs <- nil:
	default:
	}
	if e.gate != nil {
		e.openOnce()
		select {
		case <-e.gate:
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
	}
	return e.inner.Run(ctx, opts)
}

// TestDownloadPayloadGrantIsReentrant proves the shared payload grant scoped to
// a context is a no-op for nested acquisitions and is released exactly once.
func TestDownloadPayloadGrantIsReentrant(t *testing.T) {
	ctx, release, err := media.AcquirePayload(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Bounded so a regression to a blocking second acquisition fails the test
	// instead of hanging it; the value marker survives WithTimeout.
	nestedCtx, cancel := context.WithTimeout(ctx, time.Second)
	release2, err := media.AcquireDownloadRAM(nestedCtx)
	cancel()
	if err != nil {
		t.Fatalf("nested acquisition on the granted ctx must be reentrant: %v", err)
	}
	release2()
	release()
}

// TestLargeDownloadHoldsPayloadAdmissionBeforeStaging proves a job allowed above
// the buffered cap takes the shared payload slot BEFORE its subprocess starts:
// the runner's nested RAM admission is reentrant, an outside job cannot take the
// slot while staging, and the grant is released when the job ends.
func TestLargeDownloadHoldsPayloadAdmissionBeforeStaging(t *testing.T) {
	probe := newAdmissionProbeExec(&fakeDownloadExec{}, func(ctx context.Context) error {
		release, err := media.AcquireDownloadRAM(ctx)
		if err == nil {
			release()
		}
		return err
	})
	prev := downloadExec
	downloadExec = func() download.ExecRunner { return probe }
	t.Cleanup(func() { downloadExec = prev })
	t.Cleanup(probe.releaseGate)

	d := newDownloadDeps(t, &fakeMedia{})
	// A short job budget keeps a broken admission from hanging the test until
	// the default chain budget expires.
	jobCtx, cancelJob := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelJob()
	done := make(chan error, 1)
	go func() {
		done <- d.downloadAndSend(jobCtx, "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("ytmp4"))
	}()

	select {
	case <-probe.opened:
	case err := <-done:
		t.Fatalf("job ended before the runner reached the staging gate (nested admission blocked or job failed): %v", err)
	}
	// While the runner is held inside staging the grant must be held: an
	// outside acquisition cannot take it inside this short window.
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 20*time.Millisecond)
	_, rel, err := media.AcquirePayload(waitCtx)
	cancelWait()
	if err == nil {
		rel()
		t.Fatal("the payload grant was not held while the large job staged")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("outside acquisition err = %v, want the grant to stay held", err)
	}

	probeErr := <-probe.errs // sent before the staging gate opened
	probe.releaseGate()
	jobErr := <-done
	if probeErr != nil {
		t.Fatalf("nested RAM admission inside the large job is not reentrant: %v", probeErr)
	}
	if jobErr != nil {
		t.Fatalf("downloadAndSend: %v", jobErr)
	}
	// The grant must be free again once the job is done.
	afterCtx, cancelAfter := context.WithTimeout(context.Background(), 500*time.Millisecond)
	_, release, err := media.AcquirePayload(afterCtx)
	cancelAfter()
	if err != nil {
		t.Fatalf("payload grant leaked after the job: %v", err)
	}
	release()
}

// TestLargeDownloadWaitBoundedByChainBudget proves a large job waiting for the
// payload slot fails on the chain deadline instead of waiting forever outside it.
func TestLargeDownloadWaitBoundedByChainBudget(t *testing.T) {
	prev := download.ChainBudget
	download.ChainBudget = 20 * time.Millisecond
	t.Cleanup(func() { download.ChainBudget = prev })

	held, release, err := media.AcquirePayload(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	_ = held

	fake := withFakeExec(t)
	d := newDownloadDeps(t, &fakeMedia{})
	err = d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("ytmp4"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded from the bounded wait", err)
	}
	if len(fake.calls) != 0 {
		t.Fatal("a job without the payload slot started a subprocess")
	}
	if entries, derr := os.ReadDir(d.TempDir); derr != nil || len(entries) != 0 {
		t.Fatalf("staging happened without the grant: entries=%v err=%v", entries, derr)
	}
}

// TestLargeDownloadWaitHonorsJobDeadline proves the same bounded wait also ends
// when the job's own context deadline expires first.
func TestLargeDownloadWaitHonorsJobDeadline(t *testing.T) {
	held, release, err := media.AcquirePayload(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	_ = held

	fake := withFakeExec(t)
	d := newDownloadDeps(t, &fakeMedia{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err = d.downloadAndSend(ctx, "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("ytmp4"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if len(fake.calls) != 0 {
		t.Fatal("a job without the payload slot started a subprocess")
	}
}

// TestBulkDownloadKeepsTheBulkCap proves the gallery lane (and its yt-dlp
// fallback) still runs with the 200 MB buffered per-file cap.
func TestBulkDownloadKeepsTheBulkCap(t *testing.T) {
	fake := withFakeExec(t)
	d := newDownloadDeps(t, &fakeMedia{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.downloadAndSend(ctx, "chat", "", "https://www.tiktok.com/@fixture/photo/1", planImage); err != nil {
		t.Fatalf("bulk download: %v", err)
	}
	// Whichever resolver ran (gallery primary or the yt-dlp fallback), the bulk
	// cap the job was admitted with is what reached the CLI.
	carried := false
	for _, args := range fake.calls {
		if argValue(args, "--filesize-max") == "200000000" || argValue(args, "--max-filesize") == "200000000" {
			carried = true
		}
	}
	if !carried {
		t.Fatalf("no invocation carried the 200000000-byte bulk cap: %v", fake.calls)
	}
}

// TestDownloadResolverUpgradeKeepsTheAdmittedCap proves a gallery-planned job that
// falls back to yt-dlp becomes a video but never stages more than the bulk cap
// the job was admitted with.
func TestDownloadResolverUpgradeKeepsTheAdmittedCap(t *testing.T) {
	d := &Deps{TempDir: t.TempDir()}
	e := d.newDownloadEngine(t.TempDir(), "https://example.com/x", "", download.PlanForURL("https://example.com/x"), planImage, download.PlatformTikTok)
	plan := e.planForResolver(download.ResolverYTDLP)
	if plan.kind != dlVideo {
		t.Fatalf("upgraded kind = %v, want video", plan.kind)
	}
	if plan.maxBytes != planImage.maxBytes || plan.maxBytes != media.MaxDownloadBytes {
		t.Fatalf("upgraded maxBytes = %d, want the admitted bulk cap %d", plan.maxBytes, planImage.maxBytes)
	}
}

// TestDownloadGrowthBelowCapIsNotOversize proves a file that produced one byte
// past its stat size while still under the cap reports a concurrent change, and
// only an at-cap file reports the over-cap lower bound.
func TestDownloadGrowthBelowCapIsNotOversize(t *testing.T) {
	err := grewWhileReading(10, 20)
	if err == nil || errors.Is(err, download.ErrFileTooLarge) {
		t.Fatalf("grewWhileReading(10, 20) = %v, want a change error, not an over-cap", err)
	}
	atCap := grewWhileReading(20, 20)
	var size *media.SizeError
	if !errors.Is(atCap, download.ErrFileTooLarge) || !errors.As(atCap, &size) || !size.Minimum || size.Size != 21 {
		t.Fatalf("grewWhileReading(20, 20) = %v, want an at-least 21-byte over-cap error", atCap)
	}
	if !strings.Contains(size.Hint(), "setidaknya") {
		t.Fatalf("hint = %q, want a lower bound qualifier", size.Hint())
	}
}
