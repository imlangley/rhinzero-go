package commands

import (
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// An empty first page is "nothing found", not "no more results".
func TestPinterestEmptyFirstPage(t *testing.T) {
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, _ := newSearchHarness(t, &fakeSearchClient{}, media)
	_, err := runSearch(t, reg, media, "pin", "meme kucing")
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || usage.Message != "ga nemu hasil nih." {
		t.Fatalf("err = %v", err)
	}
}

// Replying to the .menu card reaches the AI; a real broken PDF is still refused.
func TestRhinRepliesToMenuDocument(t *testing.T) {
	for name, want := range map[string]int{menuDocumentV1Name: 1, "tugas.pdf": 0} {
		ih := newAIIntegrityHarness(t)
		media := ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: menuDocumentV1Mime, FileName: name, Size: uint64(len(menuDocumentV1Bytes))}
		err := ih.invoke(t, "rhin", "fiturnya apa aja", ingest.Envelope{Quoted: &ingest.QuotedMessage{Media: media}})
		if ih.provider.called != want || (err == nil) != (want == 1) {
			t.Errorf("%s: AI calls = %d, want %d (err %v)", name, ih.provider.called, want, err)
		}
	}
}
