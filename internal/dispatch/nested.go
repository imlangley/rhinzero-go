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
	env, err := nestedEnvelope(parentEnv, inv)
	if err != nil {
		return NestedResult{Result: ResultFailed, Err: err}
	}

	res := NestedResult{}
	childCtx := context.WithValue(ctx, nestedEntryKey{}, true)
	res.Result = d.dispatchAdmittedWith(childCtx, env, now, dispatchOptions{
		journal: false,
		nested:  &res,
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
