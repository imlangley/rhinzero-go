package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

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
	serviceCalls := 0
	sc := a.pending.search
	sc.RhinAPI = newAppRhinAPITestClient(t, func(w http.ResponseWriter, r *http.Request) {
		serviceCalls++
		if r.Method != http.MethodGet || r.URL.Path != "/v1/search/image" ||
			r.URL.Query().Get("q") != "sakura" || r.URL.Query().Get("source") != "google" {
			t.Errorf("unexpected service request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		if r.URL.Query().Has("key") || strings.Contains(r.URL.RawQuery, "synthetic-rhinapi-key") ||
			r.Header.Get("Authorization") != "Bearer synthetic-rhinapi-key" {
			t.Errorf("service auth wrong: auth=%q query=%q", r.Header.Get("Authorization"), r.URL.RawQuery)
		}
		items := make([]map[string]any, 0, len(urls))
		for i, u := range urls {
			source := fmt.Sprintf("https://googlepage.example/%02d", i)
			items = append(items, map[string]any{
				"title": fmt.Sprintf("GIS %02d", i),
				"url":   source,
				"fields": map[string]any{
					"image_url":  u,
					"source_url": source,
				},
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": items}})
	})
	sc.Fetch = func(_ context.Context, req search.Request) ([]byte, error) {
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
	if serviceCalls != 1 {
		t.Fatalf(".gis --geser 10 service calls = %d, want 1", serviceCalls)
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
	if len(interactive.sent) != 1 || !pagerOffers(interactive.sent[0], "--page 2") {
		t.Fatalf(".gis count pagers = %d, want one Lagi for page 2", len(interactive.sent))
	}
	if len(replies.texts) != 0 {
		t.Fatalf(".gis count sent text bubbles: %v", replies.texts)
	}

	// The default now follows the shared batch default (search.DefaultAmount).
	media.images, media.captions = nil, nil
	interactive.sent = nil
	if got := a.HandleInboundMessage(context.Background(), dmEvent("GIS-COUNT-1", chat, owner, ".gis sakura")); got != dispatch.ResultOK {
		t.Fatalf(".gis default dispatch = %v", got)
	}
	if len(media.images) != search.DefaultAmount {
		t.Fatalf(".gis default sent %d images, want %d", len(media.images), search.DefaultAmount)
	}
	if serviceCalls != 2 {
		t.Fatalf(".gis default service calls = %d, want 2", serviceCalls)
	}
	if !strings.Contains(media.captions[0], "1-5") {
		t.Fatalf("default caption = %q, want the 1-5 range", media.captions[0])
	}
	if len(interactive.sent) != 1 || !pagerOffers(interactive.sent[0], "--page 2") {
		t.Fatalf(".gis default pagers = %d, want one Lagi for page 2", len(interactive.sent))
	}
	if len(replies.texts) != 0 {
		t.Fatalf(".gis default sent text bubbles: %v", replies.texts)
	}
}

func pagerOffers(msg *waE2E.Message, want string) bool {
	for _, b := range msg.GetInteractiveMessage().GetNativeFlowMessage().GetButtons() {
		if strings.Contains(b.GetButtonParamsJSON(), want) {
			return true
		}
	}
	return false
}
