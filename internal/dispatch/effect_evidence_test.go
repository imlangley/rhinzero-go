package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func TestDispatchWithoutEffectRefundsAndRetriesOnce(t *testing.T) {
	for _, name := range []string{"no-op", "nil-helper", "reaction-only", "swallowed-reply-error", "returned-reply-error", "swallowed-send-error"} {
		t.Run(name, func(t *testing.T) {
			attempts := 0
			var lastCC *CommandContext
			p := newPipeline(t, paidRoute(func(ctx context.Context, cc *CommandContext) error {
				attempts++
				lastCC = cc
				switch name {
				case "nil-helper":
					var session *typingSession
					session.Stop(ctx) // A successful nil-safe helper is not completed command work.
				case "reaction-only":
					return cc.Reply.React(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, "⏳")
				case "swallowed-reply-error":
					_ = cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "result")
				case "returned-reply-error":
					return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "result")
				case "swallowed-send-error":
					_ = cc.Reply.Send(ctx, cc.Envelope.ChatJID, &waE2E.Message{})
				}
				return nil
			}))
			p.drainDaily(t)
			p.grantCredits(t, 100)
			failing := &errorMessenger{}
			if strings.Contains(name, "error") {
				p.d.Reply = failing
			}
			env := dmEnv("no-effect", "paid")
			now := time.Now()
			for i := 1; i <= 2; i++ {
				if got := p.d.Dispatch(context.Background(), env, now); got != ResultFailed {
					t.Fatalf("attempt %d = %v, want Failed without effect evidence", i, got)
				}
				var refundedRows int
				if err := p.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'refunded' AND cost = 1 AND refunded = 1`).Scan(&refundedRows); err != nil {
					t.Fatal(err)
				}
				if p.txCount(t) != i || refundedRows != i || p.credits(t) != 100 || p.commandCount(t) != 0 {
					t.Fatalf("attempt %d: ledger/refunded/balance/count = %d/%d/%d/%d, want %d/%d/100/0", i, p.txCount(t), refundedRows, p.credits(t), p.commandCount(t), i, i)
				}
				if lastCC.effectDone.Load() {
					t.Fatal("no-op, progress or failed delivery became effect evidence")
				}
			}
			if got := p.d.Dispatch(context.Background(), env, now); got != ResultDuplicate {
				t.Fatalf("third delivery = %v, want Duplicate after one retry", got)
			}
			if attempts != 2 || p.txCount(t) != 2 {
				t.Fatalf("attempts/ledger = %d/%d, want 2/2", attempts, p.txCount(t))
			}
			if strings.Contains(name, "error") {
				wantReplies := 4 // Two failed result replies plus two failed financial replies.
				if name == "swallowed-send-error" {
					wantReplies = 2
				}
				if failing.replyAttempts != wantReplies || len(p.msgr.replies) != 0 {
					t.Fatalf("reply attempts/deliveries = %d/%q, want %d/none", failing.replyAttempts, p.msgr.replies, wantReplies)
				}
				if name == "swallowed-send-error" && failing.sendAttempts != 2 {
					t.Fatalf("proto send attempts = %d, want 2 rejected sends", failing.sendAttempts)
				}
			} else {
				if len(p.msgr.replies) != 2 {
					t.Fatalf("replies = %q, want one failure/refund per attempt", p.msgr.replies)
				}
				for _, reply := range p.msgr.replies {
					if !strings.Contains(reply, "belum kelar") || !strings.Contains(reply, "kredit balik penuh") || !strings.Contains(reply, "1 dari 1") || strings.Contains(reply, "jangan ulang dulu") {
						t.Fatalf("no-effect failure feedback not truthful: %q", reply)
					}
				}
				if name == "reaction-only" && len(p.msgr.reacts) != 2 {
					t.Fatalf("progress reactions = %v, want one per attempt", p.msgr.reacts)
				}
			}
		})
	}
}

func TestDispatchEffectThenErrorRefundsWithoutReplay(t *testing.T) {
	for _, name := range []string{"mutation", "adapter", "reply", "send", "revoke"} {
		t.Run(name, func(t *testing.T) {
			attempts := 0
			text := "delivered result"
			msg := &waE2E.Message{Conversation: &text}
			p := newPipeline(t, paidRoute(func(ctx context.Context, cc *CommandContext) error {
				attempts++
				var err error
				switch name {
				case "mutation":
					cc.MarkEffect() // Simulate a completed mutation before finalization fails.
				case "adapter":
					RecordEffect(ctx) // Simulate a media adapter's accepted delivery.
				case "reply":
					err = cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text)
				case "send":
					err = cc.Reply.Send(ctx, cc.Envelope.ChatJID, msg)
				case "revoke":
					err = cc.Reply.RevokeMessage(ctx, cc.Envelope.ChatJID, cc.Envelope.SenderJID, "target")
				}
				if err != nil {
					return err
				}
				return errors.New("later operation failed")
			}))
			p.drainDaily(t)
			p.grantCredits(t, 100)
			env := dmEnv("effect-then-error", "paid")
			now := time.Now()
			if got := p.d.Dispatch(context.Background(), env, now); got != ResultFailed {
				t.Fatalf("partial completion = %v, want Failed, not success", got)
			}
			if got := p.d.Dispatch(context.Background(), env, now); got != ResultDuplicate {
				t.Fatalf("partial completion redelivery = %v, want Duplicate without replay", got)
			}
			status, refunded := p.txStatusAndRefunded(t)
			if attempts != 1 || p.txCount(t) != 1 || status != "refunded" || refunded != 1 || p.credits(t) != 100 || p.commandCount(t) != 0 {
				t.Fatalf("attempts/ledger/status/refund/balance/count = %d/%d/%s/%d/%d/%d, want 1/1/refunded/1/100/0", attempts, p.txCount(t), status, refunded, p.credits(t), p.commandCount(t))
			}
			wantReplies := 1
			if name == "reply" {
				wantReplies = 2
			}
			if len(p.msgr.replies) != wantReplies {
				t.Fatalf("replies = %q, want result (if any) plus one failure report", p.msgr.replies)
			}
			if name == "reply" && p.msgr.replies[0] != text {
				t.Fatalf("delivered reply = %q, want %q", p.msgr.replies[0], text)
			}
			feedback := p.msgr.replies[wantReplies-1]
			if !strings.Contains(feedback, "jangan ulang dulu") || !strings.Contains(feedback, "kredit balik penuh") || !strings.Contains(feedback, "1 dari 1") {
				t.Fatalf("partial-effect feedback not truthful: %q", feedback)
			}
			if name == "send" && (len(p.msgr.sends) != 1 || p.msgr.sends[0] != msg) {
				t.Fatalf("proto sends = %v, want one delivered result", p.msgr.sends)
			}
			if name == "revoke" && (len(p.msgr.revoked) != 1 || p.msgr.revoked[0] != [3]string{userJID, userJID, "target"}) {
				t.Fatalf("revokes = %v, want one completed revocation", p.msgr.revoked)
			}
		})
	}
}
