package composer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// rawHeadingBody is an independent read of a markdown section (heading to the
// next "## " heading, blank lines collapsed). It lets tests prove the cache
// returns the authored section untruncated instead of trusting the same helper.
func rawHeadingBody(doc, heading string) string {
	start := strings.Index(doc, heading)
	if start == -1 {
		return ""
	}
	body := doc[start+len(heading):]
	if idx := strings.Index(body, "\n## "); idx != -1 {
		body = body[:idx]
	}
	return strings.TrimSpace(strings.Join(nonEmptyTrimmedLines(body), "\n"))
}

// The AGENTS.md operating core is the bounded Runtime Constraints section.
func TestRealOperatingCoreComplete(t *testing.T) {
	c := newTestCache(t)
	raw := c.Section(fileAgents)
	if strings.TrimSpace(raw) == "" {
		t.Fatal("persona/AGENTS.md is missing or empty")
	}
	want := rawHeadingBody(raw, operatingCoreHeading)
	if want == "" {
		t.Fatalf("persona/AGENTS.md has no %q section", operatingCoreHeading)
	}
	if len(want) > operatingCoreBytes {
		t.Fatalf("authored operating core is %d bytes, over the %d safety cap", len(want), operatingCoreBytes)
	}
	if got := c.OperatingCore(); got != want {
		t.Fatalf("OperatingCore mismatch: got %d bytes, want %d", len(got), len(want))
	}
}

func TestCompactVoiceSamplesReloadWithSoul(t *testing.T) {
	dir := t.TempDir()
	c, err := NewPersonaCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.root.Close() })
	for _, line := range []string{"first", "second longer example"} {
		body := "# SOUL\n\ncontoh suara:\nuser: " + line + "\nrhin: reply"
		if err := os.WriteFile(filepath.Join(dir, fileSoul), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := c.VoiceSamples(); !strings.Contains(got, line) || got != extractVoiceSamplesSection(body) {
			t.Fatalf("stale or altered compact samples: %q", got)
		}
	}
}

// The shared bounded extractor stops at the next heading and never cuts a rune.
func TestExtractMarkdownSectionBoundsAndUTF8(t *testing.T) {
	doc := "# AGENTS\n\n" + operatingCoreHeading + "\n- one\n- two\n\n## Next\n- not ops\n"
	if got := extractMarkdownSection(doc, operatingCoreHeading, operatingCoreBytes); got != "- one\n- two" {
		t.Errorf("operating core = %q, want collapsed section", got)
	}

	wide := "# SOUL\n\n" + CoreHeading + "\n" + strings.Repeat("€", 1000) + "\n## Next\nx"
	got := extractMarkdownSection(wide, CoreHeading, 2600)
	if len(got) > 2600 {
		t.Errorf("section exceeds cap: %d > 2600", len(got))
	}
	if !utf8.ValidString(got) {
		t.Error("section truncated mid-rune")
	}
}

// SOUL.md is short on purpose: planning must carry its background, Core and
// every sample whole, on all four paths, with no em dash to imitate.
func TestRealSoulReachesPromptsWhole(t *testing.T) {
	c := newTestCache(t)
	soul := c.Section(fileSoul)
	core, samples := rawHeadingBody(soul, CoreHeading), c.VoiceSamples()
	if core == "" || c.Core() != core {
		t.Fatalf("Core cut: %d of %d bytes", len(c.Core()), len(core))
	}
	if samples == "" || !strings.HasSuffix(soul, samples) {
		t.Fatalf("samples cut at %d bytes", len(samples))
	}
	if strings.ContainsAny(soul, "\u2014\u2013") {
		t.Error("SOUL.md shows the dash it bans")
	}
	plan := systemText(t, mustCompose(t, ComposeInput{Path: ai.PathToolPlanning, Cache: c}))
	for _, want := range []string{core, samples, c.SelfLore(), "truthfully that you are an AI"} {
		if want == "" || !strings.Contains(plan, want) {
			t.Errorf("planning prompt lost %.60q", want)
		}
	}
}
