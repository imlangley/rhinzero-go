package diagnostics

import (
	"context"
	"testing"
)

func TestTraceRoundTripAndCopy(t *testing.T) {
	ids := []string{"a", "b"}
	ctx := WithTrace(context.Background(), Trace{Chat: "c", Sender: "s", RequestID: "r", Command: ".ss", OriginalIDs: ids})
	ids[0] = "mutated" // caller mutation must not affect the stored trace

	got, ok := TraceFrom(ctx)
	if !ok {
		t.Fatal("trace missing")
	}
	if got.Chat != "c" || got.Command != ".ss" || len(got.OriginalIDs) != 2 || got.OriginalIDs[0] != "a" {
		t.Fatalf("trace round-trip wrong: %+v", got)
	}
	got.OriginalIDs[0] = "changed" // returned copy mutation must not affect stored trace
	again, _ := TraceFrom(ctx)
	if again.OriginalIDs[0] != "a" {
		t.Fatalf("TraceFrom did not return a copy: %v", again.OriginalIDs)
	}
	if _, ok := TraceFrom(context.Background()); ok {
		t.Fatal("empty context reported a trace")
	}
}
