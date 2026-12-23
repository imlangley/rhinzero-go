package interactive

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func wireSections() []ListSection {
	return []ListSection{{Title: "S", Rows: []ListRow{{Title: ".menu", Description: "Buka menu", RowID: ".menu"}}}}
}

func imListRowDescription(t *testing.T, msg *waE2E.Message) string {
	t.Helper()
	var params struct {
		Sections []struct {
			Rows []struct {
				Description string `json:"description"`
			} `json:"rows"`
		} `json:"sections"`
	}
	button := msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetNativeFlowMessage().GetButtons()[0]
	if err := json.Unmarshal([]byte(button.GetButtonParamsJSON()), &params); err != nil {
		t.Fatal(err)
	}
	return params.Sections[0].Rows[0].Description
}

// wireProductHeader carries synthetic prepared-upload fields (URL/directPath/
// keys/SHAs) so the round-trip test proves they survive, not just the thumbnail.
func wireProductHeader() *waE2E.ProductMessage {
	return &waE2E.ProductMessage{
		Product: &waE2E.ProductMessage_ProductSnapshot{
			ProductImage: &waE2E.ImageMessage{
				URL:           proto.String("https://mm.example/p"),
				DirectPath:    proto.String("/v/t62.7118-24/synthetic"),
				MediaKey:      bytes.Repeat([]byte{0x11}, 32),
				FileSHA256:    bytes.Repeat([]byte{0x22}, 32),
				FileEncSHA256: bytes.Repeat([]byte{0x33}, 32),
				Mimetype:      proto.String("image/jpeg"),
				JPEGThumbnail: []byte{0xff, 0xd8, 0xff, 1, 2, 3},
			},
			ProductID: proto.String("rhinzero-menu"),
		},
		BusinessOwnerJID: proto.String("0@s.whatsapp.net"),
	}
}

// TestOrderMenuQuoteThumbnailWireGolden proves the builder stores raw JPEG bytes:
// the deterministic subset (fixed ID + the builder's thumbnail; the per-send
// token is random) marshals to the raw-bytes vector, never ASCII base64.
func TestOrderMenuQuoteThumbnailWireGolden(t *testing.T) {
	ci, err := BuildOrderMenuQuote([]byte{0xff, 0xd8, 0xff, 1, 2, 3})
	if err != nil {
		t.Fatalf("BuildOrderMenuQuote: %v", err)
	}
	subset := &waE2E.OrderMessage{
		OrderID:   proto.String("x"),
		Thumbnail: ci.GetQuotedMessage().GetOrderMessage().GetThumbnail(),
	}
	wire, err := proto.Marshal(subset)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if got := hex.EncodeToString(wire); got != "0a01781206ffd8ff010203" {
		t.Fatalf("order thumbnail wire = %s, want 0a01781206ffd8ff010203", got)
	}
}

// TestListHeaderProductOneof proves the product header uses the ProductMessage
// oneof (field 9), sets hasMediaAttachment, and survives marshal/unmarshal with
// the prepared upload fields intact.
func TestListHeaderProductOneof(t *testing.T) {
	msg, err := BuildListMessageWithHeader("T", "B", "Menu", "F",
		ListHeaderMedia{Product: wireProductHeader()}, wireSections(), nil, nil, "Pilih")
	if err != nil {
		t.Fatalf("BuildListMessageWithHeader: %v", err)
	}
	im := msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	if got := imListRowDescription(t, msg); got != "Buka menu" {
		t.Fatalf("row description = %q, want Buka menu", got)
	}
	if !im.GetHeader().GetHasMediaAttachment() {
		t.Fatal("product header must set hasMediaAttachment")
	}
	if _, ok := im.GetHeader().GetMedia().(*waE2E.InteractiveMessage_Header_ProductMessage); !ok {
		t.Fatalf("header media oneof = %T, want ProductMessage", im.GetHeader().GetMedia())
	}

	wire, err := proto.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back waE2E.Message
	if err := proto.Unmarshal(wire, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := back.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetHeader().GetProductMessage()
	if got == nil {
		t.Fatal("round-trip lost the product header")
	}
	src := wireProductHeader().GetProduct().GetProductImage()
	img := got.GetProduct().GetProductImage()
	if img.GetURL() != src.GetURL() || img.GetDirectPath() != src.GetDirectPath() ||
		img.GetMimetype() != src.GetMimetype() ||
		!bytes.Equal(img.GetMediaKey(), src.GetMediaKey()) ||
		!bytes.Equal(img.GetFileSHA256(), src.GetFileSHA256()) ||
		!bytes.Equal(img.GetFileEncSHA256(), src.GetFileEncSHA256()) ||
		!bytes.Equal(img.GetJPEGThumbnail(), src.GetJPEGThumbnail()) {
		t.Fatalf("round-trip product image lost prepared upload fields: %+v", img)
	}
}

// TestListHeaderRejectsMultipleMedia proves an ambiguous header (more than one
// media field) fails loudly instead of silently picking the first.
func TestListHeaderRejectsMultipleMedia(t *testing.T) {
	cases := map[string]ListHeaderMedia{
		"image+product":    {Image: &waE2E.ImageMessage{}, Product: wireProductHeader()},
		"video+document":   {Video: &waE2E.VideoMessage{}, Document: &waE2E.DocumentMessage{}},
		"image+video":      {Image: &waE2E.ImageMessage{}, Video: &waE2E.VideoMessage{}},
		"document+product": {Document: &waE2E.DocumentMessage{}, Product: wireProductHeader()},
	}
	for name, media := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := BuildListMessageWithHeader("T", "B", "Menu", "F", media, wireSections(), nil, nil); err == nil {
				t.Fatal("ambiguous header must be rejected")
			}
		})
	}
}

// TestListHeaderLegacyVariantsUnchanged proves the existing image/video/document
// headers and the zero-field text header keep their old shape.
func TestListHeaderLegacyVariantsUnchanged(t *testing.T) {
	cases := []struct {
		name   string
		media  ListHeaderMedia
		hasMed bool
		check  func(*waE2E.Message) bool
	}{
		{"none", ListHeaderMedia{}, false, func(*waE2E.Message) bool { return true }},
		{"image", ListHeaderMedia{Image: &waE2E.ImageMessage{}}, true,
			func(m *waE2E.Message) bool {
				return m.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetHeader().GetImageMessage() != nil
			}},
		{"video", ListHeaderMedia{Video: &waE2E.VideoMessage{}}, true,
			func(m *waE2E.Message) bool {
				return m.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetHeader().GetVideoMessage() != nil
			}},
		{"document", ListHeaderMedia{Document: &waE2E.DocumentMessage{}}, true,
			func(m *waE2E.Message) bool {
				return m.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetHeader().GetDocumentMessage() != nil
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := BuildListMessageWithHeader("T", "B", "Menu", "F", tc.media, wireSections(), nil, nil)
			if err != nil {
				t.Fatalf("BuildListMessageWithHeader: %v", err)
			}
			header := msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetHeader()
			if header.GetHasMediaAttachment() != tc.hasMed {
				t.Fatalf("hasMediaAttachment = %v, want %v", header.GetHasMediaAttachment(), tc.hasMed)
			}
			if !tc.check(msg) {
				t.Fatalf("%s header media shape changed: %+v", tc.name, header.GetMedia())
			}
		})
	}
}
