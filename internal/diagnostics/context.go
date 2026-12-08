package diagnostics

import "context"

// Trace carries per-interaction correlation fields that the app layer attaches to
// a request context so an inbound message and its outbound/runtime outcomes can
// be joined. It deliberately holds no Recorder: the handler reaches App.diag
// directly, avoiding a raw pointer or ownership coupling in the context.
type Trace struct {
	Chat        string
	Sender      string
	RequestID   string
	Command     string
	Sensitive   bool
	OriginalIDs []string // every original message id in a coalesced burst
}

type traceKey struct{}

// WithTrace returns a context carrying a copy of t (including a copied
// OriginalIDs slice), preserving immutability for callers.
func WithTrace(ctx context.Context, t Trace) context.Context {
	t.OriginalIDs = cloneStrings(t.OriginalIDs)
	return context.WithValue(ctx, traceKey{}, t)
}

// TraceFrom returns a copy of the Trace stored in ctx, if any.
func TraceFrom(ctx context.Context) (Trace, bool) {
	t, ok := ctx.Value(traceKey{}).(Trace)
	if !ok {
		return Trace{}, false
	}
	t.OriginalIDs = cloneStrings(t.OriginalIDs)
	return t, true
}

func cloneStrings(s []string) []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s))
	copy(out, s)
	return out
}
