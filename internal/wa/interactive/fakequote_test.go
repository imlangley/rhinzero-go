package interactive

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestBuildProductMenuQuoteShape(t *testing.T) {
	thumb := []byte{0xff, 0xd8, 0xff}
	ci, err := BuildProductMenuQuote(thumb)
	if err != nil {
		t.Fatalf("BuildProductMenuQuote: %v", err)
	}
	if !strings.HasPrefix(ci.GetStanzaID(), "RZMENU-") {
		t.Fatalf("stanzaId = %q", ci.GetStanzaID())
	}
	if ci.GetParticipant() != "0@s.whatsapp.net" || ci.GetRemoteJID() != "status@broadcast" {
		t.Fatalf("fake quote identity = %q/%q", ci.GetParticipant(), ci.GetRemoteJID())
	}
	pm := ci.GetQuotedMessage().GetProductMessage()
	if pm == nil {
		t.Fatal("quotedMessage is not a productMessage")
	}
	p := pm.GetProduct()
	if p.GetProductID() != "rhinzero-menu" || p.GetTitle() != "RhinZero | WhatsApp" ||
		p.GetDescription() != "Menu utama RhinZero" || p.GetCurrencyCode() != "IDR" ||
		p.GetPriceAmount1000() != 0 || p.GetRetailerID() != "Rhinzero" ||
		p.GetProductImageCount() != 1 {
		t.Fatalf("product shape = %+v", p)
	}
	if pm.GetBusinessOwnerJID() != "0@s.whatsapp.net" {
		t.Fatalf("businessOwnerJid = %q", pm.GetBusinessOwnerJID())
	}
	img := p.GetProductImage()
	if img.GetMimetype() != "image/jpeg" || string(img.GetJPEGThumbnail()) != string(thumb) {
		t.Fatalf("productImage = %+v", img)
	}

	ci, err = BuildProductMenuQuote(nil)
	if err != nil {
		t.Fatalf("BuildProductMenuQuote(nil): %v", err)
	}
	if ci.GetQuotedMessage().GetProductMessage().GetProduct().GetProductImage().GetJPEGThumbnail() != nil {
		t.Fatal("nil thumbnail must stay nil")
	}
}

func TestBuildOrderMenuQuoteShape(t *testing.T) {
	thumb := []byte{1, 2, 3}
	ci, err := BuildOrderMenuQuote(thumb)
	if err != nil {
		t.Fatalf("BuildOrderMenuQuote: %v", err)
	}
	if !strings.HasPrefix(ci.GetStanzaID(), "RZORDER-") {
		t.Fatalf("stanzaId = %q", ci.GetStanzaID())
	}
	om := ci.GetQuotedMessage().GetOrderMessage()
	if om == nil {
		t.Fatal("quotedMessage is not an orderMessage")
	}
	if om.GetOrderID() != "530240676665078" || om.GetStatus() != waE2E.OrderMessage_INQUIRY ||
		om.GetSurface() != waE2E.OrderMessage_CATALOG || om.GetItemCount() != 1 ||
		om.GetMessage() != "RhinZero | WhatsApp" || om.GetOrderTitle() != "RhinZero | WhatsApp" ||
		om.GetTotalCurrencyCode() != "Menu utama RhinZero" || om.GetSellerJID() != "0@s.whatsapp.net" {
		t.Fatalf("order shape = %+v", om)
	}
	tok, err := base64.StdEncoding.DecodeString(om.GetToken())
	if err != nil {
		t.Fatalf("token not base64: %v", err)
	}
	if len(tok) != 32 {
		t.Fatalf("token decoded len = %d, want 32", len(tok))
	}
	// The proto field is raw bytes: protobufjs decodes v1's base64 string to the
	// JPEG bytes on the wire, so the Go builder must store the same raw bytes.
	if !bytes.Equal(om.GetThumbnail(), thumb) {
		t.Fatalf("thumbnail = %x, want raw JPEG %x", om.GetThumbnail(), thumb)
	}

	ci, err = BuildOrderMenuQuote(nil)
	if err != nil {
		t.Fatalf("BuildOrderMenuQuote(nil): %v", err)
	}
	if ci.GetQuotedMessage().GetOrderMessage().GetThumbnail() != nil {
		t.Fatal("nil thumbnail must stay nil")
	}
}

func TestBuildLocationMenuQuoteShape(t *testing.T) {
	thumb := []byte{9, 8}
	ci, err := BuildLocationMenuQuote(-6.2088, 106.8456, "Rhinzero", "WhatsApp Bot", thumb)
	if err != nil {
		t.Fatalf("BuildLocationMenuQuote: %v", err)
	}
	lm := ci.GetQuotedMessage().GetLocationMessage()
	if lm == nil {
		t.Fatal("quotedMessage is not a locationMessage")
	}
	if lm.GetDegreesLatitude() != -6.2088 || lm.GetDegreesLongitude() != 106.8456 ||
		lm.GetName() != "Rhinzero" || lm.GetAddress() != "WhatsApp Bot" ||
		string(lm.GetJPEGThumbnail()) != string(thumb) {
		t.Fatalf("location shape = %+v", lm)
	}

	ci, err = BuildLocationMenuQuote(0, 0, "", "", nil)
	if err != nil {
		t.Fatalf("BuildLocationMenuQuote(nil): %v", err)
	}
	if ci.GetQuotedMessage().GetLocationMessage().GetJPEGThumbnail() != nil {
		t.Fatal("nil thumbnail must stay nil")
	}
}

func TestSetInteractiveContextInfo(t *testing.T) {
	ci, err := BuildProductMenuQuote(nil)
	if err != nil {
		t.Fatalf("BuildProductMenuQuote: %v", err)
	}

	bare, err := BuildNativeFlowMenu("H", "B", "", []ListSection{{
		Title: "S", Rows: []ListRow{{Title: ".menu", RowID: ".menu"}},
	}})
	if err != nil {
		t.Fatalf("BuildNativeFlowMenu: %v", err)
	}
	if err := SetInteractiveContextInfo(bare, ci); err != nil {
		t.Fatalf("bare SetInteractiveContextInfo: %v", err)
	}
	if bare.GetInteractiveMessage().GetContextInfo() != ci {
		t.Fatal("context info not set on bare interactiveMessage")
	}

	wrapped := &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{}},
	}}
	if err := SetInteractiveContextInfo(wrapped, ci); err != nil {
		t.Fatalf("wrapped SetInteractiveContextInfo: %v", err)
	}
	if wrapped.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetContextInfo() != ci {
		t.Fatal("context info not set on wrapped leaf")
	}

	plain := &waE2E.Message{Conversation: proto.String("hi")}
	if err := SetInteractiveContextInfo(plain, ci); err == nil {
		t.Fatal("expected error for non-interactive message")
	}
	if err := SetInteractiveContextInfo(nil, ci); err == nil {
		t.Fatal("expected error for nil message")
	}
}
