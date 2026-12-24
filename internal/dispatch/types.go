// Package dispatch routes inbound command envelopes to compiled handlers.
//
// v1 (helpers/eventHub/dispatcher.js + loader.js) re-ran every module's
// registration function on each invocation inside a per-file serial
// reloadQueues chain. v2 builds the command table ONCE at boot (Registry →
// Freeze → Router) and dispatches with an O(1) immutable map lookup, so
// concurrent commands never serialize on registration.
//
// The guard pipeline lives in guards.go (Dispatcher): dedupe → mode/ban →
// reaction guard → permission guards → rate limit → credit reserve → handler
// → commit/refund. Failed commands NEVER burn user credits.
package dispatch

import (
	"context"
	"sync/atomic"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// ReplyMessenger is the outbound surface handlers and guards may use. The bot
// adapter (M5) provides the implementation; tests provide fakes.
type ReplyMessenger interface {
	// ReplyText sends text to chatJID, quoting targetMsgID when non-empty.
	// quotedSender is the quoted message's original sender JID (v1 builds
	// contextInfo.participant from it); pass "" when quoting nothing or the
	// sender is unknown.
	ReplyText(ctx context.Context, chatJID, quotedID, quotedSender, text string) error
	// React sets emoji on targetMsgID (an empty emoji clears the reaction).
	React(ctx context.Context, chatJID, targetMsgID, emoji string) error
	// RevokeMessage unsend-stanza senderJID's msgID in chatJID.
	RevokeMessage(ctx context.Context, chatJID, senderJID, msgID string) error
	// Send sends a waE2E.Message proto to chatJID (v1 sendContent, supports
	// ContactsArrayMessage and other direct protos without a quote).
	Send(ctx context.Context, chatJID string, msg *waE2E.Message) error
}

type trackedReply struct {
	ReplyMessenger
	cc *CommandContext
}

func (r trackedReply) ReplyText(ctx context.Context, chat, id, sender, text string) error {
	if err := r.ReplyMessenger.ReplyText(ctx, chat, id, sender, text); err != nil {
		return err
	}
	if progress, _ := ctx.Value(progressContextKey{}).(bool); !progress {
		r.cc.MarkEffect()
	}
	return nil
}

func (r trackedReply) Send(ctx context.Context, chat string, msg *waE2E.Message) error {
	if err := r.ReplyMessenger.Send(ctx, chat, msg); err != nil {
		return err
	}
	if progress, _ := ctx.Value(progressContextKey{}).(bool); !progress {
		r.cc.MarkEffect()
	}
	return nil
}

func (r trackedReply) RevokeMessage(ctx context.Context, chat, sender, id string) error {
	if err := r.ReplyMessenger.RevokeMessage(ctx, chat, sender, id); err != nil {
		return err
	}
	RecordEffect(ctx)
	return nil
}

// ChatPresence shows/clears the typing indicator for a chat (v1
// presence.sendChatstate composing/paused). Non-fatal: errors are ignored.
type ChatPresence interface {
	SendChatState(ctx context.Context, chatJID string, composing bool) error
}

// GroupInspector answers per-group moderation questions lazily (only the
// guards that actually need them pay the metadata round-trip).
type GroupInspector interface {
	IsGroupAdmin(ctx context.Context, groupJID, userJID string) (isUserAdmin, isBotAdmin bool, err error)
	IsCommandBanned(ctx context.Context, groupJID, cmd string) (bool, error)
}

// HandlerFunc succeeds only with accepted delivery/completed-effect evidence and no failure.
type HandlerFunc func(ctx context.Context, cc *CommandContext) error

// UsageError reports "the input was wrong / there was nothing to do here" — a
// help-shaped outcome, not a command failure. A handler returns it (or any
// error wrapping it) instead of sending its own hint and returning nil, so the
// dispatcher can refund the lease in FULL exactly once, send exactly one usage
// message, skip the usage counter, and journal the frame as served instead of
// retryable.
//
// Message is the single user-facing hint; empty means "say nothing". The
// dispatcher owns the send, so the handler must not reply on this path.
type UsageError struct {
	Message string
}

// Error implements error.
func (e *UsageError) Error() string {
	if e == nil || e.Message == "" {
		return "dispatch: usage"
	}
	return "dispatch: usage: " + e.Message
}

// FailureNote replaces the generic "command X gagal diproses" prefix with a
// handler-authored line while the dispatcher keeps the truthful refund
// sentence. Err stays wrapped for errors.Is/As and the failure log.
type FailureNote struct {
	Note string
	Err  error
	// ExplainNoop opts this note into the explicit no-charge sentence on an
	// actual Noop lease (owner / cost-0). Paid leases keep the real refund text.
	ExplainNoop bool
}

// Error implements error.
func (e *FailureNote) Error() string {
	if e == nil {
		return "dispatch: failure"
	}
	if e.Err == nil {
		return e.Note
	}
	return e.Note + ": " + e.Err.Error()
}

// Unwrap exposes the underlying cause.
func (e *FailureNote) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// RouteSpec is the declarative registration for one command.
type RouteSpec struct {
	Name    string // canonical command word, e.g. "menu"
	Aliases []string
	// Synonyms are the aliases that run exactly as Name: the handler and guards
	// see Name, never the typed word. Added with Registry.AddAliases.
	Synonyms    []string
	Category    string
	Description string

	// Hidden keeps an internal action out of the .menu catalog while leaving it
	// dispatchable by its canonical name (v1 menu parity: token-only routes).
	Hidden           bool
	OwnerOnly        bool
	AdminOnly        bool
	BotAdminRequired bool
	GroupOnly        bool
	PrivateOnly      bool
	AllowReaction    bool
	// BadwordGuard opts this route into the owner's global badword filter (v1
	// dispatcher.js:168-183 `badword: true`): when the argument text contains a
	// listed word the command never reserves credit or runs. Set via
	// Registry.MarkBadword before Freeze, never by editing the route's file.
	BadwordGuard bool
	// FreeMenuArgs is a declarative, code-owned exemption from this route's
	// price: nil/empty keeps the normal price. Each entry is an EXACT whole
	// trimmed RawArgs word (case-insensitive); "" matches a no-argument
	// trigger. A charged fetch must never opt in by prefix — list only its
	// exact no-fetch words. A caller-supplied cost override still wins.
	FreeMenuArgs []string
	// PriceAs names the command whose price applies for these args, for a route
	// that forwards to other commands. Empty keeps this route's price.
	PriceAs func(rawArgs string) string
	// Usage lists exact invocation shapes owned by the handler, e.g.
	// "{c}remind 1m tes". {c} is replaced with the live invoke prefix. It is
	// display-only metadata for capability tutorials; it never changes dispatch.
	Usage           []string
	RateLimitPerMin int // 0 = unlimited
	Handler         HandlerFunc
}

// CommandContext is passed to every handler invocation.
type CommandContext struct {
	Envelope        ingest.Envelope
	Timer           *observability.CommandTimer
	IsOwner         bool
	IsGroupAdmin    bool
	IsBotGroupAdmin bool
	CreditLease     *credits.Lease
	Reply           ReplyMessenger

	mediaFailed atomic.Bool
	effectDone  atomic.Bool
	// noRetry marks a parent frame whose nested child already attempted work;
	// a later parent failure must journal FailedNoRetry, not a replayable one.
	noRetry atomic.Bool
	// feedbackSent records that the dispatcher itself sent guard/usage/refund
	// feedback for this frame (nested callers report it without re-sending).
	feedbackSent atomic.Bool
	// suppressFailureFeedback hides only the generic failure/refund bubble;
	// the financial result and Err stay truthful.
	suppressFailureFeedback atomic.Bool
	// terminalAction marks a successful AI turn whose terminal action already
	// delivered its own result; v1 appends the sticker surprise only to a plain
	// text reply (helpers/interactive.js:150,155,159).
	terminalAction atomic.Bool
	// allowCreditCostIncrease is the trusted admission's permission to raise the
	// pending reservation after admission. It is copied from Admission once and
	// can never be set by a handler, model output or command string.
	allowCreditCostIncrease bool
}

// MarkMediaFailed tells the dispatcher the command failed part-way (e.g. the
// media could not be fetched/sent) so the credit lease is refunded with the
// command's media refund ratio instead of committed.
func (cc *CommandContext) MarkMediaFailed() { cc.mediaFailed.Store(true) }

// MediaFailed reports whether MarkMediaFailed was called.
func (cc *CommandContext) MediaFailed() bool { return cc.mediaFailed.Load() }

// MarkEffect records an accepted delivery or completed mutation, never progress feedback.
func (cc *CommandContext) MarkEffect() { cc.effectDone.Store(true) }

// MarkNoRetry records that work was already attempted, so a later failure of
// this frame must not be replayed automatically.
func (cc *CommandContext) MarkNoRetry() { cc.noRetry.Store(true) }

// NoRetry reports whether MarkNoRetry was called.
func (cc *CommandContext) NoRetry() bool { return cc.noRetry.Load() }

// MarkTerminalAction records that the AI turn ended on a successful terminal
// action whose delivery the action itself owns.
func (cc *CommandContext) MarkTerminalAction() { cc.terminalAction.Store(true) }

// TerminalAction reports whether the turn ended on a delivered terminal action.
func (cc *CommandContext) TerminalAction() bool { return cc.terminalAction.Load() }

// FeedbackSent reports whether the dispatcher sent user-visible guard, usage or
// financial feedback for this frame.
func (cc *CommandContext) FeedbackSent() bool { return cc.feedbackSent.Load() }

// SuppressFailureFeedback hides this frame's generic failure/refund bubble.
func (cc *CommandContext) SuppressFailureFeedback() { cc.suppressFailureFeedback.Store(true) }

// FailureFeedbackSuppressed reports whether the generic bubble is off.
func (cc *CommandContext) FailureFeedbackSuppressed() bool { return cc.suppressFailureFeedback.Load() }

// ReplyTransport retains optional capabilities when the dispatcher tracks core sends.
func (cc *CommandContext) ReplyTransport() ReplyMessenger {
	if reply, ok := cc.Reply.(trackedReply); ok {
		return reply.ReplyMessenger
	}
	return cc.Reply
}
