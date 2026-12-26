package commands

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// carouselSourceURL decodes the Source CTA URL of one card.
func carouselSourceURL(t *testing.T, card *waE2E.InteractiveMessage) string {
	t.Helper()
	raw := cardButtonNames(t, card)["cta_url"]
	if raw == "" {
		return ""
	}
	var params struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal([]byte(raw), &params); err != nil {
		t.Fatalf("cta params: %v", err)
	}
	return params.URL
}

// runGISTap feeds an emitted Next/Lagi id through the real inbound path. The
// reply surface differs between album and carousel tests, so it is explicit.
func runGISTap(t *testing.T, reg *dispatch.Registry, reply dispatch.ReplyMessenger, id string) error {
	t.Helper()
	return runGISTapID(t, reg, reply, id, "GIS-TAP-"+id)
}

func runGISTapID(t *testing.T, reg *dispatch.Registry, reply dispatch.ReplyMessenger, id, msgID string) error {
	t.Helper()
	env, decision, reason := ingest.Normalize(pinTapEvent(msgID, id), ingest.NormalizeOptions{})
	if decision != ingest.DecisionNext || env.Command == "" {
		t.Fatalf("tap %q: decision=%v reason=%q cmd=%q", id, decision, reason, env.Command)
	}
	route, ok := reg.Freeze().Lookup(env.Command)
	if !ok {
		t.Fatalf("route %q missing", env.Command)
	}
	return route.Spec.Handler(context.Background(), &dispatch.CommandContext{Envelope: env, Reply: reply})
}

func gisInvalid(urls []string, n int) map[string]error {
	out := make(map[string]error, n)
	for _, u := range urls[:n] {
		out[u] = errors.New("bad image")
	}
	return out
}

// gisBothStyleMedia supports album and carousel upload, so a lost style flag
// cannot hide behind a missing capability.
type gisBothStyleMedia struct {
	leafMu sync.Mutex // cards are prepared in parallel
	*recordingGalleryAlbum
	leafCalls int
	leafErr   error
}

func (m *gisBothStyleMedia) PrepareMediaLeaf(_ context.Context, kind string, _ []byte) (*waE2E.Message, error) {
	m.leafMu.Lock()
	defer m.leafMu.Unlock()
	m.leafCalls++
	if kind != "image" {
		return nil, errors.New("unexpected media kind")
	}
	if m.leafErr != nil {
		return nil, m.leafErr
	}
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{URL: protoString2("https://cdn/card.jpg")}}, nil
}

// TestGISCarouselRefillsInvalidCandidates is the device regression: four bad
// URLs in the pool must not shrink the default five-card carousel, and the next
// tap must continue after the reserve candidates already consumed.
func TestGISCarouselRefillsInvalidCandidates(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	urls := pinURLs(12)
	valid := urls[4:]
	client := &fakeSearchClient{
		google:          urls,
		imageBytesByURL: pinBytes(t, valid),
		imageErrByURL:   gisInvalid(urls, 4),
	}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "gis", "sakura", pagerOpts); err != nil {
		t.Fatalf("gis: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want one carousel", len(sent))
	}
	cards := carouselCards(t, sent[0])
	if len(cards) != 5 {
		t.Fatalf("cards = %d, want 5 after refill", len(cards))
	}
	for i, want := range []string{"Hasil 1", "Hasil 2", "Hasil 3", "Hasil 4", "Hasil 5"} {
		if got := cards[i].GetBody().GetText(); !strings.HasPrefix(got, want) {
			t.Fatalf("card %d body = %q, want prefix %q", i, got, want)
		}
	}
	page1Sources := make(map[string]struct{}, len(cards))
	for _, card := range cards {
		page1Sources[carouselSourceURL(t, card)] = struct{}{}
	}
	next := carouselNextIDOf(t, cards)
	if next != ".gis sakura --geser 5 --page 2" {
		t.Fatalf("Next id = %q", next)
	}

	if err := runGISTap(t, reg, media.fakeMedia, next); err != nil {
		t.Fatalf("page 2 tap: %v", err)
	}
	if len(sent) != 2 {
		t.Fatalf("interactive sends = %d, want page-2 carousel", len(sent))
	}
	page2 := carouselCards(t, sent[1])
	if len(page2) != 3 {
		t.Fatalf("page 2 cards = %d, want the remaining 3", len(page2))
	}
	for i, want := range []string{"Hasil 6", "Hasil 7", "Hasil 8"} {
		if got := page2[i].GetBody().GetText(); !strings.HasPrefix(got, want) {
			t.Fatalf("page 2 card %d body = %q, want prefix %q", i, got, want)
		}
		if src := carouselSourceURL(t, page2[i]); src != "" {
			if _, dup := page1Sources[src]; dup {
				t.Fatalf("page 2 repeated page 1 source %q", src)
			}
		}
	}
}

// TestGISAlbumShortPoolReportsActualCount proves a short exhausted pool says
// what really arrived (3), not the requested 5, and offers no dead Next.
func TestGISAlbumShortPoolReportsActualCount(t *testing.T) {
	urls := pinURLs(8)
	valid := urls[5:]
	client := &fakeSearchClient{
		google:          urls,
		imageBytesByURL: pinBytes(t, valid),
		imageErrByURL:   gisInvalid(urls, 5),
	}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "gis", "sakura --album", pagerOpts); err != nil {
		t.Fatalf("gis: %v", err)
	}
	if media.calls != 1 || len(media.specs) != 3 {
		t.Fatalf("album calls/specs = %d/%d, want 1/3", media.calls, len(media.specs))
	}
	caption := media.specs[0].Caption
	if !strings.Contains(caption, "gambar 1-3") {
		t.Fatalf("caption = %q, want the actual 1-3 dari 3", caption)
	}
	if strings.Contains(caption, "1-5 dari 5") {
		t.Fatalf("caption = %q, still claims the requested range", caption)
	}
	if len(sent) != 0 {
		t.Fatalf("exhausted short pool sent %d interactive messages, want no dead Next", len(sent))
	}
}

// TestGISAlbumCursorSkipsConsumedReserves proves page 2 continues after the
// failed reserve URLs page 1 consumed, not at arithmetic offset 5. The seven
// valid URLs split 5 + 2, and the page-2 caption is 6-7 dari 7.
func TestGISAlbumCursorSkipsConsumedReserves(t *testing.T) {
	urls := pinURLs(11)
	valid := urls[4:]
	client := &fakeSearchClient{
		google:          urls,
		imageBytesByURL: pinBytes(t, valid),
		imageErrByURL:   gisInvalid(urls, 4),
	}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "gis", "sakura --album", pagerOpts); err != nil {
		t.Fatalf("gis: %v", err)
	}
	if media.calls != 1 || len(media.specs) != 5 {
		t.Fatalf("page 1 album calls/specs = %d/%d, want 1/5", media.calls, len(media.specs))
	}
	if !strings.Contains(media.specs[0].Caption, "gambar 1-5") {
		t.Fatalf("page 1 caption = %q", media.specs[0].Caption)
	}
	page1 := make([][]byte, len(media.specs))
	for i, spec := range media.specs {
		page1[i] = spec.Data
	}
	if len(sent) != 1 {
		t.Fatalf("page 1 pager sends = %d, want one Lagi", len(sent))
	}
	id := pagerButtons(t, sent[0])["Lagi"]
	if id == "" {
		t.Fatal("page 1 has no Lagi button")
	}
	if err := runGISTap(t, reg, media.fakeMedia, id); err != nil {
		t.Fatalf("page 2 tap: %v", err)
	}
	if media.calls != 2 || len(media.specs) != 7 {
		t.Fatalf("album calls/specs = %d/%d, want 2/7", media.calls, len(media.specs))
	}
	page2 := make([][]byte, 0, 2)
	for _, spec := range media.specs[5:] {
		page2 = append(page2, spec.Data)
	}
	noOverlap(t, page1, page2, "gis page 2")
	if !strings.Contains(media.specs[5].Caption, "gambar 6-7") {
		t.Fatalf("page 2 caption = %q, want 6-7 dari 7", media.specs[5].Caption)
	}
}

// TestGISCarouselRefillsUploadFailure proves an upload failure also pulls the
// next reserve candidate instead of shrinking the batch.
func TestGISCarouselRefillsUploadFailure(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	urls := pinURLs(6)
	client := &fakeSearchClient{google: urls, imageBytesByURL: pinBytes(t, urls)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}, leafFailAt: 1}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "gis", "sakura", pagerOpts); err != nil {
		t.Fatalf("gis: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want one carousel", len(sent))
	}
	cards := carouselCards(t, sent[0])
	if len(cards) != 5 {
		t.Fatalf("cards = %d, want 5 after upload refill", len(cards))
	}
	if got := cards[0].GetBody().GetText(); !strings.HasPrefix(got, "Hasil 1") {
		t.Fatalf("first card = %q, want contiguous numbering", got)
	}
	if _, ok := cardButtonNames(t, cards[len(cards)-1])["quick_reply"]; ok {
		t.Fatal("exhausted pool still offers a dead Next")
	}
}

// TestGISAlbumFlagSurvivesNext proves an explicit --album Next keeps album
// even when the saved/default style is carousel.
func TestGISAlbumFlagSurvivesNext(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	urls := pinURLs(10)
	client := &fakeSearchClient{google: urls, imageBytesByURL: pinBytes(t, urls)}
	media := &gisBothStyleMedia{recordingGalleryAlbum: &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "gis", "sakura --album", pagerOpts); err != nil {
		t.Fatalf("gis: %v", err)
	}
	if media.calls != 1 || len(media.specs) != 5 {
		t.Fatalf("album calls/specs = %d/%d, want 1/5", media.calls, len(media.specs))
	}
	id := pagerButtons(t, sent[0])["Lagi"]
	if !strings.Contains(id, "--album") {
		t.Fatalf("Next id = %q, lost --album", id)
	}
	if err := runGISTap(t, reg, media, id); err != nil {
		t.Fatalf("page 2 tap: %v", err)
	}
	if media.calls != 2 || len(media.specs) != 10 {
		t.Fatalf("album calls/specs = %d/%d, want 2/10", media.calls, len(media.specs))
	}
	if media.leafCalls != 0 {
		t.Fatalf("page 2 switched to carousel: %d uploads", media.leafCalls)
	}
}

// TestGISCarouselFallbackReusesPrepared proves an all-upload-fail carousel
// falls back to album without downloading the accepted candidates again.
func TestGISCarouselFallbackReusesPrepared(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	urls := pinURLs(5)
	client := &fakeSearchClient{google: urls, imageBytesByURL: pinBytes(t, urls)}
	media := &gisBothStyleMedia{
		recordingGalleryAlbum: &recordingGalleryAlbum{fakeMedia: &fakeMedia{}},
		leafErr:               errors.New("upload down"),
	}
	reg, _ := newSearchHarness(t, client, media)

	if _, err := runSearch(t, reg, media, "gis", "sakura", pagerOpts); err != nil {
		t.Fatalf("gis: %v", err)
	}
	if media.calls != 1 || len(media.specs) != 5 {
		t.Fatalf("album calls/specs = %d/%d, want fallback 1/5", media.calls, len(media.specs))
	}
	if client.imageCalls != len(urls) {
		t.Fatalf("image fetches = %d, want %d (fallback redownloaded)", client.imageCalls, len(urls))
	}
}

// TestGISStaleNextTapDoesNotReplay proves a repeated old Next with a different
// message id is rejected, not served from the newer cursor.
func TestGISStaleNextTapDoesNotReplay(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	urls := pinURLs(12)
	client := &fakeSearchClient{google: urls, imageBytesByURL: pinBytes(t, urls)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "gis", "sakura", pagerOpts); err != nil {
		t.Fatalf("gis: %v", err)
	}
	next := carouselNextIDOf(t, carouselCards(t, sent[0]))
	if err := runGISTapID(t, reg, media.fakeMedia, next, "GIS-TAP-FIRST"); err != nil {
		t.Fatalf("page 2 tap: %v", err)
	}
	before := len(sent)
	err := runGISTapID(t, reg, media.fakeMedia, next, "GIS-TAP-REPLAY")
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) || !strings.Contains(ue.Message, "kedaluwarsa") {
		t.Fatalf("stale tap err = %v, want expired", err)
	}
	if len(sent) != before {
		t.Fatalf("stale tap sent %d extra messages", len(sent)-before)
	}
}

// TestGISTypedPageJumpStaysExplicit proves a typed --page jump re-fetches with
// its own offset instead of silently serving the cursor's next page.
func TestGISTypedPageJumpStaysExplicit(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	urls := pinURLs(12)
	client := &fakeSearchClient{google: urls, imageBytesByURL: pinBytes(t, urls)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "gis", "sakura", pagerOpts); err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if _, err := runSearch(t, reg, media, "gis", "sakura --page 3", pagerOpts); err != nil {
		t.Fatalf("typed page 3: %v", err)
	}
	if len(sent) != 2 {
		t.Fatalf("carousel sends = %d, want page 1 + typed page 3", len(sent))
	}
	cards := carouselCards(t, sent[1])
	if len(cards) != 2 {
		t.Fatalf("typed page 3 cards = %d, want 2", len(cards))
	}
	for i, want := range []string{"Hasil 11", "Hasil 12"} {
		if got := cards[i].GetBody().GetText(); !strings.HasPrefix(got, want) {
			t.Fatalf("typed card %d = %q, want %q", i, got, want)
		}
	}
	if body := sent[1].GetInteractiveMessage().GetBody().GetText(); !strings.Contains(body, "11-12") {
		t.Fatalf("typed page body = %q, want 11-12", body)
	}
}

// TestGISBoundedCapNote proves a short page caused by the reserve cap reports
// the real count and says to continue, instead of claiming the requested five.
func TestGISBoundedCapNote(t *testing.T) {
	urls := pinURLs(22)
	client := &fakeSearchClient{
		imageBytesByURL: pinBytes(t, urls[20:]),
		imageErrByURL:   gisInvalid(urls, 20),
	}
	media := &fakeMedia{}
	sc := &searchCmds{deps: &Deps{Media: media}, client: client}
	results := make([]search.Result, len(urls))
	for i, raw := range urls {
		results[i] = search.GoogleImageResult(raw, "sakura")
	}
	sent, consumed, err := sc.sendImageBatch(context.Background(), &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: userJID},
	}, "", "sakura", results, 0, 5, true, nil)
	if err != nil {
		t.Fatalf("bounded batch: %v", err)
	}
	if sent != 2 || consumed != len(results) {
		t.Fatalf("sent/consumed = %d/%d, want 2/%d", sent, consumed, len(results))
	}
	caption := media.imageCaptions[0]
	if !strings.Contains(caption, "gambar 1-2") || !strings.Contains(caption, "sebagian gambar belum bisa gua ambil. coba cari lagi ya.") {
		t.Fatalf("caption = %q, want actual count + cap note", caption)
	}
}

// TestGISCarouselCancellationDoesNotFallback proves a canceled batch is final:
// no album/sequential fallback and no replay after the context is gone.
func TestGISCarouselCancellationDoesNotFallback(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	urls := pinURLs(6)
	client := &fakeSearchClient{google: urls, imageBytesByURL: pinBytes(t, urls)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	route, ok := reg.Freeze().Lookup("gis")
	if !ok {
		t.Fatal("gis route missing")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{MessageID: "m-gis", ChatJID: userJID, SenderJID: userJID, Command: "gis", RawArgs: "sakura"},
		Reply:    media,
	}
	err := route.Spec.Handler(ctx, cc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !cc.MediaFailed() {
		t.Fatal("canceled batch did not mark media failed")
	}
	if len(sent) != 0 || len(media.images) != 0 {
		t.Fatalf("canceled batch sent interactive/images = %d/%d", len(sent), len(media.images))
	}
}

// TestGISCarouselSendFailureDoesNotReplay proves an ambiguous carousel send is
// not retried through the album path.
func TestGISCarouselSendFailureDoesNotReplay(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	urls := pinURLs(6)
	client := &fakeSearchClient{google: urls, imageBytesByURL: pinBytes(t, urls)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, errors.New("send ambiguous"))

	cc, err := runSearch(t, reg, media, "gis", "sakura", pagerOpts)
	if err == nil {
		t.Fatal("send failure reported success")
	}
	if !cc.MediaFailed() {
		t.Fatal("send failure did not mark media failed")
	}
	if len(sent) != 1 {
		t.Fatalf("interactive attempts = %d, want exactly 1", len(sent))
	}
	if len(media.images) != 0 {
		t.Fatalf("fallback replayed %d images", len(media.images))
	}
}

func TestGISAlbumUploadFailureDoesNotFanout(t *testing.T) {
	urls := pinURLs(6)
	boom := errors.New("album upload failed")
	client := &fakeSearchClient{google: urls, imageBytesByURL: pinBytes(t, urls)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}, err: boom}
	reg, _ := newSearchHarness(t, client, media)
	cc, err := runSearch(t, reg, media, "gis", "sakura --album", pagerOpts)
	if !errors.Is(err, boom) || !cc.MediaFailed() {
		t.Fatalf("err=%v mediaFailed=%v, want album cause", err, cc.MediaFailed())
	}
	if media.calls != 1 || len(media.images) != 0 {
		t.Fatalf("album calls=%d sequential=%d, want 1/0", media.calls, len(media.images))
	}
}

func TestGISCarouselFlagOverridesAlbum(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "album")
	urls := pinURLs(5)
	client := &fakeSearchClient{google: urls, imageBytesByURL: pinBytes(t, urls)}
	media := &gisBothStyleMedia{recordingGalleryAlbum: &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	if _, err := runSearch(t, reg, media, "gis", "sakura --carousel", pagerOpts); err != nil {
		t.Fatalf("gis: %v", err)
	}
	if media.calls != 0 || len(sent) != 1 || len(carouselCards(t, sent[0])) != 5 {
		t.Fatalf("album calls=%d interactive=%d, want one five-card carousel", media.calls, len(sent))
	}
}
