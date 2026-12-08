package composer_test

// Guards that the static web/time tool instruction advertises only names and
// argument shapes that actually exist in the built-in catalog. A prompt that
// advertises a missing tool or a wrong argument shape causes an invalid tool
// handoff, so this must stay red if the catalog and the prose drift apart.

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

var advertisedToolName = regexp.MustCompile(`\b(?:web_[a-z]+|get_time_wib|time_current_time)\b`)

func availableSpecs(t *testing.T) (*tools.Catalog, map[string]ai.ToolSpec) {
	t.Helper()
	cat := tools.NewCatalog(nil, tools.CatalogOptions{})
	out := make(map[string]ai.ToolSpec)
	for _, s := range cat.AvailableTools(ai.ToolContext{}) {
		out[s.Name] = s
	}
	return cat, out
}

func TestAdvertisedToolsResolve(t *testing.T) {
	cat, specs := availableSpecs(t)
	text := composer.BuildWebToolInstruction()

	for _, name := range advertisedToolName.FindAllString(text, -1) {
		if _, ok := specs[name]; !ok {
			t.Errorf("web instruction advertises %q, but it is not in the catalog", name)
		}
	}
	for _, want := range []string{"web_search", "web_fetch", "time_current_time"} {
		if _, ok := specs[want]; !ok {
			t.Fatalf("%q missing from catalog", want)
		}
		if !strings.Contains(text, want) {
			t.Errorf("web instruction does not mention available tool %q", want)
		}
	}
	if _, ok := cat.Get("get_time_wib"); !ok {
		t.Fatal("get_time_wib compatibility alias missing from catalog")
	}
	for _, stale := range []string{"anime_search", "search_lyrics", "web_crawl"} {
		if strings.Contains(text, stale) {
			t.Errorf("web instruction advertises unsupported %q", stale)
		}
	}
	if _, ok := specs["web_crawl"]; ok {
		t.Error("web_crawl must not be in the catalog")
	}
	if !strings.Contains(text, "urls[]") {
		t.Errorf("web instruction must advertise the wired urls[] batch form")
	}

	final := composer.FinalAnswerRules(composer.EvidenceSummary{})
	for _, name := range advertisedToolName.FindAllString(final, -1) {
		// FinalAnswerRules lists forbidden names too, so this is a registration
		// check, not an offer claim.
		if _, ok := cat.Get(name); !ok {
			t.Errorf("final answer rules name unsupported tool %q", name)
		}
	}
}

func TestAdvertisedToolSchemas(t *testing.T) {
	cat, specs := availableSpecs(t)
	type prop struct {
		Type  string `json:"type"`
		Items struct {
			Type string `json:"type"`
		} `json:"items"`
	}
	type argSchema struct {
		Type       string          `json:"type"`
		Properties map[string]prop `json:"properties"`
		Required   []string        `json:"required"`
	}
	read := func(name string) argSchema {
		t.Helper()
		s, ok := specs[name]
		if !ok {
			t.Fatalf("%q missing from catalog", name)
		}
		var sc argSchema
		if err := json.Unmarshal(s.Parameters, &sc); err != nil {
			t.Fatalf("%q: invalid schema: %v", name, err)
		}
		return sc
	}

	search := read("web_search")
	if search.Properties["query"].Type != "string" || len(search.Required) != 1 || search.Required[0] != "query" {
		t.Errorf("web_search schema = %+v, want required query string", search)
	}
	for _, opt := range []string{"search_type", "max_results", "search_depth", "include_answer", "time_range", "start_date", "end_date", "country", "include_domains", "exclude_domains", "include_raw_content", "chunks_per_source", "language"} {
		if _, ok := search.Properties[opt]; !ok {
			t.Errorf("web_search missing documented option %q", opt)
		}
	}

	fetch := read("web_fetch")
	if fetch.Properties["url"].Type != "string" {
		t.Errorf("web_fetch.url = %+v, want string", fetch.Properties["url"])
	}
	if urls := fetch.Properties["urls"]; urls.Type != "array" || urls.Items.Type != "string" {
		t.Errorf("web_fetch.urls = %+v, want array of string", urls)
	}
	if len(fetch.Required) != 0 {
		t.Errorf("web_fetch required = %v, want none (url or urls[])", fetch.Required)
	}

	// The compatibility alias is no longer offered, so its schema is read from
	// the registered catalog directly (coverage kept, offer claim dropped).
	alias, ok := cat.Get("get_time_wib")
	if !ok {
		t.Fatal("get_time_wib alias missing from catalog")
	}
	var aliasSchema argSchema
	if err := json.Unmarshal(alias.Spec().Parameters, &aliasSchema); err != nil {
		t.Fatalf("get_time_wib: invalid schema: %v", err)
	}
	if len(aliasSchema.Properties) != 0 || len(aliasSchema.Required) != 0 {
		t.Errorf("get_time_wib takes no arguments, schema = %+v", aliasSchema)
	}
	now := read("time_current_time")
	if now.Properties["timezone"].Type != "string" || now.Properties["format"].Type != "string" || len(now.Required) != 0 {
		t.Errorf("time_current_time schema = %+v", now)
	}
}
