package download_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestPrivatePriorityFrameRule(t *testing.T) {
	enabled := config.Env{YTDLPPriority: true}
	dm := ingest.Envelope{ChatJID: "6281@s.whatsapp.net"}
	group := ingest.Envelope{ChatJID: "6281-g@g.us", IsGroup: true}
	if got := commands.DownloadPriorityFor(&enabled, dm); got != download.PriorityPrivate {
		t.Fatalf("DM priority = %d, want private", got)
	}
	if got := commands.DownloadPriorityFor(&enabled, group); got != download.PriorityNormal {
		t.Fatalf("group priority = %d, want normal", got)
	}
	off := config.Env{}
	if got := commands.DownloadPriorityFor(&off, dm); got != download.PriorityNormal {
		t.Fatalf("DM priority with flag off = %d, want normal", got)
	}
}

func queueFullMessage(t *testing.T, name string) string {
	t.Helper()
	q := download.NewQueue(name, 1, 1)
	t.Cleanup(q.Close)
	started, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	if err := q.Submit(context.Background(), "https://example.com/run", func(context.Context) error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("blocker never started")
	}
	if err := q.Submit(context.Background(), "https://example.com/pending", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	err := q.Submit(context.Background(), "https://example.com/full", func(context.Context) error { return nil })
	return commands.DownloadQueueFullMessage(q, err)
}

func TestQueueFullMessagesFollowV1(t *testing.T) {
	yt := queueFullMessage(t, "yt-dlp")
	if yt != "Download lagi penuh (1/1). Coba lagi beberapa menit." {
		t.Fatalf("yt-dlp full message = %q", yt)
	}
	gal := queueFullMessage(t, "gallery-dl")
	if gal != "gallery-dl sedang penuh (1/1). Coba lagi beberapa menit." {
		t.Fatalf("gallery-dl full message = %q", gal)
	}
	if strings.Contains(gal, "Download lagi") {
		t.Fatal("gallery text reused the yt-dlp wording")
	}
}
