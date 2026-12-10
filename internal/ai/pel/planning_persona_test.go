package pel

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// TestPlanningTurnCarriesCanonicalPersona captures the REAL planning request
// for a no-tool reply and proves the composed system prompt carries the
// canonical SOUL.md Core contract, all four contrast samples and the offered
// tool list. The prompt is not one of the few-shot examples. A fake provider
// only proves what reached the request — not that a live model obeys it.
func TestPlanningTurnCarriesCanonicalPersona(t *testing.T) {
	const chat = "62877@s.whatsapp.net"
	var planning ai.ChatRequest
	calls := 0
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if calls == 1 {
			planning = req
		}
		return ai.ChatResponse{Text: "matahari tetap kerja, cuma lu yang libur"}, nil
	})
	catalog := tools.NewCatalog([]ai.Tool{&toolAvailabilityProbe{}}, tools.CatalogOptions{})
	engine := testEngine(t, p, catalog, testDB(t))

	result, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: chat, SenderJID: chat, Text: "kalau matahari libur siapa yang nyalain pagi",
		ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if calls != 1 {
		t.Fatalf("provider calls = %d, want 1 (a text planning reply needs no synthesis)", calls)
	}
	if !strings.Contains(result.Text, "matahari") {
		t.Fatalf("reply = %q", result.Text)
	}
	if len(planning.Tools) == 0 {
		t.Fatal("planning request offered no tools")
	}
	sys := planning.Messages[0].Text
	for _, want := range []string{
		"[AVAILABLE TOOL CAPABILITIES]",
		"- test_availability_probe:",
		"Identity (canonical fictional identity",
		"Operational constraints (canonical)",
		"canonical SOUL core",
		"Social intent first", "playful premise", "real danger",
		"sarcasm, irony, roasting, hyperbole", "CAPS", "no quotas",
		"Never expose internals", "did not confirm", "verdict on them", "halu",
		"Voice samples",
		"bulan bisa dicicil ga sih",
		"serius, bulan itu satelit alami kan?",
		"lu yang bilang ambil aja, jangan mundur sekarang",
		"iya, tadi gua malah nyepelein. cerita lu beneran, gua dengerin",
	} {
		if !strings.Contains(sys, want) {
			t.Errorf("planning system prompt missing %q", want)
		}
	}
	if n := strings.Count(sys, "lu gila"); n != 2 {
		t.Errorf("planning system prompt carries %d identical-word samples, want 2", n)
	}
}
