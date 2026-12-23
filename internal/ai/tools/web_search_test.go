package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func TestWebSearchVariantWireBounds(t *testing.T) {
	c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"title":"R","url":"https://a.example/","snippet":"s"}]}`))
	})
	c.opts.SearchModel = "search-model"
	_, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_search",
		Arguments: json.RawMessage(`{"query":"  one   piece  ","search_type":"news","max_results":99,"search_depth":"advanced","include_answer":"basic","time_range":"week","start_date":"2026-11-01","end_date":"2026-11-30","country":"indonesia","include_domains":["https://WWW.Example.com/path"],"exclude_domains":["bad.example"],"include_raw_content":"markdown","chunks_per_source":99,"language":"EN"}`),
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	bodies, paths := gw.snapshot()
	if len(bodies) != 1 || paths[0] != "/search" {
		t.Fatalf("gateway = %v %v", paths, bodies)
	}
	b := bodies[0]
	if b["model"] != "search-model" || b["query"] != "one piece" || b["search_type"] != "news" ||
		b["max_results"] != float64(20) || b["search_depth"] != "advanced" || b["include_answer"] != "basic" ||
		b["time_range"] != "week" || b["start_date"] != "2026-11-01" || b["end_date"] != "2026-11-30" ||
		b["include_raw_content"] != "markdown" || b["chunks_per_source"] != float64(3) || b["language"] != "en" {
		t.Fatalf("search body = %#v", b)
	}
	if _, ok := b["country"]; ok {
		t.Fatalf("country must be omitted for news: %#v", b)
	}
	if b["include_domains"].([]any)[0] != "example.com" || b["exclude_domains"].([]any)[0] != "bad.example" {
		t.Fatalf("domains = %#v %#v", b["include_domains"], b["exclude_domains"])
	}

	// Country is allowed for web searches.
	c2, gw2 := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"title":"R","url":"https://a.example/"}]}`))
	})
	_, _ = c2.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"x y","search_type":"web","country":"indonesia"}`),
	})
	bodies2, _ := gw2.snapshot()
	if bodies2[0]["country"] != "indonesia" {
		t.Fatalf("web country = %#v", bodies2[0]["country"])
	}
}

func TestWebSearchNon2xxAndBackendSeam(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"results":[{"title":"POISON","url":"https://a.example/"}]}`))
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"x y"}`),
	})
	if err == nil && !res.IsError {
		t.Fatalf("non-2xx search must fail: %+v", res)
	}
	if strings.Contains(res.Content, "POISON") {
		t.Fatalf("non-2xx body became evidence: %q", res.Content)
	}

	var gotQuery string
	c2 := NewCatalog(nil, CatalogOptions{SearchBackend: func(_ context.Context, q string) (string, error) {
		gotQuery = q
		return "backend result", nil
	}})
	res, _ = c2.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"one two","max_results":5,"search_type":"finance"}`),
	})
	if res.IsError || !strings.Contains(res.Content, "backend result") || gotQuery != "one two" {
		t.Fatalf("backend seam = %+v query %q", res, gotQuery)
	}
}

func TestWebSearchIntentDefaults(t *testing.T) {
	cases := []struct{ query, want string }{
		{"harga emas hari ini", "finance"},
		{"berita terbaru gempa", "news"},
		{"jokowi profil lengkap", "web"},
	}
	for _, tc := range cases {
		c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"results":[{"title":"R","url":"https://a.example/"}]}`))
		})
		args, _ := json.Marshal(map[string]any{"query": tc.query})
		if _, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{Name: "web_search", Arguments: args}); err != nil {
			t.Fatalf("%s: %v", tc.query, err)
		}
		bodies, _ := gw.snapshot()
		if len(bodies) == 0 || bodies[0]["search_type"] != tc.want {
			t.Fatalf("%s default = %#v, want %s", tc.query, bodies[0]["search_type"], tc.want)
		}
	}
}

func TestWebSearchCountryHeal(t *testing.T) {
	var calls int
	var hadCountry []bool
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, ok := body["country"]
		hadCountry = append(hadCountry, ok)
		calls++
		if calls == 1 {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"detail":"Invalid country"}`))
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"title":"Healed","url":"https://a.example/"}]}`))
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"latest indonesia weather","search_type":"web","country":"indonesia"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "Healed") {
		t.Fatalf("country heal = %+v, err %v", res, err)
	}
	if len(hadCountry) < 2 || !hadCountry[0] || hadCountry[1] {
		t.Fatalf("country retry sequence = %v", hadCountry)
	}
}

func TestWebSearchEmptyRetryFallbackModelAndHints(t *testing.T) {
	var models []string
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		m := fmt.Sprint(body["model"])
		models = append(models, m)
		if m == "searxng" {
			_, _ = w.Write([]byte(`{"results":[{"title":"Fallback Hit","url":"https://a.example/hit"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"results":[]}`))
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"obscurewidget manual"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "Fallback Hit") {
		t.Fatalf("empty retry/fallback = %+v, err %v", res, err)
	}
	sawFallback := false
	for _, m := range models {
		if m == "searxng" {
			sawFallback = true
		}
	}
	if !sawFallback {
		t.Fatalf("fallback model never tried: %v", models)
	}
	if !strings.Contains(res.Content, "Candidate pages to read (HINTS ONLY") {
		t.Fatalf("candidate hints missing: %q", res.Content)
	}
}

func TestWebSearchPersonModelAndCancel(t *testing.T) {
	var firstModel string
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if firstModel == "" {
			firstModel = fmt.Sprint(body["model"])
		}
		_, _ = w.Write([]byte(`{"results":[{"title":"Budi","url":"https://a.example/budi"}]}`))
	})
	c.opts.PersonSearchModel = "person-model"
	_, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"siapa profil alumni Budi Santoso SMK"}`),
	})
	if err != nil {
		t.Fatalf("person search: %v", err)
	}
	if firstModel != "person-model" {
		t.Fatalf("person model = %q", firstModel)
	}

	c2, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = c2.searchDetailed(ctx, searchOpts{Query: "obscure thing", SearchType: "web", MaxResults: 5})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel cause = %v", err)
	}
}

func TestWebSearchCancelDuringRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if strings.Contains(fmt.Sprint(body["query"]), "because") {
			cancel()
		}
		_, _ = w.Write([]byte(`{"results":[]}`))
	})
	_, err := c.searchDetailed(ctx, searchOpts{Query: "obscurewidget manual because reason", SearchType: "web", MaxResults: 5})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("retry cancel cause = %v", err)
	}
}

func TestWebSearchAuthFailClosed(t *testing.T) {
	var calls int
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"bad key"}`))
	})
	res, _ := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"latest news indonesia today"}`),
	})
	if !res.IsError || calls != 1 {
		t.Fatalf("permanent 401 fanned out: calls=%d result=%+v", calls, res)
	}
}

func TestSearchPersonVariantAndHostFidelity(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	variant := buildSearchQueryVariants("siapa profil Budi Santoso alumni SMK", now)
	foundName := false
	wholeQuoted := `"` + "siapa profil Budi Santoso alumni SMK" + `"`
	for _, v := range variant {
		if v == `"Budi Santoso"` || strings.HasPrefix(v, `"Budi Santoso" `) {
			foundName = true
		}
		if strings.EqualFold(v, wholeQuoted) {
			t.Fatalf("variant quoted the whole cue instead of the name: %q", v)
		}
	}
	if !foundName {
		t.Fatalf("extracted-name variant missing: %v", variant)
	}
	if isPersonOsintQuery("github actions runner") {
		t.Fatal("github tech query misclassified as person OSINT")
	}
	if !isPersonOsintQuery("siapa profil Budi Santoso alumni SMK") {
		t.Fatal("real person OSINT query rejected")
	}
	for _, r := range buildSearchEmptyRetryVariants("alpha beta because gamma", nil, now) {
		if strings.Contains(r, "2024") || strings.Contains(r, "2025") {
			t.Fatalf("hardcoded old year in retry: %q", r)
		}
	}
	if !preferredHost("en.wikipedia.org") || preferredHost("wikipedia.org.evil.test") {
		t.Fatal("preferred host boundary failed")
	}
	ranked := rankCandidates([]searchCandidate{
		{Title: "html", URL: "https://x.example/a", Snippet: "s"},
		{Title: "pdf", URL: "https://x.example/a.pdf", Snippet: "s"},
	}, "")
	if !strings.HasSuffix(ranked[0].URL, ".pdf") {
		t.Fatalf("PDF boost missing: %+v", ranked)
	}
}

func TestSearchCandidateHintsReservedUnderBudget(t *testing.T) {
	var results []gatewaySearchResult
	for i := 0; i < 8; i++ {
		results = append(results, gatewaySearchResult{
			Title:   "Judul panjang " + strings.Repeat("漢", 40),
			URL:     "https://a.example/" + strings.Repeat("u", 300) + fmt.Sprint(i),
			Snippet: strings.Repeat("isi ", 200),
		})
	}
	out := formatSearchContext(results, "q")
	if ai.UTF16Len(out) > searchContextBudget {
		t.Fatalf("over budget: %d", ai.UTF16Len(out))
	}
	if strings.Count(out, "Candidate pages to read (HINTS ONLY") != 1 {
		t.Fatalf("candidate hint header missing")
	}
	if !strings.Contains(out, " | https://a.example/") || !strings.Contains(out, "6. ") {
		t.Fatalf("candidate hints truncated away: %q", out[len(out)/2:])
	}
}
