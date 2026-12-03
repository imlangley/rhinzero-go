// local_bench_test.go — local interactive proto-builder benchmarks. Every
// builder produces a real in-memory WhatsApp message; nothing is uploaded or
// sent. This covers the list/button/rich-HTML/carousel wire constructors.
package interactive

import (
	"strings"
	"testing"
)

func BenchmarkLocalInteractiveBuildNativeFlowMenu(b *testing.B) {
	sections := localBenchSections()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		msg, err := BuildNativeFlowMenu("Rhinzu", "Pilih menu", "footer", sections)
		if err != nil || msg.GetInteractiveMessage().GetNativeFlowMessage() == nil {
			b.Fatalf("BuildNativeFlowMenu = %+v, %v", msg, err)
		}
	}
}

func BenchmarkLocalInteractiveBuildNativeFlowQuickReplies(b *testing.B) {
	buttons := localBenchQuickReplies()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		msg, err := BuildNativeFlowQuickReplies("Rhinzu", "Aksi", "", buttons)
		if err != nil || len(msg.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()) != len(buttons) {
			b.Fatalf("BuildNativeFlowQuickReplies = %+v, %v", msg, err)
		}
	}
}

func BenchmarkLocalInteractiveBuildListMessage(b *testing.B) {
	sections := localBenchSections()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		msg, err := BuildListMessage("Rhinzu", "Pilih", "Buka", "footer", sections, "Menu")
		if err != nil || msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage() == nil {
			b.Fatalf("BuildListMessage = %+v, %v", msg, err)
		}
	}
}

func BenchmarkLocalInteractiveBuildListMessageWithActions(b *testing.B) {
	sections := localBenchSections()
	quick := localBenchQuickReplies()
	ctas := []CTA{{Text: "Source", URL: "https://example.com/source"}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		msg, err := BuildListMessageWithActions("Rhinzu", "Pilih", "Buka", "", sections, quick, ctas, "Menu")
		if err != nil {
			b.Fatalf("BuildListMessageWithActions: %v", err)
		}
		buttons := msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetNativeFlowMessage().GetButtons()
		if len(buttons) <= 1 {
			b.Fatalf("actions missing (buttons=%d)", len(buttons))
		}
	}
}

func BenchmarkLocalInteractiveBuildRichHTML(b *testing.B) {
	markup := "<!DOCTYPE html><html><body><p>local benchmark</p></body></html>"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		msg, err := BuildRichHTML(markup, "Rhinzu", "local benchmark")
		if err != nil {
			b.Fatalf("BuildRichHTML: %v", err)
		}
		rrm := msg.GetBotForwardedMessage().GetMessage().GetRichResponseMessage()
		if rrm == nil || len(rrm.GetUnifiedResponse().GetData()) == 0 ||
			!strings.Contains(string(rrm.GetUnifiedResponse().GetData()), "local benchmark") {
			b.Fatalf("rich HTML payload missing: %+v", rrm)
		}
	}
}

func BenchmarkLocalInteractiveBuildCarousel(b *testing.B) {
	cards := []CarouselCard{
		{Title: "Satu", Body: "kartu satu", Footer: "footer", Buttons: localBenchQuickReplies()[:1], CTAURL: "https://example.com/1", CTALabel: "Source"},
		{Title: "Dua", Body: "kartu dua", CTAURL: "https://example.com/2", CTALabel: "Source"},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		msg, err := BuildCarousel("Rhinzu", "Galeri", "", cards)
		if err != nil {
			b.Fatalf("BuildCarousel: %v", err)
		}
		got := msg.GetInteractiveMessage().GetCarouselMessage().GetCards()
		if len(got) != len(cards) {
			b.Fatalf("carousel cards = %d, want %d", len(got), len(cards))
		}
	}
}

func localBenchSections() []ListSection {
	return []ListSection{
		{Title: "Umum", HighlightLabel: "2", Rows: []ListRow{{Title: "Menu", RowID: "menu"}, {Title: "Ping", RowID: "ping"}}},
		{Title: "Media", Rows: []ListRow{{Title: "Sticker", RowID: "sticker"}, {Title: "Download", RowID: "download"}}},
	}
}

func localBenchQuickReplies() []QuickReply {
	return []QuickReply{{Title: "Menu", ID: "menu"}, {Title: "Ping", ID: "ping"}}
}
