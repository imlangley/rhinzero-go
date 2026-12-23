package commands

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func TestRhinAPIProfileFitJPEGUpscalesWithoutCrop(t *testing.T) {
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
	// The small portrait is enlarged to the canvas height without cropping.
	if r, _, _, _ := got.At(rhinapiProfileFitWidth/2, 50).RGBA(); r < 50000 {
		t.Fatal("top source band was cropped or not preserved")
	}
	if _, _, b, _ := got.At(rhinapiProfileFitWidth/2, rhinapiProfileFitHeight-50).RGBA(); b < 50000 {
		t.Fatal("bottom source band was cropped or not preserved")
	}
}

func TestRhinAPISingleCardWithPreparedPhotoAndCTAUsesNativeHeader(t *testing.T) {
	media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
	deps, sender, reply := profileMediaDeps(t, "{}", media, nil)
	target, _ := rhinapiStalkTargetByPlatform("github")
	profile := rhinapiResearchProfile{
		Platform: "github", Username: "akun", Name: "Akun", AvatarURL: "https://cdn.example/photo.png",
		Fields: map[string]any{"url": "https://example.com/profile"},
	}
	cc, _ := researchContext()
	cc.Reply = reply
	if err := rhinapiStalkDeliver(context.Background(), cc, deps, target, profile); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if len(sender.sent) != 1 || len(reply.replies) != 0 {
		t.Fatalf("sends=%d replies=%d, want one native result", len(sender.sent), len(reply.replies))
	}
	msg, _ := ingest.UnwrapMessage(sender.sent[0].msg)
	wire := msg.GetInteractiveMessage()
	if wire == nil {
		t.Fatal("missing native interactive")
	}
	if _, ok := wire.GetHeader().GetMedia().(*waE2E.InteractiveMessage_Header_ImageMessage); !ok || !wire.GetHeader().GetHasMediaAttachment() {
		t.Fatalf("native media header absent: %v", wire.GetHeader())
	}
	if !strings.Contains(wire.GetBody().GetText(), "Akun") || !strings.Contains(wire.GetNativeFlowMessage().String(), "https://example.com/profile") {
		t.Fatalf("body/CTA missing: %v", wire)
	}
}

func TestRhinAPIProfileOverflowUsesCachedDetailsWithoutIntroEcho(t *testing.T) {
	videos := make([]string, 0, 12)
	for i := 1; i <= 12; i++ {
		videos = append(videos, fmt.Sprintf(`{"caption":"Video %d","url":"https://www.tiktok.com/@u/video/%d","views":"%dK"}`, i, i, i))
	}
	profile := decodeProfile(t, `{"platform":"tiktok","username":"u","name":"Akun","avatar_url":"https://cdn.example/avatar.png","fields":{`+
		`"url":"https://www.tiktok.com/@u","recent_videos":[`+strings.Join(videos, ",")+`]}}`)
	target, _ := rhinapiStalkTargetByPlatform("tiktok")
	media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
	deps, sender, reply := profileMediaDeps(t, "{}", media, nil)
	cc, _ := researchContext()
	cc.Reply = reply
	if err := rhinapiStalkDeliver(context.Background(), cc, deps, target, profile); err != nil {
		t.Fatalf("deliver overflow: %v", err)
	}
	if len(sender.sent) != 1 || len(reply.replies) != 0 {
		t.Fatalf("sends=%d replies=%d, want one cached picker", len(sender.sent), len(reply.replies))
	}
	msg, _ := ingest.UnwrapMessage(sender.sent[0].msg)
	wire := msg.GetInteractiveMessage()
	if wire == nil || wire.GetNativeFlowMessage() == nil {
		t.Fatal("overflow did not use picker")
	}
	if strings.Contains(wire.GetBody().GetText(), "Video 1") || strings.Contains(wire.GetBody().GetText(), "Video 12") {
		t.Fatalf("overflow intro echoed first rows: %q", wire.GetBody().GetText())
	}
	if strings.Contains(wire.GetBody().GetText(), "https://") {
		t.Fatalf("overflow intro leaked URL: %q", wire.GetBody().GetText())
	}
	rows := pickerListRows(t, sender.sent[0].msg)
	if len(rows) != 13 {
		t.Fatalf("got %d rows, want summary + all 12 videos", len(rows))
	}
	router := pickerRouter(t, deps.RhinAPIPicker)
	for i, row := range rows {
		if _, err := pickerTap(t, router, reply, cc.Envelope, row.ID); err != nil {
			t.Fatal(err)
		}
		if len(sender.sent) != i+2 {
			t.Fatal("one tap must open one cached result")
		}
		result := sender.sent[i+1].msg
		if i == 0 {
			assertResultCTA(t, result, "Buka Profil", "https://www.tiktok.com/@u")
			assertResultCTA(t, result, "Foto profil", "https://cdn.example/avatar.png")
			continue
		}
		if row.Title != fmt.Sprintf("Video %d", i) || !strings.Contains(nativeBody(t, result), fmt.Sprintf("%d ribu", i)) {
			t.Fatal("lost or reordered video facts")
		}
		assertResultCTA(t, result, "Buka Video", fmt.Sprintf("https://www.tiktok.com/@u/video/%d", i))
	}
}

func TestRhinAPICardCarouselRequiresTwoCards(t *testing.T) {
	sender := &pickerTestSender{}
	media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
	deps := &Deps{InteractiveSender: sender, Media: media}
	cc, reply := researchContext()
	handled, err := rhinapiSendCardCarousel(context.Background(), cc, deps, "Judul", "", "", []rhinapiCard{{Title: "Satu", Body: "isi"}})
	if err != nil || handled || len(sender.sent) != 0 || len(reply.replies) != 0 {
		t.Fatalf("one-card without real media handled=%v err=%v sends=%d replies=%d", handled, err, len(sender.sent), len(reply.replies))
	}
	cc, reply = researchContext()
	handled, err = rhinapiSendCardCarousel(context.Background(), cc, deps, "Judul", "", "", []rhinapiCard{
		{Title: "Satu", Body: "isi"},
		{Title: "Foto profil", mediaOnly: true},
	})
	if err != nil || handled || len(sender.sent) != 0 || len(reply.replies) != 0 {
		t.Fatalf("media-only without URL one-card handled=%v err=%v sends=%d", handled, err, len(sender.sent))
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
	// Without a media preparer, no carousel is sent and caller fallback remains safe.
	cc, _ = researchContext()
	handled, err = rhinapiSendCardCarousel(context.Background(), cc, &Deps{InteractiveSender: sender}, "Judul", "", "", []rhinapiCard{
		{Title: "Satu", Body: "isi"},
		{Title: "Dua", Body: "isi dua"},
	})
	if err != nil || handled || len(sender.sent) != 1 {
		t.Fatalf("no-media-preparer carousel handled=%v err=%v sends=%d", handled, err, len(sender.sent))
	}
}

func TestRhinAPIProfileTikTokUsesCardPath(t *testing.T) {
	target, _ := rhinapiStalkTargetByPlatform("tiktok")
	oneBody := `{"data":{"platform":"tiktok","username":"langliey","name":"Langliey",` +
		`"avatar_url":"https://cdn.example/avatar.png",` +
		`"fields":{"display_name":"Langliey","is_private":false,"likes":"10","posts":"2",` +
		`"url":"https://www.tiktok.com/@langliey","recent_videos":[{"caption":"Video satu","url":"https://www.tiktok.com/@langliey/video/1","views":"40K"},{"caption":"Video dua","url":"https://www.tiktok.com/@langliey/video/2","views":"12K"}]}` +
		`},"meta":{"provider":"unit-test"}}`

	t.Run("TikTok uses carousel path and complete detail fallback", func(t *testing.T) {
		media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
		deps, sender, reply := profileMediaDeps(t, oneBody, media, nil)
		cc, _ := researchContext("langliey")
		cc.Reply = reply
		if err := rhinapiStalkTargetHandler(deps, target)(context.Background(), cc); err != nil {
			t.Fatalf("handler: %v", err)
		}
		if len(sender.sent) != 1 || len(reply.replies) != 0 {
			t.Fatalf("sends=%d replies=%d, want one card send", len(sender.sent), len(reply.replies))
		}
		wrapped, _ := ingest.UnwrapMessage(sender.sent[0].msg)
		if wrapped == nil || wrapped.GetInteractiveMessage().GetCarouselMessage() == nil {
			t.Fatalf("TikTok did not send native carousel: %v", wrapped)
		}
		carousel := wrapped.GetInteractiveMessage().GetCarouselMessage()
		var body strings.Builder
		for _, card := range carousel.GetCards() {
			body.WriteString(card.GetBody().GetText())
		}
		for _, want := range []string{"Video satu", "Video dua", "40 ribu", "12 ribu"} {
			if !strings.Contains(body.String(), want) {
				t.Errorf("carousel profile missing %q: %s", want, body.String())
			}
		}
		if strings.Contains(body.String(), "https://") {
			t.Fatalf("raw URL leaked in body: %s", body.String())
		}
	})

	t.Run("no preparer uses cached details and video buttons", func(t *testing.T) {
		deps, sender, reply := profileMediaDeps(t, oneBody, &profileFakeMedia{}, nil)
		cc, _ := researchContext("langliey")
		cc.Reply = reply
		if err := rhinapiStalkTargetHandler(deps, target)(context.Background(), cc); err != nil {
			t.Fatalf("handler: %v", err)
		}
		if len(sender.sent) != 1 || len(reply.replies) != 0 {
			t.Fatal("expected a single fallback sheet")
		}
		rows := pickerListRows(t, sender.sent[0].msg)
		if len(rows) != 3 {
			t.Fatalf("expected summary and two videos, got %d", len(rows))
		}
		router := pickerRouter(t, deps.RhinAPIPicker)
		for i, want := range []string{"Video satu", "Video dua"} {
			if _, err := pickerTap(t, router, reply, cc.Envelope, rows[i+1].ID); err != nil {
				t.Fatal(err)
			}
			msg := sender.sent[i+1].msg
			links := catalogCTALinks(msg)
			if !strings.Contains(nativeBody(t, msg), want) || len(links) != 1 || !strings.Contains(links[0], fmt.Sprintf("/video/%d", i+1)) {
				t.Fatal("missing video or bound CTA")
			}
		}
	})
}
