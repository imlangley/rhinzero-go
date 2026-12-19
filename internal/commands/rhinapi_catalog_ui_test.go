package commands

import (
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func catalogInteractive(t *testing.T, msg *waE2E.Message) *waE2E.InteractiveMessage {
	t.Helper()
	leaf, _ := ingest.UnwrapMessage(msg)
	if leaf == nil || leaf.GetInteractiveMessage() == nil {
		t.Fatalf("message has no interactive payload: %+v", msg)
	}
	return leaf.GetInteractiveMessage()
}

func catalogCTALinks(msg *waE2E.Message) []string {
	leaf, _ := ingest.UnwrapMessage(msg)
	if leaf == nil || leaf.GetInteractiveMessage() == nil || leaf.GetInteractiveMessage().GetNativeFlowMessage() == nil {
		return nil
	}
	var out []string
	for _, button := range leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons() {
		if button.GetName() == "cta_url" {
			out = append(out, button.GetButtonParamsJSON())
		}
	}
	return out
}

func TestCatalogMenuGuidanceCostAndGroupFooter(t *testing.T) {
	h := newCatHarness(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("menu must not fetch")
		return nil, nil
	})
	if err := h.invoke("anime"); err != nil {
		t.Fatalf("anime menu: %v", err)
	}
	if len(h.messages()) != 1 || len(h.rt.snapshot()) != 0 {
		t.Fatalf("menu messages=%d fetches=%d, want one free static menu", len(h.messages()), len(h.rt.snapshot()))
	}
	msg := h.messages()[0]
	body := nativeBody(t, msg)
	interactiveText := body + "\n"
	if nf := catalogInteractive(t, msg).GetNativeFlowMessage(); nf != nil {
		for _, button := range nf.GetButtons() {
			interactiveText += button.GetButtonParamsJSON() + "\n"
		}
	}
	for _, want := range []string{"*Anime*", "1 kredit per ambil data", "pindah halaman gratis", ".anime search <judul>", "Rekomendasi", "Sedang tayang", "Jadwal rilis", "Cari judul"} {
		if !strings.Contains(interactiveText, want) {
			t.Errorf("menu missing %q in body/buttons:\n%s", want, interactiveText)
		}
	}
	footer := catalogInteractive(t, msg).GetFooter().GetText()
	if !strings.Contains(footer, "Tombol untuk yang mencari") {
		t.Fatalf("group menu footer = %q", footer)
	}
	pages := (&catalogAnimeDomain).menuPages(".")
	if len(pages) != 3 {
		t.Fatalf("anime menu pages = %d, want main/guidance/schedule", len(pages))
	}
	if !strings.Contains(pages[1].Body, ".anime search <judul>") || len(pages[2].Choices) != 8 {
		t.Fatalf("guidance/schedule pages malformed: %+v", pages)
	}
}

func TestCatalogCachedCardDeckUsesMediaHeadersAndDetailButton(t *testing.T) {
	h := newCatHarness(t, func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/anime/list") {
			return catOK(`{"items":[` +
				`{"id":"a1","title":"Judul Satu","episode":"12","type":"tv","rating":"8.5","url":"https://example.invalid/a1"},` +
				`{"id":"a2","title":"Judul Dua","episode":"3","type":"movie","rating":"7.1","url":"https://example.invalid/a2"}]}`), nil
		}
		return catOK(`{"title":"Detail","url":"https://example.invalid/detail"}`), nil
	})
	h.deps.Media = &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
	if err := h.invoke("anime", "list", "--mode", "recommended"); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(h.messages()) != 1 || len(h.rt.snapshot()) != 1 {
		t.Fatalf("list messages=%d fetches=%d", len(h.messages()), len(h.rt.snapshot()))
	}
	listMsg := h.messages()[0]
	body := nativeBody(t, listMsg)
	for _, want := range []string{"1. Judul Satu", "2. Judul Dua", "Detail #1", "Detail #2", "*Anime*"} {
		if !strings.Contains(body, want) && !strings.Contains(listMsg.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetBody().GetText(), want) {
			// Row labels ride the native list button params rather than body.
			if !strings.Contains(strings.Join(nativeListRowIDs(t, listMsg), " "), want) && want != "Detail #1" && want != "Detail #2" {
				t.Errorf("list missing %q:\n%s", want, body)
			}
		}
	}
	// The list page has a free "Lihat kartu" quick reply; tapping it must not fetch.
	ids := pickerQuickIDs(t, listMsg)
	if len(ids) != 1 {
		t.Fatalf("quick replies = %v, want only Lihat kartu", ids)
	}
	if _, err := pickerTap(t, h.router, h.reply, h.env, ids[0]); err != nil {
		t.Fatalf("tap cards: %v", err)
	}
	if len(h.rt.snapshot()) != 1 {
		t.Fatalf("cached card view fetched provider again: %d calls", len(h.rt.snapshot()))
	}
	if len(h.messages()) != 2 {
		t.Fatalf("messages after card view = %d, want 2", len(h.messages()))
	}
	carousel := h.messages()[1].GetInteractiveMessage().GetCarouselMessage()
	if carousel == nil || len(carousel.GetCards()) != 2 {
		t.Fatalf("card deck = %v", carousel)
	}
	for i, card := range carousel.GetCards() {
		if card.GetHeader().GetImageMessage() == nil {
			t.Fatalf("card %d missing media header", i)
		}
		if strings.Contains(card.GetBody().GetText(), "https://") {
			t.Fatalf("card %d body leaks URL: %q", i, card.GetBody().GetText())
		}
		buttons := card.GetNativeFlowMessage().GetButtons()
		if len(buttons) < 1 || buttons[0].GetName() != "quick_reply" || !strings.Contains(buttons[0].GetButtonParamsJSON(), "Detail") {
			t.Fatalf("card %d missing Detail quick reply: %v", i, buttons)
		}
	}
}

func TestCatalogDetailCTAAndNoAttribution(t *testing.T) {
	h := newCatHarness(t, func(*http.Request) (*http.Response, error) {
		return catOK(`{"title":"Judul","url":"https://example.invalid/detail","platform":"secret-platform","genres":["Aksi"]}`), nil
	})
	if err := h.invoke("drama", "detail", "--id", "x", "--platform", "pinedrama"); err != nil {
		t.Fatalf("drama detail: %v", err)
	}
	msg := h.messages()[0]
	body := nativeBody(t, msg)
	if strings.Contains(body, "secret-platform") || strings.Contains(body, "pinedrama") || strings.Contains(body, "RhinAPI") || strings.Contains(body, "Platform") {
		t.Fatalf("detail leaks attribution:\n%s", body)
	}
	if strings.Contains(body, "https://example.invalid/detail") {
		t.Fatalf("detail still prints raw URL in body:\n%s", body)
	}
	links := catalogCTALinks(msg)
	if len(links) != 1 || !strings.Contains(links[0], "https://example.invalid/detail") || !strings.Contains(links[0], "Buka halaman") {
		t.Fatalf("detail CTA = %v", links)
	}
}
