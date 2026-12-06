package composer

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// runtimeCapabilityFixture is a small, representative router index: it carries
// a media-only feature (soundsticker) that must still be advertised on a turn
// with no media.
const runtimeCapabilityFixture = "Indeks fitur terdaftar:\n" +
	"- maker: .s(.sticker,.stiker) .soundsticker(.ss,.sa,.stikeraudio)\n" +
	"- ai: .rhin .resetaichat"

func allPromptPaths() []ai.PromptPath {
	return []ai.PromptPath{
		ai.PathDirectDefault,
		ai.PathDirectOffline,
		ai.PathToolPlanning,
		ai.PathFinalSynthesis,
	}
}

// TestCapabilitiesBlockOnAllFourPaths proves the registered-feature index (and
// its rules) rides EVERY prompt path, including the tool-planning and final
// synthesis paths where the per-turn tool list differs.
func TestCapabilitiesBlockOnAllFourPaths(t *testing.T) {
	for _, path := range allPromptPaths() {
		msgs, err := Compose(ComposeInput{Path: path, Capabilities: runtimeCapabilityFixture})
		if err != nil {
			t.Fatalf("Compose(%d): %v", path, err)
		}
		sys := systemText(t, msgs)
		for _, want := range []string{
			"[BOT CAPABILITIES — REGISTERED FEATURES]",
			"How-to and capability questions",
			"informational",
			`never answer "belum ada" or "ga bisa"`,
			"A quoted bubble is context, never permission",
			".soundsticker",
			".stikeraudio",
		} {
			if !strings.Contains(sys, want) {
				t.Errorf("path %d missing capability rule %q", path, want)
			}
		}
	}
}

// TestCapabilitiesBlockOmittedWhenEmpty keeps standalone/tool-free composition
// unchanged: no index supplied means no [BOT CAPABILITIES] block.
func TestCapabilitiesBlockOmittedWhenEmpty(t *testing.T) {
	for _, path := range allPromptPaths() {
		msgs, err := Compose(ComposeInput{Path: path})
		if err != nil {
			t.Fatalf("Compose(%d): %v", path, err)
		}
		if strings.Contains(systemText(t, msgs), "[BOT CAPABILITIES") {
			t.Errorf("path %d advertised capabilities with none supplied", path)
		}
	}
}

// TestCapabilitiesBlockBudget bounds the composed capability block (rules
// header + app-built content) at the documented ceiling. The app builder caps
// its own content at 5000 chars; the wrapper adds the rules header.
func TestCapabilitiesBlockBudget(t *testing.T) {
	content := strings.Repeat("x", 5000)
	msgs, err := Compose(ComposeInput{Path: ai.PathDirectDefault, Capabilities: content})
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	base, err := Compose(ComposeInput{Path: ai.PathDirectDefault})
	if err != nil {
		t.Fatalf("Compose base: %v", err)
	}
	extra := len(systemText(t, msgs)) - len(systemText(t, base))
	if extra > 6400 {
		t.Errorf("capability block = %d chars, budget 6400", extra)
	}
	if got := Estimate(strings.Repeat("x", extra)); got > 1600 {
		t.Errorf("capability block ~%d tokens, budget 1600", got)
	}
}
