package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// TestRhinGroupAIMentionHandoff: a group AI reply asks the optional mention seam
// once per bubble; handled=true replaces the plain reply, handled=false and a
// nil seam both fall back to ReplyText.
func TestRhinGroupAIMentionHandoff(t *testing.T) {
	h, provider := rhinHarness(t)
	seedAIUser(t, h)
	const group = "120363000000000001@g.us"
	provider.reply = "halo @628111222333"
	makeEnv := func(id string) ingest.Envelope {
		return ingest.Envelope{MessageID: id, ChatJID: group, SenderJID: userJID, IsGroup: true,
			Kind: ingest.KindMessage, Command: "rhin", RawArgs: "halo"}
	}

	var calls int
	h.deps.AIMentionReply = func(_ context.Context, env ingest.Envelope, text string) (bool, error) {
		calls++
		if env.ChatJID != group || text != provider.reply {
			t.Fatalf("mention seam got chat=%q text=%q", env.ChatJID, text)
		}
		return true, nil
	}
	if err := h.deps.rhinCommand()(context.Background(), &dispatch.CommandContext{
		Envelope: makeEnv("mention-handled"), Reply: h.msgr}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("mention seam calls = %d, want 1", calls)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("handled mention also sent plain reply: %v", h.msgr.replies)
	}

	// Unmatched/degraded seam: the plain bubble is still delivered.
	h.deps.AIMentionReply = func(context.Context, ingest.Envelope, string) (bool, error) {
		return false, nil
	}
	if err := h.deps.rhinCommand()(context.Background(), &dispatch.CommandContext{
		Envelope: makeEnv("mention-unmatched"), Reply: h.msgr}); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.replies) != 1 || h.msgr.replies[0] != provider.reply {
		t.Fatalf("unmatched mention replies = %q", h.msgr.replies)
	}

	// nil seam keeps the pre-fix behavior.
	h.msgr.replies = nil
	h.deps.AIMentionReply = nil
	if err := h.deps.rhinCommand()(context.Background(), &dispatch.CommandContext{
		Envelope: makeEnv("mention-nil"), Reply: h.msgr}); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.replies) != 1 || h.msgr.replies[0] != provider.reply {
		t.Fatalf("nil mention seam replies = %q", h.msgr.replies)
	}

	// DM never calls the seam even when wired.
	h.msgr.replies = nil
	h.deps.AIMentionReply = func(context.Context, ingest.Envelope, string) (bool, error) {
		t.Fatal("mention seam called for a DM reply")
		return false, nil
	}
	dm := makeEnv("mention-dm")
	dm.IsGroup, dm.ChatJID = false, userJID
	if err := h.deps.rhinCommand()(context.Background(), &dispatch.CommandContext{
		Envelope: dm, Reply: h.msgr}); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "@628111222333") {
		t.Fatalf("DM reply = %q", h.msgr.replies)
	}
}
