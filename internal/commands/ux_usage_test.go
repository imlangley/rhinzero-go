package commands

import (
	"strings"
	"testing"
)

// TestUsageTextWrapsExamplesInInlineCommand proves every usage example is
// rendered with the shared uiCommand markup, so a command span stays
// copy-pasteable even when the invoking prefix is not ".".
func TestUsageTextWrapsExamplesInInlineCommand(t *testing.T) {
	got := usageText("atur mode akses bot",
		[]string{"!set public on", "!set public off"},
		[]string{"on", "off"})

	for _, want := range []string{
		"Atur mode akses bot",
		"\n\n*Cara Pakai*\n",
		"- `!set public on`\n",
		"- `!set public off`\n",
		"\n*Alternatif*: `on`, `off`",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("usageText missing %q in:\n%s", want, got)
		}
	}
	if strings.HasSuffix(got, "\n") {
		t.Fatalf("usageText must not end with a newline: %q", got)
	}
}
