// carousel.go — bare carousel builder (v1 connection/carousel.js
// buildCarouselMessage + helpers/Events/search.js sendPinterestCarousel).
//
// Card layout mirrors v1: an uploaded image or video leaf as the card header,
// optional title for text-only cards, body/footer text, and native-flow buttons
// (cta_url "Source" plus a quick_reply "Next" on the last card). BuildCarousel
// never uploads: the caller must prepare every media leaf first.
//
// Deliberate deviation: this is a bare InteractiveMessage, not a
// viewOnceMessage wrapper. v1 wrapped the carousel in view-once; bare render
// is unproven on device, so callers keep album as an override.
package interactive

import (
	"encoding/json"
	"fmt"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// CarouselCard is one swipeable card. ImageLeaf or VideoLeaf is an already-
// uploaded leaf (PrepareMediaLeaf); when both are nil, Title must be set so the
// card has a header. CTAURL becomes a cta_url button; Buttons become quick
// replies.
type CarouselCard struct {
	ImageLeaf *waE2E.ImageMessage
	VideoLeaf *waE2E.VideoMessage
	Title     string
	Body      string
	Footer    string
	Buttons   []QuickReply
	CTAURL    string
	CTALabel  string
	// MoreCTAs are extra link buttons after the main one.
	MoreCTAs []CTA
}

// BuildCarousel builds a bare interactiveMessage carrying a carouselMessage
// with messageVersion 1. It is a single stanza, so a build error means nothing
// was sent.
func BuildCarousel(header, body, footer string, cards []CarouselCard) (*waE2E.Message, error) {
	if len(cards) == 0 {
		return nil, fmt.Errorf("interactive: at least one carousel card is required")
	}
	built := make([]*waE2E.InteractiveMessage, 0, len(cards))
	for i, card := range cards {
		if card.ImageLeaf != nil && card.VideoLeaf != nil {
			return nil, fmt.Errorf("interactive: carousel card %d has both image and video media", i)
		}
		if card.ImageLeaf == nil && card.VideoLeaf == nil && card.Title == "" {
			return nil, fmt.Errorf("interactive: carousel card %d has no media and no title", i)
		}
		buttons, err := cardNativeButtons(card, i)
		if err != nil {
			return nil, err
		}
		cm := &waE2E.InteractiveMessage{
			Header: &waE2E.InteractiveMessage_Header{},
			InteractiveMessage: &waE2E.InteractiveMessage_NativeFlowMessage_{
				NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{Buttons: buttons},
			},
		}
		switch {
		case card.ImageLeaf != nil:
			cm.Header.Media = &waE2E.InteractiveMessage_Header_ImageMessage{ImageMessage: card.ImageLeaf}
			cm.Header.HasMediaAttachment = proto.Bool(true)
		case card.VideoLeaf != nil:
			cm.Header.Media = &waE2E.InteractiveMessage_Header_VideoMessage{VideoMessage: card.VideoLeaf}
			cm.Header.HasMediaAttachment = proto.Bool(true)
		default:
			cm.Header.Title = proto.String(card.Title)
		}
		if card.Body != "" {
			cm.Body = &waE2E.InteractiveMessage_Body{Text: proto.String(card.Body)}
		}
		if card.Footer != "" {
			cm.Footer = &waE2E.InteractiveMessage_Footer{Text: proto.String(card.Footer)}
		}
		built = append(built, cm)
	}
	im := &waE2E.InteractiveMessage{
		Header: &waE2E.InteractiveMessage_Header{Title: proto.String(header)},
		Body:   &waE2E.InteractiveMessage_Body{Text: proto.String(body)},
		InteractiveMessage: &waE2E.InteractiveMessage_CarouselMessage_{
			CarouselMessage: &waE2E.InteractiveMessage_CarouselMessage{
				Cards: built, MessageVersion: proto.Int32(1),
			},
		},
	}
	if footer != "" {
		im.Footer = &waE2E.InteractiveMessage_Footer{Text: proto.String(footer)}
	}
	return &waE2E.Message{InteractiveMessage: im}, nil
}

// carouselCardButtons renders the card's quick replies then its Source CTA.
// v1's cta_url params carry display_text + url only.
func cardNativeButtons(card CarouselCard, index int) ([]*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton, error) {
	buttons, err := quickReplyButtons(card.Buttons)
	if err != nil {
		return nil, fmt.Errorf("interactive: carousel card %d: %w", index, err)
	}
	links := card.MoreCTAs
	if card.CTAURL != "" {
		links = append([]CTA{{Text: card.CTALabel, URL: card.CTAURL}}, links...)
	}
	for _, link := range links {
		label := link.Text
		if label == "" {
			label = "Buka Sumber"
		}
		params, err := json.Marshal(map[string]string{"display_text": label, "url": link.URL})
		if err != nil {
			return nil, fmt.Errorf("interactive: carousel card %d cta: %w", index, err)
		}
		buttons = append(buttons, &waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
			Name: proto.String("cta_url"), ButtonParamsJSON: proto.String(string(params)),
		})
	}
	return buttons, nil
}
