package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	leaves   int
	videoErr error
}

func (m *carouselMedia) PrepareMediaLeaf(_ context.Context, kind string, _ []byte) (*waE2E.Message, error) {
	if kind == "video" && m.videoErr != nil {
		return nil, m.videoErr
	}
	m.leaves++
	if kind == "video" {
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{URL: protoString2("https://cdn/card.mp4")}}, nil
	}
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

func TestGalleryMixedBatchSendsVideoCard(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	if err := d.sendGalleryDownload(context.Background(), &mixedGalleryExec{}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if len(media.images) != 0 || len(media.videos) != 0 {
		t.Fatalf("mixed batch fell back sequentially: images=%d videos=%d", len(media.images), len(media.videos))
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel", len(sent))
	}
	cards := carouselCards(t, sent[0])
	if len(cards) != 2 {
		t.Fatalf("cards = %d, want 2", len(cards))
	}
	headers := map[string]string{}
	for _, card := range cards {
		switch {
		case card.GetHeader().GetImageMessage() != nil:
			headers[card.GetBody().GetText()] = "image"
		case card.GetHeader().GetVideoMessage() != nil:
			headers[card.GetBody().GetText()] = "video"
		default:
			t.Fatalf("card %q has no media header", card.GetBody().GetText())
		}
		if !card.GetHeader().GetHasMediaAttachment() {
			t.Fatalf("card %q lacks hasMediaAttachment", card.GetBody().GetText())
		}
	}
	if headers["a.png"] != "image" || headers["b.mp4"] != "video" {
		t.Fatalf("card headers = %v, want image a.png + video b.mp4", headers)
	}
}

// TestGalleryVideoLeafPrepareFailureFallsBack proves a failed video upload is
// pre-send: the already prepared image leaf is not a stanza, so the mixed batch
// falls back whole with the caption on item one and no carousel replay.
func TestGalleryVideoLeafPrepareFailureFallsBack(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	media := &carouselMedia{fakeMedia: &fakeMedia{}, videoErr: errors.New("video upload down")}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	if err := d.sendGalleryDownload(context.Background(), &mixedGalleryExec{}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if len(sent) != 0 {
		t.Fatalf("interactive sends = %d, want the fallback path only", len(sent))
	}
	if media.leaves != 1 {
		t.Fatalf("prepared leaves = %d, want only the image leaf", media.leaves)
	}
	if len(media.images) != 1 || len(media.videos) != 1 {
		t.Fatalf("sequential sends = %d images/%d videos, want one each", len(media.images), len(media.videos))
	}
	if len(media.imageCaptions) != 1 || media.imageCaptions[0] == "" {
		t.Fatalf("image captions = %q, want the metadata caption once", media.imageCaptions)
	}
	if len(media.replies) != 0 {
		t.Fatalf("metadata bubbles = %v, want the caption on item one only", media.replies)
	}
}

// TestGalleryOverTenSlidesKeepsExistingPath pins the v1 2-10 card bound: a
// larger batch falls back whole instead of building cards a device may reject.
func TestGalleryOverTenSlidesKeepsExistingPath(t *testing.T) {
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	paths := make([]string, 11)
	for i := range paths {
		paths[i] = fmt.Sprintf("%d.png", i)
	}
	handled, err := d.sendGalleryAsCarousel(context.Background(), galleryAlbumChat, "", paths, "caption", download.Platform("test"))
	if handled || err != nil {
		t.Fatalf("handled/err = %v/%v, want false/nil", handled, err)
	}
	if len(sent) != 0 || media.leaves != 0 {
		t.Fatalf("11 slides sent carousel: sends=%d leaves=%d", len(sent), media.leaves)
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

// carouselNextIDOf decodes the quick-reply id on the last card.
func carouselNextIDOf(t *testing.T, cards []*waE2E.InteractiveMessage) string {
	t.Helper()
	raw := cardButtonNames(t, cards[len(cards)-1])["quick_reply"]
	if raw == "" {
		t.Fatal("last card carries no Next quick reply")
	}
	var params struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(raw), &params); err != nil {
		t.Fatalf("quick reply params: %v", err)
	}
	return params.ID
}

// TestSearchCarouselSkipsFailedCandidate proves one broken candidate no longer
// aborts the batch: the rest still forms the carousel, card numbers keep the
// original indexes and Next rides the last delivered card.
func TestSearchCarouselSkipsFailedCandidate(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	boom := errors.New("download failed")
	results := []search.Result{
		{URL: "https://cdn/a.jpg", Source: "https://src/a"},
		{URL: "https://cdn/b.jpg", Source: "https://src/b"},
		{URL: "https://cdn/c.jpg", Source: "https://src/c"},
	}
	client := &fakeSearchClient{
		results:       results,
		imageBytes:    tinySearchPNG(t),
		imageErrByURL: map[string]error{"https://cdn/b.jpg": boom},
	}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	cc, err := runSearch(t, reg, media, "safebooru", "miku --geser 3", pagerOpts)
	if err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if cc.MediaFailed() {
		t.Fatal("partial carousel wrongly marked media failed")
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	cards := carouselCards(t, sent[0])
	if len(cards) != 2 {
		t.Fatalf("cards = %d, want 2 (one candidate skipped)", len(cards))
	}
	if got := cards[0].GetBody().GetText(); got != "Result #1" {
		t.Fatalf("card 0 body = %q", got)
	}
	if got := cards[1].GetBody().GetText(); got != "Result #3" {
		t.Fatalf("card 1 body = %q, want the original index", got)
	}
	if got := sent[0].GetInteractiveMessage().GetBody().GetText(); !strings.Contains(got, "(1-3)") {
		t.Fatalf("header body = %q, want the planned range", got)
	}
	if _, ok := cardButtonNames(t, cards[0])["quick_reply"]; ok {
		t.Fatal("Next must stay on the last successful card only")
	}
	if got := carouselNextIDOf(t, cards); got != ".safebooru miku --geser 3 --page 2" {
		t.Fatalf("Next id = %q", got)
	}
}

// TestSearchCarouselAllCandidatesFailed proves the carousel reports handled=false
// with the cause when nothing could be uploaded, so the caller keeps the album.
func TestSearchCarouselAllCandidatesFailed(t *testing.T) {
	boom := errors.New("download failed")
	client := &fakeSearchClient{
		imageBytes:    tinySearchPNG(t),
		imageErrByURL: map[string]error{"https://cdn/a.jpg": boom, "https://cdn/b.jpg": boom},
	}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	deps := &Deps{Media: media}
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	sc := &searchCmds{deps: deps, client: client}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: userJID, Command: "safebooru"}}

	handled, err := sc.sendBatchAsCarousel(context.Background(), cc, "Safebooru", "miku", []search.Result{
		{URL: "https://cdn/a.jpg"}, {URL: "https://cdn/b.jpg"},
	}, 0, "next")
	if handled || err == nil {
		t.Fatalf("handled/err = %v/%v, want false + cause", handled, err)
	}
	if len(sent) != 0 {
		t.Fatalf("interactive sends = %d, want none", len(sent))
	}
}

// TestSearchCarouselPrefetchKeepsIndexOrder proves concurrent prefetch does not
// reorder cards: failed candidates at indexes 1 and 3 are skipped and the three
// survivors keep their original Result numbers.
func TestSearchCarouselPrefetchKeepsIndexOrder(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	boom := errors.New("download failed")
	results := []search.Result{
		{URL: "https://cdn/0.jpg"}, {URL: "https://cdn/1.jpg"}, {URL: "https://cdn/2.jpg"},
		{URL: "https://cdn/3.jpg"}, {URL: "https://cdn/4.jpg"},
	}
	client := &fakeSearchClient{
		results:    results,
		imageBytes: tinySearchPNG(t),
		imageErrByURL: map[string]error{
			"https://cdn/1.jpg": boom,
			"https://cdn/3.jpg": boom,
		},
	}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "miku --geser 5", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	cards := carouselCards(t, sent[0])
	if len(cards) != 3 {
		t.Fatalf("cards = %d, want 3 (two candidates skipped)", len(cards))
	}
	for i, want := range []string{"Result #1", "Result #3", "Result #5"} {
		if got := cards[i].GetBody().GetText(); got != want {
			t.Fatalf("card %d body = %q, want %q", i, got, want)
		}
	}
	if client.imageCalls != len(results) {
		t.Fatalf("image fetches = %d, want one per candidate (%d)", client.imageCalls, len(results))
	}
}

// TestSendImageBatchAlbumFallbackReusesPrefetch proves the pre-send album
// failure path reuses the prefetched stills: the sequential fallback must not
// download any candidate a second time.
func TestSendImageBatchAlbumFallbackReusesPrefetch(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "album")
	client := &fakeSearchClient{results: pagerResults(3), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}, err: errors.New("album ditolak")}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "miku --album --geser 3", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.calls != 1 {
		t.Fatalf("album calls = %d, want 1", media.calls)
	}
	if len(media.images) != 3 {
		t.Fatalf("sequential images = %d, want 3", len(media.images))
	}
	if client.imageCalls != 3 {
		t.Fatalf("image fetches = %d, want 3 (album sources re-downloaded?)", client.imageCalls)
	}
}

func TestSearchCarouselPinPagination(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	urls := make([]string, 8)
	for i := range urls {
		urls[i] = "https://i.pinimg.com/x.jpg"
	}
	client := &fakeSearchClient{pinterest: urls, imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "pin", "kucing --geser 2 --page 2", pagerOpts); err != nil {
		t.Fatalf("pin: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	cards := carouselCards(t, sent[0])
	if got := cards[0].GetBody().GetText(); got != "Result #3" {
		t.Fatalf("card 0 body = %q, want the page offset", got)
	}
	if got := carouselNextIDOf(t, cards); got != ".pin kucing --geser 2 --page 3" {
		t.Fatalf("Next id = %q", got)
	}
}

func TestSearchCarouselDanbooruNextKeepsNSFWFlags(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	owner := func(_ *ingest.Envelope, cc *dispatch.CommandContext) { cc.IsOwner = true }
	if _, err := runSearch(t, reg, media, "danbooru", "miku --nsfw --confirm", pagerOpts, owner); err != nil {
		t.Fatalf("danbooru: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	if got := carouselNextIDOf(t, carouselCards(t, sent[0])); !strings.Contains(got, "--nsfw --confirm") {
		t.Fatalf("Next id = %q, want the NSFW flags preserved", got)
	}
}

func TestSearchCarouselPixivNSFWNextKeepsConfirm(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{pixivResults: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "pixiv_nsfw", "miku --confirm", pagerOpts); err != nil {
		t.Fatalf("pixiv_nsfw: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	got := carouselNextIDOf(t, carouselCards(t, sent[0]))
	if !strings.Contains(got, "--confirm") || strings.Contains(got, "--nsfw") {
		t.Fatalf("Next id = %q, want only --confirm", got)
	}
}

func TestSearchCarouselWaifuNextKeepsNSFWFlags(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "waifu", "waifu --nsfw --confirm", pagerOpts); err != nil {
		t.Fatalf("waifu: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	if got := carouselNextIDOf(t, carouselCards(t, sent[0])); !strings.Contains(got, "--nsfw --confirm") {
		t.Fatalf("Next id = %q, want the NSFW flags preserved", got)
	}
}

func TestSearchCarouselNekoSendsCarousel(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "neko", "", pagerOpts); err != nil {
		t.Fatalf("neko: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	if got := carouselNextIDOf(t, carouselCards(t, sent[0])); got != ".neko --geser 5 --page 2" {
		t.Fatalf("Next id = %q", got)
	}
}

// TestSearchCarouselNSFWWithoutConfirmBuildsNothing pins the gate order: an
// unconfirmed NSFW request is refused before any card is prepared.
func TestSearchCarouselNSFWWithoutConfirmBuildsNothing(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	owner := func(_ *ingest.Envelope, cc *dispatch.CommandContext) { cc.IsOwner = true }
	_, err := runSearch(t, reg, media, "danbooru", "miku --nsfw", pagerOpts, owner)
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want UsageError", err)
	}
	if len(sent) != 0 || media.leaves != 0 {
		t.Fatalf("unconfirmed NSFW sent carousel: sends=%d leaves=%d", len(sent), media.leaves)
	}
}

func TestSearchCarouselAlbumFlagOnPinKeepsAlbumAndPager(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	urls := make([]string, 8)
	for i := range urls {
		urls[i] = "https://i.pinimg.com/x.jpg"
	}
	client := &fakeSearchClient{pinterest: urls, imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "pin", "kucing --geser 2 --page 2 --album", pagerOpts); err != nil {
		t.Fatalf("pin: %v", err)
	}
	if media.calls != 1 || len(media.specs) != 2 {
		t.Fatalf("album calls/sources = %d/%d, want 1/2", media.calls, len(media.specs))
	}
	if len(sent) != 1 || sent[0].GetInteractiveMessage().GetCarouselMessage() != nil {
		t.Fatalf("interactive sends = %d, want the pager only", len(sent))
	}
	if got := pagerButtons(t, sent[0])["Lagi"]; got != ".pin kucing --geser 2 --page 3" {
		t.Fatalf("Lagi id = %q", got)
	}
}
