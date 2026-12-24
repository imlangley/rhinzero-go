package composer

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func specsOf(names ...string) []ai.ToolSpec {
	out := make([]ai.ToolSpec, 0, len(names))
	for _, n := range names {
		out = append(out, ai.ToolSpec{Name: n})
	}
	return out
}

// (a) The guide mentions every family whose tools are actually offered.
func TestToolCapabilityGuideMentionsOfferedFamilies(t *testing.T) {
	guide := buildToolCapabilityGuide(specsOf(
		"web_search", "web_fetch", "time_current_time", "anime_manga_lookup",
		"search_lyrics", "get_user_stats", "get_profile_photo", "action_yt", "action_image_search",
		"action_sticker", "action_remind", "action_kick", "action_send_button",
		"action_menu",
	))
	if guide == "" {
		t.Fatal("guide empty with offered families")
	}
	for _, want := range []string{
		"[TOOLS YOU HAVE", "Web:", "Waktu:", "Anime/manga:", "Lirik:",
		"Info & statistik", "Foto profil:", "Unduh media", "Cari gambar/fanart", "Olah media",
		"Reminder", "Aksi admin grup", "Pilihan interaktif", "Menu bot",
		"[TOOL USAGE]",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("guide missing offered family %q:\n%s", want, guide)
		}
	}
}

// (b) Families whose tools were filtered out never appear, and a known
// unavailable capability (web_crawl) is never claimed.
func TestToolCapabilityGuideOmitsAbsentFamilies(t *testing.T) {
	guide := buildToolCapabilityGuide(specsOf("get_user_stats"))
	if !strings.Contains(guide, "Info & statistik") {
		t.Fatalf("present family missing:\n%s", guide)
	}
	for _, absent := range []string{
		"Web:", "web_search", "Waktu:", "time_current_time", "Anime/manga:",
		"Lirik:", "Foto profil:", "Unduh media", "Cari gambar/fanart", "Olah media",
		"Reminder & checklist", "Aksi admin grup", "Pilihan interaktif",
		"Menu bot", "web_crawl",
	} {
		if strings.Contains(guide, absent) {
			t.Errorf("guide advertises absent %q:\n%s", absent, guide)
		}
	}
	if got := buildToolCapabilityGuide(nil); got != "" {
		t.Errorf("nil specs should yield no guide, got %q", got)
	}
	if got := buildToolCapabilityGuide([]ai.ToolSpec{}); got != "" {
		t.Errorf("empty specs should yield no guide, got %q", got)
	}
}

// (c) Tool-free paths never advertise the guide or the per-tool catalog.
func TestToolCapabilityGuideOnlyOnPlanningPath(t *testing.T) {
	tools := specsOf("get_user_stats", "web_search", "action_kick")
	for _, path := range []ai.PromptPath{ai.PathDirectDefault, ai.PathDirectOffline, ai.PathFinalSynthesis} {
		msgs, err := Compose(ComposeInput{Path: path, Tools: tools})
		if err != nil {
			t.Fatalf("Compose(%s): %v", path, err)
		}
		sys := msgs[0].Text
		for _, forbidden := range []string{
			"[TOOLS YOU HAVE", "[TOOL USAGE]", "[AVAILABLE TOOL CAPABILITIES]",
			"Cari gambar/fanart", "Aksi admin grup", "Pilihan interaktif", "Unduh media",
		} {
			if strings.Contains(sys, forbidden) {
				t.Errorf("path %d advertises unavailable %q", path, forbidden)
			}
		}
	}
	msgs, err := Compose(ComposeInput{Path: ai.PathToolPlanning, Tools: tools})
	if err != nil {
		t.Fatalf("Compose planning: %v", err)
	}
	if !strings.Contains(msgs[0].Text, "[TOOLS YOU HAVE") {
		t.Error("planning path missing capability guide")
	}
}

// (d) The capability guide stays token-light (<=350 extra prompt tokens) even
// when every known family is offered at once. The existing
// TestToolPlanningPathTokenBudget assertion is untouched.
func TestToolCapabilityGuideBudget(t *testing.T) {
	var all []string
	for _, g := range capabilityGuideGroups {
		for _, item := range g.items {
			all = append(all, item.tool)
		}
	}
	guide := buildToolCapabilityGuide(specsOf(all...))
	if strings.Contains(guide, "Tool lain ditawarkan:") {
		t.Errorf("mapped aliases incorrectly counted as unmapped tools:\n%s", guide)
	}
	if got := Estimate(guide); got > 350 {
		t.Errorf("capability guide %d tokens, budget 350:\n%s", got, guide)
	}
	t.Logf("capability guide: %d chars, ~%d tokens (all families)", len(guide), Estimate(guide))
}

// (e) A partial catalog advertises only capabilities whose own tool is offered:
// an absent sibling inside the same family is never listed as callable.
func TestToolCapabilityGuidePartialCatalogIsTruthful(t *testing.T) {
	cases := []struct {
		tool   string
		want   []string
		forbid []string
	}{
		{"action_sticker", []string{"Olah media", "stiker"}, []string{"sound sticker", "transkrip", "PDF", "voice", "Aksi admin", "Unduh media"}},
		{"action_kick", []string{"Aksi admin grup", "kick"}, []string{"promote", "hidetag", "reset link", "Olah media"}},
		{"action_remind", []string{"Reminder", "reminder"}, []string{"checklist", "Olah media"}},
		{"action_image_search", []string{"Cari gambar/fanart", "cari gambar semua sumber"}, []string{"pin video", "Olah media"}},
		{"web_search", []string{"Web:", "cari web"}, []string{"baca URL", "Waktu:", "web_crawl"}},
	}
	for _, tc := range cases {
		guide := buildToolCapabilityGuide(specsOf(tc.tool))
		for _, want := range tc.want {
			if !strings.Contains(guide, want) {
				t.Errorf("%s guide missing %q:\n%s", tc.tool, want, guide)
			}
		}
		for _, absent := range tc.forbid {
			if strings.Contains(guide, absent) {
				t.Errorf("%s guide advertises absent %q:\n%s", tc.tool, absent, guide)
			}
		}
	}
}

// (f) An offered tool with no curated plain-language mapping is still
// acknowledged honestly by count and pointed at the complete offered list,
// instead of leaving the guide empty or inventing a capability.
func TestToolCapabilityGuideAcknowledgesUnmappedTool(t *testing.T) {
	guide := buildToolCapabilityGuide(specsOf("action_rhinapi_info_cuaca"))
	for _, want := range []string{"[TOOLS YOU HAVE", "Tool lain ditawarkan: 1", "[AVAILABLE TOOL CAPABILITIES]", "schema"} {
		if !strings.Contains(guide, want) {
			t.Errorf("unmapped tool guide missing %q:\n%s", want, guide)
		}
	}
	for _, absent := range []string{"Web:", "Olah media", "Aksi admin grup", "web_crawl"} {
		if strings.Contains(guide, absent) {
			t.Errorf("unmapped tool guide advertised absent %q:\n%s", absent, guide)
		}
	}
}
