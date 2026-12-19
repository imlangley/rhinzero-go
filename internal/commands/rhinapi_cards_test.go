package commands

import (
	"context"
	"strings"
	"testing"
)

func TestRhinAPICardCarouselRequiresTwoCards(t *testing.T) {
	sender := &pickerTestSender{}
	media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
	deps := &Deps{InteractiveSender: sender, Media: media}
	cc, reply := researchContext()
	handled, err := rhinapiSendCardCarousel(context.Background(), cc, deps, "Judul", "", "", []rhinapiCard{{Title: "Satu", Body: "isi"}})
	if err != nil || handled || len(sender.sent) != 0 || len(reply.replies) != 0 {
		t.Fatalf("one-card carousel handled=%v err=%v sends=%d replies=%d", handled, err, len(sender.sent), len(reply.replies))
	}
	cc, reply = researchContext()
	handled, err = rhinapiSendCardCarousel(context.Background(), cc, deps, "Judul", "", "", []rhinapiCard{
		{Title: "Satu", Body: "isi"},
		{Title: "Foto profil", mediaOnly: true},
	})
	if err != nil || handled || len(sender.sent) != 0 || len(reply.replies) != 0 {
		t.Fatalf("post-media-drop one-card carousel handled=%v err=%v sends=%d", handled, err, len(sender.sent))
	}
	cc, _ = researchContext()
	beforeLeaves := media.leaves
	handled, err = rhinapiSendCardCarousel(context.Background(), cc, deps, "Judul", "", "", []rhinapiCard{
		{Title: "Satu", Body: "isi"},
		{Title: "Dua", Body: "isi dua"},
	})
	if err != nil || !handled || len(sender.sent) != 1 {
		t.Fatalf("two-card carousel handled=%v err=%v sends=%d", handled, err, len(sender.sent))
	}
	cards := sender.sent[0].msg.GetInteractiveMessage().GetCarouselMessage().GetCards()
	if len(cards) != 2 {
		t.Fatalf("two-card carousel = %d cards", len(cards))
	}
	for i, card := range cards {
		if card.GetHeader().GetImageMessage() == nil {
			t.Fatalf("card %d missing generated header image", i)
		}
	}
	if got := cards[0].GetBody().GetText(); got != "isi" {
		t.Fatalf("generated header card body = %q, want copyable body only", got)
	}
	if media.leaves-beforeLeaves != 2 {
		t.Fatalf("generated header leaves = %d, want 2", media.leaves-beforeLeaves)
	}
	// Without the media preparer no card can get a valid header; never send a
	// text-only carousel even though there are two cards.
	cc, _ = researchContext()
	handled, err = rhinapiSendCardCarousel(context.Background(), cc, &Deps{InteractiveSender: sender}, "Judul", "", "", []rhinapiCard{
		{Title: "Satu", Body: "isi"},
		{Title: "Dua", Body: "isi dua"},
	})
	if err != nil || handled || len(sender.sent) != 1 {
		t.Fatalf("no-media-preparer carousel handled=%v err=%v sends=%d", handled, err, len(sender.sent))
	}
}

func TestRhinAPIProfileTikTokSingleSectionFallbackAndMediaCarousel(t *testing.T) {
	target, _ := rhinapiStalkTargetByPlatform("tiktok")
	oneBody := `{"data":{"platform":"tiktok","username":"langliey","name":"Langliey",` +
		`"avatar_url":"https://cdn.example/avatar.png",` +
		`"fields":{"display_name":"Langliey","is_private":false,"likes":"10","posts":"2",` +
		`"url":"https://www.tiktok.com/@langliey"}},"meta":{"provider":"unit-test"}}`

	t.Run("one section and one media stays text", func(t *testing.T) {
		media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
		deps, sender, reply := profileMediaDeps(t, oneBody, media, nil)
		cc, _ := researchContext("langliey")
		cc.Reply = reply
		if err := rhinapiStalkTargetHandler(deps, target)(context.Background(), cc); err != nil {
			t.Fatalf("handler: %v", err)
		}
		if len(sender.sent) != 0 {
			t.Fatalf("one-card result sent %d carousels, want complete text", len(sender.sent))
		}
		if len(reply.replies) != 1 || !strings.Contains(reply.replies[0], "tautan: https://www.tiktok.com/@langliey") {
			t.Fatalf("fallback replies = %v", reply.replies)
		}
	})

	t.Run("one section with two media uses media carousel", func(t *testing.T) {
		body := strings.Replace(oneBody, `"url":"https://www.tiktok.com/@langliey"`, `"url":"https://www.tiktok.com/@langliey","banner_url":"https://cdn.example/banner.png"`, 1)
		media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
		deps, sender, reply := profileMediaDeps(t, body, media, nil)
		cc, _ := researchContext("langliey")
		cc.Reply = reply
		if err := rhinapiStalkTargetHandler(deps, target)(context.Background(), cc); err != nil {
			t.Fatalf("handler: %v", err)
		}
		if len(sender.sent) != 1 || len(reply.replies) != 0 {
			t.Fatalf("sends=%d replies=%d, want one media carousel", len(sender.sent), len(reply.replies))
		}
		carousel := sender.sent[0].msg.GetInteractiveMessage().GetCarouselMessage()
		if carousel == nil || len(carousel.GetCards()) != 2 {
			t.Fatalf("TikTok carousel = %v, want 2 media cards", carousel)
		}
		first, second := carousel.GetCards()[0], carousel.GetCards()[1]
		if first.GetHeader().GetImageMessage() == nil || !strings.Contains(first.GetBody().GetText(), "*RINGKASAN*") {
			t.Errorf("first media card = %+v", first)
		}
		buttons := first.GetNativeFlowMessage().GetButtons()
		if len(buttons) != 1 || !strings.Contains(buttons[0].GetButtonParamsJSON(), `"display_text":"Buka profil"`) {
			t.Errorf("TikTok summary CTA = %v", buttons)
		}
		if second.GetHeader().GetImageMessage() == nil {
			t.Error("second TikTok card missing banner image")
		}
	})
}
