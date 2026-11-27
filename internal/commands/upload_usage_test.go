package commands

import (
	"context"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestUnconfiguredTourlDoesNotDownloadOrCharge(t *testing.T) {
	u, _, reply := newTestUtilDeps(t)
	calls := 0
	u.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		calls++
		return []byte("fixture"), "image/png", nil
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaImage}}, Reply: reply}
	var usage *dispatch.UsageError
	if err := u.uploadCmd("termaicdn")(context.Background(), cc); !errors.As(err, &usage) {
		t.Fatalf("unconfigured uploader returned %v, want UsageError", err)
	}
	if calls != 0 || cc.MediaFailed() || len(reply.replies) != 0 {
		t.Fatal("unconfigured upload performed work or faked a media failure")
	}
}
