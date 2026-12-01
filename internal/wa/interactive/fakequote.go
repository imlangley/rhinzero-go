// fakequote.go — v1 menu fake-quote builders (helpers/Events/others.js).
//
// v1 renders the interactive menu with a synthetic quoted product/order/
// location card (product/cart icon instead of a normal quoted reply). The
// ContextInfo here is transport-only: it never wraps the menu itself in a new
// view-once frame.
package interactive

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// fakeQuoteJID matches v1's status@broadcast fake quote; it is not a real chat.
const fakeQuoteJID = "status@broadcast"

func newFakeQuoteContextInfo(prefix string, quoted *waE2E.Message) *waE2E.ContextInfo {
	return &waE2E.ContextInfo{
		StanzaID:      proto.String(fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())),
		Participant:   proto.String("0@s.whatsapp.net"),
		RemoteJID:     proto.String(fakeQuoteJID),
		QuotedMessage: quoted,
	}
}

// BuildProductMenuQuote builds the v1 productMessage fake quote (others.js:431).
func BuildProductMenuQuote(thumbnail []byte) (*waE2E.ContextInfo, error) {
	image := &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg")}
	if thumbnail != nil {
		image.JPEGThumbnail = thumbnail
	}
	product := &waE2E.ProductMessage{
		Product: &waE2E.ProductMessage_ProductSnapshot{
			ProductImage:      image,
			ProductID:         proto.String("rhinzero-menu"),
			Title:             proto.String("RhinZero | WhatsApp"),
			Description:       proto.String("Menu utama RhinZero"),
			CurrencyCode:      proto.String("IDR"),
			PriceAmount1000:   proto.Int64(0),
			RetailerID:        proto.String("Rhinzero"),
			ProductImageCount: proto.Uint32(1),
		},
		BusinessOwnerJID: proto.String("0@s.whatsapp.net"),
	}
	return newFakeQuoteContextInfo("RZMENU", &waE2E.Message{ProductMessage: product}), nil
}

// BuildOrderMenuQuote builds the v1 orderMessage fake quote (others.js:518).
// Token must be random per send; 32 bytes base64 is the v1 orderMessageToken.
func BuildOrderMenuQuote(thumbnail []byte) (*waE2E.ContextInfo, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, fmt.Errorf("interactive: order token: %w", err)
	}
	order := &waE2E.OrderMessage{
		OrderID:           proto.String("530240676665078"),
		Status:            waE2E.OrderMessage_INQUIRY.Enum(),
		Surface:           waE2E.OrderMessage_CATALOG.Enum(),
		ItemCount:         proto.Int32(1),
		Message:           proto.String("RhinZero | WhatsApp"),
		OrderTitle:        proto.String("RhinZero | WhatsApp"),
		TotalCurrencyCode: proto.String("Menu utama RhinZero"),
		SellerJID:         proto.String("0@s.whatsapp.net"),
		Token:             proto.String(base64.StdEncoding.EncodeToString(raw[:])),
	}
	if thumbnail != nil {
		// v1 passes a JS base64 string for the bytes field; protobufjs decodes it
		// to the raw JPEG on the wire, so the Go builder stores the raw bytes.
		order.Thumbnail = thumbnail
	}
	return newFakeQuoteContextInfo("RZORDER", &waE2E.Message{OrderMessage: order}), nil
}

// BuildLocationMenuQuote builds the v1 location fake quote (others.js:688).
func BuildLocationMenuQuote(lat, lon float64, name, address string, thumbnail []byte) (*waE2E.ContextInfo, error) {
	loc := &waE2E.LocationMessage{
		DegreesLatitude:  proto.Float64(lat),
		DegreesLongitude: proto.Float64(lon),
		Name:             proto.String(name),
		Address:          proto.String(address),
	}
	if thumbnail != nil {
		loc.JPEGThumbnail = thumbnail
	}
	return newFakeQuoteContextInfo("RZMENU", &waE2E.Message{LocationMessage: loc}), nil
}

// SetInteractiveContextInfo attaches ci to the leaf interactiveMessage, whether
// the envelope is bare native-flow or wrapped in a view-once frame. It never
// adds a wrapper of its own.
func SetInteractiveContextInfo(msg *waE2E.Message, ci *waE2E.ContextInfo) error {
	if msg == nil {
		return fmt.Errorf("interactive: nil message")
	}
	if ci == nil {
		return fmt.Errorf("interactive: nil context info")
	}
	leaf, _ := ingest.UnwrapMessage(msg)
	if leaf == nil || leaf.GetInteractiveMessage() == nil {
		return fmt.Errorf("interactive: message is not an interactiveMessage")
	}
	leaf.InteractiveMessage.ContextInfo = ci
	return nil
}
