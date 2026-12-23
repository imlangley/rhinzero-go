package commands

import (
	"context"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
)

func TestDownloadInvalidInputBeforeWork(t *testing.T) {
	fake := withFakeExec(t)
	q := download.NewQueue("guard", 1, 1)
	t.Cleanup(func() { _ = q.CloseContext(context.Background()) })
	deps := &Deps{Queue: q, Media: &fakeMedia{}}
	for _, tc := range []struct {
		url  string
		plan downloadPlan
	}{{"http://127.0.0.1/private", planVideo}, {"https://example.com/audio", planAudioMP3Doc}} {
		cc, reply := extraCommandContext("ytdlp", "", tc.url)
		var usage *dispatch.UsageError
		if err := deps.runDownload(context.Background(), cc, q, tc.plan, "usage"); !errors.As(err, &usage) {
			t.Fatalf("no-work returned %v, want UsageError", err)
		}
		if len(reply.reacts) != 0 || cc.MediaFailed() {
			t.Fatal("bad input performed work or pretended media failed")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cc, reply := extraCommandContext("ytdlp", "", "https://example.com/video")
	if err := deps.runDownload(ctx, cc, q, planVideo, "usage"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled download returned %v", err)
	}
	if len(reply.reacts) != 0 || len(fake.lastArgs()) != 0 {
		t.Fatal("rejected download reached reaction or process")
	}
}
