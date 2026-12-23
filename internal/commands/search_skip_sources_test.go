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
	if len(media.replies) != 0 {
		t.Fatalf("replies = %v, want none: detail belongs in the first caption", media.replies)
	}
	first := media.imageCaptions[0]
	if !strings.Contains(first, `hasil "cats"`) || !strings.Contains(first, "gambar 1-5") {
		t.Fatalf("first caption %q missing query/planned range", first)
	}
	for _, caption := range media.imageCaptions[1:] {
		if strings.Contains(caption, "gambar ") || strings.Contains(caption, "hasil") {
			t.Fatalf("later caption %q still carries detail", caption)
		}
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

func TestSearchBatchCaptionNamesQueryAndRange(t *testing.T) {
	client := &fakeSearchClient{results: sourcedResults(3), imageBytes: tinySearchPNG(t)}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)

	if _, err := runSearch(t, reg, media, "safebooru", "cats"); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if len(media.replies) != 0 {
		t.Fatalf("replies = %v, want none: detail belongs in the first caption", media.replies)
	}
	if len(media.imageCaptions) != 3 {
		t.Fatalf("captions = %v, want 3", media.imageCaptions)
	}
	got := media.imageCaptions[0]
	if !strings.Contains(got, "*Gambar 1*") || strings.Contains(got, "Safebooru") || !strings.Contains(got, `hasil "cats"`) || !strings.Contains(got, "gambar 1-3") {
		t.Fatalf("first caption = %q, want title/query/range", got)
	}
	if strings.Contains(got, "https://") || strings.Contains(got, "dilewati") {
		t.Fatalf("first caption = %q, want no URLs and no skip row", got)
	}
	for _, caption := range media.imageCaptions[1:] {
		if strings.Contains(caption, "gambar ") || strings.Contains(caption, "hasil") {
			t.Fatalf("later caption %q still carries detail", caption)
		}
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
	got := media.imageCaptions[0]
	if strings.Contains(got, "gambar") || strings.Contains(got, "hasil") {
		t.Fatalf("single caption = %q, want title only", got)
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
	if media.calls != 1 || len(media.specs) != 4 {
		t.Fatalf("album calls/specs = %d/%d, want 1/4 (skip the bad image, keep one album)", media.calls, len(media.specs))
	}
	if len(media.replies) != 0 {
		t.Fatalf("replies = %v, want none", media.replies)
	}
	first := media.specs[0].Caption
	if !strings.Contains(first, "gambar 1-5") || strings.Contains(first, boom.Error()) {
		t.Fatalf("first caption = %q, want the planned range and no raw error", first)
	}
}

func TestSearchAlbumCaptionMergesDetail(t *testing.T) {
	client := &fakeSearchClient{results: sourcedResults(3), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, _ := newSearchHarness(t, client, media)

	if _, err := runSearch(t, reg, media, "safebooru", "cats"); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.calls != 1 || len(media.specs) != 3 {
		t.Fatalf("album calls/sources = %d/%d, want 1/3", media.calls, len(media.specs))
	}
	if len(media.replies) != 0 {
		t.Fatalf("replies = %v, want none", media.replies)
	}
	got := media.specs[0].Caption
	if !strings.Contains(got, `hasil "cats"`) || !strings.Contains(got, "gambar 1-3") || strings.Contains(got, "https://") {
		t.Fatalf("first caption = %q wrong", got)
	}
	if media.specs[1].Caption != "" || media.specs[2].Caption != "" {
		t.Fatalf("later captions = %q/%q, want empty", media.specs[1].Caption, media.specs[2].Caption)
	}
}
