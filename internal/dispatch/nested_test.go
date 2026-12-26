package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func nestedRoute(name string, handler HandlerFunc) RouteSpec {
	return RouteSpec{Name: name, Category: "umum", Description: "nested fixture", Handler: handler}
}

func nestedTxCosts(t *testing.T, p *pipeline) []int64 {
	t.Helper()
	rows, err := p.db.Query(`SELECT cost FROM credit_transactions ORDER BY cost`)
	if err != nil {
		t.Fatalf("query tx costs: %v", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var cost int64
		if err := rows.Scan(&cost); err != nil {
			t.Fatal(err)
		}
		out = append(out, cost)
	}
	return out
}

func nestedCommitted(t *testing.T, p *pipeline) int {
	t.Helper()
	var n int
	if err := p.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'committed'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestAIParityNestedAdditiveCostAndJournal proves the outer and actual typed
// action each reserve/commit once, and a redelivery is one duplicate.
func TestAIParityNestedAdditiveCostAndJournal(t *testing.T) {
	var nested NestedResult
	var p *pipeline
	p = newPipeline(t,
		nestedRoute("rhin", func(ctx context.Context, cc *CommandContext) error {
			nested = p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid", RawArgs: "hello"}, time.Now())
			cc.MarkEffect()
			return nil
		}),
		paidRoute(func(_ context.Context, cc *CommandContext) error {
			cc.MarkEffect()
			return nil
		}),
	)
	p.grantCredits(t, 100)
	p.drainDaily(t)
	before := p.credits(t)
	env := dmEnv("nested-additive", "rhin")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("outer dispatch = %v", got)
	}
	if nested.Result != ResultOK || !nested.EffectDone || !nested.Attempted || nested.Err != nil {
		t.Fatalf("nested result = %+v", nested)
	}
	if costs := nestedTxCosts(t, p); len(costs) != 2 || costs[0] != 1 || costs[1] != 1 {
		t.Fatalf("ledger costs = %v, want two cost-1 reservations", costs)
	}
	if after := p.credits(t); before-after != 2 {
		t.Fatalf("balance delta = %d, want 2", before-after)
	}
	if nestedCommitted(t, p) != 2 {
		t.Fatal("outer+child were not both committed")
	}
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if p.txCount(t) != 2 {
		t.Fatal("redelivery reserved again")
	}
}

// TestAIParityNestedNoJournalTouch runs the child with no parent journal entry:
// a child Acquire/Mark would create one, so Acquire still returning Process
// proves the child never touched the journal.
func TestAIParityNestedNoJournalTouch(t *testing.T) {
	p := newPipeline(t, paidRoute(func(_ context.Context, cc *CommandContext) error {
		cc.MarkEffect()
		return nil
	}))
	p.grantCredits(t, 10)
	parentCC := &CommandContext{Envelope: dmEnv("nested-nojournal", "rhin")}
	env := parentCC.Envelope
	ctx := withReplyEnvelope(context.Background(), env)
	ctx = context.WithValue(ctx, commandContextKey{}, parentCC)
	res := p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid"}, time.Now())
	if res.Result != ResultOK || !res.EffectDone {
		t.Fatalf("nested result = %+v", res)
	}
	if got := p.d.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("child touched parent journal: Acquire = %v", got)
	}
}

// TestAIParityNestedUnknownDoesNotFinalizeParentJournal proves a child that
// would journal "served" (unknown route) cannot finalize the parent entry: the
// parent failure stays retryable once.
func TestAIParityNestedUnknownDoesNotFinalizeParentJournal(t *testing.T) {
	ran := 0
	var p *pipeline
	p = newPipeline(t, nestedRoute("rhin", func(ctx context.Context, cc *CommandContext) error {
		res := p.d.ExecuteNested(ctx, NestedInvocation{Command: "nosuch"}, time.Now())
		if res.Result != ResultUnknownCommand {
			t.Errorf("nested unknown = %+v", res)
		}
		ran++
		return errors.New("outer failed")
	}))
	env := dmEnv("nested-unknown-journal", "rhin")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
		t.Fatalf("first = %v", got)
	}
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
		t.Fatalf("retry = %v, want a retryable failure (child did not finalize the journal)", got)
	}
	if ran != 2 {
		t.Fatalf("handler ran %d times, want 2 (one retry)", ran)
	}
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultDuplicate {
		t.Fatalf("third = %v, want Duplicate", got)
	}
}

// TestAIParityNestedDerivedArgsBounds proves derived RawArgs tokens obey the
// same limits as explicit Args: reject, never truncate.
func TestAIParityNestedDerivedArgsBounds(t *testing.T) {
	ran := 0
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		ran++
		return nil
	}))
	parentCC := &CommandContext{Envelope: dmEnv("nested-bounds", "rhin")}
	ctx := withReplyEnvelope(context.Background(), parentCC.Envelope)
	ctx = context.WithValue(ctx, commandContextKey{}, parentCC)

	tooMany := strings.Fields(strings.Repeat("a ", maxNestedArgs+1))
	if res := p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid", RawArgs: "a", Args: tooMany}, time.Now()); res.Result != ResultFailed || res.Err == nil || !strings.Contains(res.Err.Error(), "too many") {
		t.Fatalf("explicit arg count accepted: %+v", res)
	}
	if res := p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid", RawArgs: strings.Repeat("a ", maxNestedArgs+1)}, time.Now()); res.Result != ResultFailed || res.Err == nil || !strings.Contains(res.Err.Error(), "too large") {
		t.Fatalf("oversized raw args accepted: %+v", res)
	}
	tooLong := strings.Repeat("x", maxNestedArgLen+1)
	if res := p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid", RawArgs: tooLong}, time.Now()); res.Result != ResultFailed || res.Err == nil || !strings.Contains(res.Err.Error(), "too large") {
		t.Fatalf("derived long arg accepted: %+v", res)
	}
	if ran != 0 || p.txCount(t) != 0 {
		t.Fatalf("invalid nested args ran=%d tx=%d", ran, p.txCount(t))
	}
}

// TestAIParityNestedRequiresCompleteParentFrame rejects a trusted frame with a
// missing chat, sender or message id.
func TestAIParityNestedRequiresCompleteParentFrame(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error { return nil }))
	for _, blank := range []string{"chat", "sender", "message"} {
		env := dmEnv("nested-ids", "rhin")
		switch blank {
		case "chat":
			env.ChatJID = ""
		case "sender":
			env.SenderJID = ""
		case "message":
			env.MessageID = ""
		}
		parentCC := &CommandContext{Envelope: env}
		ctx := withReplyEnvelope(context.Background(), env)
		ctx = context.WithValue(ctx, commandContextKey{}, parentCC)
		res := p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid"}, time.Now())
		if res.Result != ResultFailed || res.Err == nil || !strings.Contains(res.Err.Error(), "complete parent frame") {
			t.Fatalf("blank %s accepted: %+v", blank, res)
		}
	}
}

// TestAIParityNestedEnvelopeQuoteEffects preserves the real inbound quote/media
// identity while forcing the message path, and lifts the child effect.
func TestAIParityNestedEnvelopeQuoteEffects(t *testing.T) {
	var seen ingest.Envelope
	var parentEffect bool
	var p *pipeline
	p = newPipeline(t,
		RouteSpec{Name: "rhin", AllowReaction: true, Handler: func(ctx context.Context, cc *CommandContext) error {
			res := p.d.ExecuteNested(ctx, NestedInvocation{
				Command: "paid", RawArgs: "a b", Args: []string{"a", "b"},
			}, time.Now())
			parentEffect = cc.effectDone.Load()
			if res.Result != ResultOK {
				t.Errorf("nested = %+v", res)
			}
			cc.MarkEffect()
			return nil
		}},
		paidRoute(func(_ context.Context, cc *CommandContext) error {
			seen = cc.Envelope
			cc.MarkEffect()
			return nil
		}),
	)
	p.grantCredits(t, 10)
	env := dmEnv("nested-quote", "rhin")
	env.Raw = &waE2E.Message{Conversation: proto.String("private leaf")}
	env.IsViewOnce = true
	env.Quoted = &ingest.QuotedMessage{StanzaID: "quoted-1", Participant: "62812@s.whatsapp.net", Text: "original"}
	env.Media = ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"}
	env.Kind = ingest.KindReaction
	env.ReactionTargetID = "reaction-target"
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("outer = %v", got)
	}
	if seen.MessageID != env.MessageID || seen.ChatJID != env.ChatJID || seen.SenderJID != env.SenderJID {
		t.Fatalf("child identity changed: %+v", seen)
	}
	if seen.Command != "paid" || seen.RawText != ".paid a b" || strings.Join(seen.Args, ",") != "a,b" {
		t.Fatalf("child args = %q %q %v", seen.Command, seen.RawText, seen.Args)
	}
	if seen.Kind != ingest.KindMessage || seen.ReactionTargetID != "" || seen.ReactionEmoji != "" {
		t.Fatalf("child was not forced to the message path: %+v", seen)
	}
	if seen.Quoted == nil || seen.Quoted.StanzaID != "quoted-1" || seen.Media.Kind != ingest.MediaImage {
		t.Fatalf("child lost source quote/media: %+v", seen)
	}
	if !seen.IsViewOnce || seen.Raw != env.Raw {
		t.Fatalf("child lost private provenance: viewOnce=%v raw=%p", seen.IsViewOnce, seen.Raw)
	}
	if !parentEffect {
		t.Fatal("child effect was not lifted to the parent")
	}
}

// TestAIParityNestedStaleRoleAndRecursion proves the child re-checks live role
// and cannot nest a second time.
func TestAIParityNestedStaleRoleAndRecursion(t *testing.T) {
	ran := 0
	var recursive NestedResult
	var p *pipeline
	p = newPipeline(t,
		nestedRoute("rhin", func(ctx context.Context, cc *CommandContext) error {
			role := p.d.ExecuteNested(ctx, NestedInvocation{Command: "owneronly"}, time.Now())
			if role.Result != ResultGuardRejected {
				t.Errorf("stale owner role = %+v", role)
			}
			if res := p.d.ExecuteNested(ctx, NestedInvocation{Command: "recursor"}, time.Now()); res.Result != ResultOK {
				t.Errorf("recursor = %+v", res)
			}
			cc.MarkEffect()
			return nil
		}),
		RouteSpec{Name: "owneronly", OwnerOnly: true, Handler: func(context.Context, *CommandContext) error {
			ran++
			return nil
		}},
		nestedRoute("recursor", func(ctx context.Context, cc *CommandContext) error {
			recursive = p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid"}, time.Now())
			cc.MarkEffect()
			return nil
		}),
	)
	p.grantCredits(t, 10)
	if got := p.d.Dispatch(context.Background(), dmEnv("nested-role", "rhin"), time.Now()); got != ResultOK {
		t.Fatalf("outer = %v", got)
	}
	if ran != 0 {
		t.Fatal("owner-only child ran for a non-owner")
	}
	if recursive.Result != ResultFailed || recursive.Err == nil || !strings.Contains(recursive.Err.Error(), "recursive") {
		t.Fatalf("recursive result = %+v", recursive)
	}
}

// TestAIParityNestedUsageRefundFeedbackOnce proves a child usage hint is sent
// once, fully refunded, and never doubled by the parent bubble.
func TestAIParityNestedUsageRefundFeedbackOnce(t *testing.T) {
	var nested NestedResult
	var p *pipeline
	p = newPipeline(t,
		nestedRoute("rhin", func(ctx context.Context, cc *CommandContext) error {
			nested = p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid"}, time.Now())
			cc.MarkEffect()
			return nil
		}),
		paidRoute(func(context.Context, *CommandContext) error {
			return &UsageError{Message: "pakai format x"}
		}),
	)
	p.grantCredits(t, 10)
	p.drainDaily(t)
	if got := p.d.Dispatch(context.Background(), dmEnv("nested-usage", "rhin"), time.Now()); got != ResultOK {
		t.Fatalf("outer = %v", got)
	}
	if !nested.Usage || nested.Result != ResultOK || nested.Err != nil || !nested.FeedbackSent {
		t.Fatalf("usage nested result = %+v", nested)
	}
	if len(p.msgr.replies) != 1 || p.msgr.replies[0] != "pakai format x" {
		t.Fatalf("usage feedback = %q, want exactly one hint", p.msgr.replies)
	}
	var refunded int
	if err := p.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'refunded' AND refunded = 1`).Scan(&refunded); err != nil {
		t.Fatal(err)
	}
	if refunded != 1 {
		t.Fatalf("child usage refunds = %d, want 1", refunded)
	}
}

type nestedFailReply struct {
	*fakeMessenger
	err error
}

func (f nestedFailReply) ReplyText(context.Context, string, string, string, string) error {
	return f.err
}

// TestAIParityNestedFailureNoReplayAndCancel covers provider/send failure,
// effect evidence, canceled finalization, and the single parent bubble.
func TestAIParityNestedFailureNoReplayAndCancel(t *testing.T) {
	t.Run("child failure parent success", func(t *testing.T) {
		var nested NestedResult
		var p *pipeline
		p = newPipeline(t,
			nestedRoute("rhin", func(ctx context.Context, cc *CommandContext) error {
				nested = p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid"}, time.Now())
				cc.MarkEffect()
				return nil
			}),
			paidRoute(func(context.Context, *CommandContext) error {
				return errors.New("provider down")
			}),
		)
		p.grantCredits(t, 10)
		p.drainDaily(t)
		if got := p.d.Dispatch(context.Background(), dmEnv("nested-childfail", "rhin"), time.Now()); got != ResultOK {
			t.Fatalf("outer = %v", got)
		}
		if len(p.msgr.replies) != 1 {
			t.Fatalf("replies = %q, want the child's truthful refund line", p.msgr.replies)
		}
		if !strings.Contains(p.msgr.replies[0], "`paid`") || strings.Contains(p.msgr.replies[0], "kredit") {
			t.Fatalf("child refund not visible: %q", p.msgr.replies[0])
		}
		var refunded int
		if err := p.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'refunded' AND refunded = 1`).Scan(&refunded); err != nil {
			t.Fatal(err)
		}
		if refunded != 1 || nested.Result != ResultFailed {
			t.Fatalf("child refund=%d nested=%+v", refunded, nested)
		}
	})

	t.Run("handler failure", func(t *testing.T) {
		var nested NestedResult
		ran := 0
		var p *pipeline
		p = newPipeline(t,
			nestedRoute("rhin", func(ctx context.Context, cc *CommandContext) error {
				nested = p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid"}, time.Now())
				return nested.Err
			}),
			paidRoute(func(_ context.Context, cc *CommandContext) error {
				ran++
				cc.MarkEffect()
				return errors.New("provider down")
			}),
		)
		p.grantCredits(t, 10)
		env := dmEnv("nested-fail", "rhin")
		if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
			t.Fatalf("outer = %v", got)
		}
		if nested.Result != ResultFailed || !nested.EffectDone || nested.Err == nil || !strings.Contains(nested.Err.Error(), "provider down") {
			t.Fatalf("failure nested = %+v", nested)
		}
		if len(p.msgr.replies) != 2 {
			t.Fatalf("replies = %q, want one truthful child line and one outer line", p.msgr.replies)
		}
		joined := strings.Join(p.msgr.replies, "\n")
		for _, want := range []string{"`paid`", "`rhin`"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("missing %q in %q", want, joined)
			}
		}
		if strings.Count(joined, "jangan ulang dulu") != 2 || strings.Contains(joined, "kredit") {
			t.Fatalf("refund truth = %q, want both ledgers reported", joined)
		}
		var refunded int
		if err := p.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'refunded' AND refunded = 1`).Scan(&refunded); err != nil {
			t.Fatal(err)
		}
		if refunded != 2 {
			t.Fatalf("refunded ledgers = %d, want child+outer", refunded)
		}
		if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultDuplicate {
			t.Fatalf("redelivery = %v, want Duplicate (no replay after effect)", got)
		}
		if ran != 1 {
			t.Fatalf("child ran %d times, want 1", ran)
		}
	})

	t.Run("send failure", func(t *testing.T) {
		var nested NestedResult
		var p *pipeline
		p = newPipeline(t,
			nestedRoute("rhin", func(ctx context.Context, cc *CommandContext) error {
				nested = p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid"}, time.Now())
				cc.MarkEffect()
				return nil
			}),
			paidRoute(func(ctx context.Context, cc *CommandContext) error {
				return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "media")
			}),
		)
		p.grantCredits(t, 10)
		p.d.Reply = nestedFailReply{fakeMessenger: p.msgr, err: errors.New("send failed")}
		if got := p.d.Dispatch(context.Background(), dmEnv("nested-sendfail", "rhin"), time.Now()); got != ResultOK {
			t.Fatalf("outer = %v", got)
		}
		if nested.Result != ResultFailed || nested.Err == nil || !strings.Contains(nested.Err.Error(), "send failed") {
			t.Fatalf("send failure nested = %+v", nested)
		}
	})

	t.Run("canceled finalization", func(t *testing.T) {
		var nested NestedResult
		var p *pipeline
		p = newPipeline(t,
			nestedRoute("rhin", func(ctx context.Context, cc *CommandContext) error {
				nested = p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid"}, time.Now())
				cc.MarkEffect()
				return nil
			}),
			paidRoute(func(ctx context.Context, _ *CommandContext) error {
				return context.Canceled
			}),
		)
		p.grantCredits(t, 10)
		if got := p.d.Dispatch(context.Background(), dmEnv("nested-cancel", "rhin"), time.Now()); got != ResultOK {
			t.Fatalf("outer = %v", got)
		}
		if nested.Err == nil || !errors.Is(nested.Err, context.Canceled) {
			t.Fatalf("cancel cause lost: %+v", nested)
		}
		var refunded int
		if err := p.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'refunded' AND refunded = 1`).Scan(&refunded); err != nil {
			t.Fatal(err)
		}
		if refunded != 1 {
			t.Fatalf("canceled child refunds = %d, want 1", refunded)
		}
	})
}

// TestAIParityCommandBridgeOwnerBypass proves the child keeps the owner
// cost-zero lease and writes no ledger row.
func TestAIParityCommandBridgeOwnerBypass(t *testing.T) {
	var nested NestedResult
	var p *pipeline
	p = newPipeline(t,
		nestedRoute("rhin", func(ctx context.Context, cc *CommandContext) error {
			nested = p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid"}, time.Now())
			cc.MarkEffect()
			return nil
		}),
		paidRoute(func(_ context.Context, cc *CommandContext) error {
			cc.MarkEffect()
			return nil
		}),
	)
	env := dmEnv("nested-owner", "rhin")
	env.SenderJID = ownerJID
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("owner outer = %v", got)
	}
	if nested.Result != ResultOK || p.txCount(t) != 0 {
		t.Fatalf("owner bypass nested=%+v tx=%d", nested, p.txCount(t))
	}
}

// TestAIParityPassiveBillingOverride proves the trusted override is bounded to
// the rhin trigger, keeps normal routes at their typed cost, and never leaks
// into nested child dispatch.
func TestAIParityPassiveBillingOverride(t *testing.T) {
	var nested NestedResult
	var p *pipeline
	p = newPipeline(t,
		nestedRoute("rhin", func(ctx context.Context, cc *CommandContext) error {
			nested = p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid"}, time.Now())
			cc.MarkEffect()
			return nil
		}),
		paidRoute(func(_ context.Context, cc *CommandContext) error {
			cc.MarkEffect()
			return nil
		}),
	)
	p.grantCredits(t, 100)
	p.drainDaily(t)
	env := dmEnv("passive-override", "rhin")
	if got := p.d.Deduper.Acquire(env.ChatJID, env.MessageID, time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("pre-acquire = %v", got)
	}
	admission := Admission{CostSpec: &credits.CostSpec{Cost: 5, Category: "ai", DefaultRefundRatio: 1}}
	if got := p.d.DispatchAdmittedWith(context.Background(), env, time.Now(), admission); got != ResultOK {
		t.Fatalf("admitted-with = %v", got)
	}
	if costs := nestedTxCosts(t, p); len(costs) != 2 || costs[0] != 1 || costs[1] != 5 {
		t.Fatalf("costs = %v, want child 1 + outer override 5", costs)
	}
	if nested.Result != ResultOK {
		t.Fatalf("nested = %+v", nested)
	}

	// Normal dispatch of the same action keeps its typed cost 1.
	normal := newPipeline(t, paidRoute(func(_ context.Context, cc *CommandContext) error {
		cc.MarkEffect()
		return nil
	}))
	normal.grantCredits(t, 10)
	normal.drainDaily(t)
	if got := normal.d.Dispatch(context.Background(), dmEnv("passive-normal", "paid"), time.Now()); got != ResultOK {
		t.Fatalf("normal dispatch = %v", got)
	}
	if costs := nestedTxCosts(t, normal); len(costs) != 1 || costs[0] != 1 {
		t.Fatalf("normal costs = %v, want [1]", costs)
	}

	// Override is rejected off the rhin trigger and for a negative cost.
	bad := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error { return nil }))
	bad.grantCredits(t, 10)
	if got := bad.d.DispatchAdmittedWith(context.Background(), dmEnv("passive-bad", "paid"), time.Now(), admission); got != ResultGuardRejected {
		t.Fatalf("non-rhin override = %v, want guard rejection", got)
	}
	if got := bad.d.DispatchAdmittedWith(context.Background(), dmEnv("passive-neg", "rhin"), time.Now(),
		Admission{CostSpec: &credits.CostSpec{Cost: -1, Category: "ai"}}); got != ResultGuardRejected {
		t.Fatalf("negative override = %v, want guard rejection", got)
	}
	if bad.txCount(t) != 0 {
		t.Fatal("rejected override wrote a ledger row")
	}
}
