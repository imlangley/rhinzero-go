// broadcast_mention_test.go — the shared mention standard applied to the
// broadcast family: a MentionedJID is emitted only when its @token is visible in
// the text that goes out, and passive source text never carries a live token.
package commands

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// TestBroadcastCaptionlessLeavesCarryNoHiddenMention proves an audio or sticker
// leaf (no caption field) keeps the fresh forwarding ContextInfo but never the
// owner mention its dropped footer would have carried.
func TestBroadcastCaptionlessLeavesCarryNoHiddenMention(t *testing.T) {
	cases := []struct {
		name string
		kind ingest.MediaKind
		raw  *waE2E.Message
		ci   func(*waE2E.Message) *waE2E.ContextInfo
	}{
		{
			name: "audio",
			kind: ingest.MediaAudio,
			raw:  &waE2E.Message{AudioMessage: &waE2E.AudioMessage{FileLength: proto.Uint64(4096)}},
			ci:   func(m *waE2E.Message) *waE2E.ContextInfo { return m.GetAudioMessage().GetContextInfo() },
		},
		{
			name: "sticker",
			kind: ingest.MediaSticker,
			raw:  &waE2E.Message{StickerMessage: &waE2E.StickerMessage{FileLength: proto.Uint64(4096)}},
			ci:   func(m *waE2E.Message) *waE2E.ContextInfo { return m.GetStickerMessage().GetContextInfo() },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newBroadcastHarness(t)
			h.seedGroups(1)
			env := h.env("")
			env.Media = ingest.MediaInfo{Kind: tc.kind}
			env.Raw = tc.raw
			if err := h.run(env); err != nil {
				t.Fatalf("draft: %v", err)
			}
			if err := h.runArgs("mode chat"); err != nil {
				t.Fatalf("mode: %v", err)
			}
			if err := h.runArgs("target semua"); err != nil {
				t.Fatalf("target: %v", err)
			}
			if err := h.runArgs("confirm y"); err != nil {
				t.Fatalf("confirm: %v", err)
			}
			sent := h.msgr.sent()
			if len(sent) != 1 {
				t.Fatalf("sends = %d, want 1", len(sent))
			}
			ci := tc.ci(sent[0].msg)
			if ci == nil {
				t.Fatal("forwarding context missing")
			}
			if mentions := ci.GetMentionedJID(); len(mentions) != 0 {
				t.Fatalf("hidden mention on a captionless leaf: %v", mentions)
			}
			if !ci.GetIsForwarded() {
				t.Fatal("forward marker lost")
			}
		})
	}
}

// TestBroadcastTextNeutralizesCopiedMention proves a quoted @number becomes
// passive text, while the owner footer keeps its own native mention. A short
// opaque token is caught through the quote's own ContextInfo metadata.
func TestBroadcastTextNeutralizesCopiedMention(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	const copied = "halo @628123456789 @abc"
	env := h.env("")
	env.Quoted = &ingest.QuotedMessage{
		Text: copied,
		RawQuoted: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(copied),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"abc@lid"}},
		}},
	}
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode chat"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	if err := h.runArgs("target semua"); err != nil {
		t.Fatalf("target: %v", err)
	}
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	sent := h.msgr.sent()
	if len(sent) != 1 {
		t.Fatalf("sends = %d, want 1", len(sent))
	}
	ext := sent[0].msg.GetExtendedTextMessage()
	if ext == nil {
		t.Fatalf("text broadcast shape = %v", sent[0].msg)
	}
	if strings.Contains(ext.GetText(), "@628123456789") || strings.Contains(ext.GetText(), "@abc") {
		t.Fatalf("copied mention survived: %q", ext.GetText())
	}
	if !strings.Contains(ext.GetText(), "anggota") {
		t.Fatalf("copied mention not neutralized: %q", ext.GetText())
	}
	mentions := ext.GetContextInfo().GetMentionedJID()
	if len(mentions) != 1 || mentions[0] != broadcastTestOwner() {
		t.Fatalf("mentions = %v, want only the owner", mentions)
	}
}

// TestBroadcastMediaCaptionNeutralizesCopiedMention proves the same rewrite for
// an owner caption, and that the source caption never leaks.
func TestBroadcastMediaCaptionNeutralizesCopiedMention(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	original := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:    proto.String("caption sumber @628777777777"),
		FileLength: proto.Uint64(2048),
	}}
	env := h.env("promo\n@628123456789")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg", Size: 2048}
	env.Raw = original
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode chat"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	if err := h.runArgs("target semua"); err != nil {
		t.Fatalf("target: %v", err)
	}
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	sent := h.msgr.sent()
	if len(sent) != 1 {
		t.Fatalf("sends = %d, want 1", len(sent))
	}
	leaf := sent[0].msg.GetImageMessage()
	if leaf == nil {
		t.Fatalf("media shape = %v", sent[0].msg)
	}
	caption := leaf.GetCaption()
	if !strings.HasPrefix(caption, "promo\nanggota") {
		t.Fatalf("owner caption not neutralized: %q", caption)
	}
	if strings.Contains(caption, "@628123456789") || strings.Contains(caption, "@628777777777") {
		t.Fatalf("raw mention in caption: %q", caption)
	}
	mentions := leaf.GetContextInfo().GetMentionedJID()
	if len(mentions) != 1 || mentions[0] != broadcastTestOwner() {
		t.Fatalf("mentions = %v, want only the owner", mentions)
	}
}

// TestBroadcastSWGCCaptionNeutralizesCopiedMention proves a group status never
// renders a foreign token nor an owner token (a status has no mention surface).
func TestBroadcastSWGCCaptionNeutralizesCopiedMention(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	statusSender := &fakeGroupStatusSender{msgr: h.msgr}
	h.deps.Media = statusSender
	if err := h.runArgs("promo @628123456789"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode swgc"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	if err := h.runArgs("target semua"); err != nil {
		t.Fatalf("target: %v", err)
	}
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if len(statusSender.sent) != 1 {
		t.Fatalf("status sends = %+v", statusSender.sent)
	}
	caption := statusSender.sent[0].Caption
	if !strings.HasPrefix(caption, "promo anggota") {
		t.Fatalf("status caption not neutralized: %q", caption)
	}
	if strings.Contains(caption, "@628123456789") || strings.Contains(caption, "@628999999999") {
		t.Fatalf("status caption carries a token: %q", caption)
	}
	if !strings.Contains(caption, "_*Broadcast from*_ Owner") {
		t.Fatalf("owner label missing: %q", caption)
	}
}

// TestBroadcastPreviewCarriesNoNativeToken proves the owner-facing preview and
// the LID owner label never echo a raw token.
func TestBroadcastPreviewCarriesNoNativeToken(t *testing.T) {
	label := broadcastDraftLabel(broadcastDraft{kind: broadcastDraftText, text: "hai @628123456789"})
	if strings.Contains(label, "@628") {
		t.Fatalf("preview echoed a raw token: %q", label)
	}
	if !strings.Contains(label, "anggota") {
		t.Fatalf("preview did not neutralize the token: %q", label)
	}
	owner := broadcastOwnerLabel(broadcastSession{mode: broadcastModeChat, ownerJID: "301234@lid"})
	if strings.Contains(owner, "301234") || strings.Contains(owner, "@") {
		t.Fatalf("LID owner label = %q, want no digits or token", owner)
	}
}

// TestBroadcastMentionTargetsAreExactAndPNOwnly proves the owner mention needs a
// whole token match and an explicit PN: a longer number that merely starts with
// the owner digits is not tagged, and a bare/LID value never becomes a phone.
func TestBroadcastMentionTargetsAreExactAndPNOwnly(t *testing.T) {
	owner := broadcastTestOwner()
	if got := broadcastMentionTargets(owner, "halo @6289999999991"); len(got) != 0 {
		t.Fatalf("prefix matched the owner: %v", got)
	}
	if got := broadcastMentionTargets(owner, "halo @628999999999"); len(got) != 1 || got[0] != owner {
		t.Fatalf("exact token = %v, want [%s]", got, owner)
	}
	if got := broadcastOwnerMention("301234@lid"); got != "" {
		t.Fatalf("LID owner accepted: %q", got)
	}
	if got := broadcastOwnerMention("628999999999"); got != "" {
		t.Fatalf("bare digits became a phone JID: %q", got)
	}
	if got := broadcastOwnerMention("628999999999:4@s.whatsapp.net"); got != owner {
		t.Fatalf("device-suffixed PN = %q, want %s", got, owner)
	}
}
