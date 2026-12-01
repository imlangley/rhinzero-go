package tools

// web_search — v1 WEB_SEARCH_TOOL + gateway /search request body
// (webTools.js:173-250, 1296-1346, 1924-2143). Keeps the injected
// SearchBackend seam intact; the gateway path carries the source option
// variants with strict bounds and never echoes provider bodies.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

const (
	searchDefaultModel      = "tavily"
	searchDefaultMaxResults = 16
	searchTimeout           = 15 * time.Second
	searchGatewayMaxByte    = 1 << 20
	searchArgsMaxByte       = 64 << 10
	searchDomainListMax     = 10
	searchDomainChars       = 120
)

var isoDatePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func (c *Catalog) searchModel() string {
	if m := strings.TrimSpace(c.opts.SearchModel); m != "" {
		return m
	}
	return searchDefaultModel
}

func (c *Catalog) searchFallbackModel() string {
	if m := strings.TrimSpace(c.opts.SearchFallbackModel); m != "" {
		return m
	}
	return "searxng"
}

func (c *Catalog) personSearchModel() string {
	if m := strings.TrimSpace(c.opts.PersonSearchModel); m != "" {
		return m
	}
	return c.searchModel()
}

func cleanDomainList(in []string) []string {
	return cleanStringList(in, searchDomainListMax, searchDomainChars, func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		s = strings.TrimPrefix(s, "https://")
		s = strings.TrimPrefix(s, "http://")
		s = strings.TrimPrefix(s, "www.")
		if i := strings.IndexAny(s, "/?#"); i >= 0 {
			s = s[:i]
		}
		return s
	})
}

func cleanStringList(in []string, max, maxChars int, normalize func(string) string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, item := range in {
		s := normalize(item)
		if s == "" || len(s) > maxChars || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		if len(out) >= max {
			break
		}
	}
	return out
}

type searchOpts struct {
	Query              string
	SearchType         string
	SearchTypeExplicit bool
	MaxResults         int
	SearchDepth        string
	IncludeAnswer      string
	TimeRange          string
	StartDate          string
	EndDate            string
	Country            string
	IncludeDomains     []string
	ExcludeDomains     []string
	IncludeRaw         string
	ChunksPerSource    int
	Language           string
}

type searchArgs struct {
	Query           string          `json:"query"`
	SearchType      string          `json:"search_type"`
	Topic           string          `json:"topic"`
	MaxResults      json.RawMessage `json:"max_results"`
	SearchDepth     string          `json:"search_depth"`
	IncludeAnswer   string          `json:"include_answer"`
	TimeRange       string          `json:"time_range"`
	StartDate       string          `json:"start_date"`
	EndDate         string          `json:"end_date"`
	Country         string          `json:"country"`
	IncludeDomains  []string        `json:"include_domains"`
	ExcludeDomains  []string        `json:"exclude_domains"`
	IncludeRaw      string          `json:"include_raw_content"`
	ChunksPerSource json.RawMessage `json:"chunks_per_source"`
	Language        string          `json:"language"`
}

func newWebSearchTool(c *Catalog) ai.Tool {
	return webTool{
		catalog: c,
		name:    "web_search",
		description: "Search the internet for current information, news, finance/prices, weather, schedules, people, " +
			"regulations, or real-time data. Craft investigator keywords, not chat sentences. After weak results, " +
			"rewrite then web_fetch the best page.",
		parameters: json.RawMessage(`{"type":"object","properties":{
			"query":{"type":"string","description":"Investigator keywords: [entity] [topic] [year/event]."},
			"search_type":{"type":"string","enum":["web","news","finance"],"description":"web=general (default), news=recent articles, finance=markets/prices."},
			"max_results":{"type":"number","description":"How many results to request (1-20). Default 16."},
			"search_depth":{"type":"string","enum":["basic","advanced"]},
			"include_answer":{"type":"string","enum":["none","basic","advanced"]},
			"time_range":{"type":"string","enum":["day","week","month","year"]},
			"start_date":{"type":"string","description":"Lower bound YYYY-MM-DD."},
			"end_date":{"type":"string","description":"Upper bound YYYY-MM-DD."},
			"country":{"type":"string","description":"Full lowercase country name, only for search_type=web."},
			"include_domains":{"type":"array","items":{"type":"string"},"description":"Prefer these hostnames (max 10)."},
			"exclude_domains":{"type":"array","items":{"type":"string"},"description":"Drop these hostnames (max 10)."},
			"include_raw_content":{"type":"string","enum":["none","markdown","text"]},
			"chunks_per_source":{"type":"number","description":"1-3 chunks when search_depth=advanced."},
			"language":{"type":"string","description":"Optional language hint, e.g. id, en, ja."}
		},"required":["query"]}`),
		run: func(ctx context.Context, c *Catalog, _ ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			if len(rawArgs) > searchArgsMaxByte {
				return "", fmt.Errorf("invalid arguments: too large")
			}
			opts, err := normalizeSearchArgs(rawArgs)
			if err != nil {
				return "", err
			}
			var out string
			if backend := c.opts.SearchBackend; backend != nil {
				out, err = backend(ctx, opts.Query)
			} else {
				out, err = c.searchDetailed(ctx, opts)
			}
			if err != nil {
				return "", err
			}
			if strings.TrimSpace(out) == "" {
				return "", fmt.Errorf("empty SERP for %q", opts.Query)
			}
			return truncateRunes(out, searchContextBudget+2000), nil
		},
	}
}

func normalizeSearchArgs(rawArgs json.RawMessage) (searchOpts, error) {
	var args searchArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return searchOpts{}, fmt.Errorf("invalid arguments")
	}
	opts := searchOpts{
		Query:      strings.Join(strings.Fields(args.Query), " "),
		SearchType: "web",
		MaxResults: searchDefaultMaxResults,
	}
	if opts.Query == "" {
		return searchOpts{}, fmt.Errorf("query required")
	}
	if t := strings.ToLower(strings.TrimSpace(first(args.SearchType, args.Topic))); t != "" {
		opts.SearchTypeExplicit = true
		switch t {
		case "web", "general":
			opts.SearchType = "web"
		case "news", "finance":
			opts.SearchType = t
		}
	}
	if n, ok := flexibleNumber(args.MaxResults); ok {
		opts.MaxResults = clampFloatToInt(n, 1, 20)
	}
	if d := strings.ToLower(strings.TrimSpace(args.SearchDepth)); d == "advanced" || d == "basic" {
		opts.SearchDepth = d
	}
	switch strings.ToLower(strings.TrimSpace(args.IncludeAnswer)) {
	case "basic", "advanced":
		opts.IncludeAnswer = strings.ToLower(strings.TrimSpace(args.IncludeAnswer))
	}
	switch strings.ToLower(strings.TrimSpace(args.TimeRange)) {
	case "day", "week", "month", "year":
		opts.TimeRange = strings.ToLower(strings.TrimSpace(args.TimeRange))
	}
	if d := strings.TrimSpace(args.StartDate); isoDatePattern.MatchString(d) {
		opts.StartDate = d
	}
	if d := strings.TrimSpace(args.EndDate); isoDatePattern.MatchString(d) {
		opts.EndDate = d
	}
	if opts.SearchType == "web" {
		if c := strings.ToLower(strings.TrimSpace(args.Country)); c != "" && len(c) <= 64 {
			opts.Country = c
		}
	}
	opts.IncludeDomains = cleanDomainList(args.IncludeDomains)
	opts.ExcludeDomains = cleanDomainList(args.ExcludeDomains)
	switch strings.ToLower(strings.TrimSpace(args.IncludeRaw)) {
	case "markdown", "text":
		opts.IncludeRaw = strings.ToLower(strings.TrimSpace(args.IncludeRaw))
	}
	if opts.SearchDepth == "advanced" {
		if n, ok := flexibleNumber(args.ChunksPerSource); ok {
			opts.ChunksPerSource = clampFloatToInt(n, 1, 3)
		}
	}
	opts.Language = truncateRunes(strings.ToLower(strings.TrimSpace(args.Language)), 16)
	return opts, nil
}
