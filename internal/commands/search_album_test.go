package commands

import (
	"errors"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/wa"
)

func albumResults(n int) []search.Result {
	results := make([]search.Result, n)
	for i := range results {
		results[i] = search.Result{URL: "https://example.com/" + string(rune('a'+i)) + ".jpg", Source: "src", Title: "Album image"}
	}
	return results
}

// TestSearchAlbumReplacesSequentialFanout proves one multi-result command sends
// ONE native album whose first caption carries the title and the batch detail,
// and does not also replay the images sequentially or send a second card.
func TestSearchAlbumReplacesSequentialFanout(t *testing.T) {
	client := &fakeSearchClient{results: albumResults(3), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, _ := newSearchHarness(t, client, media)

	if _, err := runSearch(t, reg, media, "safebooru", "cats"); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.calls != 1 {
		t.Fatalf("album calls = %d, want 1", media.calls)
	}
	if len(media.specs) != 3 {
		t.Fatalf("album sources = %d, want 3", len(media.specs))
	}
	for i, spec := range media.specs {
		if spec.Kind != wa.MediaKindImage || spec.MimeType != "image/jpeg" || len(spec.Data) == 0 {
			t.Fatalf("source %d = %+v, want normalized JPEG", i, spec)
		}
	}
	if media.specs[0].Caption != "Album image\nhasil \"cats\" · gambar 1-3 dari 3" {
		t.Fatalf("first caption = %q, want title + detail", media.specs[0].Caption)
	}
	if strings.Contains(media.specs[0].Caption, "src") {
		t.Fatalf("caption still carries the source: %q", media.specs[0].Caption)
	}
	if media.specs[1].Caption != "" || media.specs[2].Caption != "" {
		t.Fatalf("later captions = %q/%q, want empty", media.specs[1].Caption, media.specs[2].Caption)
	}
	if len(media.replies) != 0 {
		t.Fatalf("replies = %v, want none (detail lives in the album caption)", media.replies)
	}
	if len(media.images) != 0 {
		t.Fatalf("sequential fanout still ran: images=%d", len(media.images))
	}
}

// TestSearchAlbumPreSendFailureFallsBack keeps the old sequential behavior when
// no album stanza was acknowledged.
func TestSearchAlbumPreSendFailureFallsBack(t *testing.T) {
	boom := errors.New("prepare failed")
	client := &fakeSearchClient{results: albumResults(3), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}, err: boom}
	reg, _ := newSearchHarness(t, client, media)

	if _, err := runSearch(t, reg, media, "safebooru", "cats"); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.calls != 1 {
		t.Fatalf("album calls = %d, want 1", media.calls)
	}
	if len(media.images) != 3 {
		t.Fatalf("fallback images = %d, want 3", len(media.images))
	}
}

// TestSearchAlbumPartialFailureDoesNotReplay proves an acknowledged parent makes
// the partial failure final: no sequential replay, and the handler marks the
// media failure so the dispatcher owns the refund.
func TestSearchAlbumPartialFailureDoesNotReplay(t *testing.T) {
	boom := errors.New("child send failed")
	client := &fakeSearchClient{results: albumResults(3), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{
		fakeMedia: &fakeMedia{},
		result:    wa.AlbumResult{ParentID: "PARENT-1", Sent: 1, SendAttempted: true},
		err:       boom,
	}
	reg, _ := newSearchHarness(t, client, media)

	cc, err := runSearch(t, reg, media, "safebooru", "cats")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want album cause", err)
	}
	if !cc.MediaFailed() {
		t.Fatal("media failure not marked")
	}
	if media.calls != 1 {
		t.Fatalf("album calls = %d, want 1", media.calls)
	}
	if len(media.images) != 0 {
		t.Fatalf("fallback replayed delivered items: images=%d", len(media.images))
	}
}

// TestSearchAlbumAmbiguousSendDoesNotFallback proves an attempted parent send
// with no acknowledged ParentID is still final: a timeout may have delivered
// the album, so sequential replay is forbidden.
func TestSearchAlbumAmbiguousSendDoesNotFallback(t *testing.T) {
	boom := errors.New("album send timeout")
	client := &fakeSearchClient{results: albumResults(3), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{
		fakeMedia: &fakeMedia{},
		result:    wa.AlbumResult{SendAttempted: true},
		err:       boom,
	}
	reg, _ := newSearchHarness(t, client, media)

	cc, err := runSearch(t, reg, media, "safebooru", "cats")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want album cause", err)
	}
	if !cc.MediaFailed() {
		t.Fatal("media failure not marked")
	}
	if media.calls != 1 {
		t.Fatalf("album calls = %d, want 1", media.calls)
	}
	if len(media.images) != 0 {
		t.Fatalf("ambiguous send replayed sequentially: images=%d", len(media.images))
	}
}

// TestPinAlbumKeepsPaginationCaption proves `.pin` paging feeds the album with
// the sliced results and preserves the offset caption on the first source.
func TestPinAlbumKeepsPaginationCaption(t *testing.T) {
	client := &fakeSearchClient{
		pinterest:  []string{"https://i.pinimg.com/1.jpg", "https://i.pinimg.com/2.jpg", "https://i.pinimg.com/3.jpg", "https://i.pinimg.com/4.jpg"},
		imageBytes: tinySearchPNG(t),
	}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, _ := newSearchHarness(t, client, media)

	if _, err := runSearch(t, reg, media, "pin", "kucing --geser 2 --page 2"); err != nil {
		t.Fatalf("pin: %v", err)
	}
	if media.calls != 1 || len(media.specs) != 2 {
		t.Fatalf("album calls/sources = %d/%d, want 1/2", media.calls, len(media.specs))
	}
	if strings.Contains(media.specs[0].Caption, "Pinterest #") {
		t.Fatalf("first caption = %q, synthetic title leaked", media.specs[0].Caption)
	}
	if !strings.Contains(media.specs[0].Caption, "gambar ") {
		t.Fatalf("first caption = %q, want the batch range", media.specs[0].Caption)
	}
	if !strings.Contains(media.specs[0].Caption, `hasil "kucing" · gambar 3-4 dari 4`) {
		t.Fatalf("first caption = %q, want the page range merged in", media.specs[0].Caption)
	}
	if media.specs[1].Caption != "" {
		t.Fatalf("second caption = %q, want empty", media.specs[1].Caption)
	}
	if len(media.replies) != 0 {
		t.Fatalf("replies = %v, want none", media.replies)
	}
	if len(media.images) != 0 {
		t.Fatalf("sequential fanout still ran: images=%d", len(media.images))
	}
}

func TestPinAlbumCaptionDenominatorAbsolute(t *testing.T) {
	urls := make([]string, 16)
	for i := range urls {
		urls[i] = "https://i.pinimg.com/x.jpg"
	}
	client := &fakeSearchClient{pinterest: urls, imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, _ := newSearchHarness(t, client, media)

	if _, err := runSearch(t, reg, media, "pin", "kucing --geser 8 --page 2"); err != nil {
		t.Fatalf("pin: %v", err)
	}
	if media.calls != 1 || len(media.specs) != 8 {
		t.Fatalf("album calls/sources = %d/%d, want 1/8", media.calls, len(media.specs))
	}
	if !strings.Contains(media.specs[0].Caption, "gambar 9-16 dari 16") {
		t.Fatalf("first caption = %q, want gambar 9-16 dari 16", media.specs[0].Caption)
	}
	if strings.Contains(media.specs[0].Caption, "dari 8") {
		t.Fatalf("first caption = %q, still uses the page size as denominator", media.specs[0].Caption)
	}
}
