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
	"strings"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// replyEnvelopeKey is the private context key; no other package can set it.
type replyEnvelopeKey struct{}

type commandContextKey struct{}
type progressContextKey struct{}
type botActionCommandKey struct{}
type failureFeedbackKey struct{}
type resultRefsKey struct{}

// ResultRef is one bounded reference to a result the admitted command actually
// produced: what it was (kind), the item number the user saw, a short summary
// of output already produced and, when one really exists, a public source URL.
// It never carries media bytes, local paths, prompts or provider bodies.
type ResultRef struct {
	Kind        string
	ItemOrdinal int
	Summary     string
	SourceURL   string
}

// ResultRefsContext declares the result references the next acknowledged send
// of this handler carries. Only the adapter's success path persists them, so a
// failed/ambiguous send or a progress preamble never becomes a reference.
// Empty refs leave ctx unchanged.
func ResultRefsContext(ctx context.Context, refs []ResultRef) context.Context {
	if ctx == nil || len(refs) == 0 {
		return ctx
	}
	copied := make([]ResultRef, len(refs))
	copy(copied, refs)
	return context.WithValue(ctx, resultRefsKey{}, copied)
}

// ResultRefs returns the result references declared for this send, if any.
func ResultRefs(ctx context.Context) ([]ResultRef, bool) {
	refs, ok := ctx.Value(resultRefsKey{}).([]ResultRef)
	return refs, ok && len(refs) > 0
}

// WithoutResultRefs returns ctx with any declared result references removed. A
// handler uses it for an ancillary send that is NOT itself the result (for
// example an audio metadata caption), so only the real content send anchors the
// reference. A nil ctx still yields a usable empty value-less context.
func WithoutResultRefs(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, resultRefsKey{}, []ResultRef(nil))
}

// MarkNoRetry records that the admitted frame already attempted work, so a
// later failure is journaled FailedNoRetry instead of a replayable failure.
func MarkNoRetry(ctx context.Context) {
	if cc, ok := ctx.Value(commandContextKey{}).(*CommandContext); ok {
		cc.MarkNoRetry()
	}
}

// NoRetryRequested reports whether MarkNoRetry was recorded for this frame.
func NoRetryRequested(ctx context.Context) bool {
	cc, ok := ctx.Value(commandContextKey{}).(*CommandContext)
	return ok && cc.NoRetry()
}

// SuppressFailureFeedback hides the dispatcher's generic failure/refund bubble
// for a nested child whose outcome the trusted caller reports itself. The
// financial result and error stay truthful; only the duplicate bubble is cut.
func SuppressFailureFeedback(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	return context.WithValue(ctx, failureFeedbackKey{}, true)
}

// FailureFeedbackSuppressed reports whether the generic failure bubble is off.
func FailureFeedbackSuppressed(ctx context.Context) bool {
	suppressed, _ := ctx.Value(failureFeedbackKey{}).(bool)
	return suppressed
}

// RecordEffect prevents replay of an accepted send or completed mutation after a later failure.
func RecordEffect(ctx context.Context) {
	if progress, _ := ctx.Value(progressContextKey{}).(bool); progress {
		return
	}
	if cc, ok := ctx.Value(commandContextKey{}).(*CommandContext); ok {
		cc.MarkEffect()
	}
}

// ProgressContext excludes a preamble from completion and replay evidence.
func ProgressContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, progressContextKey{}, true)
}

// IsProgress reports whether ctx is a progress preamble send. Transport
// observers use it to skip progress feedback the same way RecordEffect does.
func IsProgress(ctx context.Context) bool {
	progress, _ := ctx.Value(progressContextKey{}).(bool)
	return progress
}

// IsAdmitted reports whether ctx is inside an admitted command handler. Guard
// rejections and bare transport callers carry the reply envelope but not this
// marker, so observers can avoid recording them as command results.
func IsAdmitted(ctx context.Context) bool {
	_, ok := ctx.Value(commandContextKey{}).(*CommandContext)
	return ok
}

// BotActionContext marks a trusted runtime caller that sends its own confirmed
// bot output outside the dispatcher (passive sticker reply). Ordinary callers
// carrying only WithReplyEnvelope are not command results and stay unmarked.
func BotActionContext(ctx context.Context, command string) context.Context {
	if ctx == nil {
		return nil
	}
	command = strings.TrimSpace(command)
	if command == "" {
		return ctx
	}
	return context.WithValue(ctx, botActionCommandKey{}, command)
}

// BotActionCommand returns the trusted runtime command marker when present.
func BotActionCommand(ctx context.Context) (string, bool) {
	command, ok := ctx.Value(botActionCommandKey{}).(string)
	return command, ok && command != ""
}

// withReplyEnvelope installs env on ctx for the outbound quote seam. The value
// is the original normalized envelope (env.Raw stays the inbound command leaf);
// callers must pass it by value and never mutate the stored one.
func withReplyEnvelope(ctx context.Context, env ingest.Envelope) context.Context {
	return context.WithValue(ctx, replyEnvelopeKey{}, env)
}

// WithReplyEnvelope installs an already-admitted inbound envelope for a caller
// that sends outside the dispatcher but must still quote the same trusted leaf
// (the passive sticker reply). Only pass a normalized envelope for this send;
// never one from another chat or message.
func WithReplyEnvelope(ctx context.Context, env ingest.Envelope) context.Context {
	return withReplyEnvelope(ctx, env)
}

// ReplyEnvelope returns the original normalized envelope the dispatcher
// installed for this handler context. ok is false when dispatch did not install
// one (a bare caller). It returns the immutable stored value — callers must not
// mutate it.
func ReplyEnvelope(ctx context.Context) (ingest.Envelope, bool) {
	env, ok := ctx.Value(replyEnvelopeKey{}).(ingest.Envelope)
	return env, ok
}
