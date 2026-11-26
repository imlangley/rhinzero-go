package dispatch

import (
	"context"
	"testing"
	"time"
)

func TestGuardFeedbackFailureIsRetryableWithoutExecutingCommand(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "send-error", true: "missing-transport"}[missing], func(t *testing.T) {
			ran := 0
			route := paidRoute(func(context.Context, *CommandContext) error { ran++; return nil })
			route.OwnerOnly = true
			p := newPipeline(t, route)
			p.d.Reply = &errorMessenger{}
			if missing {
				p.d.Reply = nil
			}
			env := dmEnv("guard-feedback", "paid")
			if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
				t.Fatalf("undelivered guard = %v, want Failed", got)
			}
			p.d.Reply = p.msgr
			if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultGuardRejected {
				t.Fatalf("retry = %v, want delivered rejection", got)
			}
			if ran != 0 || p.txCount(t) != 0 || len(p.msgr.replies) != 1 {
				t.Fatalf("guard executed or charged command: ran=%d, replies=%q", ran, p.msgr.replies)
			}
			if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultDuplicate {
				t.Fatalf("delivered rejection redelivery = %v, want Duplicate", got)
			}
		})
	}
}

func TestInsufficientCreditFeedbackFailureDoesNotBecomeSuccess(t *testing.T) {
	p := newPipeline(t, paidRoute(func(context.Context, *CommandContext) error {
		t.Fatal("insufficient-credit handler ran")
		return nil
	}))
	p.drainDaily(t)
	p.d.Reply = &errorMessenger{}
	env := dmEnv("credit-feedback", "paid")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
		t.Fatalf("undelivered denial = %v, want Failed", got)
	}
	p.d.Reply = p.msgr
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultInsufficientCredits {
		t.Fatalf("retry = %v, want delivered credit denial", got)
	}
	if p.txCount(t) != 0 || len(p.msgr.replies) != 1 || p.commandCount(t) != 0 {
		t.Fatal("credit denial charged, counted or omitted its feedback")
	}
}
