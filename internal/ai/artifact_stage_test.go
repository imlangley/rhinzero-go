package ai

// Internal-stage marker: a producer stage must be able to say "capture my
// output, do not deliver it". The helper is a plain context value; the adapter
// funnels read it, and nothing here routes on text.

import (
	"context"
	"testing"
)

// foreignStageKey is a different key type: a derived context must keep the
// marker, and an unrelated key must not be mistaken for it.
type foreignStageKey struct{}

func TestInternalStageRoundTrip(t *testing.T) {
	if IsInternalStage(context.Background()) {
		t.Fatal("plain context reported internal stage")
	}
	var nilCtx context.Context
	if IsInternalStage(nilCtx) {
		t.Fatal("nil context reported internal stage")
	}
	ctx := WithInternalStage(context.Background())
	if !IsInternalStage(ctx) {
		t.Fatal("internal stage marker not visible")
	}
	if !IsInternalStage(context.WithValue(ctx, foreignStageKey{}, true)) {
		t.Fatal("derived context lost the marker")
	}
	if IsInternalStage(context.WithValue(context.Background(), foreignStageKey{}, true)) {
		t.Fatal("foreign context key reported internal stage")
	}
}

func TestWithInternalStageNilContext(t *testing.T) {
	var nilCtx context.Context
	ctx := WithInternalStage(nilCtx)
	if ctx == nil || !IsInternalStage(ctx) {
		t.Fatal("nil context did not get a usable stage marker")
	}
}
