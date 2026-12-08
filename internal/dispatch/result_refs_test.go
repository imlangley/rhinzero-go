package dispatch

import (
	"context"
	"testing"
)

func TestResultRefsContextRoundTrip(t *testing.T) {
	ctx := context.Background()
	if _, ok := ResultRefs(ctx); ok {
		t.Fatal("bare context reported result refs")
	}
	if got := ResultRefsContext(ctx, nil); got != ctx {
		t.Fatal("empty refs must leave the context unchanged")
	}
	if ResultRefsContext(nil, []ResultRef{{Kind: "image"}}) != nil { //nolint:staticcheck // explicitly test supported nil boundary
		t.Fatal("nil context must stay nil")
	}

	refs := []ResultRef{{Kind: "image", ItemOrdinal: 2, Summary: "kucing", SourceURL: "https://example.com/p/2"}}
	with := ResultRefsContext(ctx, refs)
	got, ok := ResultRefs(with)
	if !ok || len(got) != 1 || got[0].ItemOrdinal != 2 || got[0].Kind != "image" {
		t.Fatalf("round trip = %+v ok=%v", got, ok)
	}
	// The setter copies the slice: a caller mutating its own slice afterwards
	// cannot change what this send persists.
	refs[0].Kind = "mutated"
	got, _ = ResultRefs(with)
	if got[0].Kind != "image" {
		t.Fatalf("setter kept the caller slice: %+v", got)
	}
	// Progress does not strip the declared refs; the transport decides whether
	// this send is a result (progress sends never are).
	if _, ok := ResultRefs(ProgressContext(with)); !ok {
		t.Fatal("progress context lost the declared refs")
	}
}

// TestWithoutResultRefsStripsOnlyRefs: an ancillary send (audio metadata
// caption) must not anchor the content's reference, but unrelated context values
// stay intact.
func TestWithoutResultRefsStripsOnlyRefs(t *testing.T) {
	ctx := ResultRefsContext(ProgressContext(context.Background()), []ResultRef{{Kind: "audio", ItemOrdinal: 1}})
	clean := WithoutResultRefs(ctx)
	if _, ok := ResultRefs(clean); ok {
		t.Fatal("WithoutResultRefs kept the refs")
	}
	if !IsProgress(clean) {
		t.Fatal("WithoutResultRefs dropped unrelated context values")
	}
	if _, ok := ResultRefs(WithoutResultRefs(nil)); ok { //nolint:staticcheck // explicitly test supported nil boundary
		t.Fatal("nil context yielded refs")
	}
}
