package app

import (
	"context"
	"github.com/imlangley/rhinzero-go/internal/download"
	"path/filepath"
	"testing"
)

func TestBootUsesDownloaderQueueLimits(t *testing.T) {
	env := testEnv(t)
	env.YTDLPConcurrency, env.YTDLPMaxQueue = 1, 3
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir, ConfigPath: filepath.Join(env.AuthDir, "absent-config.json")})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		close(release)
		if err := a.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := a.YTQueue.SubmitPriority(context.Background(), "https://example.com/a", download.PriorityNormal, func(context.Context) error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	<-started
	for range 3 {
		if err := a.YTQueue.SubmitPriority(context.Background(), "https://example.com/b", download.PriorityNormal, func(ctx context.Context) error { return ctx.Err() }); err != nil {
			t.Fatal(err)
		}
	}
	status := a.YTQueue.Status()
	if status.Active != 1 || status.Queued != 3 || status.Max != 3 || !status.Saturated {
		t.Fatalf("configured queue limits were ignored: %+v", status)
	}
}
