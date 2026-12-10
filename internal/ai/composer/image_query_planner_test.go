package composer

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

var allImageQueryActions = []string{
	"action_image_source_chooser",
	"action_pinterest",
	"action_pinsticker",
	"action_pinterestvideo",
	"action_googleimage",
	"action_safebooru",
	"action_danbooru",
	"action_waifu",
	"action_neko",
	"action_openimg",
	"action_pixiv_safe",
	"action_pixiv_nsfw",
}

func TestImageQueryPlannerRequiresImageAction(t *testing.T) {
	cases := []struct {
		name  string
		specs []ai.ToolSpec
	}{
		{"nil", nil},
		{"empty", []ai.ToolSpec{}},
		{"download only", specsOf("action_pinterestdl", "action_yt", "action_ytdlp")},
		{"web only", specsOf("web_search", "web_fetch", "time_current_time")},
		{"non-image actions", specsOf("action_sticker", "action_smeme", "action_imageedit", "action_voice")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildImageQueryPlannerBlock(tc.specs); got != "" {
				t.Fatalf("expected no planner block, got:\n%s", got)
			}
		})
	}
}

func TestImageQueryPlannerOnlyMentionsOfferedSources(t *testing.T) {
	offered := []string{"action_image_source_chooser", "action_pinterest", "action_safebooru", "action_pixiv_safe"}
	block := buildImageQueryPlannerBlock(specsOf(offered...))
	if block == "" {
		t.Fatal("planner block empty with offered image actions")
	}
	for _, name := range offered {
		if !strings.Contains(block, name) {
			t.Errorf("block missing offered action %q:\n%s", name, block)
		}
	}
	for _, absent := range []string{
		"action_pinterestvideo", "action_googleimage", "action_danbooru",
		"action_waifu", "action_neko", "action_openimg", "action_pixiv_nsfw",
		"Pinterest Video", "Google Images", "Danbooru", "waifu.im",
		"NekosAPI", "Openverse", "Pixiv NSFW",
	} {
		if strings.Contains(block, absent) {
			t.Errorf("block mentions unoffered source %q:\n%s", absent, block)
		}
	}
}

func TestImageQueryPlannerAllSourceRules(t *testing.T) {
	specs := append(specsOf(allImageQueryActions...), specsOf("action_send_button", "web_search")...)
	block := buildImageQueryPlannerBlock(specs)
	if block == "" {
		t.Fatal("planner block empty with every image action offered")
	}
	if got := strings.Count(block, "[IMAGE QUERY PLANNING]"); got != 1 {
		t.Errorf("preamble count = %d, want 1:\n%s", got, block)
	}
	if len(block) > maxImageQueryPlannerChars {
		t.Errorf("block %d chars, cap %d", len(block), maxImageQueryPlannerChars)
	}

	wants := []string{
		"subject/character + useful style",
		"yaudah",
		"action_send_button",
		"action_image_source_chooser",
		"`amount`",
		"Default to one image",
		"artifact:<id>",
		"buatin stiker meme X",
		"once per returned",
		"say honestly how many were made",
		"continue=false",
		"--confirm",
		"web_search only when needed",
		"Source chooser:",
		"Pinterest: natural keyword",
		"Pinterest Sticker:",
		"Pinterest Video:",
		"Google Images: descriptive",
		"Safebooru: lowercase_underscore",
		"Danbooru: lowercase underscore",
		"rating:safe",
		"waifu.im: supported short categories",
		"safe by default",
		"NekosAPI: safe random/category only",
		"not real cats",
		"Openverse: factual",
		"Pixiv Safe: character/franchise",
		"R-18/NSFW",
		"Pixiv NSFW: character/franchise",
		"never invent fetish/body tags",
		"runtime confirmation",
	}
	for _, want := range wants {
		if !strings.Contains(block, want) {
			t.Errorf("block missing rule %q:\n%s", want, block)
		}
	}
}

func TestImageQueryPlannerAmbiguityFallback(t *testing.T) {
	withButton := buildImageQueryPlannerBlock(specsOf("action_pinterest", "action_send_button"))
	if !strings.Contains(withButton, "action_send_button") {
		t.Errorf("ambiguous request with send_button offered should use it:\n%s", withButton)
	}
	if strings.Contains(withButton, "action_image_source_chooser") {
		t.Errorf("block mentions unoffered chooser:\n%s", withButton)
	}

	withoutButton := buildImageQueryPlannerBlock(specsOf("action_pinterest"))
	if strings.Contains(withoutButton, "action_send_button") {
		t.Errorf("block mentions unoffered send_button:\n%s", withoutButton)
	}
	if !strings.Contains(withoutButton, "short text question") {
		t.Errorf("ambiguous request without buttons should ask in text:\n%s", withoutButton)
	}
}

// The planner picks the source by purpose; the chooser is only an escalation
// when several sources genuinely fit or the user asks, never a forced step.
func TestImageQueryPlannerChoosesSourceByPurpose(t *testing.T) {
	withChooser := buildImageQueryPlannerBlock(specsOf("action_image_source_chooser", "action_googleimage"))
	if !strings.Contains(withChooser, "best matching offered source") {
		t.Errorf("chooser offered but block does not prefer the best matching source:\n%s", withChooser)
	}
	if !strings.Contains(withChooser, "only when the request genuinely fits several sources") {
		t.Errorf("chooser escalation is not conditional:\n%s", withChooser)
	}

	withoutChooser := buildImageQueryPlannerBlock(specsOf("action_googleimage"))
	if !strings.Contains(withoutChooser, "best matching offered source") {
		t.Errorf("block must still choose a source without a chooser:\n%s", withoutChooser)
	}
	if strings.Contains(withoutChooser, "action_image_source_chooser") {
		t.Errorf("block mentions unoffered chooser:\n%s", withoutChooser)
	}

	all := buildImageQueryPlannerBlock(specsOf(allImageQueryActions...))
	for _, want := range []string{
		"general meme/photo/scenery",
		"anime/manga fanart",
		"real-world/open-license",
		"anime/manga adult artwork",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("block missing source purpose %q:\n%s", want, all)
		}
	}
}

func TestImageQueryPlannerWebSearchOnlyWhenOffered(t *testing.T) {
	withSearch := buildImageQueryPlannerBlock(specsOf("action_pinterest", "web_search"))
	if !strings.Contains(withSearch, "web_search only when needed") {
		t.Errorf("offered web_search missing research rule:\n%s", withSearch)
	}
	withoutSearch := buildImageQueryPlannerBlock(specsOf("action_pinterest"))
	if strings.Contains(withoutSearch, "web_search") {
		t.Errorf("block mentions unoffered web_search:\n%s", withoutSearch)
	}
}

func TestImageQueryPlannerConfirmOnlyForNsfwCapableSource(t *testing.T) {
	withNsfw := buildImageQueryPlannerBlock(specsOf("action_danbooru"))
	if !strings.Contains(withNsfw, "--confirm") {
		t.Errorf("NSFW-capable source missing confirmation guard:\n%s", withNsfw)
	}
	withoutNsfw := buildImageQueryPlannerBlock(specsOf("action_safebooru"))
	if strings.Contains(withoutNsfw, "--confirm") {
		t.Errorf("safe-only source should not carry confirmation flag:\n%s", withoutNsfw)
	}
}

func TestImageQueryPlannerNoRawCommandsOrUnavailableClaims(t *testing.T) {
	specs := append(specsOf(allImageQueryActions...), specsOf("action_send_button", "web_search")...)
	block := buildImageQueryPlannerBlock(specs)
	for _, forbidden := range []string{
		"crawl", "web_crawl", "cfg.", "cmd:", ".pinterest", "curl",
		"--geser", "--page",
		"unavailable", "not available", "tidak tersedia", "not offered", "missing",
	} {
		if strings.Contains(block, forbidden) {
			t.Errorf("block contains forbidden text %q:\n%s", forbidden, block)
		}
	}
}

func TestImageQueryPlannerOnlyInToolPlanning(t *testing.T) {
	specs := specsOf("action_image_source_chooser", "action_pinterest")
	for _, path := range []ai.PromptPath{ai.PathToolPlanning, ai.PathDirectDefault, ai.PathDirectOffline, ai.PathFinalSynthesis} {
		msgs, err := Compose(ComposeInput{Path: path, Tools: specs})
		if err != nil {
			t.Fatalf("Compose(%v): %v", path, err)
		}
		if len(msgs) != 1 {
			t.Fatalf("Compose(%v) messages = %d", path, len(msgs))
		}
		got := strings.Contains(msgs[0].Text, "[IMAGE QUERY PLANNING]")
		if want := path == ai.PathToolPlanning; got != want {
			t.Errorf("path %v planner=%v, want %v", path, got, want)
		}
	}
}
