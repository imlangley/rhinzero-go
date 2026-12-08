package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
)

// resultRefMedia records the result references declared on each image send,
// then delegates to the shared fake media.
type resultRefMedia struct {
	*fakeMedia
	refs [][]dispatch.ResultRef
}

func (m *resultRefMedia) SendImage(ctx context.Context, chat, quotedID, caption string, img []byte) error {
	refs, _ := dispatch.ResultRefs(ctx)
	m.refs = append(m.refs, refs)
	return m.fakeMedia.SendImage(ctx, chat, quotedID, caption, img)
}

// TestSearchImageBatchDeclaresStableItemRefs proves each delivered search image
// carries the number the user saw plus its provider title/page URL, so a later
// turn can resolve "yang nomor 2" without a new search or stored bytes.
func TestSearchImageBatchDeclaresStableItemRefs(t *testing.T) {
	results := []search.Result{
		{URL: "https://cdn/1.jpg", Source: "https://src/1", Title: "kucing oren", Body: "artist: x"},
		{URL: "https://cdn/2.jpg", Title: ""},
		{URL: "https://cdn/3.jpg", Source: "javascript:alert(1)", Title: "kucing hitam"},
	}
	client := &fakeSearchClient{results: results, imageBytes: tinySearchPNG(t)}
	media := &resultRefMedia{fakeMedia: &fakeMedia{}}
	reg, _ := newSearchHarness(t, client, media)
	if _, err := runSearch(t, reg, media, "safebooru", "kucing", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if len(media.refs) != 3 {
		t.Fatalf("image sends = %d, want 3", len(media.refs))
	}
	want := []struct {
		ordinal int
		summary string
		source  string
	}{
		{1, "kucing oren — artist: x", "https://src/1"},
		{2, "", "https://cdn/2.jpg"},
		// An invalid page URL falls back to the provider image URL.
		{3, "kucing hitam", "https://cdn/3.jpg"},
	}
	for i, tc := range want {
		if len(media.refs[i]) != 1 {
			t.Fatalf("item %d declared %d refs, want 1", i+1, len(media.refs[i]))
		}
		ref := media.refs[i][0]
		if ref.ItemOrdinal != tc.ordinal || ref.Kind != "image" || ref.SourceURL != tc.source {
			t.Fatalf("item %d ref = %+v", i+1, ref)
		}
		if tc.summary == "" {
			if ref.Summary == "" || !strings.Contains(ref.Summary, "Safebooru") {
				t.Fatalf("item %d summary = %q, want the provider title fallback", i+1, ref.Summary)
			}
			continue
		}
		if ref.Summary != tc.summary {
			t.Fatalf("item %d summary = %q, want %q", i+1, ref.Summary, tc.summary)
		}
	}
	firstItemTwo := media.refs[1][0]

	// A later, different search is a new list: it starts at item 1 again and
	// never rewrites the earlier item 2 capture.
	other := &resultRefMedia{fakeMedia: &fakeMedia{}}
	client2 := &fakeSearchClient{
		results:    []search.Result{{URL: "https://cdn/9.jpg", Source: "https://src/9", Title: "anjing"}},
		imageBytes: tinySearchPNG(t),
	}
	reg2, _ := newSearchHarness(t, client2, other)
	if _, err := runSearch(t, reg2, other, "safebooru", "anjing", pagerOpts); err != nil {
		t.Fatalf("second search: %v", err)
	}
	if len(other.refs) != 1 || other.refs[0][0].ItemOrdinal != 1 || other.refs[0][0].Summary != "anjing" {
		t.Fatalf("second search refs = %+v", other.refs)
	}
	if media.refs[1][0] != firstItemTwo {
		t.Fatal("a later search rewrote the earlier item capture")
	}
}

// TestResultRefContextSetsOneBoundedItem: the shared producer helper attaches a
// single item-1 reference (bounded, source preserved) and leaves the context
// untouched when it has no real output to summarize.
func TestResultRefContextSetsOneBoundedItem(t *testing.T) {
	ctx := resultRefContext(context.Background(), "audio_analysis", "  judul lagu  ", "https://example.com/s")
	refs, ok := dispatch.ResultRefs(ctx)
	if !ok || len(refs) != 1 {
		t.Fatalf("refs = %v ok=%v", refs, ok)
	}
	ref := refs[0]
	if ref.Kind != "audio_analysis" || ref.ItemOrdinal != 1 || ref.Summary != "judul lagu" ||
		ref.SourceURL != "https://example.com/s" {
		t.Fatalf("ref = %+v", ref)
	}
	if _, ok := dispatch.ResultRefs(resultRefContext(context.Background(), "audio_analysis", "   ", "")); ok {
		t.Fatal("empty output declared a reference")
	}
}

// TestResetAIChatCurrentPreservesResultRefs: `.resetaichat current` clears AI
// chat history only. Result references are the requester's own bounded follow-up
// state and must survive the reset (no silent action-memory/fact/ref wipe).
func TestResetAIChatCurrentPreservesResultRefs(t *testing.T) {
	h, _ := rhinHarness(t)
	ctx := context.Background()
	if err := h.deps.DB.AppendResultRef(ctx, store.ResultRef{
		ChatJID: userJID, RequesterJID: userJID, MessageID: "keep-ref",
		Command: "gis", Kind: "image", ItemOrdinal: 1, Summary: "kucing oren",
	}); err != nil {
		t.Fatalf("seed ref: %v", err)
	}
	if err := callReset(t, h, resetEnv(userJID, userJID, "resetaichat", "current", "current"), true); err != nil {
		t.Fatalf("resetaichat current: %v", err)
	}
	rows, err := h.deps.DB.ListResultRefs(ctx, userJID, userJID)
	if err != nil || len(rows) != 1 || rows[0].MessageID != "keep-ref" {
		t.Fatalf("reset dropped result refs: rows=%v err=%v", rows, err)
	}
}

// TestDownloadGalleryRefsPerItem: a multi-item gallery declares one bounded ref
// per item with the ordinal the user receives, the item's own kind and the
// requested public source page -- never one summary for the whole batch.
func TestDownloadGalleryRefsPerItem(t *testing.T) {
	items := []downloadItem{
		{kind: wa.MediaKindImage, path: "/tmp/a.jpg"},
		{kind: wa.MediaKindVideo, path: "/tmp/b.mp4"},
		{kind: wa.MediaKindDocument, fileName: "c.pdf", path: "/tmp/c.pdf"},
	}
	refs := downloadGalleryRefs(items, "https://source.example/page", "")
	if len(refs) != 3 {
		t.Fatalf("refs = %d, want 3", len(refs))
	}
	wantKind := []string{"image", "video", "document"}
	for i, ref := range refs {
		if ref.ItemOrdinal != i+1 || ref.Kind != wantKind[i] || ref.SourceURL != "https://source.example/page" {
			t.Fatalf("item %d ref = %+v", i+1, ref)
		}
	}
	if refs[2].Summary != "c.pdf" {
		t.Fatalf("document summary = %q, want filename fallback", refs[2].Summary)
	}
	// A batch title, when present, is the shared human summary; the ordinal still
	// distinguishes each delivered item.
	titled := downloadGalleryRefs(items, "https://source.example/page", "Album Kucing")
	if titled[0].Summary != "Album Kucing" || titled[1].ItemOrdinal != 2 {
		t.Fatalf("titled refs = %+v", titled)
	}
}
