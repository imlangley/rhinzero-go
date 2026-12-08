package composer

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// TestToolCapabilitiesBlockOmitsProviderDescriptions locks the split between the
// planning system text and the provider tool schemas: the
// [AVAILABLE TOOL CAPABILITIES] block names every offered tool, but the full
// description (and parameters) travel once, in the wire function definition
// (provider client.go builds Name/Description/Parameters per tool). Synthetic,
// unique descriptions mean a match inside the block can only come from this
// block repeating the schema, never from persona text.
func TestToolCapabilitiesBlockOmitsProviderDescriptions(t *testing.T) {
	specs := []ai.ToolSpec{
		{
			Name:        "synth_alpha_probe",
			Description: "synthetic alpha description 8f3c1d",
			Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
		},
		{
			Name:        "synth_beta_probe",
			Description: "synthetic beta description 2a7e94",
			Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
		},
		{
			Name:        "synth_gamma_probe",
			Description: "synthetic gamma description 6b0d55",
			Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
		},
	}

	msgs, err := Compose(ComposeInput{Path: ai.PathToolPlanning, Tools: specs})
	if err != nil {
		t.Fatalf("Compose planning: %v", err)
	}
	block := availableToolCapabilitiesBlock(t, systemText(t, msgs))
	t.Logf("capability block: %d bytes, %d runes", len(block), utf8.RuneCountInString(block))

	for _, spec := range specs {
		if !strings.Contains(block, "- "+spec.Name) {
			t.Errorf("capability block dropped offered tool %q:\n%s", spec.Name, block)
		}
		if strings.Contains(block, spec.Description) {
			t.Errorf("capability block repeats provider description %q; it already travels in the tool schema:\n%s", spec.Description, block)
		}
	}
}

// availableToolCapabilitiesBlock returns the [AVAILABLE TOOL CAPABILITIES]
// section of an assembled system prompt. The marker includes the trailing
// newline so it selects the standalone heading, not the inline
// "tools listed in [AVAILABLE TOOL CAPABILITIES]. ..." prose in
// buildFilteredWebInstruction (honesty.go), which precedes it on this path.
// Turn blocks are joined with a blank line and the block itself uses single
// newlines, so the section ends at the next blank line.
func availableToolCapabilitiesBlock(t *testing.T, sys string) string {
	t.Helper()
	const marker = "[AVAILABLE TOOL CAPABILITIES]\n"
	i := strings.Index(sys, marker)
	if i < 0 {
		t.Fatalf("planning prompt missing %q:\n%s", marker, sys)
	}
	block := sys[i:]
	if j := strings.Index(block, "\n\n"); j >= 0 {
		block = block[:j]
	}
	return block
}
