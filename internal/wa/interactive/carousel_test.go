package interactive

import (
	"encoding/json"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func carouselCardButtons(t *testing.T, card *waE2E.InteractiveMessage) []map[string]string {
	t.Helper()
	nf := card.GetNativeFlowMessage()
	if nf == nil {
		t.Fatal("card carries no native flow")
	}
	out := make([]map[string]string, 0, len(nf.GetButtons()))
	for _, b := range nf.GetButtons() {
		var params map[string]string
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("button params: %v", err)
		}
		params["name"] = b.GetName()
		out = append(out, params)
	}
	return out
}

func TestCarouselBuilderShape(t *testing.T) {
	image := &waE2E.ImageMessage{URL: protoString("https://cdn/x.jpg")}
	msg, err := BuildCarousel("Safebooru", `hasil "miku" (1-2)`, "", []CarouselCard{
		{ImageLeaf: image, Body: "Result #1", Footer: "miku", CTAURL: "https://src/1", CTALabel: "Source"},
		{ImageLeaf: image, Body: "Result #2", Footer: "miku",
			Buttons: []QuickReply{{Title: "Next", ID: ".booru miku --geser 5 --page 2"}}},
	})
	if err != nil {
		t.Fatalf("BuildCarousel: %v", err)
	}
	im := msg.GetInteractiveMessage()
	if im == nil {
		t.Fatal("bare carousel expected")
	}
	if msg.GetViewOnceMessage() != nil {
		t.Fatal("carousel must not be wrapped in view-once")
	}
	carousel := im.GetCarouselMessage()
	if carousel == nil {
		t.Fatal("carouselMessage missing")
	}
	if carousel.GetMessageVersion() != 1 {
		t.Fatalf("messageVersion = %d, want 1", carousel.GetMessageVersion())
	}
	cards := carousel.GetCards()
	if len(cards) != 2 {
		t.Fatalf("cards = %d, want 2", len(cards))
	}
	if cards[0].GetHeader().GetImageMessage() == nil || !cards[0].GetHeader().GetHasMediaAttachment() {
		t.Fatal("card 0 header image/hasMediaAttachment missing")
	}
	if got := cards[0].GetBody().GetText(); got != "Result #1" {
		t.Fatalf("card 0 body = %q", got)
	}
	if got := cards[0].GetFooter().GetText(); got != "miku" {
		t.Fatalf("card 0 footer = %q", got)
	}
	first := carouselCardButtons(t, cards[0])
	if len(first) != 1 || first[0]["name"] != "cta_url" || first[0]["url"] != "https://src/1" {
		t.Fatalf("card 0 buttons = %v, want one Source cta_url", first)
	}
	second := carouselCardButtons(t, cards[1])
	if len(second) != 1 || second[0]["name"] != "quick_reply" || second[0]["id"] != ".booru miku --geser 5 --page 2" {
		t.Fatalf("card 1 buttons = %v, want the Next quick reply", second)
	}
}

func TestCarouselBuilderRejectsBadCards(t *testing.T) {
	if _, err := BuildCarousel("h", "b", "", nil); err == nil {
		t.Fatal("empty card list must error")
	}
	if _, err := BuildCarousel("h", "b", "", []CarouselCard{{Body: "no header"}}); err == nil {
		t.Fatal("card without media and title must error")
	}
	if _, err := BuildCarousel("h", "b", "", []CarouselCard{{
		ImageLeaf: &waE2E.ImageMessage{}, VideoLeaf: &waE2E.VideoMessage{},
	}}); err == nil {
		t.Fatal("card with both image and video must error")
	}
	// A text-only card is valid.
	if _, err := BuildCarousel("h", "b", "", []CarouselCard{{Title: "Text card"}}); err != nil {
		t.Fatalf("text card: %v", err)
	}
}

// TestCarouselBuilderVideoHeader pins the mixed-media path: a video leaf rides
// the same header oneof v1's sendGalleryCarousel sets.
func TestCarouselBuilderVideoHeader(t *testing.T) {
	video := &waE2E.VideoMessage{URL: protoString("https://cdn/x.mp4")}
	msg, err := BuildCarousel("Galeri", "2 media", "", []CarouselCard{{VideoLeaf: video, Body: "b.mp4"}})
	if err != nil {
		t.Fatalf("BuildCarousel: %v", err)
	}
	card := msg.GetInteractiveMessage().GetCarouselMessage().GetCards()[0]
	if card.GetHeader().GetVideoMessage() == nil || !card.GetHeader().GetHasMediaAttachment() {
		t.Fatal("card header video/hasMediaAttachment missing")
	}
	if card.GetHeader().GetTitle() != "" {
		t.Fatalf("video card also carries a title %q", card.GetHeader().GetTitle())
	}
}

// TestCarouselNeedsBizNode proves a bare carousel-only interactive is
// classified like every other native-flow message: whatsmeow attaches no biz
// node, so we must.
func TestCarouselNeedsBizNode(t *testing.T) {
	msg, err := BuildCarousel("h", "b", "", []CarouselCard{{Title: "card"}})
	if err != nil {
		t.Fatalf("BuildCarousel: %v", err)
	}
	if !needsBizNode(msg) {
		t.Fatal("needsBizNode = false for carousel")
	}
	if zapoAttachesBizNode(msg) {
		t.Fatal("whatsmeow was assumed to attach a biz node for carousel")
	}
	nodes := InteractiveAdditionalNodes(dmJID, msg, nil)
	if got := tagsOf(nodes); len(got) != 1 || got[0] != "biz" {
		t.Fatalf("nodes = %v, want [biz]", got)
	}
}

func protoString(s string) *string { return &s }
