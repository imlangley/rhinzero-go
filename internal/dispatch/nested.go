package dispatch

// nested.go - guarded inline dispatch of one command from inside an admitted
// handler (F7a action bridge).
//
// The child reuses the full guard/credit/handler pipeline on a copy of the
// parent's ORIGINAL envelope: same chat, sender and WhatsApp message id, so the
// quote seam still points at the real inbound leaf. The child never acquires or
// marks the parent dedupe journal, never fabricates a message id, and cannot
// recurse.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	maxNestedCommandLen = 64
	maxNestedRawArgs    = 4096
	maxNestedArgs       = 64
	maxNestedArgLen     = 512
)

// NestedInvocation is the child command the trusted parent wants to run.
type NestedInvocation struct {
	Command string
	RawArgs string
	Args    []string
	// MentionedJIDs replaces the frame's mention and quote with targets the
	// runtime already resolved, for commands that read their target from them.
	// A confirm tap carries no mention and quotes the bot's own question.
	MentionedJIDs []string
	// As runs the child as the member who asked, from the admitted envelope
	// stored at offer time: their guards, rate limit and credits apply while
	// someone else in the same chat tapped. It must be a frame of that chat.
	As *ingest.Envelope
}

// NestedResult is the truthful child outcome for the parent terminal tool.
type NestedResult struct {
	Result       Result
	EffectDone   bool
	Attempted    bool
	MediaFailed  bool
	Usage        bool
	FeedbackSent bool
	Err          error
}

// nestedEntryKey marks a context that is already inside a nested child; a
// second ExecuteNested on it is denied instead of recursing.
type nestedEntryKey struct{}

// TrustedInput is a trusted, already-admitted input SOURCE for a nested child.
// It overlays only the child's input media; it never changes the parent's
// chat/sender/message identity or the outbound quote leaf (the parent command
// message stays the quoted target). This is how a child reads the exact bytes a
// sole burst sibling carried or a runtime artifact produced, instead of guessing
// an anchor from a bare MediaKind.
type TrustedInput struct {
	// Source is a same-chat, same-sender accepted burst envelope (a sole sibling)
	// whose own media the child reads. Its Raw/Media/Quoted drive the download;
	// its identity is never adopted. A foreign or stale frame supplies nothing.
	Source *ingest.Envelope
	// Media is a trusted media descriptor for a runtime-produced artifact whose
	// bytes are supplied separately by the caller's context (the adapter read
	// seam). It only lets the child's readiness gate see the right kind/mime.
	Media *ingest.MediaInfo
}

type trustedInputKey struct{}

// WithTrustedInput installs a trusted child input source on ctx. A zero value
// leaves ctx unchanged.
func WithTrustedInput(ctx context.Context, in TrustedInput) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if in.Source == nil && in.Media == nil {
		return ctx
	}
	return context.WithValue(ctx, trustedInputKey{}, in)
}

// TrustedInputFrom returns the child input source, if one was installed.
func TrustedInputFrom(ctx context.Context) (TrustedInput, bool) {
	if ctx == nil {
		return TrustedInput{}, false
	}
	in, ok := ctx.Value(trustedInputKey{}).(TrustedInput)
	return in, ok && (in.Source != nil || in.Media != nil)
}

// ExecuteNested runs inv through the full admitted pipeline using the trusted
// parent envelope and live role/ban/rate/credit checks. The caller must be an
// admitted handler (CommandContext) with the original ReplyEnvelope. It never
// invokes the scheduler, acquires dedupe, or mutates the parent journal.
func (d *Dispatcher) ExecuteNested(ctx context.Context, inv NestedInvocation, now time.Time) NestedResult {
	if ctx == nil {
		return NestedResult{Result: ResultFailed, Err: errors.New("dispatch: nested dispatch requires a context")}
	}
	if ctx.Value(nestedEntryKey{}) != nil {
		return NestedResult{Result: ResultFailed, Err: errors.New("dispatch: recursive nested dispatch denied")}
	}
	parentCC, ok := ctx.Value(commandContextKey{}).(*CommandContext)
	if !ok || parentCC == nil {
		return NestedResult{Result: ResultFailed, Err: errors.New("dispatch: nested dispatch requires an admitted parent")}
	}
	parentEnv, ok := ReplyEnvelope(ctx)
	if !ok {
		return NestedResult{Result: ResultFailed, Err: errors.New("dispatch: nested dispatch requires the parent reply envelope")}
	}
	if parentEnv.ChatJID != parentCC.Envelope.ChatJID ||
		parentEnv.SenderJID != parentCC.Envelope.SenderJID ||
		parentEnv.MessageID != parentCC.Envelope.MessageID {
		return NestedResult{Result: ResultFailed, Err: errors.New("dispatch: nested envelope does not match the admitted parent")}
	}
	if parentEnv.ChatJID == "" || parentEnv.SenderJID == "" || parentEnv.MessageID == "" {
		return NestedResult{Result: ResultFailed, Err: errors.New("dispatch: nested dispatch requires a complete parent frame")}
	}
	if inv.As != nil {
		if inv.As.ChatJID != parentEnv.ChatJID || inv.As.SenderJID == "" || inv.As.MessageID == "" {
			return NestedResult{Result: ResultFailed, Err: errors.New("dispatch: nested asker is not from this chat")}
		}
		parentEnv = *inv.As
	}
	env, err := nestedEnvelope(parentEnv, inv)
	if err != nil {
		return NestedResult{Result: ResultFailed, Err: err}
	}
	// A trusted input source overlays ONLY the child's input media. The parent
	// identity (chat/sender/message) and the outbound quote leaf are untouched,
	// so the parent journal/effect identity and the quoted command stay intact.
	if in, ok := TrustedInputFrom(ctx); ok {
		env = applyTrustedInput(parentEnv, env, in)
	}

	res := NestedResult{}
	childCtx := context.WithValue(ctx, nestedEntryKey{}, true)
	quoteEnv := parentEnv
	quoteEnv.Command, quoteEnv.RawArgs, quoteEnv.Args = env.Command, env.RawArgs, env.Args
	res.Result = d.dispatchAdmittedWith(childCtx, env, now, dispatchOptions{
		journal:       false,
		nested:        &res,
		replyEnvelope: &quoteEnv,
	})
	// A started child must never be replayed by the parent, and a confirmed
	// child effect is the parent's effect too.
	if res.Attempted {
		MarkNoRetry(ctx)
	}
	if res.EffectDone {
		RecordEffect(ctx)
	}
	return res
}

func nestedEnvelope(parent ingest.Envelope, inv NestedInvocation) (ingest.Envelope, error) {
	cmd := strings.ToLower(strings.TrimSpace(inv.Command))
	if !validNestedCommand(cmd) {
		return ingest.Envelope{}, fmt.Errorf("dispatch: invalid nested command")
	}
	if len(inv.RawArgs) > maxNestedRawArgs {
		return ingest.Envelope{}, fmt.Errorf("dispatch: nested raw args too large")
	}
	if len(inv.Args) > maxNestedArgs {
		return ingest.Envelope{}, fmt.Errorf("dispatch: nested args too many")
	}
	args := make([]string, 0, len(inv.Args))
	for _, arg := range inv.Args {
		if len(arg) > maxNestedArgLen {
			return ingest.Envelope{}, fmt.Errorf("dispatch: nested arg too large")
		}
		args = append(args, arg)
	}
	if inv.Args == nil && inv.RawArgs != "" {
		args = strings.Fields(inv.RawArgs)
		if len(args) > maxNestedArgs {
			return ingest.Envelope{}, fmt.Errorf("dispatch: nested args too many")
		}
		for _, arg := range args {
			if len(arg) > maxNestedArgLen {
				return ingest.Envelope{}, fmt.Errorf("dispatch: nested arg too large")
			}
		}
	}

	env := parent
	env.Command = cmd
	env.RawArgs = inv.RawArgs
	env.Args = args
	if len(inv.MentionedJIDs) > 0 {
		env.MentionedJIDs, env.Quoted, env.QuotedParticipantAlt = inv.MentionedJIDs, nil, ""
	}
	prefix := parent.Prefix
	if prefix == "" {
		prefix = "."
	}
	env.RawText = prefix + cmd
	if inv.RawArgs != "" {
		env.RawText += " " + inv.RawArgs
	}
	// Force the message path: the child is an action, not a reaction/edit.
	// IsViewOnce and the raw leaf stay as the original private provenance.
	env.Kind = ingest.KindMessage
	env.ReactionEmoji = ""
	env.ReactionTargetID = ""
	env.IsEdit = false
	env.IsGroupStatusMention = false
	return env, nil
}

// applyTrustedInput overlays a trusted child input source onto the child
// envelope. Only the child's media DESCRIPTOR is changed; ChatJID/SenderJID/
// MessageID, Raw (the quoted command leaf) and Quoted stay the parent's, so the
// outbound quote and the parent journal identity are untouched. The adapter read
// seam pulls the actual leaf bytes from the sibling itself. A sibling Source must
// match the admitted parent's chat+sender or it supplies nothing (fail closed,
// never cross-identity input).
func applyTrustedInput(parent, child ingest.Envelope, in TrustedInput) ingest.Envelope {
	if src := in.Source; src != nil {
		if src.ChatJID != parent.ChatJID || src.SenderJID != parent.SenderJID ||
			src.ChatJID == "" || src.SenderJID == "" {
			return child
		}
		child.Media = effectiveMedia(*src)
		child.Raw = src.Raw
		child.Quoted = src.Quoted
		return child
	}
	if in.Media != nil {
		child.Media = *in.Media
		child.Raw = nil
		child.Quoted = nil
	}
	return child
}

// effectiveMedia is the media an envelope will actually supply, mirroring
// adapter.downloadMedia: a quoted leaf wins when the quote carries media, else
// the attached leaf. Selection and fetch must agree on which leaf is used.
func effectiveMedia(env ingest.Envelope) ingest.MediaInfo {
	if env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone {
		return env.Quoted.Media
	}
	return env.Media
}

func validNestedCommand(cmd string) bool {
	if cmd == "" || len(cmd) > maxNestedCommandLen {
		return false
	}
	for _, r := range cmd {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}
