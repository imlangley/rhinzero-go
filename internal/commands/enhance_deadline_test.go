package commands

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestEnhanceSharesTotalDeadlineAcrossProviderWork(t *testing.T) {
	h := newMediaToolsHarness(t)
	var first time.Time
	gets := 0
	h.m.u.ud.fetchGet = func(ctx context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 2*time.Minute {
			t.Fatal("enhance provider work lacks a bounded total deadline")
		}
		if first.IsZero() {
			first = deadline
		} else if !deadline.Equal(first) {
			t.Fatal("enhance reset its total deadline between provider calls")
		}
		gets++
		return h.routeGet(rawURL)
	}
	if err := h.m.enhanceCmd()(context.Background(), h.cc("enhance", ingest.MediaImage, "")); err != nil {
		t.Fatal(err)
	}
	if gets < 3 || len(h.media.images) != 1 {
		t.Fatalf("provider calls=%d images=%d", gets, len(h.media.images))
	}
}
