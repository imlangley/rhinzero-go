// reply_context.go — the outbound quote seam.
//
// The dispatcher installs the ORIGINAL immutable normalized envelope on the
// handler context so the transport (the wa adapter) can quote the inbound
// command leaf itself. It must NOT thread env.Quoted.RawQuoted here: that is
// the message the USER replied to, not the command they typed, and conflating
// the two mis-attributes quotes (parity review item 2).
//
// The context value is set once per dispatch and read by the adapter; it is a
// plain immutable struct, not a cache, registry or global. The transport owns
// the ReplyKey / send consumer — this file only carries the envelope and the
// getter.
package dispatch

import (
	"context"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// replyEnvelopeKey is the private context key; no other package can set it.
type replyEnvelopeKey struct{}

// withReplyEnvelope installs env on ctx for the outbound quote seam. The value
// is the original normalized envelope (env.Raw stays the inbound command leaf);
// callers must pass it by value and never mutate the stored one.
func withReplyEnvelope(ctx context.Context, env ingest.Envelope) context.Context {
	return context.WithValue(ctx, replyEnvelopeKey{}, env)
}

// ReplyEnvelope returns the original normalized envelope the dispatcher
// installed for this handler context. ok is false when dispatch did not install
// one (a bare caller). It returns the immutable stored value — callers must not
// mutate it.
func ReplyEnvelope(ctx context.Context) (ingest.Envelope, bool) {
	if ctx == nil {
		return ingest.Envelope{}, false
	}
	env, ok := ctx.Value(replyEnvelopeKey{}).(ingest.Envelope)
	return env, ok
}
