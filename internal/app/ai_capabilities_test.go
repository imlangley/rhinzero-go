package app

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// capabilityGuideHas reports whether guide contains prefix+token as a whole
// feature token (so ".s" does not match inside ".soundsticker").
func capabilityGuideHas(guide, prefix, token string) bool {
	full := prefix + token
	for i := 0; i+len(full) <= len(guide); i++ {
		if guide[i:i+len(full)] != full {
			continue
		}
		end := i + len(full)
		if end == len(guide) {
			return true
		}
		c := guide[end]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return true
		}
	}
	return false
}

func capabilityTestRoutes() []dispatch.CompiledRoute {
	specs := []dispatch.RouteSpec{
		{Name: "s", Aliases: []string{"sticker", "stiker"}, Category: "maker", Description: "Sticker dari media"},
		{Name: "soundsticker", Aliases: []string{"ss", "sa", "stikeraudio"}, Category: "maker", Description: "Sticker animasi bersuara dari video (maks 10 detik)"},
		{Name: "menu", Aliases: []string{"help"}, Category: "umum", Description: "Daftar semua perintah"},
		{Name: "set", Category: "owner", OwnerOnly: true, Description: "Pengaturan owner"},
		{Name: "kick", Aliases: []string{"tendang"}, Category: "group", GroupOnly: true, AdminOnly: true, Description: "Keluarkan member"},
		{Name: "grouplink", Category: "group", GroupOnly: true, BotAdminRequired: true, Description: "Link grup"},
		{Name: "dmcmd", Category: "private", PrivateOnly: true, Description: "Hanya DM"},
		{Name: "internal", Category: "owner", Hidden: true, Description: "Internal"},
	}
	routes := make([]dispatch.CompiledRoute, 0, len(specs))
	for _, spec := range specs {
		routes = append(routes, dispatch.CompiledRoute{Spec: spec})
	}
	return routes
}

// TestCapabilityGuideCoversPermittedRoutes proves the compact index names every
// route allowed for a plain DM sender and its aliases, and hides owner-only,
// group-only and hidden routes.
func TestCapabilityGuideCoversPermittedRoutes(t *testing.T) {
	guide := buildCapabilityGuide(capabilityTestRoutes(), ".", "", capabilityAccess{})
	for _, name := range []string{"s", "soundsticker", "menu", "dmcmd"} {
		if !capabilityGuideHas(guide, ".", name) {
			t.Errorf("missing permitted route .%s:\n%s", name, guide)
		}
	}
	for _, alias := range []string{"stiker", "stikeraudio", "help"} {
		if !capabilityGuideHas(guide, ".", alias) {
			t.Errorf("missing permitted alias .%s:\n%s", alias, guide)
		}
	}
	for _, name := range []string{"set", "kick", "grouplink", "internal"} {
		if capabilityGuideHas(guide, ".", name) {
			t.Errorf("leaked unavailable route .%s:\n%s", name, guide)
		}
	}
}

// TestCapabilityGuideOwnerAndHiddenGating proves owner/admin/bot-admin guards
// mirror the dispatcher and Hidden routes never appear, even for the owner.
func TestCapabilityGuideOwnerAndHiddenGating(t *testing.T) {
	acc := capabilityAccess{isOwner: true, isGroup: true, adminKnown: true, isAdmin: true, isBotAdmin: true}
	guide := buildCapabilityGuide(capabilityTestRoutes(), ".", "", acc)
	for _, name := range []string{"set", "kick", "grouplink", "s", "menu"} {
		if !capabilityGuideHas(guide, ".", name) {
			t.Errorf("owner+admin missing .%s:\n%s", name, guide)
		}
	}
	if capabilityGuideHas(guide, ".", "internal") {
		t.Errorf("hidden route leaked even for owner:\n%s", guide)
	}
	if capabilityGuideHas(guide, ".", "dmcmd") {
		t.Errorf("private-only route leaked into a group:\n%s", guide)
	}

	// Group admin known but bot not admin: AdminOnly visible, BotAdminRequired hidden.
	acc = capabilityAccess{isGroup: true, adminKnown: true, isAdmin: true}
	guide = buildCapabilityGuide(capabilityTestRoutes(), ".", "", acc)
	if !capabilityGuideHas(guide, ".", "kick") {
		t.Errorf("group admin missing .kick:\n%s", guide)
	}
	if capabilityGuideHas(guide, ".", "grouplink") {
		t.Errorf("non-bot-admin leaked .grouplink:\n%s", guide)
	}
}

// TestCapabilityGuideUsesLivePrefix proves every example and alias carries the
// live prefix, not a hardcoded ".".
func TestCapabilityGuideUsesLivePrefix(t *testing.T) {
	guide := buildCapabilityGuide(capabilityTestRoutes(), "!", "", capabilityAccess{})
	for _, token := range []string{"s", "soundsticker", "stikeraudio", "menu", "dmcmd"} {
		if !capabilityGuideHas(guide, "!", token) {
			t.Errorf("missing prefixed token !%s:\n%s", token, guide)
		}
	}
	if strings.Contains(guide, ".soundsticker") || strings.Contains(guide, ".menu") {
		t.Errorf("guide kept a stale '.' prefix:\n%s", guide)
	}
}

// TestCapabilityGuideRelevantSoundStickerWithoutMedia proves a how-to query for
// a sound sticker surfaces the real command, its audio alias and the real
// duration limit, with NO media present and NO execution.
func TestCapabilityGuideRelevantSoundStickerWithoutMedia(t *testing.T) {
	guide := buildCapabilityGuide(capabilityTestRoutes(), ".", "command apa buat stiker audio", capabilityAccess{})
	if !strings.Contains(guide, "Fitur paling relevan") {
		t.Fatalf("no relevant section:\n%s", guide)
	}
	for _, want := range []string{".soundsticker", ".stikeraudio", "maks 10 detik"} {
		if !strings.Contains(guide, want) {
			t.Errorf("sound sticker how-to missing %q:\n%s", want, guide)
		}
	}
}

// TestCapabilityGuideTypoStillMatches proves a misspelled extra token ("audip")
// does not need a special case: the real "stiker" term still matches and the
// relevant section still surfaces a sticker route.
func TestCapabilityGuideTypoStillMatches(t *testing.T) {
	guide := buildCapabilityGuide(capabilityTestRoutes(), ".", "stiker audip", capabilityAccess{})
	relevant, _, ok := strings.Cut(guide, "Indeks fitur terdaftar:")
	if !ok || !strings.Contains(relevant, "Fitur paling relevan") {
		t.Fatalf("typo query produced no relevant section:\n%s", guide)
	}
	if !capabilityGuideHas(relevant, ".", "soundsticker") && !capabilityGuideHas(relevant, ".", "s") {
		t.Fatalf("typo query lost the sticker routes in relevance:\n%s", relevant)
	}
}

// TestCapabilityGuideUnrelatedGreetingKeepsFullIndex proves a greeting with no
// matching terms still carries the full registered index (never an empty answer).
func TestCapabilityGuideUnrelatedGreetingKeepsFullIndex(t *testing.T) {
	guide := buildCapabilityGuide(capabilityTestRoutes(), ".", "halo selamat pagi semuanya", capabilityAccess{})
	if strings.Contains(guide, "Fitur paling relevan") {
		t.Errorf("greeting should not invent relevance:\n%s", guide)
	}
	for _, name := range []string{"s", "soundsticker", "menu", "dmcmd"} {
		if !capabilityGuideHas(guide, ".", name) {
			t.Errorf("greeting dropped route .%s:\n%s", name, guide)
		}
	}
}

// TestCapabilityGuideReflectsNewRoute proves the index is derived from the live
// route slice: a newly registered synthetic command appears automatically.
func TestCapabilityGuideReflectsNewRoute(t *testing.T) {
	routes := capabilityTestRoutes()
	before := buildCapabilityGuide(routes, ".", "zebra", capabilityAccess{})
	if capabilityGuideHas(before, ".", "zebra") {
		t.Fatal("zebra present before registration")
	}
	routes = append(routes, dispatch.CompiledRoute{Spec: dispatch.RouteSpec{
		Name: "zebra", Aliases: []string{"zeb"}, Category: "test", Description: "Zebra feature",
	}})
	after := buildCapabilityGuide(routes, ".", "zebra", capabilityAccess{})
	if !capabilityGuideHas(after, ".", "zebra") || !strings.Contains(after, "Zebra feature") {
		t.Fatalf("new route not reflected:\n%s", after)
	}
}

// TestCapabilityGuideBudget proves the builder never exceeds its documented
// ceiling: a huge catalog degrades to category counts instead of silently
// truncating a partial list.
func TestCapabilityGuideBudget(t *testing.T) {
	routes := make([]dispatch.CompiledRoute, 0, 800)
	for i := 0; i < 800; i++ {
		routes = append(routes, dispatch.CompiledRoute{Spec: dispatch.RouteSpec{
			Name:        "command" + capabilityItoa(i),
			Aliases:     []string{"aliasone" + capabilityItoa(i), "aliastwo" + capabilityItoa(i), "aliasthree" + capabilityItoa(i)},
			Category:    "bulk",
			Description: "Long synthetic description to force the index past the budget",
		}})
	}
	guide := buildCapabilityGuide(routes, ".", "", capabilityAccess{})
	if len(guide) > capabilityGuideBudget {
		t.Fatalf("guide = %d chars, budget %d", len(guide), capabilityGuideBudget)
	}
	if !strings.Contains(guide, "Kategori fitur") {
		t.Errorf("oversized catalog should fall back to category counts:\n%s", guide)
	}
}

// TestCapabilityGuideNamesOnlyFallback proves the middle tier: when aliases push
// the index over budget but the names alone fit, every command NAME still
// appears (full catalog coverage) and the label states the list is names-only.
func TestCapabilityGuideNamesOnlyFallback(t *testing.T) {
	routes := make([]dispatch.CompiledRoute, 0, 250)
	for i := 0; i < 250; i++ {
		routes = append(routes, dispatch.CompiledRoute{Spec: dispatch.RouteSpec{
			Name:        "command" + capabilityItoa(i),
			Aliases:     []string{"aliasone" + capabilityItoa(i), "aliastwo" + capabilityItoa(i), "aliasthree" + capabilityItoa(i)},
			Category:    "bulk",
			Description: "synthetic",
		}})
	}
	guide := buildCapabilityGuide(routes, ".", "", capabilityAccess{})
	if len(guide) > capabilityGuideBudget {
		t.Fatalf("guide = %d chars, budget %d", len(guide), capabilityGuideBudget)
	}
	if !strings.Contains(guide, "Indeks fitur terdaftar (nama):") {
		t.Fatalf("expected names-only index tier:\n%s", guide)
	}
	for i := 0; i < 250; i++ {
		if !capabilityGuideHas(guide, ".", "command"+capabilityItoa(i)) {
			t.Fatalf("names-only index dropped command%d", i)
		}
	}
}
