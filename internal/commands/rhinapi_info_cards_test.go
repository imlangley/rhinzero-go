package commands

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func infoCarouselCardButtons(t *testing.T, card *waE2E.InteractiveMessage) []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton {
	t.Helper()
	if card.GetNativeFlowMessage() == nil {
		t.Fatalf("card has no native flow message: %v", card)
	}
	return card.GetNativeFlowMessage().GetButtons()
}

func TestRhinAPIInfoNewsAndRadioCardsUseCTAs(t *testing.T) {
	newsBody := `{"data":{"source":"kompas","items":[` +
		`{"title":"Judul Satu","url":"https://example.com/news/1?utm_source=x&id=7","type":"article","date":"19 Desember 2026","fields":{"summary":"Ringkasan satu."}},` +
		`{"title":"Judul Dua","url":"https://example.com/news/2","type":"News","date":"18 Desember 2026","fields":{"summary":"Ringkasan dua."}}` +
		`]}}`
	radioBody := `{"data":{"stations":[` +
		`{"name":"Radio Satu","stream_url":"https://radio.example/one","homepage":"https://radio.example/site","codec":"AAC","bitrate":"64","fields":{"tags":"pop"}},` +
		`{"name":"Radio Dua","homepage":"https://radio.example/two","codec":"MP3"}` +
		`]}}`
	sender := &pickerTestSender{}
	media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
	deps := &Deps{InteractiveSender: sender, Media: media}
	deps.RhinAPIPicker = NewRhinAPIPicker(deps)
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/info/news" {
			return rhinAPIJSONResponse(r, http.StatusOK, newsBody), nil
		}
		return rhinAPIJSONResponse(r, http.StatusOK, radioBody), nil
	}))
	router := infoTestRouter(t, deps)
	reply := &pickerTestMessenger{}

	if err := infoTestCall(t, context.Background(), router, "berita", []string{"kompas"}, reply, false); err != nil {
		t.Fatalf("berita: %v", err)
	}
	if len(sender.sent) != 1 || len(reply.replies) != 0 {
		t.Fatalf("berita sends interactive=%d text=%d, want one carousel", len(sender.sent), len(reply.replies))
	}
	carousel := sender.sent[0].msg.GetInteractiveMessage().GetCarouselMessage()
	if carousel == nil || len(carousel.GetCards()) != 2 {
		t.Fatalf("berita carousel = %v", carousel)
	}
	newsCards := carousel.GetCards()
	if newsCards[0].GetHeader().GetImageMessage() == nil {
		t.Error("news card missing generated header image")
	}
	if body := newsCards[0].GetBody().GetText(); !strings.Contains(body, "*Judul Satu*") || !strings.Contains(body, "19 Desember 2026 · Artikel") || !strings.Contains(body, "Ringkasan satu.") {
		t.Errorf("news card body = %q", body)
	} else if strings.Contains(body, "https://") {
		t.Errorf("news card body leaks URL: %q", body)
	}
	buttons := infoCarouselCardButtons(t, newsCards[0])
	if len(buttons) != 1 || buttons[0].GetName() != "cta_url" ||
		!strings.Contains(buttons[0].GetButtonParamsJSON(), `"display_text":"Baca Berita"`) ||
		!strings.Contains(buttons[0].GetButtonParamsJSON(), `https://example.com/news/1?id=7`) {
		t.Errorf("news CTA buttons = %v", buttons)
	}
	if strings.Contains(buttons[0].GetButtonParamsJSON(), "utm_") {
		t.Errorf("news CTA kept tracking params: %s", buttons[0].GetButtonParamsJSON())
	}

	if err := infoTestCall(t, context.Background(), router, "radio", []string{"--tag", "news"}, reply, false); err != nil {
		t.Fatalf("radio: %v", err)
	}
	if len(sender.sent) != 2 {
		t.Fatalf("radio interactive sends = %d, want 2 total", len(sender.sent))
	}
	radioCarousel := sender.sent[1].msg.GetInteractiveMessage().GetCarouselMessage()
	if radioCarousel == nil || len(radioCarousel.GetCards()) != 2 {
		t.Fatalf("radio carousel = %v", radioCarousel)
	}
	radioCards := radioCarousel.GetCards()
	if radioCards[0].GetHeader().GetImageMessage() == nil {
		t.Error("radio card missing generated header image")
	}
	if body := radioCards[0].GetBody().GetText(); strings.Contains(body, "https://") || strings.Contains(body, "Codec") {
		t.Errorf("radio card body = %q", body)
	}
	streamButtons := infoCarouselCardButtons(t, radioCards[0])
	if len(streamButtons) != 2 || !strings.Contains(streamButtons[1].GetButtonParamsJSON(), `"display_text":"Buka Situs"`) || !strings.Contains(streamButtons[0].GetButtonParamsJSON(), `https://radio.example/one`) ||
		!strings.Contains(streamButtons[0].GetButtonParamsJSON(), `"display_text":"Putar Radio"`) {
		t.Errorf("radio stream CTA = %v", streamButtons)
	}
	homeButtons := infoCarouselCardButtons(t, radioCards[1])
	if len(homeButtons) != 1 || !strings.Contains(homeButtons[0].GetButtonParamsJSON(), `https://radio.example/two`) ||
		!strings.Contains(homeButtons[0].GetButtonParamsJSON(), `"display_text":"Buka Situs"`) {
		t.Errorf("radio home CTA = %v", homeButtons)
	}
	var combined strings.Builder
	for _, card := range append(append([]*waE2E.InteractiveMessage{}, newsCards...), radioCards...) {
		combined.WriteString(card.GetHeader().GetTitle())
		combined.WriteString("\n")
		combined.WriteString(card.GetBody().GetText())
		combined.WriteString("\n")
		for _, button := range infoCarouselCardButtons(t, card) {
			combined.WriteString(button.GetButtonParamsJSON())
			combined.WriteString("\n")
		}
	}
	assertNoProviderAttribution(t, combined.String())
}

func TestRhinAPIInfoNewsCachedPickerPreservesAllArticlesAndCTA(t *testing.T) {
	if _, _, cards, ok := infoNewsCarouselCards(rhinapiInfoData{}); ok || len(cards) != 0 {
		t.Fatal("empty news data must not build cards")
	}
	items := make([]rhinapiInfoItem, 20)
	for i := range items {
		items[i] = rhinapiInfoItem{Title: fmt.Sprintf("Judul %02d", i+1), URL: "https://example.com/news"}
	}
	if _, _, cards, ok := infoNewsCarouselCards(rhinapiInfoData{Items: items}); ok || len(cards) != 0 {
		t.Fatal("20 news items must not be represented as carousel")
	}
	if pages := infoNewsArticlePages(rhinapiInfoData{Items: items}); len(pages) != 1 || len(pages[0].Choices) != 20 || pages[0].Choices[0].Title != "Judul 01" || pages[0].Choices[19].Title != "Judul 20" || pages[0].Choices[0].Detail == nil || pages[0].Choices[0].Detail.Body != "*Judul 01*" || len(pages[0].Choices[0].Detail.CTAs) != 1 || pages[0].Choices[0].Detail.CTAs[0].Text != "Baca Berita" || pages[0].Choices[0].Detail.CTAs[0].URL != "https://example.com/news" {
		t.Fatalf("20-news cached picker = %#v", pages)
	}
	items[0].Fields = rhinapiInfoFields{"summary": "Ringkasan yang tersedia"}
	if pages := infoNewsArticlePages(rhinapiInfoData{Items: items[:1]}); len(pages) != 1 || len(pages[0].Choices) != 0 || pages[0].Body != "*Judul 01*\nRingkasan yang tersedia" {
		t.Fatalf("one news item detail = %#v", pages)
	}
	if pages := infoNewsArticlePages(rhinapiInfoData{Items: []rhinapiInfoItem{{Title: "Judul Penuh", URL: "https://example.com/news"}}}); len(pages) != 1 || len(pages[0].Choices) != 0 || pages[0].Body != "*Judul Penuh*" || len(pages[0].CTAs) != 1 || pages[0].CTAs[0].Text != "Baca Berita" || pages[0].CTAs[0].URL != "https://example.com/news" {
		t.Fatalf("empty summary must omit field, preserve title and CTA: %#v", pages)
	}
	if _, _, empty, ok := infoNewsCarouselCards(rhinapiInfoData{Items: []rhinapiInfoItem{{Title: "Tanpa Ringkasan"}, {Title: "Artikel Lain"}}}); !ok || len(empty) != 2 || empty[0].Title != "Tanpa Ringkasan" || empty[0].Body != "*Tanpa Ringkasan*" {
		t.Fatalf("empty-summary article carousel cards = %#v ok=%v", empty, ok)
	}
	cards, ok := infoGenericCarouselCards("libur", "Kalender Libur", []string{"- 1 Jan — Libur A", "- 2 Jan — Libur B"})
	if !ok || len(cards) != 2 {
		t.Fatalf("single-line generic cards = %#v ok=%v", cards, ok)
	}
	for i, want := range []string{"1 Jan — Libur A", "2 Jan — Libur B"} {
		if cards[i].Title != want || cards[i].Body != "" {
			t.Errorf("generic card %d = %#v, want full title %q without duplicate body", i+1, cards[i], want)
		}
	}
}

func TestRhinAPIInfoSingleNewsPhotoAndCTA(t *testing.T) {
	const body = `{"data":{"items":[{"title":"Judul Utuh","link":"https://example.com/a","poster":"https://cdn.example/cover.png"}]}}`
	deps, sender, reply := profileMediaDeps(t, body, &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}, nil)
	if err := infoTestCall(t, context.Background(), infoTestRouter(t, deps), "berita", []string{"kompas"}, reply, false); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || len(reply.replies) != 0 {
		t.Fatal("expected one photo result")
	}
	msg := sender.sent[0].msg
	view := catalogInteractive(t, msg)
	if view.GetHeader().GetImageMessage() == nil || view.GetCarouselMessage() != nil || strings.Count(view.GetHeader().GetTitle()+view.GetBody().GetText(), "Judul Utuh") != 1 {
		t.Fatal("missing media, title echo or fake carousel")
	}
	assertResultCTA(t, msg, "Baca Berita", "https://example.com/a")
}

func TestRhinAPIInfoGenericSectionsBuildCards(t *testing.T) {
	sender := &pickerTestSender{}
	media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
	deps := &Deps{InteractiveSender: sender, Media: media}
	deps.RhinAPIPicker = NewRhinAPIPicker(deps)
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/info/earthquake" {
			return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[`+
				`{"title":"Gempa Satu","fields":{"magnitude":"5.1","kedalaman":"10 km","tanggal":"19 Des 2026","jam":"10:00 WIB"}},`+
				`{"title":"Gempa Dua","fields":{"magnitude":"4.2","kedalaman":"12 km","tanggal":"19 Des 2026","jam":"11:00 WIB"}}`+
				`]}}`), nil
		}
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[{"title":"Cerah","fields":{"weather_desc":"Cerah","temperature_c":"30"}}]}}`), nil
	}))
	router := infoTestRouter(t, deps)
	reply := &pickerTestMessenger{}
	if err := infoTestCall(t, context.Background(), router, "gempa", nil, reply, false); err != nil {
		t.Fatalf("gempa: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("gempa interactive sends = %d, want 1", len(sender.sent))
	}
	cards := sender.sent[0].msg.GetInteractiveMessage().GetCarouselMessage().GetCards()
	if len(cards) != 2 {
		t.Fatalf("gempa cards = %d, want 2", len(cards))
	}
	if cards[0].GetHeader().GetImageMessage() == nil {
		t.Error("gempa card missing generated header image")
	}
	if !strings.Contains(cards[0].GetBody().GetText(), "*Magnitudo*: 5,1") {
		t.Errorf("gempa card body = %q", cards[0].GetBody().GetText())
	}
	if err := infoTestCall(t, context.Background(), router, "cuaca", []string{"--adm4", "31.71"}, reply, false); err != nil {
		t.Fatalf("cuaca: %v", err)
	}
	if len(sender.sent) != 2 {
		t.Fatalf("cuaca interactive sends = %d, want 2 total", len(sender.sent))
	}
	weatherCards := sender.sent[1].msg.GetInteractiveMessage().GetCarouselMessage().GetCards()
	if len(weatherCards) != 2 {
		t.Fatalf("weather cards = %d, want 2", len(weatherCards))
	}
	for i, card := range weatherCards {
		if card.GetHeader().GetImageMessage() == nil {
			t.Errorf("weather card %d missing generated header image", i)
		}
	}
	if !strings.Contains(weatherCards[0].GetBody().GetText(), "Cerah") || !strings.Contains(weatherCards[1].GetBody().GetText(), "30°C") {
		t.Fatalf("weather bodies = %q / %q", weatherCards[0].GetBody().GetText(), weatherCards[1].GetBody().GetText())
	}
}
