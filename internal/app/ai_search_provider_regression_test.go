package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
)

// TestSearchGISCountStateMachine is the count-lane app proof: a real inbound
// `.gis <q> --geser 10` must actually deliver ten distinct images through the
// dispatcher + provider + media seam (the old handler always sent one), while
// the default request keeps v1's single random image.
func TestSearchGISCountStateMachine(t *testing.T) {
	a, replies := e2eApp(t)
	const (
		owner = "628999999999@s.whatsapp.net"
		chat  = "6281111111111@s.whatsapp.net"
	)
	a.Env.BotOwnerNumbers = []string{owner}
	if err := a.ConfigMgr.Update(func(c *config.FileConfig) error {
		c.Cfg.BatchStyle = "album"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	urls := make([]string, 12)
	images := make(map[string][]byte, len(urls))
	for i := range urls {
		urls[i] = fmt.Sprintf("https://i.googleimg.test/%02d.jpg", i)
		images[urls[i]] = pagerPNG(t, i)
	}
	sc := a.pending.search
	sc.XTermURL = "https://xterm.test"
	sc.XTermKey = "k"
	sc.Fetch = func(_ context.Context, req search.Request) ([]byte, error) {
		if strings.Contains(req.URL, "/api/search/google-image") {
			return json.Marshal(map[string][]string{"data": urls})
		}
		if img, ok := images[req.URL]; ok {
			return img, nil
		}
		return nil, fmt.Errorf("unexpected fetch %q", req.URL)
	}

	media := &pagerMedia{}
	interactive := &captureInteractive{}
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	deps.Media = media
	deps.InteractiveSender = interactive

	if got := a.HandleInboundMessage(context.Background(), dmEvent("GIS-COUNT-10", chat, owner, ".gis sakura --geser 10")); got != dispatch.ResultOK {
		t.Fatalf(".gis count dispatch = %v", got)
	}
	if len(media.images) != 10 {
		t.Fatalf(".gis --geser 10 sent %d images, want 10", len(media.images))
	}
	seen := make(map[string]bool, len(media.images))
	for _, img := range media.images {
		if seen[string(img)] {
			t.Fatal(".gis count sent a duplicate image")
		}
		seen[string(img)] = true
	}
	if !strings.Contains(media.captions[0], "1-10") {
		t.Fatalf("count caption = %q, want the 1-10 range", media.captions[0])
	}
	if len(interactive.sent) != 0 {
		t.Fatalf(".gis count opened %d pagers, want none (the provider has no page API)", len(interactive.sent))
	}
	if len(replies.texts) != 0 {
		t.Fatalf(".gis count sent text bubbles: %v", replies.texts)
	}

	// V1 default: no count still means exactly one image, no batch.
	media.images, media.captions = nil, nil
	if got := a.HandleInboundMessage(context.Background(), dmEvent("GIS-COUNT-1", chat, owner, ".gis sakura")); got != dispatch.ResultOK {
		t.Fatalf(".gis default dispatch = %v", got)
	}
	if len(media.images) != 1 {
		t.Fatalf(".gis default sent %d images, want v1's single image", len(media.images))
	}
	if len(interactive.sent) != 0 || len(replies.texts) != 0 {
		t.Fatalf("single .gis added interactive=%d text=%v", len(interactive.sent), replies.texts)
	}
}
