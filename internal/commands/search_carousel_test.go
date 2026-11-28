package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// carouselMedia adds the upload seam the carousel needs; it deliberately does
// NOT implement GalleryAlbumMessenger so tests cannot silently take the album.
type carouselMedia struct {
	*fakeMedia
	leaves int
}

func (m *carouselMedia) PrepareMediaLeaf(_ context.Context, _ string, _ []byte) (*waE2E.Message, error) {
	m.leaves++
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{URL: protoString2("https://cdn/card.jpg")}}, nil
}

func protoString2(s string) *string { return &s }

func carouselCards(t *testing.T, msg *waE2E.Message) []*waE2E.InteractiveMessage {
	t.Helper()
	carousel := msg.GetInteractiveMessage().GetCarouselMessage()
	if carousel == nil {
		t.Fatal("interactive message carries no carousel")
	}
	if got := carousel.GetMessageVersion(); got != 1 {
		t.Fatalf("messageVersion = %d, want 1", got)
	}
	return carousel.GetCards()
}

func cardButtonNames(t *testing.T, card *waE2E.InteractiveMessage) map[string]string {
	t.Helper()
	out := make(map[string]string)
	for _, b := range card.GetNativeFlowMessage().GetButtons() {
		out[b.GetName()] = b.GetButtonParamsJSON()
	}
	return out
}

func TestSearchCarouselEnvReplacesAlbumAndPager(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	cc, err := runSearch(t, reg, media, "safebooru", "miku", pagerOpts)
	if err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if cc.MediaFailed() {
		t.Fatal("successful carousel marked media failed")
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	if media.leaves != 5 {
		t.Fatalf("prepared leaves = %d, want 5", media.leaves)
	}
	if len(media.images) != 0 || len(media.replies) != 0 {
		t.Fatalf("carousel mode also sent bubbles: images=%d replies=%v", len(media.images), media.replies)
	}
	cards := carouselCards(t, sent[0])
	if len(cards) != 5 {
		t.Fatalf("cards = %d, want 5", len(cards))
	}
	for i, card := range cards {
		if card.GetHeader().GetImageMessage() == nil || !card.GetHeader().GetHasMediaAttachment() {
			t.Fatalf("card %d missing image header", i)
		}
		if card.GetBody().GetText() == "" || card.GetFooter().GetText() != "miku" {
			t.Fatalf("card %d body/footer = %q/%q", i, card.GetBody().GetText(), card.GetFooter().GetText())
		}
	}
	if _, ok := cardButtonNames(t, cards[0])["quick_reply"]; ok {
		t.Fatal("Next quick reply must be on the last card only")
	}
	last := cardButtonNames(t, cards[len(cards)-1])
	if !strings.Contains(last["quick_reply"], ".safebooru miku --geser 5 --page 2") {
		t.Fatalf("Next id = %s", last["quick_reply"])
	}
	if !strings.Contains(last["cta_url"], "https://src") {
		t.Fatalf("Source cta = %s", last["cta_url"])
	}
}

// TestSearchCarouselFlagStrippedFromQuery proves --carousel never reaches the
// provider query: with no upload seam the batch falls back to the album but the
// caption still names the bare query.
func TestSearchCarouselFlagStrippedFromQuery(t *testing.T) {
	client := &fakeSearchClient{results: pagerResults(3), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "miku --carousel", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.calls != 1 {
		t.Fatalf("album calls = %d, want the fallback album", media.calls)
	}
	first := media.specs[0].Caption
	if !strings.Contains(first, `hasil "miku"`) || strings.Contains(first, "--carousel") {
		t.Fatalf("fallback caption = %q, want the flag stripped", first)
	}
}

func TestSearchCarouselAlbumStaysDefault(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "album")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "cats", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.calls != 1 || len(media.images) != 0 {
		t.Fatalf("album calls/sequential = %d/%d, want 1/0", media.calls, len(media.images))
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the pager only", len(sent))
	}
	if sent[0].GetInteractiveMessage().GetCarouselMessage() != nil {
		t.Fatal("album mode sent a carousel")
	}
}

func TestSearchCarouselSourceCTAOnlyForValidURL(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	results := []search.Result{
		{URL: "https://cdn/a.jpg", Source: ""},
		{URL: "https://cdn/b.jpg", Source: "notaurl"},
		{URL: "https://cdn/c.jpg", Source: "https://page/c"},
	}
	client := &fakeSearchClient{results: results, imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "x", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	cards := carouselCards(t, sent[0])
	for i, want := range []bool{false, false, true} {
		_, got := cardButtonNames(t, cards[i])["cta_url"]
		if got != want {
			t.Fatalf("card %d cta = %v, want %v", i, got, want)
		}
	}
	if strings.Contains(cardButtonNames(t, cards[2])["cta_url"], "description") {
		t.Fatal("cta params must not carry a description")
	}
}

// TestSearchCarouselAlbumFlagForcesAlbumAndPager proves --album overrides an
// available carousel capability: the batch goes sequential (no album seam here)
// and the pager still rides its own bubble.
func TestSearchCarouselAlbumFlagForcesAlbumAndPager(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "cats --album", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.leaves != 0 {
		t.Fatalf("carousel leaves prepared in album mode: %d", media.leaves)
	}
	if len(media.images) != 5 {
		t.Fatalf("sequential images = %d, want 5", len(media.images))
	}
	if len(sent) != 1 || sent[0].GetInteractiveMessage().GetCarouselMessage() != nil {
		t.Fatalf("interactive sends = %d, want the pager only", len(sent))
	}
	if len(media.replies) != 0 {
		t.Fatalf("replies = %v", media.replies)
	}
}

// TestSearchCarouselGlobalNumberingAndProviderBody pins the card contract:
// numbering continues across pages and the provider body line rides the card.
func TestSearchCarouselGlobalNumberingAndProviderBody(t *testing.T) {
	results := []search.Result{
		{URL: "https://cdn/a.jpg", Source: "https://src/a", Body: "by artist"},
		{URL: "https://cdn/b.jpg", Source: "https://src/b"},
	}
	client := &fakeSearchClient{imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	deps := &Deps{Media: media}
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	sc := &searchCmds{deps: deps, client: client}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: userJID, Command: "safebooru"}}

	handled, err := sc.sendBatchAsCarousel(context.Background(), cc, "Safebooru", "miku", results, 5, "")
	if err != nil || !handled {
		t.Fatalf("handled/err = %v/%v", handled, err)
	}
	cards := carouselCards(t, sent[0])
	if got := cards[0].GetBody().GetText(); got != "Result #6\nby artist" {
		t.Fatalf("card 0 body = %q", got)
	}
	if got := cards[1].GetBody().GetText(); got != "Result #7" {
		t.Fatalf("card 1 body = %q", got)
	}
}

func TestSearchCarouselSendFailureIsFinal(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	client := &fakeSearchClient{results: pagerResults(3), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	boom := errors.New("interactive down")
	withPagerSender(deps, &sent, boom)

	cc, err := runSearch(t, reg, media, "safebooru", "miku", pagerOpts)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the send cause", err)
	}
	if !cc.MediaFailed() {
		t.Fatal("carousel send failure not marked")
	}
	if len(media.images) != 0 {
		t.Fatalf("ambiguous send was replayed sequentially: images=%d", len(media.images))
	}
}

// mixedGalleryExec writes one PNG and one MP4 so the all-image pre-check fails.
type mixedGalleryExec struct{}

func (f *mixedGalleryExec) Run(ctx context.Context, opts download.ExecOptions) (string, string, error) {
	if _, _, err := (&galleryAlbumExec{names: []string{"a.png"}}).Run(ctx, opts); err != nil {
		return "", "", err
	}
	head := append([]byte{0, 0, 0, 0x18}, []byte("ftypisom")...)
	data := make([]byte, len(head)+32)
	copy(data, head)
	if err := os.WriteFile(filepath.Join(opts.Dir, "b.mp4"), data, 0o600); err != nil {
		return "", "", err
	}
	return "", "", nil
}

func TestGalleryCarouselAllImages(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	if err := d.sendGalleryDownload(context.Background(), &galleryAlbumExec{names: []string{"a.png", "b.png"}}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if len(media.replies) != 1 {
		t.Fatalf("metadata bubbles = %d, want 1 before the carousel", len(media.replies))
	}
	if len(media.images) != 0 {
		t.Fatalf("sequential images = %d, want none", len(media.images))
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel", len(sent))
	}
	cards := carouselCards(t, sent[0])
	if len(cards) != 2 {
		t.Fatalf("cards = %d, want 2", len(cards))
	}
	if got := cards[0].GetBody().GetText(); got != "a.png" {
		t.Fatalf("card body = %q, want the filename", got)
	}
	if _, ok := cardButtonNames(t, cards[0])["cta_url"]; ok {
		t.Fatal("gallery cards must not carry a Source cta_url")
	}
}

func TestGalleryMixedBatchKeepsExistingPath(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	if err := d.sendGalleryDownload(context.Background(), &mixedGalleryExec{}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if len(sent) != 0 {
		t.Fatalf("mixed batch sent %d carousels", len(sent))
	}
	if len(media.images) != 1 || len(media.videos) != 1 {
		t.Fatalf("images/videos = %d/%d, want 1/1", len(media.images), len(media.videos))
	}
}

func TestGalleryAlbumEnvSkipsCarousel(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "album")
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	if err := d.sendGalleryDownload(context.Background(), &galleryAlbumExec{names: []string{"a.png", "b.png"}}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if len(sent) != 0 || media.leaves != 0 {
		t.Fatalf("album mode sent carousel: sends=%d leaves=%d", len(sent), media.leaves)
	}
	if len(media.images) != 2 {
		t.Fatalf("sequential images = %d, want 2", len(media.images))
	}
}
