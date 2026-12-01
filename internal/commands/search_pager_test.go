package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// pagerButtons decodes the quick-reply buttons of one interactive message into
// display_text → id.
func pagerButtons(t *testing.T, msg *waE2E.Message) map[string]string {
	t.Helper()
	nf := msg.GetInteractiveMessage().GetNativeFlowMessage()
	if nf == nil {
		t.Fatal("interactive message carries no native flow")
	}
	out := make(map[string]string, len(nf.GetButtons()))
	for _, b := range nf.GetButtons() {
		var params struct {
			DisplayText string `json:"display_text"`
			ID          string `json:"id"`
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("button params: %v", err)
		}
		out[params.DisplayText] = params.ID
	}
	return out
}

// withPagerSender wires a capturing interactive sender onto deps.
func withPagerSender(deps *Deps, sent *[]*waE2E.Message, err error) {
	deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		*sent = append(*sent, msg)
		return err
	})
}

func pagerResults(n int) []search.Result {
	out := make([]search.Result, n)
	for i := range out {
		// Distinct URLs: random providers dedupe a batch by URL, so identical
		// fixture entries would collapse to a single delivered card.
		out[i] = search.Result{
			URL:    fmt.Sprintf("https://cdn/%d.jpg", i),
			Source: fmt.Sprintf("https://src/%d", i),
		}
	}
	return out
}

func pagerOpts(e *ingest.Envelope, _ *dispatch.CommandContext) { e.Prefix = "." }

func TestPinPagerSendsNextOnly(t *testing.T) {
	urls := make([]string, 10)
	for i := range urls {
		urls[i] = "https://i.pinimg.com/x.jpg"
	}
	client := &fakeSearchClient{pinterest: urls, imageBytes: tinySearchPNG(t)}
	media := &fakeMedia{}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "pin", "kucing", pagerOpts); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want 1", len(sent))
	}
	btns := pagerButtons(t, sent[0])
	if len(btns) != 1 {
		t.Fatalf("buttons = %v, want only Lagi on page 1", btns)
	}
	if got := btns["Lagi"]; got != ".pin kucing --geser 5 --page 2" {
		t.Fatalf("Lagi id = %q", got)
	}
	if len(media.replies) != 0 {
		t.Fatalf("summary replies = %v, want none", media.replies)
	}
}

// TestSearchAlbumPagerIsOnlySecondBubble proves a multi-image batch leaves two
// bubbles: the album (detail in its first caption) and the pager. No summary.
func TestSearchAlbumPagerIsOnlySecondBubble(t *testing.T) {
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "miku", pagerOpts); err != nil {
		t.Fatalf("err = %v", err)
	}
	if media.calls != 1 || len(media.specs) != 5 {
		t.Fatalf("album calls/sources = %d/%d, want 1/5", media.calls, len(media.specs))
	}
	if len(media.replies) != 0 || len(media.images) != 0 {
		t.Fatalf("extra text/sequential bubbles: replies=%v images=%d", media.replies, len(media.images))
	}
	if !strings.Contains(media.specs[0].Caption, "gambar 1-5 dari 5") {
		t.Fatalf("first caption = %q, want merged detail", media.specs[0].Caption)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the pager only", len(sent))
	}
}

func TestPinPagerSendsPrevWhenPageAboveOne(t *testing.T) {
	urls := make([]string, 30)
	for i := range urls {
		urls[i] = "https://i.pinimg.com/x.jpg"
	}
	client := &fakeSearchClient{pinterest: urls, imageBytes: tinySearchPNG(t)}
	media := &fakeMedia{}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "pin", "kucing --geser 5 --page 3", pagerOpts); err != nil {
		t.Fatalf("err = %v", err)
	}
	btns := pagerButtons(t, sent[0])
	if got := btns["Sebelumnya"]; got != ".pin kucing --geser 5 --page 2" {
		t.Fatalf("Sebelumnya id = %q", got)
	}
	if got := btns["Lagi"]; got != ".pin kucing --geser 5 --page 4" {
		t.Fatalf("Lagi id = %q", got)
	}
}

func TestSearchPagerUsesTypedCommandName(t *testing.T) {
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &fakeMedia{}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "booru", "hatsune miku", pagerOpts); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want 1", len(sent))
	}
	if got := pagerButtons(t, sent[0])["Lagi"]; got != ".booru hatsune miku --geser 5 --page 2" {
		t.Fatalf("Lagi id = %q, want typed alias", got)
	}

	// Pixiv keeps the typed alias too, and page 2 offers both directions.
	client.pixivResults = pagerResults(5)
	sent = nil
	if _, err := runSearch(t, reg, media, "pixiv_safe", "miku --page 2", pagerOpts); err != nil {
		t.Fatalf("pixiv err = %v", err)
	}
	btns := pagerButtons(t, sent[0])
	if got := btns["Sebelumnya"]; got != ".pixiv_safe miku --geser 5 --page 1" {
		t.Fatalf("pixiv Sebelumnya id = %q", got)
	}
	if got := btns["Lagi"]; got != ".pixiv_safe miku --geser 5 --page 3" {
		t.Fatalf("pixiv Lagi id = %q", got)
	}
}

func TestSearchPagerFailureKeepsCommandSuccess(t *testing.T) {
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &fakeMedia{}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, errors.New("interactive down"))

	cc, err := runSearch(t, reg, media, "safebooru", "miku", pagerOpts)
	if err != nil {
		t.Fatalf("interactive failure leaked into command result: %v", err)
	}
	if cc.MediaFailed() {
		t.Error("interactive failure wrongly marked media failed")
	}
	if len(sent) != 1 {
		t.Fatalf("interactive attempts = %d, want 1", len(sent))
	}
	if len(media.images) != 5 {
		t.Fatalf("images sent = %d, want 5", len(media.images))
	}
}

func TestSearchPagerSkippedWhenEmptyOrUnpaged(t *testing.T) {
	// Zero results: typed usage, no interactive send.
	client := &fakeSearchClient{}
	media := &fakeMedia{}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	_, _ = runSearch(t, reg, media, "safebooru", "xyzzy", pagerOpts)
	if len(sent) != 0 {
		t.Fatalf("zero results sent %d interactive messages", len(sent))
	}

	// Single-image .gis and video .pinvid never get a pager.
	client.google = []string{"https://cdn.example/g.jpg"}
	client.imageBytes = tinySearchPNG(t)
	if _, err := runSearch(t, reg, media, "gis", "cat", pagerOpts); err != nil {
		t.Fatalf("gis err = %v", err)
	}
	client.pins = []search.Pin{{Link: "https://pin.it/x"}}
	client.videoURL = "https://cdn.example/v.mp4"
	client.videoBytes = mp4Bytes()
	if _, err := runSearch(t, reg, media, "pinvid", "cat", pagerOpts); err != nil {
		t.Fatalf("pinvid err = %v", err)
	}
	if len(sent) != 0 {
		t.Fatalf("gis/pinvid sent %d interactive messages", len(sent))
	}
}
