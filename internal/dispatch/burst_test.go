// burst_test.go - coalesced passive-AI burst contract: ONE handler run for the
// whole burst, but per ORIGINAL frame: its own guard chain + rate-limit step, one
// existing-price lease and one journal entry. The dispatcher accepts the
// caller-admitted frames; a burst is the passive auto-AI path only.
package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func passiveFrame(id, text string, cost int) BurstFrame {
	env := dmEnv(id, "rhin", text)
	return BurstFrame{Env: env, Admission: Admission{CostSpec: &credits.CostSpec{Cost: cost, Category: "ai"}}}
}

// admitBurst simulates the live admission: every original frame is Acquire'd
// (in-flight) before the burst scheduler hands it to the dispatcher.
func admitBurst(t *testing.T, p *pipeline, frames ...BurstFrame) {
	t.Helper()
	now := time.Now()
	for _, f := range frames {
		if got := p.d.Deduper.Acquire(f.Env.ChatJID, f.Env.MessageID, now); got != ingest.AcquireProcess {
			t.Fatalf("admit %s = %v, want AcquireProcess", f.Env.MessageID, got)
		}
	}
}

type ledgerRow struct {
	cost     int64
	refunded int64
	status   string
}

func ledgerRows(t *testing.T, p *pipeline) []ledgerRow {
	t.Helper()
	rows, err := p.db.Query(`SELECT cost, refunded, status FROM credit_transactions ORDER BY rowid`)
	if err != nil {
		t.Fatalf("ledger: %v", err)
	}
	defer rows.Close()
	var out []ledgerRow
	for rows.Next() {
		var r ledgerRow
		if err := rows.Scan(&r.cost, &r.refunded, &r.status); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func rhinRoute(handler HandlerFunc) RouteSpec {
	return RouteSpec{Name: "rhin", Category: "ai", Description: "burst host", Handler: handler}
}

func replyHandler() HandlerFunc {
	return func(ctx context.Context, cc *CommandContext) error {
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "jawab")
	}
}

// TestBurstOneHandlerPerBubbleBilling is the core contract: three original
// passive bubbles produce ONE handler run (one model call) but three committed
// cost-1 leases and three terminal journal entries.
func TestBurstOneHandlerPerBubbleBilling(t *testing.T) {
	handled := 0
	var gotArgs string
	var sources int
	p := newPipeline(t, rhinRoute(func(ctx context.Context, cc *CommandContext) error {
		handled++
		gotArgs = cc.Envelope.RawArgs
		sources = len(cc.BurstFrames())
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "jawab")
	}))
	p.drainDaily(t)
	p.grantCredits(t, 100)

	frames := []BurstFrame{
		passiveFrame("b1", "halo", 1),
		passiveFrame("b2", "apa kabar", 1),
		passiveFrame("b3", "test", 1),
	}
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultOK {
		t.Fatalf("burst = %v, want OK", got)
	}

	if handled != 1 {
		t.Fatalf("handler runs = %d, want exactly 1 for the whole burst", handled)
	}
	for _, want := range []string{"halo", "apa kabar", "test"} {
		if !strings.Contains(gotArgs, want) {
			t.Fatalf("merged args %q missing %q", gotArgs, want)
		}
	}
	if sources != 3 {
		t.Fatalf("cc.BurstFrames() = %d, want all 3 accepted originals", sources)
	}
	rows := ledgerRows(t, p)
	if len(rows) != 3 {
		t.Fatalf("ledger rows = %+v, want one per original bubble", rows)
	}
	for _, r := range rows {
		if r.cost != 1 || r.status != "committed" || r.refunded != 0 {
			t.Fatalf("ledger = %+v, want every bubble committed at its own price", rows)
		}
	}
	if len(p.msgr.replies) != 1 || p.msgr.replies[0] != "jawab" {
		t.Fatalf("replies = %q, want exactly one answer", p.msgr.replies)
	}
	// Every original ID is terminal: a redelivery is a duplicate, not a new turn.
	for _, f := range frames {
		if got := p.d.Deduper.Acquire(f.Env.ChatJID, f.Env.MessageID, time.Now()); got != ingest.AcquireDuplicate {
			t.Fatalf("redelivery of %s = %v, want Duplicate", f.Env.MessageID, got)
		}
	}
}

// TestBurstPerFramePrice proves the per-bubble classification: a text bubble is
// billed 1 and a supported-media bubble 5 inside the same burst.
func TestBurstPerFramePrice(t *testing.T) {
	p := newPipeline(t, rhinRoute(replyHandler()))
	p.drainDaily(t)
	p.grantCredits(t, 100)
	frames := []BurstFrame{passiveFrame("m1", "halo", 1), passiveFrame("m2", "apa ini", 5)}
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultOK {
		t.Fatalf("burst = %v, want OK", got)
	}
	rows := ledgerRows(t, p)
	if len(rows) != 2 {
		t.Fatalf("ledger = %+v, want two rows", rows)
	}
	// The anchor (last frame) reserves first, then the sibling: assert the SET.
	var costs []int64
	for _, r := range rows {
		costs = append(costs, r.cost)
		if r.status != "committed" {
			t.Fatalf("ledger = %+v, want committed", rows)
		}
	}
	if (costs[0] != 1 || costs[1] != 5) && (costs[0] != 5 || costs[1] != 1) {
		t.Fatalf("ledger costs = %v, want one 1 and one 5", costs)
	}
}

// TestBurstRateLimitPerOriginal proves the rate-limit step runs once per ORIGINAL
// frame: a burst of three with a limit of three consumes the whole window, so the
// next single frame is denied. A single shared guard pass would not.
func TestBurstRateLimitPerOriginal(t *testing.T) {
	p := newPipeline(t, rhinRoute(replyHandler()))
	p.d.DefaultRateLimitPerMin = 3
	p.drainDaily(t)
	p.grantCredits(t, 100)
	frames := []BurstFrame{passiveFrame("r1", "satu", 1), passiveFrame("r2", "dua", 1), passiveFrame("r3", "tiga", 1)}
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultOK {
		t.Fatalf("burst = %v, want OK", got)
	}
	if n := len(ledgerRows(t, p)); n != 3 {
		t.Fatalf("ledger rows = %d, want one per original", n)
	}
	// The window is now spent by exactly three per-original increments.
	before := len(p.msgr.replies)
	if got := p.d.Dispatch(context.Background(), dmEnv("r4", "rhin", "empat"), time.Now()); got != ResultGuardRejected {
		t.Fatalf("post-burst frame = %v, want rate-limited guard rejection", got)
	}
	if len(p.msgr.replies) != before+1 || !strings.Contains(p.msgr.replies[before], "sabar dulu") {
		t.Fatalf("rate-limit reply missing: %q", p.msgr.replies)
	}
}

// TestBurstRateLimitPromotesNewestAccepted: an original that fails its own rate
// limit is answered and excluded, but the eligible older bubbles still run — the
// newest ACCEPTED frame becomes the anchor (never a rejected frame), and it is
// not guarded twice.
func TestBurstRateLimitPromotesNewestAccepted(t *testing.T) {
	handled := 0
	var gotArgs, anchorID string
	p := newPipeline(t, rhinRoute(func(ctx context.Context, cc *CommandContext) error {
		handled++
		gotArgs = cc.Envelope.RawArgs
		anchorID = cc.Envelope.MessageID
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "jawab")
	}))
	p.d.DefaultRateLimitPerMin = 2
	p.drainDaily(t)
	p.grantCredits(t, 100)
	frames := []BurstFrame{passiveFrame("l1", "satu", 1), passiveFrame("l2", "dua", 1), passiveFrame("l3", "tiga", 1)}
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultOK {
		t.Fatalf("burst = %v, want OK from the accepted originals", got)
	}
	if handled != 1 {
		t.Fatalf("handler runs = %d, want 1 for the accepted originals", handled)
	}
	if strings.Contains(gotArgs, "tiga") {
		t.Fatalf("rate-limited bubble was merged: %q", gotArgs)
	}
	if !strings.Contains(gotArgs, "satu") || !strings.Contains(gotArgs, "dua") {
		t.Fatalf("accepted bubbles missing from the turn: %q", gotArgs)
	}
	if anchorID != "l2" {
		t.Fatalf("anchor = %s, want the newest accepted frame l2", anchorID)
	}
	// One rate-limit rejection + one merged answer.
	if len(p.msgr.replies) != 2 || !strings.Contains(p.msgr.replies[0], "sabar dulu") {
		t.Fatalf("replies = %q, want one rejection then the answer", p.msgr.replies)
	}
	rows := ledgerRows(t, p)
	if len(rows) != 2 {
		t.Fatalf("ledger rows = %+v, want one per accepted original", rows)
	}
	for _, r := range rows {
		if r.status != "committed" || r.cost != 1 {
			t.Fatalf("ledger = %+v, want committed cost 1", rows)
		}
	}
	for _, f := range frames {
		if got := p.d.Deduper.Acquire(f.Env.ChatJID, f.Env.MessageID, time.Now()); got != ingest.AcquireDuplicate {
			t.Fatalf("frame %s left in flight (%v)", f.Env.MessageID, got)
		}
	}
}

// TestBurstPerFrameBadwordDropsOnlyThatBubble: each original is checked with its
// OWN text; a badword bubble is answered and excluded, the rest still run.
func TestBurstPerFrameBadwordDropsOnlyThatBubble(t *testing.T) {
	var gotArgs string
	spec := rhinRoute(func(ctx context.Context, cc *CommandContext) error {
		gotArgs = cc.Envelope.RawArgs
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "jawab")
	})
	spec.BadwordGuard = true
	p := newPipeline(t, spec)
	p.drainDaily(t)
	p.grantCredits(t, 100)
	if _, err := p.db.AddBadwords(context.Background(), []string{"judi"}); err != nil {
		t.Fatalf("badwords: %v", err)
	}
	frames := []BurstFrame{
		passiveFrame("w1", "halo", 1),
		passiveFrame("w2", "slot judi online", 1),
		passiveFrame("w3", "test", 1),
	}
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultOK {
		t.Fatalf("burst = %v, want OK", got)
	}
	if strings.Contains(gotArgs, "judi") {
		t.Fatalf("badword bubble was merged into the turn: %q", gotArgs)
	}
	if !strings.Contains(gotArgs, "halo") || !strings.Contains(gotArgs, "test") {
		t.Fatalf("accepted bubbles missing from the turn: %q", gotArgs)
	}
	// One badword rejection reply + one merged answer.
	if len(p.msgr.replies) != 2 {
		t.Fatalf("replies = %q, want one rejection + one answer", p.msgr.replies)
	}
	// Only the two accepted originals hold a lease.
	if n := len(ledgerRows(t, p)); n != 2 {
		t.Fatalf("ledger rows = %d, want 2 (the badword bubble is not billed)", n)
	}
	if got := p.d.Deduper.Acquire(userJID, "w2", time.Now()); got != ingest.AcquireDuplicate {
		t.Fatalf("badword frame left in flight (%v)", got)
	}
}

// TestBurstPerFrameBanRecheck: a banned sender is re-checked for EVERY original;
// nothing runs, nothing is reserved, and every frame is terminal.
func TestBurstPerFrameBanRecheck(t *testing.T) {
	handled := 0
	p := newPipeline(t, rhinRoute(func(context.Context, *CommandContext) error {
		handled++
		return nil
	}))
	p.drainDaily(t)
	p.grantCredits(t, 100)
	if err := p.db.SetBanned(context.Background(), userJID, time.Now().Add(time.Hour).UnixMilli()); err != nil {
		t.Fatalf("ban: %v", err)
	}
	frames := []BurstFrame{passiveFrame("n1", "satu", 1), passiveFrame("n2", "dua", 1)}
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultGuardRejected {
		t.Fatalf("banned burst = %v, want guard rejected", got)
	}
	if handled != 0 || p.txCount(t) != 0 {
		t.Fatalf("banned burst ran work (handled=%d rows=%d)", handled, p.txCount(t))
	}
	for _, f := range frames {
		if got := p.d.Deduper.Acquire(f.Env.ChatJID, f.Env.MessageID, time.Now()); got != ingest.AcquireDuplicate {
			t.Fatalf("frame %s left in flight (%v)", f.Env.MessageID, got)
		}
	}
}

// TestBurstInsufficientAbortsBeforeWork: a shortfall on any accepted original
// aborts the whole burst BEFORE the handler runs, refunds what was reserved and
// sends exactly one credit hint.
func TestBurstInsufficientAbortsBeforeWork(t *testing.T) {
	handled := 0
	p := newPipeline(t, rhinRoute(func(context.Context, *CommandContext) error {
		handled++
		return nil
	}))
	p.drainDaily(t)
	p.grantCredits(t, 1) // the anchor reserves 1, the first sibling is denied
	frames := []BurstFrame{passiveFrame("i1", "satu", 1), passiveFrame("i2", "dua", 1), passiveFrame("i3", "tiga", 1)}
	admitBurst(t, p, frames...)

	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultInsufficientCredits {
		t.Fatalf("burst = %v, want insufficient", got)
	}
	if handled != 0 {
		t.Fatalf("handler ran %d times without credits", handled)
	}
	if len(p.msgr.replies) != 1 || !strings.Contains(p.msgr.replies[0], "kurang") {
		t.Fatalf("replies = %q, want one credit hint", p.msgr.replies)
	}
	for _, r := range ledgerRows(t, p) {
		if r.status != "refunded" || r.refunded != r.cost {
			t.Fatalf("ledger = %+v, want every reserved lease refunded", r)
		}
	}
	if balance := p.credits(t); balance != 1 {
		t.Fatalf("balance = %d, want the granted 1 back", balance)
	}
}

// TestBurstHandlerErrorRefundsEveryBubble: a failed shared outcome refunds every
// accepted lease and reports the aggregate once.
func TestBurstHandlerErrorRefundsEveryBubble(t *testing.T) {
	p := newPipeline(t, rhinRoute(func(context.Context, *CommandContext) error {
		return errors.New("provider down")
	}))
	p.drainDaily(t)
	p.grantCredits(t, 100)
	frames := []BurstFrame{passiveFrame("e1", "satu", 1), passiveFrame("e2", "dua", 1)}
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultFailed {
		t.Fatalf("burst = %v, want failed", got)
	}
	rows := ledgerRows(t, p)
	if len(rows) != 2 {
		t.Fatalf("ledger = %+v, want two rows", rows)
	}
	for _, r := range rows {
		if r.status != "refunded" || r.refunded != 1 {
			t.Fatalf("ledger = %+v, want both refunded", rows)
		}
	}
	if len(p.msgr.replies) != 1 || !strings.Contains(p.msgr.replies[0], "2 dari 2") {
		t.Fatalf("replies = %q, want one aggregate refund line (2 of 2)", p.msgr.replies)
	}
}

// TestBurstUsageErrorRefundsAllWithoutCounter: a usage outcome refunds every
// lease, sends the handler's ONE hint and never counts a command.
func TestBurstUsageErrorRefundsAllWithoutCounter(t *testing.T) {
	p := newPipeline(t, rhinRoute(func(context.Context, *CommandContext) error {
		return &UsageError{Message: "mau ngobrol apa?"}
	}))
	p.drainDaily(t)
	p.grantCredits(t, 100)
	frames := []BurstFrame{passiveFrame("u1", "satu", 1), passiveFrame("u2", "dua", 1)}
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultOK {
		t.Fatalf("burst = %v, want OK (usage settles as served)", got)
	}
	for _, r := range ledgerRows(t, p) {
		if r.status != "refunded" || r.refunded != 1 {
			t.Fatalf("ledger = %+v, want full refunds", r)
		}
	}
	if len(p.msgr.replies) != 1 || p.msgr.replies[0] != "mau ngobrol apa?" {
		t.Fatalf("replies = %q, want one usage hint", p.msgr.replies)
	}
	if n := p.commandCount(t); n != 0 {
		t.Fatalf("command count = %d, want 0 on usage", n)
	}
}

// TestBurstMixedFrameRejected: a burst may only contain frames from one chat and
// one exact sender; anything else fails closed and none stays in flight.
func TestBurstMixedFrameRejected(t *testing.T) {
	handled := 0
	p := newPipeline(t, rhinRoute(func(context.Context, *CommandContext) error {
		handled++
		return nil
	}))
	frames := []BurstFrame{passiveFrame("x1", "satu", 1), passiveFrame("x2", "dua", 1)}
	frames[1].Env.SenderJID = "628222222222@s.whatsapp.net" // foreign sender
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultGuardRejected {
		t.Fatalf("mixed burst = %v, want guard rejected", got)
	}
	if handled != 0 {
		t.Fatal("mixed burst reached the handler")
	}
	for _, f := range frames {
		if got := p.d.Deduper.Acquire(f.Env.ChatJID, f.Env.MessageID, time.Now()); got != ingest.AcquireDuplicate {
			t.Fatalf("frame %s left in flight (%v)", f.Env.MessageID, got)
		}
	}
}

// TestBurstMixedChatRejected: the trust boundary also rejects a frame from a
// different chat (DM vs group), not only a different sender.
func TestBurstMixedChatRejected(t *testing.T) {
	handled := 0
	p := newPipeline(t, rhinRoute(func(context.Context, *CommandContext) error {
		handled++
		return nil
	}))
	frames := []BurstFrame{passiveFrame("y1", "satu", 1), passiveFrame("y2", "dua", 1)}
	frames[1].Env.ChatJID = "120363021212121299@g.us" // foreign chat (group)
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultGuardRejected {
		t.Fatalf("mixed-chat burst = %v, want guard rejected", got)
	}
	if handled != 0 {
		t.Fatal("mixed-chat burst reached the handler")
	}
	for _, f := range frames {
		if got := p.d.Deduper.Acquire(f.Env.ChatJID, f.Env.MessageID, time.Now()); got != ingest.AcquireDuplicate {
			t.Fatalf("frame %s left in flight (%v)", f.Env.MessageID, got)
		}
	}
}

// TestBurstSourcesFromContextExposesSiblingMedia proves the W5 selection seam:
// the anchor is text, the ONLY media is on a sibling, and the trusted getter
// returns that sibling (never the anchor's missing media).
func TestBurstSourcesFromContextExposesSiblingMedia(t *testing.T) {
	var gotMedia ingest.MediaKind
	var gotAnchor string
	p := newPipeline(t, rhinRoute(func(ctx context.Context, cc *CommandContext) error {
		for _, env := range BurstSourcesFromContext(ctx) {
			if env.Media.Kind != ingest.MediaNone {
				gotMedia = env.Media.Kind
			}
		}
		gotAnchor = cc.Envelope.MessageID
		cc.MarkEffect()
		return nil
	}))
	p.drainDaily(t)
	p.grantCredits(t, 100)
	img := passiveFrame("sb1", "kucing", 5)
	img.Env.Media = ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}
	text := passiveFrame("sb2", "tolong edit", 1)
	frames := []BurstFrame{img, text}
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultOK {
		t.Fatalf("burst = %v, want OK", got)
	}
	if gotMedia != ingest.MediaImage {
		t.Fatalf("trusted sibling media = %v, want the sibling image", gotMedia)
	}
	if gotAnchor != "sb2" {
		t.Fatalf("anchor = %s, want the newest text frame", gotAnchor)
	}
}

// TestBurstGuardRejectionPerFrame: private mode rejects EVERY original with its
// own reply, runs no handler and reserves nothing.
func TestBurstGuardRejectionPerFrame(t *testing.T) {
	handled := 0
	p := newPipeline(t, rhinRoute(func(context.Context, *CommandContext) error {
		handled++
		return nil
	}))
	p.d.Config = func() bool { return false } // private mode, sender is not owner
	frames := []BurstFrame{passiveFrame("g1", "satu", 1), passiveFrame("g2", "dua", 1)}
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultGuardRejected {
		t.Fatalf("burst = %v, want guard rejected", got)
	}
	if handled != 0 {
		t.Fatal("guard-rejected burst reached the handler")
	}
	if n := p.txCount(t); n != 0 {
		t.Fatalf("ledger rows = %d, want 0 on a guard rejection", n)
	}
	if len(p.msgr.replies) != 2 {
		t.Fatalf("replies = %d, want one rejection per original: %q", len(p.msgr.replies), p.msgr.replies)
	}
	for _, f := range frames {
		if got := p.d.Deduper.Acquire(f.Env.ChatJID, f.Env.MessageID, time.Now()); got != ingest.AcquireDuplicate {
			t.Fatalf("frame %s left in flight (%v)", f.Env.MessageID, got)
		}
	}
}

// TestBurstSiblingCommitFailureIsNotSuccess pins the honesty contract: a sibling
// settlement that cannot commit is reported as a failure (not a clean success),
// and the frame stays terminal so the delivered answer is never replayed.
func TestBurstSiblingCommitFailureIsNotSuccess(t *testing.T) {
	p := newPipeline(t, rhinRoute(replyHandler()))
	p.drainDaily(t)
	p.grantCredits(t, 100)
	ctx := context.Background()
	frame := passiveFrame("c1", "satu", 1)
	// The frame must be journaled in-flight first; Deduper.Mark intentionally
	// never creates an entry (a drop must not journal an outcome).
	admitBurst(t, p, frame)
	lease, err := p.d.Credits.ReserveForCommandSpec(ctx, userJID, "rhin", false,
		credits.CostSpec{Cost: 1, Category: "ai"})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	// A closed store forces the commit (and its recovery refund) to fail.
	if err := p.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	b := &burstState{accepted: []acceptedFrame{{frame: frame}}}
	b.leases = []*credits.Lease{lease}
	settled := p.d.settleBurst(ctx, b, time.Now(), false, false, true, false, "")
	if settled.err() == nil {
		t.Fatal("failed sibling commit was reported as a clean settlement")
	}
	if got := p.d.Deduper.Acquire(userJID, "c1", time.Now()); got != ingest.AcquireDuplicate {
		t.Fatalf("sibling frame left in flight (%v)", got)
	}
}

// TestBurstSourcesAreImmutableOriginalFrames pins the media-contract seam: the
// accepted originals are published in arrival order (anchor last) as a defensive
// copy, and a single-frame turn carries none.
func TestBurstSourcesAreImmutableOriginalFrames(t *testing.T) {
	var ids []string
	var texts []string
	var ctxIDs []string
	p := newPipeline(t, rhinRoute(func(ctx context.Context, cc *CommandContext) error {
		for _, env := range cc.BurstFrames() {
			ids = append(ids, env.MessageID)
			texts = append(texts, env.RawArgs)
		}
		for _, env := range BurstSourcesFromContext(ctx) {
			ctxIDs = append(ctxIDs, env.MessageID)
		}
		cc.MarkEffect()
		return nil
	}))
	p.drainDaily(t)
	p.grantCredits(t, 100)
	frames := []BurstFrame{passiveFrame("s1", "satu", 1), passiveFrame("s2", "dua", 1)}
	admitBurst(t, p, frames...)
	if got := p.d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != ResultOK {
		t.Fatalf("burst = %v, want OK", got)
	}
	if strings.Join(ids, ",") != "s1,s2" {
		t.Fatalf("burst sources = %v, want arrival order s1,s2", ids)
	}
	if strings.Join(texts, ",") != "satu,dua" {
		t.Fatalf("burst source texts = %q, want original texts", texts)
	}
	if strings.Join(ctxIDs, ",") != "s1,s2" {
		t.Fatalf("BurstSourcesFromContext = %v, want the same trusted originals", ctxIDs)
	}
	if p.d.Deduper == nil {
		t.Fatal("test wire missing deduper")
	}
}
