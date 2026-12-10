package pel

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// This proves the real engine puts the clarified contract and the earlier name
// introduction into the next request. A fake provider cannot show whether the
// live model follows it; no provider call is made here.
func TestPersonaMicroRefinementEngineContext(t *testing.T) {
	const chat = "persona-micro@s.whatsapp.net"
	var requests []ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		requests = append(requests, req)
		return ai.ChatResponse{Text: "synthetic reply"}, nil
	})
	e := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), testDB(t))
	turns := []string{
		"gue Raka. panggil gue Raka ya.",
		"kalau chat ini selesai, lu masih ingat nama gue besok?",
	}
	for _, text := range turns {
		if _, err := e.RunTurn(context.Background(), TurnRequest{
			ChatJID: chat, SenderJID: chat, Text: text, ForceDirect: true,
			ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	system := requests[1].Messages[0].Text
	for _, want := range []string{
		"When they invite a joke, roast or rant, let it land",
		"do not append unrequested tips",
		"volunteer storage/memory limits",
		"Introducing a name or simple preference needs no storage disclaimer",
		"without promising permanence",
	} {
		if !strings.Contains(system, want) {
			t.Errorf("second-turn system prompt missing %q", want)
		}
	}
	var history strings.Builder
	for _, message := range requests[1].Messages[1:] {
		history.WriteString(message.Text)
		history.WriteByte('\n')
	}
	for _, want := range []string{"gue Raka", "panggil gue Raka"} {
		if !strings.Contains(history.String(), want) {
			t.Errorf("second-turn history missing earlier introduction %q", want)
		}
	}
}
