package commands

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestRhinAPIProfileFitJPEGLetterboxesWithoutCrop(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 40, 80))
	for y := 0; y < 10; y++ {
		for x := 0; x < 40; x++ {
			src.Set(x, y, color.RGBA{R: 255, A: 255})
		}
	}
	for y := 70; y < 80; y++ {
		for x := 0; x < 40; x++ {
			src.Set(x, y, color.RGBA{B: 255, A: 255})
		}
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, src, nil); err != nil {
		t.Fatal(err)
	}
	out, err := rhinapiProfileFitJPEG(encoded.Bytes())
	if err != nil {
		t.Fatalf("fit profile: %v", err)
	}
	got, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode fit profile: %v", err)
	}
	if got.Bounds().Dx() != rhinapiProfileFitWidth || got.Bounds().Dy() != rhinapiProfileFitHeight {
		t.Fatalf("fit dimensions = %v", got.Bounds())
	}
	// The source stays at native 40x80 size, centered in the 1000x750 canvas.
	// Its colored bands are therefore visible around the vertical center.
	if r, _, _, _ := got.At(rhinapiProfileFitWidth/2, 337).RGBA(); r < 50000 {
		t.Fatal("top source band was cropped or not preserved")
	}
	if _, _, b, _ := got.At(rhinapiProfileFitWidth/2, 412).RGBA(); b < 50000 {
		t.Fatal("bottom source band was cropped or not preserved")
	}
}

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
	inner, _ := ingest.UnwrapMessage(sender.sent[0].msg)
	interactive := inner.GetInteractiveMessage()
	if outer := interactive.GetBody().GetText(); outer != "" {
		t.Errorf("empty intro rendered nonempty outer body: %q", outer)
	}
	cards := interactive.GetCarouselMessage().GetCards()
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

func TestRhinAPIProfileTikTokUsesNativeCompatibilityPicker(t *testing.T) {
	target, _ := rhinapiStalkTargetByPlatform("tiktok")
	oneBody := `{"data":{"platform":"tiktok","username":"langliey","name":"Langliey",` +
		`"avatar_url":"https://cdn.example/avatar.png",` +
		`"fields":{"display_name":"Langliey","is_private":false,"likes":"10","posts":"2",` +
		`"url":"https://www.tiktok.com/@langliey"}},"meta":{"provider":"unit-test"}}`

	t.Run("one section and one media uses list", func(t *testing.T) {
		media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
		deps, sender, reply := profileMediaDeps(t, oneBody, media, nil)
		cc, _ := researchContext("langliey")
		cc.Reply = reply
		if err := rhinapiStalkTargetHandler(deps, target)(context.Background(), cc); err != nil {
			t.Fatalf("handler: %v", err)
		}
		if len(sender.sent) != 1 {
			t.Fatalf("TikTok compatibility sends=%d", len(sender.sent))
		}
		wrapped, _ := ingest.UnwrapMessage(sender.sent[0].msg)
		if wrapped == nil {
			t.Fatal("missing wrapped outbound message")
		}
		wire := wrapped.GetInteractiveMessage()
		if wire == nil || wire.GetNativeFlowMessage() == nil {
			t.Fatalf("TikTok compatibility picker sends=%d, want native list", len(sender.sent))
		}
		if len(reply.replies) != 0 {
			t.Fatalf("TikTok list emitted duplicate text: %v", reply.replies)
		}
	})

	t.Run("one section with two media uses cached native picker", func(t *testing.T) {
		body := strings.Replace(oneBody, `"url":"https://www.tiktok.com/@langliey"`, `"url":"https://www.tiktok.com/@langliey","banner_url":"https://cdn.example/banner.png"`, 1)
		media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
		deps, sender, reply := profileMediaDeps(t, body, media, nil)
		cc, _ := researchContext("langliey")
		cc.Reply = reply
		if err := rhinapiStalkTargetHandler(deps, target)(context.Background(), cc); err != nil {
			t.Fatalf("handler: %v", err)
		}
		if len(sender.sent) != 1 || len(reply.replies) != 0 {
			t.Fatalf("sends=%d replies=%d, want one native compatibility list", len(sender.sent), len(reply.replies))
		}
		wrapped, _ := ingest.UnwrapMessage(sender.sent[0].msg)
		if wrapped == nil {
			t.Fatal("missing wrapped outbound message")
		}
		wire := wrapped.GetInteractiveMessage()
		if wire == nil || wire.GetNativeFlowMessage() == nil {
			t.Fatalf("TikTok sent unsupported carousel rather than compatibility list")
		}
		if !strings.Contains(wire.GetBody().GetText(), "STALK TIKTOK") {
			t.Fatal("TikTok compatibility list omitted profile summary")
		}
		if len(wire.GetNativeFlowMessage().GetButtons()) == 0 {
			t.Fatal("TikTok compatibility list omitted native choice rows")
		}
		if outer := wire.GetBody().GetText(); strings.Contains(outer, "Geser kartu") {
			t.Errorf("outer body has carousel preface: %q", outer)
		}
	})
}
