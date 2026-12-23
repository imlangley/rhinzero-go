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
)

type queueDownloadExec func(context.Context, download.ExecOptions) (string, string, error)

func (f queueDownloadExec) Run(ctx context.Context, opts download.ExecOptions) (string, string, error) {
	return f(ctx, opts)
}

type queueDownloadMedia struct {
	*fakeMedia
	send func(context.Context) error
}

func (m queueDownloadMedia) SendAudio(ctx context.Context, _, _ string, _ []byte, _ bool) error {
	return m.send(ctx)
}

func waitDownloadSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(2 * time.Second):
		t.Fatal("download never reached the expected stage")
	}
}

func waitDownloadResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("download handler did not complete")
		return nil
	}
}

func downloadStillRunning(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		t.Fatalf("handler returned before job cleanup: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
}

func downloadTempCleaned(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("download temp files remain: %v, %v", entries, err)
	}
}

func TestRunDownloadCancellationJoinsCleanup(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		name := "request-cancel"
		if shutdown {
			name = "queue-close"
		}
		t.Run(name, func(t *testing.T) {
			fake := withFakeExec(t)
			started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			downloadExec = func() download.ExecRunner {
				return queueDownloadExec(func(ctx context.Context, opts download.ExecOptions) (string, string, error) {
					if opts.Timeout <= 0 {
						return "", "", errors.New("runner lost its timeout")
					}
					if _, _, err := fake.Run(ctx, opts); err != nil {
						return "", "", err
					}
					close(started)
					<-ctx.Done()
					close(canceled)
					<-release
					return "", "", ctx.Err()
				})
			}
			media := &fakeMedia{}
			deps := newDownloadDeps(t, media)
			q := download.NewQueue("join", 1, 1)
			t.Cleanup(func() { _ = q.CloseContext(context.Background()) })
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cc, _ := extraCommandContext("play", "", "https://www.youtube.com/watch?v=fixture")
			result := make(chan error, 1)
			go func() { result <- deps.runDownload(ctx, cc, q, planAudioM4A, "usage") }()
			waitDownloadSignal(t, started)
			closed := make(chan struct{})
			if shutdown {
				go func() { _ = q.CloseContext(context.Background()); close(closed) }()
			} else {
				cancel()
			}
			waitDownloadSignal(t, canceled)
			downloadStillRunning(t, result)
			entries, err := os.ReadDir(deps.TempDir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("expected held download temp directory: %v, %v", entries, err)
			}
			if shutdown {
				select {
				case <-closed:
					t.Fatal("queue closed before cleanup was released")
				default:
				}
			}
			unblock()
			if err := waitDownloadResult(t, result); !errors.Is(err, context.Canceled) || !cc.MediaFailed() {
				t.Fatalf("canceled result = %v, media failed = %v", err, cc.MediaFailed())
			}
			downloadTempCleaned(t, deps.TempDir)
			if len(media.audios) != 0 {
				t.Fatal("canceled runner sent media")
			}
			if shutdown {
				waitDownloadSignal(t, closed)
			} else if q.Closed() {
				t.Fatal("request cancellation closed the shared queue")
			}
		})
	}
}

func TestRunDownloadCanceledSendWaitsForResult(t *testing.T) {
	failure := errors.New("controlled send failure")
	for _, sendErr := range []error{nil, failure} {
		name := "success-wins-cancel"
		if sendErr != nil {
			name = "failure-cause-preserved"
		}
		t.Run(name, func(t *testing.T) {
			withFakeExec(t)
			started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			media := queueDownloadMedia{fakeMedia: &fakeMedia{}, send: func(ctx context.Context) error {
				close(started)
				<-ctx.Done()
				close(canceled)
				<-release
				return sendErr
			}}
			deps := newDownloadDeps(t, media)
			q := download.NewQueue("send-join", 1, 1)
			t.Cleanup(func() { _ = q.CloseContext(context.Background()) })
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cc, reply := extraCommandContext("play", "", "https://www.youtube.com/watch?v=fixture")
			result := make(chan error, 1)
			go func() { result <- deps.runDownload(ctx, cc, q, planAudioM4A, "usage") }()
			waitDownloadSignal(t, started)
			cancel()
			waitDownloadSignal(t, canceled)
			downloadStillRunning(t, result)
			unblock()
			if err := waitDownloadResult(t, result); !errors.Is(err, sendErr) || cc.MediaFailed() != (sendErr != nil) {
				t.Fatalf("send result = %v, want %v; media failed = %v", err, sendErr, cc.MediaFailed())
			}
			wantReact := download.ReactSuccess
			if sendErr != nil {
				wantReact = download.ReactError
			}
			if len(reply.reacts) != 2 || reply.lastReact() != wantReact {
				t.Fatalf("reactions = %v, want pending then %s", reply.reacts, wantReact)
			}
			downloadTempCleaned(t, deps.TempDir)
		})
	}
}

func TestRunDownloadPanicCompletesAndWorkerSurvives(t *testing.T) {
	for _, sendPanic := range []bool{false, true} {
		name := "executor"
		if sendPanic {
			name = "send"
		}
		t.Run(name, func(t *testing.T) {
			fake := withFakeExec(t)
			media := queueDownloadMedia{fakeMedia: &fakeMedia{}, send: func(context.Context) error {
				panic("private send diagnostics")
			}}
			if !sendPanic {
				downloadExec = func() download.ExecRunner {
					return queueDownloadExec(func(ctx context.Context, opts download.ExecOptions) (string, string, error) {
						if _, _, err := fake.Run(ctx, opts); err != nil {
							return "", "", err
						}
						panic("private executor diagnostics")
					})
				}
			}
			deps := newDownloadDeps(t, media)
			q := download.NewQueue("panic", 1, 1)
			t.Cleanup(func() { _ = q.CloseContext(context.Background()) })
			cc, _ := extraCommandContext("play", "", "https://www.youtube.com/watch?v=fixture")
			result := make(chan error, 1)
			go func() { result <- deps.runDownload(context.Background(), cc, q, planAudioM4A, "usage") }()
			if err := waitDownloadResult(t, result); !errors.Is(err, download.ErrSubprocessFailed) || strings.Contains(err.Error(), "private") || !cc.MediaFailed() {
				t.Fatalf("panic result = %v, media failed = %v", err, cc.MediaFailed())
			}
			downloadTempCleaned(t, deps.TempDir)
			next := make(chan struct{})
			if err := q.SubmitPriority(context.Background(), "https://example.com/next", download.PriorityNormal, func(context.Context) error {
				close(next)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			waitDownloadSignal(t, next)
		})
	}
}

func TestRunDownloadCanceledQueuedJobCompletesWithoutWork(t *testing.T) {
	fake := withFakeExec(t)
	media := &fakeMedia{}
	deps := newDownloadDeps(t, media)
	q := download.NewQueue("queued-cancel", 1, 1)
	t.Cleanup(func() { _ = q.CloseContext(context.Background()) })
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	if err := q.SubmitPriority(context.Background(), "https://example.com/blocker", download.PriorityNormal, func(context.Context) error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitDownloadSignal(t, started)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cc, _ := extraCommandContext("play", "", "https://www.youtube.com/watch?v=fixture")
	result := make(chan error, 1)
	go func() { result <- deps.runDownload(ctx, cc, q, planAudioM4A, "usage") }()
	timeout := time.NewTimer(2 * time.Second)
	defer timeout.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for q.Status().Queued != 1 {
		select {
		case <-tick.C:
		case <-timeout.C:
			t.Fatal("download never entered the wait queue")
		}
	}
	cancel()
	downloadStillRunning(t, result)
	unblock()
	if err := waitDownloadResult(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("queued cancellation result = %v", err)
	}
	if len(fake.lastArgs()) != 0 || len(media.audios) != 0 {
		t.Fatal("canceled queued download ran the executor or sent media")
	}
	downloadTempCleaned(t, deps.TempDir)
}
