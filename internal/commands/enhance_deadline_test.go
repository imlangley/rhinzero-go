package commands

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// The upload and the edit are each bounded, and a slow upload never eats into
// the 190 seconds the edit gets, whichever command asks for it.
func TestImageEditCommandsGetTheFullEditTimeout(t *testing.T) {
	for name, cmd := range map[string]func(*mediaToolsRegistry) dispatch.HandlerFunc{
		"enhance":  (*mediaToolsRegistry).enhanceCmd,
		"remini":   (*mediaToolsRegistry).reminiCmd,
		"removebg": (*mediaToolsRegistry).removeBgCmd,
	} {
		t.Run(name, func(t *testing.T) { checkEditTimeout(t, name, cmd) })
	}
}

func checkEditTimeout(t *testing.T, name string, cmd func(*mediaToolsRegistry) dispatch.HandlerFunc) {
	h := newMediaToolsHarness(t)
	calls := 0
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		left := time.Until(deadline)
		if !ok || left > 190*time.Second {
			t.Errorf("%s has no bounded deadline: left=%v", r.URL.Path, left)
		}
		if r.URL.Path == "/v1/ai/image-edit" && left < 189*time.Second {
			t.Errorf("image edit has only %v left, want 190s", left)
		}
		calls++
		return h.routeRhinAPI(r), nil
	}))
	if err := cmd(h.m)(context.Background(), h.cc(name, ingest.MediaImage, "")); err != nil {
		t.Fatal(err)
	}
	if calls < 2 || len(h.media.images) != 1 {
		t.Fatalf("provider calls=%d images=%d", calls, len(h.media.images))
	}
}
