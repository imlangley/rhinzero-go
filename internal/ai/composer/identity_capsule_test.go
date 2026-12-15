package composer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// firstNonEmptyLine returns the first trimmed non-empty line, used as a stable
// anchor that survives both raw and collapsed rendering.
func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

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

// The authored IDENTITY.md capsule must reach the planner complete: the same
// collapsed heading section, inside the safety cap, valid UTF-8.
func TestRealIdentityCapsuleComplete(t *testing.T) {
	c := newTestCache(t)
	raw := c.Section(fileIdentity)
	if strings.TrimSpace(raw) == "" {
		t.Fatal("persona/IDENTITY.md is missing or empty")
	}
	want := rawHeadingBody(raw, identityCapsuleHeading)
	if want == "" {
		t.Fatalf("persona/IDENTITY.md has no %q section", identityCapsuleHeading)
	}
	if len(want) > identityCapsuleBytes {
		t.Fatalf("authored capsule is %d bytes, over the %d safety cap", len(want), identityCapsuleBytes)
	}
	got := c.IdentityCapsule()
	if got != want {
		t.Fatalf("IdentityCapsule mismatch: got %d bytes, want %d (truncated or wrong section)", len(got), len(want))
	}
	if !utf8.ValidString(got) {
		t.Fatal("identity capsule is not valid UTF-8")
	}
	for _, token := range placeholderRe.FindAllString(got, -1) {
		if token != "{{botFullName}}" && token != "{{botNickname}}" {
			t.Errorf("identity capsule uses unsupported placeholder %s (names must use botFullName/botNickname)", token)
		}
	}

	soul := c.Section(fileSoul)
	coreWant := rawHeadingBody(soul, CoreHeading)
	if coreWant == "" {
		t.Fatalf("persona/SOUL.md has no %q section", CoreHeading)
	}
	if len(coreWant) > coreCapChars {
		t.Fatalf("authored SOUL core is %d bytes, over the %d safety cap", len(coreWant), coreCapChars)
	}
	if coreGot := c.Core(); coreGot != coreWant {
		t.Fatalf("Core mismatch: got %d bytes, want %d", len(coreGot), len(coreWant))
	}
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

// Full composition carries the raw IDENTITY (capsule + expanded background)
// and raw AGENTS; planning carries only the capsule and the operating core.
func TestRealIdentityFullVsPlanningProgressive(t *testing.T) {
	c := newTestCache(t)
	capsule, ops := c.IdentityCapsule(), c.OperatingCore()
	if capsule == "" || ops == "" {
		t.Fatal("IDENTITY Runtime Capsule and AGENTS Runtime Constraints are missing")
	}
	tokens := baseTokens("TestBot", "tb", "Owner")
	capLine := firstNonEmptyLine(RenderTokens(capsule, tokens))
	opsLine := firstNonEmptyLine(RenderTokens(ops, tokens))

	now := func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }
	in := ComposeInput{Cache: c, BotFullName: "TestBot", BotNickname: "tb", OwnerName: "Owner", Now: now,
		OfflineReason: "maintenance", OfflineSince: "10:00"}
	prompts := make(map[ai.PromptPath]string)
	for _, path := range []ai.PromptPath{ai.PathDirectDefault, ai.PathDirectOffline, ai.PathToolPlanning, ai.PathFinalSynthesis} {
		in.Path = path
		prompts[path] = systemText(t, mustCompose(t, in))
	}

	for path, sys := range prompts {
		if !strings.Contains(sys, capLine) {
			t.Errorf("%s prompt missing identity capsule anchor", path)
		}
		if !strings.Contains(sys, opsLine) {
			t.Errorf("%s prompt missing operating constraint anchor", path)
		}
		if strings.Contains(sys, "{{") {
			t.Errorf("%s prompt left unsubstituted placeholders", path)
		}
	}
	for _, path := range []ai.PromptPath{ai.PathDirectDefault, ai.PathDirectOffline, ai.PathFinalSynthesis} {
		if !strings.Contains(prompts[path], "## Life and formative experiences") {
			t.Errorf("%s full prompt must carry the expanded identity background", path)
		}
	}
	if strings.Contains(prompts[ai.PathToolPlanning], "## Life and formative experiences") {
		t.Error("planning must not carry the expanded identity background")
	}
}

// The synthetic fixture proves the same progressive contract with anchors the
// test owns, independent of the shipped prose.
func TestSyntheticProgressiveIdentityAndOps(t *testing.T) {
	c := localBenchPersona(t)
	now := func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }
	in := ComposeInput{Cache: c, BotFullName: "TestBot", BotNickname: "tb", OwnerName: "Owner", Now: now}
	in.Path = ai.PathDirectDefault
	full := systemText(t, mustCompose(t, in))
	in.Path = ai.PathToolPlanning
	plan := systemText(t, mustCompose(t, in))

	for _, sys := range []string{full, plan} {
		for _, want := range []string{
			"synthetic identity capsule: TestBot (tb)",
			"synthetic capsule anchor",
			"synthetic constraint one",
		} {
			if !strings.Contains(sys, want) {
				t.Errorf("prompt missing %q", want)
			}
		}
	}
	if !strings.Contains(full, "synthetic expanded anchor") {
		t.Error("full composition missing expanded identity anchor")
	}
	if strings.Contains(plan, "synthetic expanded anchor") {
		t.Error("planning must not load the expanded identity background")
	}
	if strings.Contains(plan, "- synthetic other") {
		t.Error("planning must not load the raw AGENTS/SOUL bodies")
	}
	if !strings.Contains(plan, "Operational constraints (canonical)") {
		t.Error("planning missing operating core block")
	}
	if !strings.Contains(plan, "Identity (canonical fictional identity") {
		t.Error("planning missing the canonical fictional identity label")
	}
	if !strings.Contains(plan, "canonical SOUL core") || !strings.Contains(plan, "Voice samples") {
		t.Error("planning missing the preserved Core/voice labels")
	}
	if strings.Contains(plan, "vulgar-mirror") {
		t.Error("planning still carries the stale vulgar-mirror label")
	}
}

// SelfLore keeps its public shape: IDENTITY capsule when present, whole
// IDENTITY for full, SOUL extraction only for older deployments.
func TestSelfLoreIdentityAndLegacyFallback(t *testing.T) {
	c := localBenchPersona(t)
	if got := c.SelfLore(true); got != c.IdentityCapsule() {
		t.Errorf("compact SelfLore = %d bytes, want identity capsule %d", len(got), len(c.IdentityCapsule()))
	}
	if got := c.SelfLore(false); !strings.Contains(got, "synthetic expanded anchor") {
		t.Error("full SelfLore must return the whole identity")
	}

	legacy := writePersonaFiles(t, map[string]string{
		fileAgents: "# AGENTS\n\n## Other\n- synthetic other\n",
		fileSoul:   "# SOUL\n\nbackground (self-lore):\n- synthetic legacy lore one\n- synthetic legacy lore two\nkey: stop\n",
	})
	if got := legacy.SelfLore(true); !strings.Contains(got, "synthetic legacy lore one") {
		t.Errorf("legacy deployment must keep SOUL self-lore, got %q", got)
	}
	legacyPlan := systemText(t, mustCompose(t, ComposeInput{
		Path: ai.PathToolPlanning, Cache: legacy,
		Now: func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) },
	}))
	if !strings.Contains(legacyPlan, "Self-lore (canonical background") {
		t.Error("legacy planning must label the SOUL self-lore fallback")
	}
}

// A present IDENTITY.md without a capsule warns and stays on bounded identity;
// it never silently reverts to SOUL lore.
func TestIdentityWithoutCapsuleDoesNotFallBackToSOUL(t *testing.T) {
	c := writePersonaFiles(t, map[string]string{
		fileIdentity: "# IDENTITY\n\n## Life and formative experiences\n- identity-only anchor\n",
		fileSoul:     "# SOUL\n\nbackground (self-lore):\n- soul lore must not be used\nkey: stop\n",
		fileAgents:   "# AGENTS\n\n## Other\n- synthetic other\n",
	})
	got := c.SelfLore(true)
	if strings.Contains(got, "soul lore must not be used") {
		t.Fatal("present IDENTITY without capsule must not fall back to SOUL lore")
	}
	if !strings.Contains(got, "identity-only anchor") {
		t.Errorf("bounded full identity missing, got %q", got)
	}
	if len(got) > identityCapsuleBytes {
		t.Errorf("bounded identity exceeds %d bytes: %d", identityCapsuleBytes, len(got))
	}
	plan := systemText(t, mustCompose(t, ComposeInput{Path: ai.PathToolPlanning, Cache: c}))
	if !strings.Contains(plan, "identity-only anchor") || strings.Contains(plan, "soul lore must not be used") {
		t.Fatal("malformed identity fallback did not reach planning faithfully")
	}

	c.mu.RLock()
	warns := append([]string(nil), c.warns...)
	c.mu.RUnlock()
	found := false
	for _, w := range warns {
		if strings.Contains(w, identityCapsuleHeading) {
			found = true
		}
	}
	if !found {
		t.Errorf("missing capsule must warn, got %v", warns)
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
		if got := c.VoiceSamples(true); !strings.Contains(got, line) || got != extractVoiceSamplesSection(body, true) {
			t.Fatalf("stale or altered compact samples: %q", got)
		}
	}
}

// Cache invalidation must pick up a rewritten IDENTITY capsule.
func TestPersonaCacheReloadsIdentityCapsule(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, fileIdentity)
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write IDENTITY.md: %v", err)
		}
	}
	write("# IDENTITY\n\n" + identityCapsuleHeading + "\n- first capsule anchor\n")
	c, err := NewPersonaCache(dir)
	if err != nil {
		t.Fatalf("NewPersonaCache: %v", err)
	}
	t.Cleanup(func() { _ = c.root.Close() })

	if got := c.IdentityCapsule(); !strings.Contains(got, "first capsule anchor") {
		t.Fatalf("initial capsule = %q", got)
	}
	write("# IDENTITY\n\n" + identityCapsuleHeading + "\n- second capsule anchor with a longer body\n")
	if got := c.IdentityCapsule(); !strings.Contains(got, "second capsule anchor") {
		t.Fatalf("reloaded capsule = %q", got)
	}
}

// The shared bounded extractor stops at the next heading and never cuts a rune.
func TestExtractMarkdownSectionBoundsAndUTF8(t *testing.T) {
	doc := "# AGENTS\n\n" + operatingCoreHeading + "\n- one\n- two\n\n## Next\n- not ops\n"
	if got := extractMarkdownSection(doc, operatingCoreHeading, operatingCoreBytes); got != "- one\n- two" {
		t.Errorf("operating core = %q, want collapsed section", got)
	}

	wide := "# IDENTITY\n\n" + identityCapsuleHeading + "\n" + strings.Repeat("€", 1000) + "\n## Next\nx"
	got := extractMarkdownSection(wide, identityCapsuleHeading, identityCapsuleBytes)
	if len(got) > identityCapsuleBytes {
		t.Errorf("capsule exceeds cap: %d > %d", len(got), identityCapsuleBytes)
	}
	if !utf8.ValidString(got) {
		t.Error("capsule truncated mid-rune")
	}
}

// TestPromptStaticFootprint is a test-only diagnostic. Set
// PERSONA_EVAL_BASELINE_DIR to a snapshot of the persona root taken before the
// identity/ops edits. Both sides use the SAME composer: the baseline has no
// IDENTITY.md, so its identity comes from SelfLore/SOUL. Values are static
// prompt bytes, not token counts or the previous composer's exact bytes.
func TestPromptStaticFootprint(t *testing.T) {
	baselineDir := strings.TrimSpace(os.Getenv("PERSONA_EVAL_BASELINE_DIR"))
	if baselineDir == "" {
		t.Skip("PERSONA_EVAL_BASELINE_DIR not set")
	}
	current := newTestCache(t)
	baseline, err := NewPersonaCache(baselineDir)
	if err != nil {
		t.Fatalf("open baseline persona root: %v", err)
	}
	t.Cleanup(func() { _ = baseline.root.Close() })

	// Epoch 0 UTC + default names match the parent's pre-edit snapshot run.
	now := func() time.Time { return time.Unix(0, 0).UTC() }
	for _, side := range []struct {
		label string
		cache *PersonaCache
	}{{"baseline", baseline}, {"current", current}} {
		reportFootprint(t, side.label, side.cache, now)
	}
}

// reportFootprint logs static byte counts once per side. history and
// tool_schema stay 0 because this comparison carries no chat history or tool
// schema, matching the parent's pre-edit snapshot.
func reportFootprint(t *testing.T, label string, c *PersonaCache, now func() time.Time) {
	t.Helper()
	const (
		bot   = "Rhinzero"
		nick  = "rhin"
		owner = "Owner"
	)
	tokens := baseTokens(bot, nick, owner)
	in := ComposeInput{Cache: c, BotFullName: bot, BotNickname: nick, OwnerName: owner, Now: now}
	paths := []struct {
		name string
		path ai.PromptPath
	}{
		{"direct", ai.PathDirectDefault},
		{"offline", ai.PathDirectOffline},
		{"planning", ai.PathToolPlanning},
		{"synthesis", ai.PathFinalSynthesis},
	}
	sizes := make([]int, 0, len(paths))
	for _, p := range paths {
		in.Path = p.path
		msgs, err := Compose(in)
		if err != nil {
			t.Fatalf("compose %s footprint: %v", p.name, err)
		}
		sizes = append(sizes, len(msgs[0].Text))
	}
	t.Logf("footprint source=%s direct=%d offline=%d planning=%d synthesis=%d persona=%d planning_identity=%d turn_context=%d history=0 tool_schema=0",
		label, sizes[0], sizes[1], sizes[2], sizes[3],
		len(composeFullPersona(c, bot, nick, owner)),
		len(toolsIdentityBlock(c, bot, nick, owner)),
		len(turnBlocks(ComposeInput{Now: now})))
	t.Logf("footprint components source=%s identity_capsule=%d full_identity=%d behavior_core_4examples=%d full_soul=%d ops_core=%d full_agents=%d memory=%d guard=%d default=%d honesty=%d tool_instructions=%d",
		label,
		len(RenderTokens(c.IdentityCapsule(), tokens)),
		len(RenderTokens(c.Section(fileIdentity), tokens)),
		len(c.Core())+len(c.VoiceSamples(true)),
		len(c.Section(fileSoul)),
		len(RenderTokens(c.OperatingCore(), tokens)),
		len(c.Section(fileAgents)),
		len(c.Section(fileMemory)),
		len(guardMode(c)),
		len(defaultMode(c)),
		len(withHonestyRule("")),
		len(toolPlanPolicy)+len(buildFilteredWebInstruction(nil))+len(buildToolCapabilityGuide(nil))+len(buildImageQueryPlannerBlock(nil)))
}
