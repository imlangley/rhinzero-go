package dispatch

import (
	"context"
	"testing"
	"time"
)

func TestBlockedCommandCostsNothingAndIsObserved(t *testing.T) {
	ran := 0
	p := newPipeline(t, RouteSpec{Name: "plain", Handler: func(_ context.Context, cc *CommandContext) error {
		ran++
		cc.MarkEffect()
		return nil
	}})
	p.grantCredits(t, 100)
	var seen []Observation
	p.d.Observe = func(o Observation) { seen = append(seen, o) }
	off := true
	p.d.Blocked = func(command string, _ bool) (string, bool) { return "lagi dimatiin", off && command == "plain" }
	if res := p.d.Dispatch(context.Background(), dmEnv("ob1", "plain", "a"), time.Now()); res != ResultGuardRejected || ran != 0 {
		t.Fatalf("blocked = %v, ran %d", res, ran)
	}
	if len(p.msgr.replies) != 1 || p.msgr.replies[0] != "lagi dimatiin" || p.txCount(t) != 0 {
		t.Fatalf("replies = %v, transactions = %d", p.msgr.replies, p.txCount(t))
	}
	off = false
	if res := p.d.Dispatch(context.Background(), dmEnv("ob2", "plain", "a"), time.Now()); res != ResultOK || ran != 1 {
		t.Fatalf("open = %v, ran %d", res, ran)
	}
	if len(seen) != 2 || seen[0].Command != "plain" || seen[0].Result != ResultGuardRejected || seen[1].Result != ResultOK {
		t.Fatalf("observed = %+v", seen)
	}
}
