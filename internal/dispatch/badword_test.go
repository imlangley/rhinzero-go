// badword_test.go — the global badword dispatcher guard (v1
// helpers/eventHub/dispatcher.js:168-183) and the Registry opt-in resolution.
package dispatch

import (
	"context"
	"strings"
	"testing"
	"time"
)

func markEffectHandler(invoked *bool) HandlerFunc {
	return func(_ context.Context, cc *CommandContext) error {
		*invoked = true
		cc.MarkEffect()
		return nil
	}
}

// TestBadwordGuardBlocksOptedIn proves an opted-in route whose argument text
// contains a listed word never reserves credit, never runs its handler, and
// sends exactly one reply naming the matched word.
func TestBadwordGuardBlocksOptedIn(t *testing.T) {
	invoked := false
	p := newPipeline(t,
		RouteSpec{Name: "searcher", BadwordGuard: true, Handler: markEffectHandler(&invoked)},
	)
	p.grantCredits(t, 100)
	if _, err := p.db.AddBadwords(context.Background(), []string{"kata"}); err != nil {
		t.Fatalf("seed badword: %v", err)
	}

	res := p.d.Dispatch(context.Background(), dmEnv("bw1", "searcher", "kata", "sulit"), time.Now())
	if res != ResultGuardRejected {
		t.Fatalf("result = %v, want ResultGuardRejected", res)
	}
	if invoked {
		t.Fatal("opted-in handler ran despite a badword hit")
	}
	if len(p.msgr.replies) != 1 {
		t.Fatalf("replies = %d, want exactly 1: %v", len(p.msgr.replies), p.msgr.replies)
	}
	if !strings.Contains(p.msgr.replies[0], "kata") {
		t.Fatalf("reply does not name the matched word: %q", p.msgr.replies[0])
	}
	if n := p.txCount(t); n != 0 {
		t.Fatalf("credit reserved before the guard: %d transactions", n)
	}
}

// TestBadwordGuardCaseAndUnopted pins v1's case-SENSITIVE substring match
// (dispatcher.js:176 `args.includes(a)`) and proves an un-opted route is never
// filtered.
func TestBadwordGuardCaseAndUnopted(t *testing.T) {
	var searcherRan, plainRan bool
	p := newPipeline(t,
		RouteSpec{Name: "searcher", BadwordGuard: true, Handler: markEffectHandler(&searcherRan)},
		RouteSpec{Name: "plain", Handler: markEffectHandler(&plainRan)},
	)
	p.grantCredits(t, 100)
	if _, err := p.db.AddBadwords(context.Background(), []string{"kata"}); err != nil {
		t.Fatalf("seed badword: %v", err)
	}

	// Uppercase does not match a lowercase stored word (case-sensitive).
	if res := p.d.Dispatch(context.Background(), dmEnv("bw2", "searcher", "KATA"), time.Now()); res != ResultOK || !searcherRan {
		t.Fatalf("uppercase match = %v invoked=%v, want OK/invoked", res, searcherRan)
	}
	// A route that did not opt in is never blocked.
	if res := p.d.Dispatch(context.Background(), dmEnv("bw3", "plain", "kata"), time.Now()); res != ResultOK || !plainRan {
		t.Fatalf("unopted route blocked = %v invoked=%v", res, plainRan)
	}
}

// TestBadwordGuardEmptyList allows everything when the list is empty.
func TestBadwordGuardEmptyList(t *testing.T) {
	invoked := false
	p := newPipeline(t, RouteSpec{Name: "searcher", BadwordGuard: true, Handler: markEffectHandler(&invoked)})
	p.grantCredits(t, 100)
	if res := p.d.Dispatch(context.Background(), dmEnv("bw4", "searcher", "anything"), time.Now()); res != ResultOK || !invoked {
		t.Fatalf("empty-list dispatch = %v invoked=%v, want OK/invoked", res, invoked)
	}
}

// TestMarkBadwordResolvesAndRejectsUnknown proves the opt-in list is applied on
// the real registry before Freeze and that an unknown name is an error rather
// than a silent no-op.
func TestMarkBadwordResolvesAndRejectsUnknown(t *testing.T) {
	noop := func(context.Context, *CommandContext) error { return nil }
	reg := NewRegistry()
	if err := reg.Register(RouteSpec{Name: "pin", Handler: noop}); err != nil {
		t.Fatal(err)
	}
	if err := reg.MarkBadword("pin"); err != nil {
		t.Fatalf("mark known route: %v", err)
	}
	if err := reg.MarkBadword("missing"); err == nil {
		t.Fatal("unknown badword route accepted")
	}
	route, ok := reg.Freeze().Lookup("pin")
	if !ok || !route.Spec.BadwordGuard {
		t.Fatal("marked route did not carry BadwordGuard into the frozen router")
	}
	if err := reg.MarkBadword("pin"); err == nil {
		t.Fatal("mark after Freeze accepted")
	}
}
