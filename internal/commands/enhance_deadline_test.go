package commands

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestEnhanceSharesTotalDeadlineAcrossProviderWork(t *testing.T) {
	h := newMediaToolsHarness(t)
	var first time.Time
	calls := 0
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok || time.Until(deadline) > 2*time.Minute {
			t.Fatal("enhance provider work lacks a bounded total deadline")
		}
		if first.IsZero() {
			first = deadline
		} else if !deadline.Equal(first) {
			t.Fatal("enhance reset its total deadline between provider calls")
		}
		calls++
		return h.routeRhinAPI(r), nil
	}))
	if err := h.m.enhanceCmd()(context.Background(), h.cc("enhance", ingest.MediaImage, "")); err != nil {
		t.Fatal(err)
	}
	if calls < 2 || len(h.media.images) != 1 {
		t.Fatalf("provider calls=%d images=%d", calls, len(h.media.images))
	}
}
