package pel

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// The real history/store path is exercised; a fake provider cannot establish
// whether a live summarizer retains the social meaning of an exchange.
func TestCharacterContinuitySummaryIsolation(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	const chatA, chatB = "fiction-a@lid", "fiction-b@lid"
	const privateSummary = "PRIVATE_A_SUMMARY_CANARY"
	const userPreference = "PRIVATE_A_PREFERENCE_CANARY"
	if err := db.ReplaceCompactedHistory(ctx, chatA, privateSummary, []store.AIMessage{
		{SenderJID: chatA, Role: "user", Content: userPreference},
	}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		var content strings.Builder
		for _, m := range req.Messages {
			content.WriteString(m.Text)
		}
		text := content.String()
		if calls == 1 {
			if !strings.Contains(text, privateSummary) || !strings.Contains(text, userPreference) {
				t.Fatal("same-chat history or summary was lost")
			}
		} else if strings.Contains(text, privateSummary) || strings.Contains(text, userPreference) {
			t.Fatal("another chat's history or summary entered the request")
		}
		return ai.ChatResponse{Text: "synthetic reply"}, nil
	})
	e := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	for _, chat := range []string{chatA, chatB} {
		if _, err := e.RunTurn(ctx, TurnRequest{
			ChatJID: chat, SenderJID: chat, Text: "lanjut obrolan", ForceDirect: true,
			ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("provider calls = %d, want 2", calls)
	}
	if summary, _, err := db.GetAIChatState(ctx, chatA); err != nil || summary != privateSummary {
		t.Fatalf("chat A state changed: summary=%q err=%v", summary, err)
	}
}

func TestCharacterContinuityCompactionKeepsProvenance(t *testing.T) {
	ctx := context.Background()
	rows := []store.AIMessage{
		{SenderJID: "a@lid", Role: "user", Content: "cerita bercanda: gua beli matahari"},
		{SenderJID: "b@lid", Role: "user", Content: "bukan beneran, itu running joke kita"},
		{Role: "assistant", Content: "adegan fiksi: gua buka toko awan"},
	}
	var captured ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		captured = req
		return ai.ChatResponse{Text: "synthetic summary"}, nil
	})
	e := testEngine(t, p, nil, testDB(t))
	old := make([]ai.Message, len(rows))
	for i, row := range rows {
		old[i] = ai.Message{Role: normalizeStoredRole(row.Role), Text: row.Content}
	}
	_, _, err := e.summarizeHistory(ctx, TurnRequest{ToolContext: ai.ToolContext{IsGroup: true}}, "", rows, old)
	if err != nil {
		t.Fatal(err)
	}
	if len(captured.Messages) != 2 || captured.Messages[0].Text != historySummaryInstruction {
		t.Fatal("canonical continuity instruction did not reach the summarizer")
	}
	for _, want := range []string{`speaker "a@lid"`, `speaker "b@lid"`, "running joke kita", "adegan fiksi"} {
		if !strings.Contains(captured.Messages[1].Text, want) {
			t.Errorf("summarizer input lost attribution/content %q", want)
		}
	}
	if captured.MaxTokens != 1200 || captured.MaxAttempts != 2 {
		t.Fatal("continuity refinement changed the existing summarizer budget")
	}
}
