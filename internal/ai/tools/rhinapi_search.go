package tools

// RhinAPI search.web is a last-resort read-only fallback after the existing
// primary web_search strategy fails or is unconfigured. It is used only for an
// equivalent query-only general web request and never retried.

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

const rhinAPISearchMaxByte = 1 << 20

var errRhinAPISearchEmpty = errors.New("rhinapi search: no usable results")

func (c *Catalog) searchDetailed(ctx context.Context, opts searchOpts) (string, error) {
	out, err := c.searchDetailedPrimary(ctx, opts)
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil || c.opts.RhinAPI == nil {
		return "", err
	}
	reqOpts := c.buildSearchRequestOptions(opts)
	if !rhinAPISearchCompatible(reqOpts) {
		return "", err
	}
	return c.rhinAPISearchFallback(ctx, reqOpts, err)
}

// rhinAPISearchCompatible is intentionally conservative: any explicit or
// inferred semantic option the RhinAPI search.web contract cannot honor skips
// the fallback and keeps the primary error. Basic depth is allowed because it
// matches the service's default behavior.
func rhinAPISearchCompatible(o searchRequestOptions) bool {
	if strings.TrimSpace(o.original) == "" {
		return false
	}
	if o.searchType != "web" {
		return false
	}
	if o.country != "" || o.language != "" {
		return false
	}
	if o.searchDepth != "" && o.searchDepth != "basic" {
		return false
	}
	if o.includeAnswer != "" || o.timeRange != "" || o.startDate != "" || o.endDate != "" {
		return false
	}
	if len(o.includeDomains) > 0 || len(o.excludeDomains) > 0 {
		return false
	}
	if o.includeRaw != "" || o.chunksPerSource > 0 {
		return false
	}
	return true
}

func (c *Catalog) rhinAPISearchFallback(ctx context.Context, o searchRequestOptions, primaryErr error) (string, error) {
	var data struct {
		Items []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Snippet string `json:"snippet"`
			Fields  struct {
				Snippet string `json:"snippet"`
			} `json:"fields"`
		} `json:"items"`
	}
	_, err := c.opts.RhinAPI.Get(ctx, "/v1/search/web", url.Values{"q": {o.original}}, rhinAPISearchMaxByte, &data)
	if err != nil {
		return "", errors.Join(primaryErr, err)
	}
	mapped := make([]gatewaySearchResult, 0, len(data.Items))
	for _, item := range data.Items {
		mapped = append(mapped, gatewaySearchResult{
			Title:   item.Title,
			URL:     item.URL,
			Snippet: first(item.Fields.Snippet, item.Snippet),
		})
	}
	candidates := extractSearchCandidates(mapped)
	if o.maxResults > 0 && len(candidates) > o.maxResults {
		candidates = candidates[:o.maxResults]
	}
	if len(candidates) == 0 {
		return "", errors.Join(primaryErr, errRhinAPISearchEmpty)
	}
	results := make([]gatewaySearchResult, 0, len(candidates))
	for _, candidate := range candidates {
		results = append(results, gatewaySearchResult{
			Title:   candidate.Title,
			URL:     candidate.URL,
			Snippet: candidate.Snippet,
		})
	}
	issueSearchArtifacts(ctx, results)
	return formatSearchContext(results, o.original), nil
}
