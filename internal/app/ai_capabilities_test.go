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
	for _, name := range []string{"set", "internal"} {
		if capabilityGuideHas(guide, ".", name) {
			t.Errorf("leaked unavailable route .%s:\n%s", name, guide)
		}
	}
	// Group commands are named once, as something to explain and not to run.
	for _, name := range []string{"kick", "grouplink"} {
		if !capabilityGuideHas(guide, ".", name) || capabilityGuideHas(runnableGuide(guide), ".", name) {
			t.Errorf(".%s must be explain-only here:\n%s", name, guide)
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
	if capabilityGuideHas(runnableGuide(guide), ".", "grouplink") {
		t.Errorf("non-bot-admin can run .grouplink:\n%s", guide)
	}
}

// runnableGuide drops the explain-only lines of a guide.
func runnableGuide(guide string) string {
	var out []string
	for _, line := range strings.Split(guide, "\n") {
		if !strings.HasPrefix(line, "Ada juga, tapi butuh grup") && !strings.HasPrefix(line, "Fitur tersedia, hanya untuk penjelasan") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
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

// TestCapabilityGuideNoPrefixMode proves no-prefix mode emits bare command
// names/aliases and never invents a stale "." prefix (explicit empty prefix
// list is no-prefix, nil config still defaults to ".").
func TestCapabilityGuideNoPrefixMode(t *testing.T) {
	guide := buildCapabilityGuide(capabilityTestRoutes(), "", "help", capabilityAccess{})
	if !strings.Contains(guide, "Tanpa prefix") {
		t.Fatalf("no-prefix guide missing explicit no-prefix note:\n%s", guide)
	}
	for _, token := range []string{"menu", "help", "soundsticker", "stikeraudio", "s"} {
		if !capabilityGuideHas(guide, "", token) {
			t.Errorf("no-prefix guide missing bare %q:\n%s", token, guide)
		}
	}
	if capabilityGuideHas(guide, ".", "menu") || strings.Contains(guide, ".soundsticker") {
		t.Errorf("no-prefix guide kept a stale '.' prefix:\n%s", guide)
	}
}

// TestCapabilityGuideIncludesRuntimeUsageMetadata proves the relevant tutorial
// carries real input usage from the live action manifest, not only the route
// name/Description, and that a route with no Description falls back to the
// action description instead of an invented how-to.
func TestCapabilityGuideIncludesRuntimeUsageMetadata(t *testing.T) {
	routes := []dispatch.CompiledRoute{
		{Spec: dispatch.RouteSpec{Name: "cuaca", Category: "info", Description: "Prakiraan cuaca."}},
		{Spec: dispatch.RouteSpec{Name: "remind", Category: "personal", Description: "Reminder personal (add/list/done/delete)"}},
		{Spec: dispatch.RouteSpec{Name: "kbbi", Category: "info"}},
	}
	for _, name := range []string{"cuaca", "remind", "kbbi"} {
		meta, ok := capabilityActionByCommand[name]
		if !ok {
			t.Fatalf("action manifest has no command %q", name)
		}
		if meta.Inputs == "" && meta.Description == "" {
			t.Fatalf("action manifest metadata empty for %q", name)
		}
		guide := buildCapabilityGuide(routes, ".", name, capabilityAccess{})
		if name == "kbbi" {
			if !strings.Contains(guide, capabilityClean(meta.Description, 140)) {
				t.Errorf("kbbi tutorial did not use action description:\n%s", guide)
			}
		}
		if meta.Inputs != "" && !strings.Contains(guide, capabilityClean(meta.Inputs, 180)) {
			t.Errorf("%s tutorial missing action input metadata %q:\n%s", name, meta.Inputs, guide)
		}
	}
}

// TestCapabilityGuideUsageUsesLivePrefixAndNoPrefix proves handler-owned Usage
// metadata is rendered with the live invoke prefix, including no-prefix mode.
func TestCapabilityGuideUsageUsesLivePrefixAndNoPrefix(t *testing.T) {
	routes := []dispatch.CompiledRoute{{Spec: dispatch.RouteSpec{
		Name: "demo", Category: "test", Description: "Demo baru",
		Usage: []string{"{c}demo <arg>", "{c}demo"},
	}}}
	prefixed := buildCapabilityGuide(routes, "!", "demo", capabilityAccess{})
	if !strings.Contains(prefixed, "pakai: !demo <arg>; !demo") {
		t.Fatalf("prefixed usage not rendered:\n%s", prefixed)
	}
	bare := buildCapabilityGuide(routes, "", "demo", capabilityAccess{})
	if !strings.Contains(bare, "pakai: demo <arg>; demo") {
		t.Fatalf("no-prefix usage not rendered:\n%s", bare)
	}
	if strings.Contains(bare, "!demo") || strings.Contains(bare, ".demo") {
		t.Fatalf("no-prefix usage kept a stale prefix:\n%s", bare)
	}
}

func TestCapabilityUsageKeepsWholeInvocationsWithinBudget(t *testing.T) {
	long := "{c}demo --query " + strings.Repeat("x", 260)
	valid := "{c}demo --query " + strings.Repeat("y", 100)
	got := capabilityUsage([]string{long, valid, "{c}demo"}, "!")
	want := strings.ReplaceAll(valid, "{c}", "!") + "; !demo"
	if got != want || len(got) > 260 {
		t.Fatalf("usage = %q (%d bytes), want complete invocations %q", got, len(got), want)
	}
}

// TestCapabilityGuideHiddenKeywordSurfacesVisibleCategory proves a hidden
// token-only legacy route ("stalk") can point relevance at visible
// same-category commands without advertising the hidden route itself.
func TestCapabilityGuideHiddenKeywordSurfacesVisibleCategory(t *testing.T) {
	routes := []dispatch.CompiledRoute{
		{Spec: dispatch.RouteSpec{Name: "stalk", Category: "profil", Hidden: true}},
		{Spec: dispatch.RouteSpec{Name: "cektiktok", Category: "profil", Description: "cek profil publik TikTok"}},
		{Spec: dispatch.RouteSpec{Name: "s", Category: "maker", Description: "Sticker dari media"}},
	}
	guide := buildCapabilityGuide(routes, ".", "stalk", capabilityAccess{})
	relevant, _, ok := strings.Cut(guide, "Indeks fitur terdaftar:")
	if !ok || !strings.Contains(relevant, "Fitur paling relevan") {
		t.Fatalf("hidden keyword produced no relevant section:\n%s", guide)
	}
	if !strings.Contains(relevant, ".cektiktok") || !strings.Contains(relevant, "cek profil publik TikTok") {
		t.Fatalf("stalk query lost visible profile tutorial:\n%s", relevant)
	}
	if capabilityGuideHas(guide, ".", "stalk") {
		t.Fatalf("hidden route leaked into the guide:\n%s", guide)
	}
}

// TestCapabilityGuideDynamicRouteRespectsGuards proves a newly registered
// route becomes visible automatically with its real description while the same
// private/group/owner guards still apply.
func TestCapabilityGuideDynamicRouteRespectsGuards(t *testing.T) {
	routes := append(capabilityTestRoutes(), dispatch.CompiledRoute{Spec: dispatch.RouteSpec{
		Name: "zebra", Category: "test", PrivateOnly: true, Description: "Tutorial zebra baru",
	}})
	dm := buildCapabilityGuide(routes, ".", "zebra", capabilityAccess{})
	if !capabilityGuideHas(dm, ".", "zebra") || !strings.Contains(dm, "Tutorial zebra baru") {
		t.Fatalf("dynamic private route missing in DM:\n%s", dm)
	}
	group := buildCapabilityGuide(routes, ".", "zebra", capabilityAccess{isGroup: true})
	if capabilityGuideHas(group, ".", "zebra") {
		t.Fatalf("dynamic private route leaked into group:\n%s", group)
	}
}

// TestCapabilityGuideAliasQueryKeepsMatchedAlias proves a later alias beyond
// the compact line cap is still shown when the user queried that alias.
func TestCapabilityGuideAliasQueryKeepsMatchedAlias(t *testing.T) {
	routes := []dispatch.CompiledRoute{{Spec: dispatch.RouteSpec{
		Name: "ytdlp", Aliases: []string{"a1", "a2", "a3", "a4", "a5", "a6", "zdepth"},
		Category: "download", Description: "unduh media dari URL",
	}}}
	guide := buildCapabilityGuide(routes, ".", "zdepth", capabilityAccess{})
	if !strings.Contains(guide, ".zdepth") || !strings.Contains(guide, "unduh media dari URL") {
		t.Fatalf("later alias query lost alias/tutorial:\n%s", guide)
	}
}

// TestCapabilityGuideRelevantKeepsNamesOnFallback proves the names-only index
// tier still carries the relevant exact tutorial instead of collapsing to only
// the command-name list.
func TestCapabilityGuideRelevantKeepsNamesOnFallback(t *testing.T) {
	routes := make([]dispatch.CompiledRoute, 0, 250)
	for i := 0; i < 250; i++ {
		routes = append(routes, dispatch.CompiledRoute{Spec: dispatch.RouteSpec{
			Name:        "command" + capabilityItoa(i),
			Aliases:     []string{"aliasone" + capabilityItoa(i), "aliastwo" + capabilityItoa(i), "aliasthree" + capabilityItoa(i)},
			Category:    "bulk",
			Description: "tutorial nyata command" + capabilityItoa(i),
		}})
	}
	guide := buildCapabilityGuide(routes, ".", "command42", capabilityAccess{})
	if !strings.Contains(guide, "Indeks fitur terdaftar (nama):") {
		t.Fatalf("expected names-only full index:\n%s", guide)
	}
	if !strings.Contains(guide, "Fitur paling relevan") || !strings.Contains(guide, "tutorial nyata command42") {
		t.Fatalf("relevant tutorial collapsed to a name-only list:\n%s", guide)
	}
}
