package search

// Pinterest and Google image search, Pinterest video search and Pinterest
// video resolution use the shared RhinAPI service canonical contracts:
//
//	GET /v1/search/image?q=&source=pinterest|google&page=1&limit=50
//	GET /v1/search/video?q=&platform=pinterest
//	GET /v1/download/social?platform=pinterest&url=
//
// One service call per operation, no retries and no direct Termai fallback.
// The old XTerm endpoints are gone.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

const (
	// search_cmds caches the full fetched pool and paginates locally. RhinAPI
	// search.image caps one page at 50 and the generic pinterest/google
	// providers reject page>1, so one page-1 call at the service max is the
	// largest equivalent pool. has_more/total are not surfaced by those
	// providers; recorded gap, no blind smaller cap.
	rhinAPIImageSearchPage  = 1
	rhinAPIImageSearchLimit = 50
)

func (c *Client) requireRhinAPI() error {
	if c == nil || c.RhinAPI == nil {
		return fmt.Errorf("%w: %w", ErrProviderUnavailable, rhinapi.ErrNotConfigured)
	}
	return nil
}

func isRhinAPINotFound(err error) bool {
	var apiErr *rhinapi.Error
	return errors.As(err, &apiErr) && apiErr.Code == "not_found"
}

// decodeRhinAPIList distinguishes an explicit empty array from a missing/null
// or malformed field. Missing list data is a provider fault, never empty SERP.
func decodeRhinAPIList(raw json.RawMessage, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || trimmed[0] != '[' {
		return errMissingData
	}
	if err := json.Unmarshal(trimmed, out); err != nil {
		return errMissingData
	}
	return nil
}

type rhinAPIImageItem struct {
	Title     string `json:"title"`
	URL       string `json:"url"`
	ImageURL  string `json:"image_url"`
	SourceURL string `json:"source_url"`
	Fields    struct {
		ImageURL  string `json:"image_url"`
		SourceURL string `json:"source_url"`
	} `json:"fields"`
}

// rhinAPIImageURL picks an actual image URL only: fields.image_url first, then
// the canonical URL when it is not the source page. Never returns source_url.
func rhinAPIImageURL(item rhinAPIImageItem) string {
	for _, raw := range []string{item.Fields.ImageURL, item.ImageURL} {
		if u := strings.TrimSpace(raw); httpURL(u) {
			return u
		}
	}
	rawURL := strings.TrimSpace(item.URL)
	if !httpURL(rawURL) {
		return ""
	}
	source := strings.TrimSpace(item.Fields.SourceURL)
	if source == "" {
		source = strings.TrimSpace(item.SourceURL)
	}
	if source != "" && rawURL == source {
		return ""
	}
	return rawURL
}

func (c *Client) rhinAPIImageSearch(ctx context.Context, text, source string) ([]string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	if err := c.requireRhinAPI(); err != nil {
		return nil, err
	}
	var data struct {
		Items json.RawMessage `json:"items"`
	}
	params := url.Values{
		"q":      {text},
		"source": {source},
		"page":   {strconv.Itoa(rhinAPIImageSearchPage)},
		"limit":  {strconv.Itoa(rhinAPIImageSearchLimit)},
	}
	_, err := c.RhinAPI.Get(ctx, "/v1/search/image", params, int64(maxJSONBytes), &data)
	if err != nil {
		if isRhinAPINotFound(err) {
			return []string{}, nil
		}
		return nil, err
	}
	var items []rhinAPIImageItem
	if err := decodeRhinAPIList(data.Items, &items); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		u := rhinAPIImageURL(item)
		if u == "" {
			continue
		}
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	return out, nil
}

// Pinterest returns the direct image URL list for a query. The command layer
// keeps its existing client-side windowing over this pool.
func (c *Client) Pinterest(ctx context.Context, text string) ([]string, error) {
	return c.rhinAPIImageSearch(ctx, text, "pinterest")
}

// PinterestVideos returns Pinterest video metadata (search only, not download).
func (c *Client) PinterestVideos(ctx context.Context, text string) ([]Pin, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	if err := c.requireRhinAPI(); err != nil {
		return nil, err
	}
	var data struct {
		Items json.RawMessage `json:"items"`
	}
	params := url.Values{"q": {text}, "platform": {"pinterest"}}
	_, err := c.RhinAPI.Get(ctx, "/v1/search/video", params, int64(maxJSONBytes), &data)
	if err != nil {
		if isRhinAPINotFound(err) {
			return []Pin{}, nil
		}
		return nil, err
	}
	var items []struct {
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	if err := decodeRhinAPIList(data.Items, &items); err != nil {
		return nil, err
	}
	out := make([]Pin, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		link := strings.TrimSpace(item.URL)
		if !httpURL(link) {
			continue
		}
		if _, dup := seen[link]; dup {
			continue
		}
		seen[link] = struct{}{}
		out = append(out, Pin{Link: link, Title: strings.TrimSpace(item.Title)})
	}
	return out, nil
}

// PinterestVideoDownload resolves one pin link to the first canonical video
// media URL in stable array order. Poster and audio are never substituted.
func (c *Client) PinterestVideoDownload(ctx context.Context, pinURL string) (string, error) {
	pinURL = strings.TrimSpace(pinURL)
	if !httpURL(pinURL) {
		return "", nil
	}
	if err := c.requireRhinAPI(); err != nil {
		return "", err
	}
	var data struct {
		Medias json.RawMessage `json:"medias"`
	}
	params := url.Values{"platform": {"pinterest"}, "url": {pinURL}}
	_, err := c.RhinAPI.Get(ctx, "/v1/download/social", params, int64(maxJSONBytes), &data)
	if err != nil {
		if isRhinAPINotFound(err) {
			return "", nil
		}
		return "", err
	}
	var medias []struct {
		Type string `json:"type"`
		URL  string `json:"url"`
	}
	if err := decodeRhinAPIList(data.Medias, &medias); err != nil {
		return "", err
	}
	for _, media := range medias {
		if !strings.EqualFold(strings.TrimSpace(media.Type), "video") {
			continue
		}
		if u := strings.TrimSpace(media.URL); httpURL(u) {
			return u, nil
		}
	}
	return "", nil
}

// GoogleImages returns the direct image URL list for a query.
func (c *Client) GoogleImages(ctx context.Context, text string) ([]string, error) {
	return c.rhinAPIImageSearch(ctx, text, "google")
}

// GoogleImageResult wraps one picked Google image URL in the shared Result
// shape (the v1 .gis command sends a single image).
func GoogleImageResult(rawURL, query string) Result {
	return Result{
		URL:    rawURL,
		Source: rawURL,
		Title:  "Google Image Search",
		Body:   "Query: " + compactText(query, 80),
	}
}
