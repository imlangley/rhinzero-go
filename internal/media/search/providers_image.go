package search

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
)

// ImageSearch returns one page of an image source through RhinAPI
// search.image, without a rating filter. RhinAPI itself refuses content that
// involves minors.
func (c *Client) ImageSearch(ctx context.Context, args Args, source string) ([]Result, error) {
	if strings.TrimSpace(args.Text) == "" {
		return nil, nil
	}
	if err := c.requireRhinAPI(); err != nil {
		return nil, err
	}
	params := url.Values{
		"q":      {args.Text},
		"source": {source},
		"page":   {strconv.Itoa(max(1, args.Page))},
		"limit":  {strconv.Itoa(args.Amount)},
	}
	var data struct {
		Items json.RawMessage `json:"items"`
	}
	if _, err := c.RhinAPI.Get(ctx, "/v1/search/image", params, int64(maxJSONBytes), &data); err != nil {
		if isRhinAPINotFound(err) {
			return []Result{}, nil
		}
		return nil, err
	}
	var items []rhinAPICanonicalItem
	if err := decodeRhinAPIList(data.Items, &items); err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(items))
	for _, item := range items {
		// Commons originals can be huge; its thumbnail is the sendable one.
		keys := []string{"image_url", "thumbnail_url"}
		if source == "wikimedia" {
			keys = []string{"thumbnail_url", "image_url"}
		}
		imageURL := ""
		for _, u := range []string{rhinAPIFieldString(item.Fields, keys[0]), rhinAPIFieldString(item.Fields, keys[1]), strings.TrimSpace(item.Poster)} {
			if httpURL(u) {
				imageURL = u
				break
			}
		}
		if imageURL == "" {
			continue
		}
		page := rhinAPIFieldString(item.Fields, "source_url")
		if !httpURL(page) {
			page = strings.TrimSpace(item.URL)
		}
		title := strings.TrimSpace(item.Title)
		if title == "" {
			title = "Gambar"
		}
		out = append(out, Result{URL: imageURL, Source: page, Title: compactText(title, 60), Body: imageResultBody(item.Fields)})
	}
	return trimResults(dedupeResults(out), args.Amount), nil
}

// imageResultBody keeps the credit a source reports: artist or creator, license
// and tags.
func imageResultBody(fields map[string]any) string {
	var lines []string
	add := func(label, value string) {
		if value != "" {
			lines = append(lines, captionFact(label, compactText(value, 140)))
		}
	}
	list := func(key string) string {
		if s := rhinAPIFieldString(fields, key); s != "" {
			return s
		}
		values, _ := fields[key].([]any)
		parts := make([]string, 0, len(values))
		for _, v := range values {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
			}
		}
		return strings.Join(parts, ", ")
	}
	creator := list("artist")
	if creator == "" {
		creator = list("creator")
	}
	add("Pembuat", creator)
	add("Lisensi", list("license"))
	add("Tag", list("tags"))
	return strings.Join(lines, "\n")
}
