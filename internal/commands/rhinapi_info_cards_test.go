package commands

import (
	"context"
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
	deps := &Deps{InteractiveSender: sender}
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
	if got := newsCards[0].GetHeader().GetTitle(); got != "Judul Satu" {
		t.Errorf("news card title = %q", got)
	}
	if body := newsCards[0].GetBody().GetText(); !strings.Contains(body, "19 Desember 2026 · Artikel") || !strings.Contains(body, "Ringkasan satu.") {
		t.Errorf("news card body = %q", body)
	} else if strings.Contains(body, "https://") {
		t.Errorf("news card body leaks URL: %q", body)
	}
	buttons := infoCarouselCardButtons(t, newsCards[0])
	if len(buttons) != 1 || buttons[0].GetName() != "cta_url" ||
		!strings.Contains(buttons[0].GetButtonParamsJSON(), `"display_text":"Baca berita"`) ||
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
	if body := radioCards[0].GetBody().GetText(); strings.Contains(body, "https://") || !strings.Contains(body, "Codec AAC") {
		t.Errorf("radio card body = %q", body)
	}
	streamButtons := infoCarouselCardButtons(t, radioCards[0])
	if len(streamButtons) != 1 || !strings.Contains(streamButtons[0].GetButtonParamsJSON(), `https://radio.example/one`) ||
		!strings.Contains(streamButtons[0].GetButtonParamsJSON(), `"display_text":"Putar radio"`) {
		t.Errorf("radio stream CTA = %v", streamButtons)
	}
	homeButtons := infoCarouselCardButtons(t, radioCards[1])
	if len(homeButtons) != 1 || !strings.Contains(homeButtons[0].GetButtonParamsJSON(), `https://radio.example/two`) ||
		!strings.Contains(homeButtons[0].GetButtonParamsJSON(), `"display_text":"Buka situs"`) {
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

func TestRhinAPIInfoCardsPreferPickerFallbackForOverflowAndMissingSender(t *testing.T) {
	if _, _, cards, ok := infoNewsCarouselCards(rhinapiInfoData{}); ok || len(cards) != 0 {
		t.Fatal("empty news data must not build cards")
	}
	items := make([]rhinapiInfoItem, 11)
	for i := range items {
		items[i] = rhinapiInfoItem{Title: "Judul", URL: "https://example.com/news"}
	}
	if _, _, cards, ok := infoNewsCarouselCards(rhinapiInfoData{Items: items}); ok || len(cards) != 0 {
		t.Fatal("more than 10 news items must keep picker pagination")
	}
	title, intro, cards, ok := infoNewsCarouselCards(rhinapiInfoData{Items: items[:1]})
	if !ok || title != "Berita" || len(cards) != 1 || len(intro) == 0 {
		t.Fatalf("one news item cards = %q %q %d ok=%v", title, intro, len(cards), ok)
	}
	if cards[0].CTAURL != "https://example.com/news" {
		t.Fatalf("one news item CTA = %q", cards[0].CTAURL)
	}
}

func TestRhinAPIInfoGenericSectionsBuildCards(t *testing.T) {
	sender := &pickerTestSender{}
	deps := &Deps{InteractiveSender: sender}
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
	if got := cards[0].GetHeader().GetTitle(); got != "Gempa Satu" {
		t.Errorf("gempa card title = %q", got)
	}
	if !strings.Contains(cards[0].GetBody().GetText(), "Magnitudo: 5.1") {
		t.Errorf("gempa card body = %q", cards[0].GetBody().GetText())
	}
	if err := infoTestCall(t, context.Background(), router, "cuaca", []string{"--adm4", "31.71"}, reply, false); err != nil {
		t.Fatalf("cuaca: %v", err)
	}
	if len(sender.sent) != 2 {
		t.Fatalf("cuaca interactive sends = %d, want 2 total", len(sender.sent))
	}
	weatherCards := sender.sent[1].msg.GetInteractiveMessage().GetCarouselMessage().GetCards()
	if len(weatherCards) != 2 || weatherCards[0].GetHeader().GetTitle() != "Lokasi" || weatherCards[1].GetHeader().GetTitle() != "Prakiraan" {
		t.Fatalf("weather cards = %d titles=%q/%q", len(weatherCards), weatherCards[0].GetHeader().GetTitle(), weatherCards[1].GetHeader().GetTitle())
	}
}
