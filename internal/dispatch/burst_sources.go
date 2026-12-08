package dispatch

import (
	"context"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// BurstSourcesFromContext returns the accepted originals of the coalesced
// passive burst running for ctx, in arrival order (anchor last), as a defensive
// copy. It returns nil for a single-frame command or when ctx carries no
// admitted command.
//
// The frames are the trusted, already-admitted originals: a caller selecting a
// per-source input (for example a media action that must operate on the source
// the user referenced) must read each frame's own leaf under current-first
// rules and must never treat a source's text as consent. The slice is a copy;
// the caller must not mutate the envelopes.
func BurstSourcesFromContext(ctx context.Context) []ingest.Envelope {
	if ctx == nil {
		return nil
	}
	cc, ok := ctx.Value(commandContextKey{}).(*CommandContext)
	if !ok || cc == nil {
		return nil
	}
	return cc.BurstFrames()
}
