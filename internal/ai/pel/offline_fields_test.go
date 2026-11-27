package pel

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// TestOfflinePromptFieldsReachComposer proves the two new TurnRequest fields
// reach the offline persona placeholders without mutating the shared engine
// prompt, and that the offline direct path stays tool-free.
func TestOfflinePromptFieldsReachComposer(t *testing.T) {
	p := &recordingProvider{reply: "oke"}
	db := testDB(t)
	engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	engine.Prompt = composer.ComposeInput{Cache: testCache(t)}
	if _, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID:       "62811@s.whatsapp.net",
		SenderJID:     "62811@s.whatsapp.net",
		Text:          "halo",
		Offline:       true,
		OfflineReason: "maintenance",
		OfflineSince:  "25/11/2026 12:30:00",
		ToolContext:   ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"},
	}); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(p.reqs))
	}
	if len(p.reqs[0].Tools) != 0 {
		t.Fatalf("offline request offered %d tools, want none", len(p.reqs[0].Tools))
	}
	sys := p.firstSystem()
	for _, want := range []string{`"maintenance"`, "25/11/2026 12:30:00"} {
		if !strings.Contains(sys, want) {
			t.Errorf("offline system prompt missing %q:\n%s", want, sys)
		}
	}
	if engine.Prompt.OfflineReason != "" || engine.Prompt.OfflineSince != "" {
		t.Fatalf("shared engine prompt mutated: %+v", engine.Prompt)
	}
}
