package commands

import (
	"context"
	"strings"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// TestMenuFakeQuoteVariants pins the fake-quote contract: interactive-product
// and interactive-order send exactly one interactive list whose contextInfo
// quotes the v1-shaped product/order card. Location is a real-quote variant now
// (TestMenuRealQuoteNotFabricated), never a fabricated location card. Rows never
// carry a description.
func TestMenuFakeQuoteVariants(t *testing.T) {
	cases := []struct {
		variant string
		want    func(*waE2E.ContextInfo) bool
	}{
		{"interactive-product", func(ci *waE2E.ContextInfo) bool { return ci.GetQuotedMessage().GetProductMessage() != nil }},
		{"interactive-order", func(ci *waE2E.ContextInfo) bool { return ci.GetQuotedMessage().GetOrderMessage() != nil }},
	}
	for _, tc := range cases {
		t.Run(tc.variant, func(t *testing.T) {
			h := newHarness(t)
			var sent []*waE2E.Message
			h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
				sent = append(sent, msg)
				return nil
			})
			if err := invokeUX(t, h, uxEnvelope("menu", tc.variant), true); err != nil {
				t.Fatal(err)
			}
			if len(h.msgr.replies) != 0 {
				t.Fatalf("%s sent a redundant text bubble: %v", tc.variant, h.msgr.replies)
			}
			if len(sent) != 1 {
				t.Fatalf("%s interactive sends = %d, want 1", tc.variant, len(sent))
			}
			if out := menuInteractive(sent[0]).GetBody().GetText(); !strings.Contains(out, "KATEGORI") {
				t.Fatalf("%s lost the summary from its interactive body: %q", tc.variant, out)
			}
			im := sent[0].GetViewOnceMessage().GetMessage().GetInteractiveMessage()
			if im == nil {
				t.Fatalf("%s payload is not a wrapped interactive list: %+v", tc.variant, sent[0])
			}
			ci := im.GetContextInfo()
			if !tc.want(ci) {
				t.Fatalf("%s contextInfo quotes the wrong message type: %+v", tc.variant, ci)
			}
			if got := ci.GetParticipant(); got != "0@s.whatsapp.net" {
				t.Fatalf("%s fake participant = %q", tc.variant, got)
			}
			if got := ci.GetRemoteJID(); got != "status@broadcast" {
				t.Fatalf("%s fake remoteJid = %q", tc.variant, got)
			}
			if !strings.HasPrefix(ci.GetStanzaID(), "RZ") {
				t.Fatalf("%s stanzaId = %q, want RZ prefix", tc.variant, ci.GetStanzaID())
			}
		})
	}
}

// TestMenuSubmenuContentFakeQuote pins the --content submenu: the command list
// ships as an ExtendedTextMessage quoting the per-category order card
// (v1 others.js:341-370).
func TestMenuSubmenuContentFakeQuote(t *testing.T) {
	h := newHarness(t)
	if err := invokeUX(t, h, uxEnvelope("menu", "umum --content"), true); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.sent) == 0 {
		t.Fatalf("submenu sent no raw proto; replies: %q", h.msgr.replies)
	}
	ci := h.msgr.sent[len(h.msgr.sent)-1].GetExtendedTextMessage().GetContextInfo()
	om := ci.GetQuotedMessage().GetOrderMessage()
	if om == nil {
		t.Fatalf("submenu quote is not an orderMessage: %+v", ci)
	}
	if om.GetOrderTitle() != "Umum Menu" {
		t.Fatalf("orderTitle = %q, want category-named title", om.GetOrderTitle())
	}
}

// TestMenuCatalogTextFakeQuote pins v1 catalog (others.js:635-666): the summary
// text rides an ExtendedTextMessage quoting the synthetic product card, while
// the interactive list stays plain (no contextInfo, no media header).
func TestMenuCatalogTextFakeQuote(t *testing.T) {
	path := useTempThumbnail(t, realMenuJPEG(t, 64))
	t.Setenv("RHINZERO_MENU_THUMBNAIL", path)

	h := newHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("menu", "catalog"), true); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.sent) == 0 {
		t.Fatalf("catalog summary quote not sent; replies: %q", h.msgr.replies)
	}
	ci := h.msgr.sent[0].GetExtendedTextMessage().GetContextInfo()
	if ci.GetQuotedMessage().GetProductMessage() == nil {
		t.Fatalf("catalog summary quote is not a productMessage: %+v", ci)
	}
	if got := ci.GetParticipant(); got != "0@s.whatsapp.net" {
		t.Fatalf("catalog quote participant = %q", got)
	}
	if got := ci.GetRemoteJID(); got != "status@broadcast" {
		t.Fatalf("catalog quote remoteJid = %q", got)
	}
	if !strings.HasPrefix(ci.GetStanzaID(), "RZ") {
		t.Fatalf("catalog stanzaId = %q, want RZ prefix", ci.GetStanzaID())
	}
	if ci.GetForwardingScore() != 1 || !ci.GetIsForwarded() {
		t.Fatalf("catalog quote forwarding = %d/%v", ci.GetForwardingScore(), ci.GetIsForwarded())
	}
	if len(sent) != 1 {
		t.Fatalf("catalog sent %d interactive messages, want 1", len(sent))
	}
	im := menuInteractive(sent[0])
	if im.GetContextInfo() != nil {
		t.Fatalf("catalog interactive must stay plain, got %+v", im.GetContextInfo())
	}
	if im.GetHeader().GetHasMediaAttachment() {
		t.Fatal("catalog interactive must not carry a media header")
	}
}
