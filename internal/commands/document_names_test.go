// document_names_test.go — proves the docask system prompt resolves the LIVE
// operator names (v1 promptBuilder.js:353-355) through the same engine seam
// the chat paths use, so a config reload reaches document answers too.
//
// The DirectDefault path renders names via the identity fallback (persona
// files carry no {{botFullName}} token), which is exactly the observable seam:
// docask must call PromptWithLiveNames(), not the boot-captured base Prompt.
package commands

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/config"
)

func TestDocAskComposeUsesLiveNames(t *testing.T) {
	h := newDocHarness(t, samplePDF)
	provider := &fakeAIProvider{reply: "ringkasannya: alpha."}
	h.provider = provider

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{BotName: "BootBot"}); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	mgr := config.NewManager(cfgPath, loaded)

	// Nil Cache forces the identity fallback, which renders the operator names
	// — the only DirectDefault text that carries them.
	engine := &pel.Engine{
		Provider:  provider,
		Prompt:    composer.ComposeInput{BotFullName: "BootBot"},
		ConfigMgr: mgr,
	}
	h.deps.AI = engine

	withExtractor(t, docExtractor(
		func() ([]byte, []byte, error) { return []byte("isi dokumen"), nil, nil },
		func() ([]byte, []byte, error) { return []byte("Pages: 1\n"), nil, nil }))

	// Reload AFTER wiring: the docask prompt must pick up the new name live.
	if err := mgr.Update(func(fc *config.FileConfig) error {
		fc.BotName = "DocLiveName"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.run(t, "docask", "1-1|ringkas dong"); err != nil {
		t.Fatalf("docask: %v", err)
	}
	if provider.called != 1 {
		t.Fatalf("provider called %d times, want 1", provider.called)
	}
	sys := provider.req.Messages[0].Text
	if !strings.Contains(sys, "DocLiveName") {
		t.Errorf("docask system prompt missing live name:\n%s", sys)
	}
	if strings.Contains(sys, "BootBot") {
		t.Errorf("docask system prompt used the stale boot name:\n%s", sys)
	}
	// Shared base prompt must be untouched (value copy in composeDocAsk).
	if engine.Prompt.BotFullName == "DocLiveName" {
		t.Errorf("composeDocAsk mutated the shared base prompt: %+v", engine.Prompt)
	}
}
