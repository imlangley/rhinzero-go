package commands

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// warnLegacyInteractive is an old-style sender that cannot report the accepted
// message ID; a one-tap prompt must fail closed instead of guessing an ID.
type warnLegacyInteractive struct {
	msgs []*waE2E.Message
}

func (f *warnLegacyInteractive) SendInteractive(_ context.Context, _ string, msg *waE2E.Message) error {
	f.msgs = append(f.msgs, msg)
	return nil
}

func warnSeedThree(t *testing.T, h *smokeHarness) {
	t.Helper()
	quoted := &ingest.QuotedMessage{StanzaID: "q-target", Participant: warnTargetJID}
	for i := 0; i < store.ManualWarnMax; i++ {
		if res, _ := h.warnDispatch(t, userJID, "warn", "spam", quoted, nil); res != dispatch.ResultOK {
			t.Fatalf("warn #%d = %v", i+1, res)
		}
	}
}

// warnResponseLeaf builds the inbound leaf for one phone tap shape. The quote
// ContextInfo is the stanza the phone replied to (the actual prompt message).
func warnResponseLeaf(kind, buttonID, label, quoteID string) *waE2E.Message {
	var ci *waE2E.ContextInfo
	if quoteID != "" {
		ci = &waE2E.ContextInfo{StanzaID: proto.String(quoteID)}
	}
	switch kind {
	case "interactive":
		return &waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
			ContextInfo: ci,
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
				NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
					ParamsJSON: proto.String(fmt.Sprintf(`{"id":%q}`, buttonID)),
				},
			},
		}}
	case "buttons":
		return &waE2E.Message{ButtonsResponseMessage: &waE2E.ButtonsResponseMessage{
			SelectedButtonID: proto.String(buttonID),
			Response:         &waE2E.ButtonsResponseMessage_SelectedDisplayText{SelectedDisplayText: label},
			ContextInfo:      ci,
		}}
	case "list":
		return &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
			ContextInfo: ci,
			SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{
				SelectedRowID: proto.String(buttonID),
			},
		}}
	case "template":
		return &waE2E.Message{TemplateButtonReplyMessage: &waE2E.TemplateButtonReplyMessage{
			SelectedID:          proto.String(buttonID),
			SelectedDisplayText: proto.String(label),
			ContextInfo:         ci,
		}}
	default: // typed text, optionally quoting the prompt
		return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(buttonID), ContextInfo: ci,
		}}
	}
}

// warnRealTap normalizes one inbound tap through the real ingest pipeline,
// exactly like production, and asserts it routes to warn_confirm.
func warnRealTap(t *testing.T, msgID, chat, sender, kind, buttonID, label, quoteID string) ingest.Envelope {
	t.Helper()
	chatJID, err := types.ParseJID(chat)
	if err != nil {
		t.Fatalf("chat jid: %v", err)
	}
	senderJID, err := types.ParseJID(sender)
	if err != nil {
		t.Fatalf("sender jid: %v", err)
	}
	evt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID, IsGroup: true},
			ID:            msgID, PushName: "tapper", Timestamp: time.Now(),
		},
		Message: warnResponseLeaf(kind, buttonID, label, quoteID),
	}
	env, decision, reason := ingest.Normalize(evt, ingest.NormalizeOptions{Prefixes: []string{"."}})
	if decision != ingest.DecisionNext {
		t.Fatalf("tap normalize decision=%v reason=%s", decision, reason)
	}
	if env.Command != "warn_confirm" || len(env.Args) != 1 {
		t.Fatalf("tap parsed command=%q args=%v, want warn_confirm <token>", env.Command, env.Args)
	}
	return env
}

// TestManualWarnButtonResponseVariants drives each real outbound prompt through
// every ingress-recognized button response shape and proves Kick/Maafkan/Batal
// act by their bound IDs, never by the display label. On iPhone a quick-reply
// tap can quote the prompt and arrive as a different response proto than the
// Android native-flow shape; all must work without loosening the guard.
func TestManualWarnButtonResponseVariants(t *testing.T) {
	actions := []struct {
		name      string
		idx       int
		wantCount int
		wantReply string
	}{
		{"kick", 0, 0, "udah dikick"},
		{"forgive", 1, 0, "reset ke 0"},
		{"cancel", 2, store.ManualWarnMax, "tetap 3/3"},
	}
	for _, kind := range []string{"interactive", "buttons", "list", "template"} {
		for _, action := range actions {
			t.Run(kind+"/"+action.name, func(t *testing.T) {
				h, _, it := newWarnHarness(t)
				warnSeedThree(t, h)
				if len(it.msgs) != 1 || len(it.ids) != 1 {
					t.Fatalf("offers=%d ids=%d, want one bound prompt", len(it.msgs), len(it.ids))
				}
				buttons := warnButtons(t, it.msgs[0])
				if len(buttons) != 3 {
					t.Fatalf("buttons = %+v, want 3", buttons)
				}
				// Mismatched label on purpose for buttons/template: the action
				// must follow the bound ID, never the visible title.
				env := warnRealTap(t, "tap-"+kind+"-"+action.name, warnGroupJIDStr, userJID,
					kind, buttons[action.idx].ID, "Kick", it.ids[0])
				res, msgr := h.warnDispatchEnvelope(t, env)
				if res != dispatch.ResultOK {
					t.Fatalf("%s %s tap = %v, want OK", kind, action.name, res)
				}
				if got := warnCount(t, h, warnTargetJID); got != action.wantCount {
					t.Fatalf("count = %d, want %d", got, action.wantCount)
				}
				wantKicks := 0
				if action.name == "kick" {
					wantKicks = 1
				}
				if len(h.groups.calls) != wantKicks {
					t.Fatalf("kick calls = %v, want %d", h.groups.calls, wantKicks)
				}
				if wantKicks == 1 && h.groups.calls[0] != "kick:"+warnTargetJID {
					t.Fatalf("kick calls = %v, want one kick of %s", h.groups.calls, warnTargetJID)
				}
				if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], action.wantReply) {
					t.Fatalf("%s reply = %v, want %q", action.name, msgr.replies, action.wantReply)
				}
			})
		}
	}
}

// TestManualWarnButtonQuoteBinding proves the token is bound to the actual
// outbound prompt message ID: missing or wrong quote stanzas are rejected and
// leave the real prompt unconsumed.
func TestManualWarnButtonQuoteBinding(t *testing.T) {
	for _, tc := range []struct {
		name, kind, quote string
	}{
		{"missing-quote-interactive", "interactive", ""},
		{"wrong-quote-interactive", "interactive", "other-stanza"},
		{"missing-quote-buttons", "buttons", ""},
		{"wrong-quote-buttons", "buttons", "other-stanza"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, it := newWarnHarness(t)
			warnSeedThree(t, h)
			buttons := warnButtons(t, it.msgs[0])
			bad := warnRealTap(t, "tap-bad-"+tc.name, warnGroupJIDStr, userJID,
				tc.kind, buttons[0].ID, "Kick", tc.quote)
			res, msgr := h.warnDispatchEnvelope(t, bad)
			if res != dispatch.ResultOK || len(h.groups.calls) != 0 || warnCount(t, h, warnTargetJID) != store.ManualWarnMax {
				t.Fatalf("bad quote tap result=%v kicks=%v count=%d", res, h.groups.calls, warnCount(t, h, warnTargetJID))
			}
			if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "nggak berlaku") {
				t.Fatalf("bad quote reply = %v", msgr.replies)
			}
			// The bad-quote tap must not consume the real prompt.
			good := warnRealTap(t, "tap-good-"+tc.name, warnGroupJIDStr, userJID,
				tc.kind, buttons[0].ID, "Kick", it.ids[0])
			res, _ = h.warnDispatchEnvelope(t, good)
			if res != dispatch.ResultOK || len(h.groups.calls) != 1 || warnCount(t, h, warnTargetJID) != 0 {
				t.Fatalf("real tap after bad quote result=%v kicks=%v count=%d", res, h.groups.calls, warnCount(t, h, warnTargetJID))
			}
		})
	}
}

// TestManualWarnButtonRejectsTextForeignExpired covers the remaining tap
// rejections: typed text (even quoting the prompt), foreign admin/chat, expiry,
// protected target, sibling and replay.
func TestManualWarnButtonRejectsTextForeignExpired(t *testing.T) {
	t.Run("typed-text-with-prompt-quote", func(t *testing.T) {
		h, _, it := newWarnHarness(t)
		warnSeedThree(t, h)
		buttons := warnButtons(t, it.msgs[0])
		token := strings.Fields(buttons[0].ID)[1]
		env := warnRealTap(t, "tap-text", warnGroupJIDStr, userJID, "text", ".warn_confirm "+token, "", it.ids[0])
		res, msgr := h.warnDispatchEnvelope(t, env)
		if res != dispatch.ResultOK || len(h.groups.calls) != 0 || warnCount(t, h, warnTargetJID) != store.ManualWarnMax {
			t.Fatalf("typed text result=%v kicks=%v count=%d", res, h.groups.calls, warnCount(t, h, warnTargetJID))
		}
		if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "harus ditekan") {
			t.Fatalf("typed text reply = %v", msgr.replies)
		}
		good := warnRealTap(t, "tap-good-text", warnGroupJIDStr, userJID, "buttons", buttons[0].ID, "Kick", it.ids[0])
		if res, _ := h.warnDispatchEnvelope(t, good); res != dispatch.ResultOK || len(h.groups.calls) != 1 {
			t.Fatalf("real tap after typed text result=%v kicks=%v", res, h.groups.calls)
		}
	})

	t.Run("expired", func(t *testing.T) {
		h, _, it := newWarnHarness(t)
		warnSeedThree(t, h)
		buttons := warnButtons(t, it.msgs[0])
		token := strings.Fields(buttons[0].ID)[1]
		st := h.deps.warnStore()
		st.mu.Lock()
		p := st.pending[token]
		if p == nil {
			st.mu.Unlock()
			t.Fatalf("pending token %q missing", token)
		}
		p.exp = time.Now().Add(-time.Second)
		st.mu.Unlock()
		env := warnRealTap(t, "tap-expired", warnGroupJIDStr, userJID, "interactive", buttons[0].ID, "Kick", it.ids[0])
		res, msgr := h.warnDispatchEnvelope(t, env)
		if res != dispatch.ResultOK || len(h.groups.calls) != 0 || warnCount(t, h, warnTargetJID) != store.ManualWarnMax {
			t.Fatalf("expired tap result=%v kicks=%v count=%d", res, h.groups.calls, warnCount(t, h, warnTargetJID))
		}
		if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "nggak berlaku") {
			t.Fatalf("expired reply = %v", msgr.replies)
		}
	})

	t.Run("foreign-admin-and-chat", func(t *testing.T) {
		h, _, it := newWarnHarness(t)
		warnSeedThree(t, h)
		buttons := warnButtons(t, it.msgs[0])
		foreign := warnRealTap(t, "tap-foreign", warnGroupJIDStr, warnOtherJID, "buttons", buttons[0].ID, "Kick", it.ids[0])
		res, msgr := h.warnDispatchEnvelope(t, foreign)
		if res != dispatch.ResultOK || len(h.groups.calls) != 0 {
			t.Fatalf("foreign tap result=%v kicks=%v", res, h.groups.calls)
		}
		if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "nggak berlaku") {
			t.Fatalf("foreign reply = %v", msgr.replies)
		}
		otherChat := warnRealTap(t, "tap-other-chat", "999@g.us", userJID, "buttons", buttons[0].ID, "Kick", it.ids[0])
		res, msgr = h.warnDispatchEnvelope(t, otherChat)
		if res != dispatch.ResultOK || len(h.groups.calls) != 0 {
			t.Fatalf("other-chat tap result=%v kicks=%v", res, h.groups.calls)
		}
		if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "nggak berlaku") {
			t.Fatalf("other-chat reply = %v", msgr.replies)
		}
		good := warnRealTap(t, "tap-good-foreign", warnGroupJIDStr, userJID, "buttons", buttons[0].ID, "Kick", it.ids[0])
		if res, _ := h.warnDispatchEnvelope(t, good); res != dispatch.ResultOK || len(h.groups.calls) != 1 {
			t.Fatalf("real tap after foreign taps result=%v kicks=%v", res, h.groups.calls)
		}
	})

	t.Run("protected-target", func(t *testing.T) {
		h, lister, it := newWarnHarness(t)
		warnSeedThree(t, h)
		buttons := warnButtons(t, it.msgs[0])
		lister.detail.Admins = []string{warnTargetJID}
		env := warnRealTap(t, "tap-protected", warnGroupJIDStr, userJID, "buttons", buttons[0].ID, "Kick", it.ids[0])
		res, msgr := h.warnDispatchEnvelope(t, env)
		if res != dispatch.ResultOK || len(h.groups.calls) != 0 || warnCount(t, h, warnTargetJID) != store.ManualWarnMax {
			t.Fatalf("protected target result=%v kicks=%v count=%d", res, h.groups.calls, warnCount(t, h, warnTargetJID))
		}
		if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "ga bisa dikick") {
			t.Fatalf("protected target reply = %v", msgr.replies)
		}
	})

	t.Run("sibling-and-replay", func(t *testing.T) {
		h, _, it := newWarnHarness(t)
		warnSeedThree(t, h)
		buttons := warnButtons(t, it.msgs[0])
		kick := warnRealTap(t, "tap-kick", warnGroupJIDStr, userJID, "buttons", buttons[0].ID, "Kick", it.ids[0])
		if res, _ := h.warnDispatchEnvelope(t, kick); res != dispatch.ResultOK || len(h.groups.calls) != 1 {
			t.Fatalf("kick tap result=%v kicks=%v", res, h.groups.calls)
		}
		sibling := warnRealTap(t, "tap-sibling", warnGroupJIDStr, userJID, "buttons", buttons[1].ID, "Kick", it.ids[0])
		res, msgr := h.warnDispatchEnvelope(t, sibling)
		if res != dispatch.ResultOK || len(h.groups.calls) != 1 {
			t.Fatalf("sibling tap result=%v kicks=%v", res, h.groups.calls)
		}
		if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "nggak berlaku") {
			t.Fatalf("sibling reply = %v", msgr.replies)
		}
		replay := warnRealTap(t, "tap-replay", warnGroupJIDStr, userJID, "buttons", buttons[0].ID, "Kick", it.ids[0])
		res, msgr = h.warnDispatchEnvelope(t, replay)
		if res != dispatch.ResultOK || len(h.groups.calls) != 1 {
			t.Fatalf("replay tap result=%v kicks=%v", res, h.groups.calls)
		}
		if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "nggak berlaku") {
			t.Fatalf("replay reply = %v", msgr.replies)
		}
	})
}

// TestManualWarnButtonRequiresSentID proves a sender that cannot report the
// accepted message ID fails closed: no prompt is sent and no unbound token is
// stored.
func TestManualWarnButtonRequiresSentID(t *testing.T) {
	h, _, _ := newWarnHarness(t)
	legacy := &warnLegacyInteractive{}
	h.deps.InteractiveSender = legacy
	warnSeedThree(t, h)
	if len(legacy.msgs) != 0 {
		t.Fatalf("legacy sender without message id received %d prompt(s), want fail-closed", len(legacy.msgs))
	}
	st := h.deps.warnStore()
	st.mu.Lock()
	pending := len(st.pending)
	st.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending tokens = %d, want none without a bound prompt id", pending)
	}
}
