package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// TestDispatchFailureNeverCharges proves every failed dispatch finalizes its
// reservation as a full refund — handler errors, media failures, and both
// rhinapi outcome_unknown variants — leaving balance, period usage and command
// count untouched, and logs charged=false on the reservation seam.
func TestDispatchFailureNeverCharges(t *testing.T) {
	apiFailure := func(unknown bool) error {
		return &FailureNote{
			Note: "gagal",
			Err:  fmt.Errorf("video enhance: %w", &rhinapi.Error{Status: 502, Code: "upstream_invalid", OutcomeUnknown: unknown}),
		}
	}
	cases := []struct {
		name    string
		handler HandlerFunc
	}{
		{"command_failed", func(context.Context, *CommandContext) error { return errors.New("boom") }},
		{"media_failed", func(_ context.Context, cc *CommandContext) error { cc.MarkMediaFailed(); return nil }},
		{"outcome_unknown_true", func(context.Context, *CommandContext) error { return apiFailure(true) }},
		{"outcome_unknown_false", func(context.Context, *CommandContext) error { return apiFailure(false) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPipeline(t, paidRoute(tc.handler))
			var logs bytes.Buffer
			p.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			p.drainDaily(t)
			p.grantCredits(t, 100)
			before, err := p.db.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
			if err != nil {
				t.Fatalf("profile before: %v", err)
			}
			if got := p.d.Dispatch(context.Background(), dmEnv("fail-"+tc.name, "paid"), time.Now()); got != ResultFailed {
				t.Fatalf("dispatch = %v, want ResultFailed", got)
			}
			after, err := p.db.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
			if err != nil {
				t.Fatalf("profile after: %v", err)
			}
			if after.Credits != before.Credits || after.PeriodCreditUsed != before.PeriodCreditUsed || after.CommandCount != before.CommandCount {
				t.Fatalf("profile credits/used/count %d/%d/%d -> %d/%d/%d, want unchanged",
					before.Credits, before.PeriodCreditUsed, before.CommandCount,
					after.Credits, after.PeriodCreditUsed, after.CommandCount)
			}
			status, refunded := p.txStatusAndRefunded(t)
			cost := p.txCost(t)
			if p.txCount(t) != 1 || status != "refunded" || refunded != cost {
				t.Fatalf("ledger = rows=%d status=%s refunded=%d cost=%d, want one full refund",
					p.txCount(t), status, refunded, cost)
			}
			if !strings.Contains(logs.String(), "charged=false") || !strings.Contains(logs.String(), "noop=false") {
				t.Fatalf("credit_outcome log = %q, want charged=false noop=false", logs.String())
			}
		})
	}
}

// TestDispatchSuccessCommitsWithChargedTrue proves the charged flag on the same
// log line distinguishes a real committed dispatch from a failed refund.
func TestDispatchSuccessCommitsWithChargedTrue(t *testing.T) {
	p := newPipeline(t, paidRoute(func(_ context.Context, cc *CommandContext) error {
		cc.MarkEffect()
		return nil
	}))
	var logs bytes.Buffer
	p.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	p.drainDaily(t)
	p.grantCredits(t, 100)
	if got := p.d.Dispatch(context.Background(), dmEnv("ok-charged", "paid"), time.Now()); got != ResultOK {
		t.Fatalf("dispatch = %v, want ResultOK", got)
	}
	if status, refunded := p.txStatusAndRefunded(t); status != "committed" || refunded != 0 {
		t.Fatalf("ledger = %s/%d, want committed/0", status, refunded)
	}
	if !strings.Contains(logs.String(), "charged=true") {
		t.Fatalf("credit_outcome log = %q, want charged=true", logs.String())
	}
}
