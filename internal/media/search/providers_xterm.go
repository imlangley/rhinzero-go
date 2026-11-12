package search

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
)

// This file ports the providers that go through the v1 XTerm API
// (`api.xterm.url`, toolkit/set/global.js:73-80 — config.json api.xterm with
// XTERM_API_URL/XTERM_API_KEY env override). Endpoints, query parameter names
// and response paths are exactly v1's:
//
//	pinterest.js:114-121   GET /api/search/pinterest-image?query=&key=  → {data: []}
//	pinterestvideo.js:3-9  GET /api/search/pinterest-video?query=&key=  → {data: {pins: []}}
//	pinterestvideo.js:11-20 GET /api/downloader/pinterest?url=&key=     → {data: {videos: {…: {url}}}}
//	googleimage.js:3-10    GET /api/search/google-image?query=&key=     → {data: []}
//
// Adaptation (recorded, not exact v1): the XTerm query parameters are encoded
// exactly ONCE by url.Values. v1 passed `encodeURIComponent(query)` into
// URLSearchParams.set (googleimage.js:5), i.e. double-encoded, which garbles
// non-ASCII/spaces for the provider. Single UTF-8 encoding is the intended
// behavior for all four endpoints here.

// pinterestSearchPayload is the v1 `{ data }` envelope; data is a bare array of
// image URL strings.
type pinterestSearchPayload struct {
	Data []string `json:"data"`
}

// Pinterest returns the raw image URL list for a query. v1 keeps the whole
// list and paginates client-side (`data.slice(offset, offset+amount)` in
// sendPinterestCarousel), so the command layer does the same windowing.
func (c *Client) Pinterest(ctx context.Context, text string) ([]string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	var payload pinterestSearchPayload
	if err := c.xterm(ctx, "/api/search/pinterest-image", url.Values{"query": {text}}, &payload); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(payload.Data))
	seen := make(map[string]struct{}, len(payload.Data))
	for _, raw := range payload.Data {
		u := strings.TrimSpace(raw)
		if !httpURL(u) {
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

// PinterestVideos returns the `data.pins[]` list for a query.
func (c *Client) PinterestVideos(ctx context.Context, text string) ([]Pin, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	var payload struct {
		Data struct {
			Pins []struct {
				Link  string `json:"link"`
				Title string `json:"title"`
			} `json:"pins"`
		} `json:"data"`
	}
	if err := c.xterm(ctx, "/api/search/pinterest-video", url.Values{"query": {text}}, &payload); err != nil {
		return nil, err
	}
	out := make([]Pin, 0, len(payload.Data.Pins))
	seen := make(map[string]struct{}, len(payload.Data.Pins))
	for _, pin := range payload.Data.Pins {
		link := strings.TrimSpace(pin.Link)
		if !httpURL(link) {
			continue
		}
		if _, dup := seen[link]; dup {
			continue
		}
		seen[link] = struct{}{}
		out = append(out, Pin{Link: link, Title: strings.TrimSpace(pin.Title)})
	}
	return out, nil
}

// PinterestVideoDownload resolves one pin link to a direct video URL
// (v1 `Object.values(res.data.videos)[0].url`). v1 returned null when the
// envelope was absent; Go callers get an empty string plus a nil error so the
// command can report "no video" instead of a fabricated one.
func (c *Client) PinterestVideoDownload(ctx context.Context, pinURL string) (string, error) {
	pinURL = strings.TrimSpace(pinURL)
	if !httpURL(pinURL) {
		return "", nil
	}
	var payload struct {
		Data struct {
			Videos map[string]struct {
				URL string `json:"url"`
			} `json:"videos"`
		} `json:"data"`
	}
	if err := c.xterm(ctx, "/api/downloader/pinterest", url.Values{"url": {pinURL}}, &payload); err != nil {
		return "", err
	}
	if len(payload.Data.Videos) == 0 {
		return "", nil
	}
	// Go's map iteration is random; sort the keys so the pick is deterministic
	// (v1 took whatever Object.values happened to return first).
	keys := make([]string, 0, len(payload.Data.Videos))
	for key := range payload.Data.Videos {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if u := strings.TrimSpace(payload.Data.Videos[key].URL); httpURL(u) {
			return u, nil
		}
	}
	return "", nil
}

// GoogleImages returns the `data` array of image URLs (v1 googleimage.js:3-10).
// v1 threw "Response missing data" when the field was absent; a missing field
// is an error here too, so a broken upstream never reads as "no results".
func (c *Client) GoogleImages(ctx context.Context, text string) ([]string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	var payload struct {
		Data json.RawMessage `json:"data"`
	}
	if err := c.xterm(ctx, "/api/search/google-image", url.Values{"query": {text}}, &payload); err != nil {
		return nil, err
	}
	if len(payload.Data) == 0 || string(payload.Data) == "null" {
		return nil, errMissingData
	}
	var items []string
	if err := json.Unmarshal(payload.Data, &items); err != nil {
		return nil, errMissingData
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, raw := range items {
		u := strings.TrimSpace(raw)
		if !httpURL(u) {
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
