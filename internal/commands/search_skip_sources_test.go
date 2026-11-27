package commands

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media/search"
)

// sourcedResults builds n results whose URLs and sources are distinct so a
// leaked URL is attributable to one image.
func sourcedResults(n int) []search.Result {
	out := make([]search.Result, n)
	for i := range out {
		out[i] = search.Result{
			URL:    fmt.Sprintf("https://example.com/%d.jpg", i+1),
			Source: fmt.Sprintf("https://src/%d", i+1),
		}
	}
	return out
}

func TestSearchBatchSkipsUnsupportedImage(t *testing.T) {
	boom := errors.New("media image: dimensions exceed limit")
	results := sourcedResults(5)
	client := &fakeSearchClient{
		results:       results,
		imageBytes:    tinySearchPNG(t),
		imageErrByURL: map[string]error{results[2].URL: boom},
	}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)

	cc, err := runSearch(t, reg, media, "safebooru", "cats")
	if err != nil {
		t.Fatalf("one bad candidate failed the batch: %v", err)
	}
	if cc.MediaFailed() {
		t.Fatal("skip wrongly marked media failed")
	}
	if len(media.images) != 4 {
		t.Fatalf("images sent = %d, want 4", len(media.images))
	}
	if len(media.replies) != 1 {
		t.Fatalf("summary replies = %d, want 1: %v", len(media.replies), media.replies)
	}
	got := media.replies[0]
	if !strings.Contains(got, `hasil "cats"`) || !strings.Contains(got, "gambar 1-4 dari 4") {
		t.Fatalf("summary %q missing query/range", got)
	}
	if strings.Contains(got, "dilewati") || strings.Count(got, "\n│ ") != 2 {
		t.Fatalf("summary %q must carry exactly query+range", got)
	}
	for _, caption := range media.imageCaptions {
		if strings.Contains(caption, "https://") || strings.Contains(caption, boom.Error()) {
			t.Fatalf("caption leaked a URL or raw error: %q", caption)
		}
	}
}

func TestSearchBatchAllUnsupportedReturnsError(t *testing.T) {
	boom := errors.New("media image: dimensions exceed limit")
	results := sourcedResults(3)
	fail := map[string]error{}
	for _, result := range results {
		fail[result.URL] = boom
	}
	client := &fakeSearchClient{results: results, imageBytes: tinySearchPNG(t), imageErrByURL: fail}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)

	cc, err := runSearch(t, reg, media, "safebooru", "cats")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want prepare cause", err)
	}
	if !cc.MediaFailed() {
		t.Fatal("all-skipped batch must mark media failed")
	}
	if len(media.images) != 0 || len(media.replies) != 0 {
		t.Fatalf("sent images/replies = %d/%d, want 0/0", len(media.images), len(media.replies))
	}
}

func TestSearchBatchSummaryNamesQueryAndRange(t *testing.T) {
	client := &fakeSearchClient{results: sourcedResults(3), imageBytes: tinySearchPNG(t)}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)

	if _, err := runSearch(t, reg, media, "safebooru", "cats"); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if len(media.replies) != 1 {
		t.Fatalf("summary replies = %d, want 1: %v", len(media.replies), media.replies)
	}
	got := media.replies[0]
	if !strings.Contains(got, "*SAFEBOORU*") || !strings.Contains(got, `hasil "cats"`) || !strings.Contains(got, "gambar 1-3 dari 3") {
		t.Fatalf("summary = %q, want platform/query/range", got)
	}
	if strings.Contains(got, "https://") || strings.Contains(got, "dilewati") {
		t.Fatalf("summary = %q, want no URLs and no skip row", got)
	}
}

func TestSearchSingleResultSendsNoSummary(t *testing.T) {
	client := &fakeSearchClient{results: sourcedResults(1), imageBytes: tinySearchPNG(t)}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)

	if _, err := runSearch(t, reg, media, "safebooru", "cats"); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if len(media.images) != 1 || len(media.replies) != 0 {
		t.Fatalf("images/replies = %d/%d, want 1/0", len(media.images), len(media.replies))
	}
}

func TestSearchAlbumSkipsUnsupportedImage(t *testing.T) {
	boom := errors.New("media image: dimensions exceed limit")
	results := sourcedResults(5)
	client := &fakeSearchClient{
		results:       results,
		imageBytes:    tinySearchPNG(t),
		imageErrByURL: map[string]error{results[2].URL: boom},
	}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, _ := newSearchHarness(t, client, media)

	cc, err := runSearch(t, reg, media, "safebooru", "cats")
	if err != nil {
		t.Fatalf("album batch failed on one candidate: %v", err)
	}
	if cc.MediaFailed() {
		t.Fatal("skip wrongly marked media failed")
	}
	if len(media.images) != 4 {
		t.Fatalf("fallback images = %d, want 4", len(media.images))
	}
	if len(media.replies) != 1 || strings.Contains(media.replies[0], "dilewati") {
		t.Fatalf("summary = %v, want one silent card", media.replies)
	}
	if strings.Contains(media.replies[0], boom.Error()) {
		t.Fatalf("summary leaked raw error: %q", media.replies[0])
	}
}

func TestSearchAlbumSendsSummaryAfterAlbum(t *testing.T) {
	client := &fakeSearchClient{results: sourcedResults(3), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, _ := newSearchHarness(t, client, media)

	if _, err := runSearch(t, reg, media, "safebooru", "cats"); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.calls != 1 || len(media.specs) != 3 {
		t.Fatalf("album calls/sources = %d/%d, want 1/3", media.calls, len(media.specs))
	}
	if len(media.replies) != 1 {
		t.Fatalf("summary replies = %d, want 1: %v", len(media.replies), media.replies)
	}
	got := media.replies[0]
	if !strings.Contains(got, `hasil "cats"`) || !strings.Contains(got, "gambar 1-3 dari 3") || strings.Contains(got, "https://") {
		t.Fatalf("summary = %q wrong", got)
	}
}
