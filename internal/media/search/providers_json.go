package search

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// This file ports the JSON-API providers that need no credentials:
// safebooru (SFW booru), danbooru (SAFE by default), waifu.im, nekos.best /
// nekosapi, and openverse. Every URL and field name comes from
// toolkit/providers/{safebooru,danbooru,waifu,neko,openverse}.js; the JSON
// shapes were re-checked against the live endpoints where reachable.

// ── safebooru ───────────────────────────────────────────────────────────────

// safebooruPost is the safebooru dapi JSON item shape (verified live:
// file_url/sample_url/tags/id are the fields v1 reads).
type safebooruPost struct {
	ID        int    `json:"id"`
	FileURL   string `json:"file_url"`
	SampleURL string `json:"sample_url"`
	Tags      string `json:"tags"`
}

// Safebooru searches safebooru.org (v1 safebooru.js:3-27). `limit` is a count
// and `pid` a 0-based page; it returns a bare JSON array. Like v1, every
// candidate tag form is tried and the query with the most posts wins.
func (c *Client) Safebooru(ctx context.Context, args Args) ([]Result, error) {
	if strings.TrimSpace(args.Text) == "" {
		return nil, nil
	}
	pid := max(0, args.Page-1)
	var posts []safebooruPost
	var lastErr error
	for _, tags := range booruCandidates(args.Text) {
		endpoint := "https://safebooru.org/index.php?" + url.Values{
			"page":  {"dapi"},
			"s":     {"post"},
			"q":     {"index"},
			"json":  {"1"},
			"limit": {strconv.Itoa(args.Amount)},
			"pid":   {strconv.Itoa(pid)},
			"tags":  {tags},
		}.Encode()
		var candidate []safebooruPost
		if err := c.getJSON(ctx, endpoint, &candidate); err != nil {
			lastErr = err
			continue
		}
		lastErr = nil
		if len(candidate) > len(posts) {
			posts = candidate
		}
		if len(posts) >= args.Amount {
			break
		}
	}
	// Truthful failure: v1 swallowed candidate errors into "no results",
	// which reads as "nothing exists" while the provider is down.
	if len(posts) == 0 && lastErr != nil {
		return nil, lastErr
	}
	out := make([]Result, 0, len(posts))
	for _, post := range posts {
		// Prefer the sample: file_url is often a multi-MB original PNG, and
		// v1's selection (file_url || sample_url) never implied downloading
		// originals. Never invent a URL when both are empty.
		imageURL := post.SampleURL
		if imageURL == "" {
			imageURL = post.FileURL
		}
		if imageURL == "" {
			continue
		}
		out = append(out, Result{
			URL:    imageURL,
			Source: "https://safebooru.org/index.php?page=post&s=view&id=" + strconv.Itoa(post.ID),
			Title:  "Safebooru #" + strconv.Itoa(post.ID),
			Body:   "Rating: safe\nTags: " + compactText(post.Tags, 120),
		})
	}
	return trimResults(dedupeResults(out), args.Amount), nil
}

// ── danbooru ────────────────────────────────────────────────────────────────

// danbooruRatingsAllowed is the SAFE default: only general (and safe) posts
// leave this provider unless the caller opted in explicitly. v1's danbooru
// command already demands an explicit `--confirm` after an NSFW warning
// (helpers/Events/search.js:969-983); this port keeps the same gate and, unlike
// v1, also filters the response so a provider ignoring `rating:general` cannot
// smuggle explicit posts through.
var danbooruRatingsAllowed = map[string]bool{"g": true, "general": true, "s": true, "safe": true}

// danbooruPost is the danbooru /posts.json item shape (verified against v1
// danbooru.js:17-26 field reads; the endpoint is Cloudflare-gated from this
// network so the shape is source-derived, not live-verified).
type danbooruPost struct {
	ID           int    `json:"id"`
	FileURL      string `json:"file_url"`
	LargeFileURL string `json:"large_file_url"`
	Rating       string `json:"rating"`
	Score        int    `json:"score"`
	TagString    string `json:"tag_string"`
}

// Danbooru searches danbooru.donmai.us (v1 danbooru.js:3-27). The response is
// a bare JSON array; `page` is 1-based here (unlike safebooru).
//
// allowNSFW is an EXPLICIT parameter, not a flag read off Args: the command
// layer owns the policy (v1's --confirm prompt + owner/admin group gate) and
// only passes true once that policy allowed it. When false the request is
// pinned to `rating:general` AND the response is filtered, so a provider that
// ignores the tag cannot smuggle explicit posts through.
func (c *Client) Danbooru(ctx context.Context, args Args, allowNSFW bool) ([]Result, error) {
	if strings.TrimSpace(args.Text) == "" {
		return nil, nil
	}
	page := max(1, args.Page)
	var posts []danbooruPost
	var lastErr error
	for _, tags := range booruCandidates(args.Text) {
		if !allowNSFW {
			tags = "rating:general " + tags
		}
		endpoint := "https://danbooru.donmai.us/posts.json?" + url.Values{
			"limit": {strconv.Itoa(args.Amount)},
			"page":  {strconv.Itoa(page)},
			"tags":  {tags},
		}.Encode()
		var candidate []danbooruPost
		if err := c.getJSON(ctx, endpoint, &candidate); err != nil {
			lastErr = err
			continue
		}
		lastErr = nil
		if len(candidate) > len(posts) {
			posts = candidate
		}
		if len(posts) >= args.Amount {
			break
		}
	}
	// Truthful failure: v1 swallowed every candidate error into "no results",
	// which reads to the user as "nothing exists" while the provider is down.
	if len(posts) == 0 && lastErr != nil {
		return nil, lastErr
	}
	out := make([]Result, 0, len(posts))
	for _, post := range posts {
		if !allowNSFW && !danbooruRatingsAllowed[strings.ToLower(post.Rating)] {
			continue
		}
		imageURL := post.FileURL
		if imageURL == "" {
			imageURL = post.LargeFileURL
		}
		if imageURL == "" {
			continue
		}
		out = append(out, Result{
			URL:    imageURL,
			Source: "https://danbooru.donmai.us/posts/" + strconv.Itoa(post.ID),
			Title:  "Danbooru #" + strconv.Itoa(post.ID),
			Body: fmt.Sprintf("Rating: %s\nScore: %d\nTags: %s",
				ratingLabel(post.Rating), post.Score, compactText(post.TagString, 110)),
		})
	}
	return trimResults(dedupeResults(out), args.Amount), nil
}

// ratingLabel renders danbooru's single-letter rating the way v1's
// `post.rating || "unknown"` did, but expanded for readers.
func ratingLabel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "g", "general", "s", "safe":
		return "safe"
	case "sensitive", "q", "questionable":
		return "questionable"
	case "e", "explicit":
		return "explicit"
	default:
		return "unknown"
	}
}

// ── waifu.im ────────────────────────────────────────────────────────────────

// WaifuIm fetches random images by tag (v1 waifu.js:3-16). waifu.im only
// accepts known `included_tags` values; an unknown tag surfaces the provider's
// 4xx as an error, exactly as v1's failed fetch did.
//
// allowNSFW is an EXPLICIT parameter: the command layer owns the policy (v1's
// --confirm prompt) and passes true only after the user consented. When false
// the request asks for SFW AND the response is filtered, so a provider that
// ignores `is_nsfw=false` cannot leak explicit posts.
func (c *Client) WaifuIm(ctx context.Context, args Args, allowNSFW bool) ([]Result, error) {
	tag := strings.TrimSpace(args.Text)
	if tag == "" {
		tag = "waifu"
	}
	endpoint := "https://api.waifu.im/images?" + url.Values{
		"included_tags": {tag},
		"is_nsfw":       {strconv.FormatBool(allowNSFW)},
		"limit":         {strconv.Itoa(args.Amount)},
	}.Encode()

	var payload struct {
		Items []struct {
			ID      int    `json:"id"`
			URL     string `json:"url"`
			Source  string `json:"source"`
			IsNSFW  bool   `json:"isNsfw"`
			Artists []struct {
				Name string `json:"name"`
			} `json:"artists"`
		} `json:"items"`
	}
	if err := c.getJSON(ctx, endpoint, &payload); err != nil {
		// An NSFW request must never be silently downgraded to an SFW source.
		if allowNSFW {
			return nil, err
		}
		// waifu.im can be unreachable by DNS (seen live); nekos.best exposes
		// the same `waifu` category with a compatible response shape.
		fallback, ferr := c.nekosBestCategory(ctx, "waifu", "Nekos.best waifu", args.Amount)
		if ferr == nil && len(fallback) > 0 {
			return fallback, nil
		}
		// nekos.best blocks some ASNs (HTTP 403, seen live); nekos.life serves
		// one SFW waifu URL per call, so fewer results are returned honestly.
		life, lerr := c.nekosLife(ctx)
		if lerr == nil && len(life) > 0 {
			return life, nil
		}
		return nil, fmt.Errorf("search: waifu.im + fallback SFW gagal: %w", errors.Join(err, ferr, lerr))
	}
	out := make([]Result, 0, len(payload.Items))
	for _, item := range payload.Items {
		if item.URL == "" {
			continue
		}
		// Defense in depth: never emit an NSFW item when the caller did not
		// explicitly opt in.
		if item.IsNSFW && !allowNSFW {
			continue
		}
		artist := "Unknown"
		if len(item.Artists) > 0 && item.Artists[0].Name != "" {
			artist = item.Artists[0].Name
		}
		source := item.Source
		if source == "" {
			source = item.URL
		}
		rating := "safe"
		if item.IsNSFW {
			rating = "nsfw"
		}
		out = append(out, Result{
			URL:    item.URL,
			Source: source,
			Title:  "Waifu.im #" + strconv.Itoa(item.ID),
			Body:   fmt.Sprintf("Rating: %s\nArtist: %s", rating, compactText(artist, 80)),
		})
	}
	return trimResults(dedupeResults(out), args.Amount), nil
}

// ── neko (nekosapi primary, nekos.best fallback) ────────────────────────────

// Neko fetches the requested amount of safe neko images. v1 (neko.js:18-34)
// tries nekosapi first and falls back to nekos.best; both stay rating=safe.
func (c *Client) Neko(ctx context.Context, args Args) ([]Result, error) {
	if out, err := c.nekosAPI(ctx, args.Amount); err == nil && len(out) > 0 {
		return out, nil
	}
	return c.nekosBest(ctx, args.Amount)
}

func (c *Client) nekosAPI(ctx context.Context, amount int) ([]Result, error) {
	endpoint := "https://api.nekosapi.com/v4/images/random?" + url.Values{
		"rating": {"safe"},
		"limit":  {strconv.Itoa(amount)},
	}.Encode()
	var items []struct {
		ID         int    `json:"id"`
		URL        string `json:"url"`
		Rating     string `json:"rating"`
		ArtistName string `json:"artist_name"`
		SourceURL  string `json:"source_url"`
	}
	if err := c.getJSON(ctx, endpoint, &items); err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(items))
	for _, item := range items {
		if item.URL == "" {
			continue
		}
		source := item.SourceURL
		if source == "" {
			source = item.URL
		}
		rating := item.Rating
		if rating == "" {
			rating = "safe"
		}
		artist := item.ArtistName
		if artist == "" {
			artist = "Unknown"
		}
		out = append(out, Result{
			URL:    item.URL,
			Source: source,
			Title:  "NekosAPI #" + strconv.Itoa(item.ID),
			Body:   fmt.Sprintf("Rating: %s\nArtist: %s", rating, compactText(artist, 80)),
		})
	}
	return trimResults(dedupeResults(out), amount), nil
}

func (c *Client) nekosBest(ctx context.Context, amount int) ([]Result, error) {
	return c.nekosBestCategory(ctx, "neko", "Nekos.best", amount)
}

// nekosBestCategory queries one nekos.best category (neko, waifu, ...) and
// labels the results with the real provider name.
func (c *Client) nekosBestCategory(ctx context.Context, category, label string, amount int) ([]Result, error) {
	endpoint := "https://nekos.best/api/v2/" + category + "?" + url.Values{
		"amount": {strconv.Itoa(amount)},
	}.Encode()
	var payload struct {
		Results []struct {
			ArtistName string `json:"artist_name"`
			ArtistHref string `json:"artist_href"`
			SourceURL  string `json:"source_url"`
			URL        string `json:"url"`
		} `json:"results"`
	}
	if err := c.getJSON(ctx, endpoint, &payload); err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(payload.Results))
	for idx, item := range payload.Results {
		if item.URL == "" {
			continue
		}
		source := item.SourceURL
		if source == "" {
			source = item.ArtistHref
		}
		if source == "" {
			source = item.URL
		}
		artist := item.ArtistName
		if artist == "" {
			artist = "Unknown"
		}
		out = append(out, Result{
			URL:    item.URL,
			Source: source,
			Title:  fmt.Sprintf("%s #%d", label, idx+1),
			Body:   "Rating: safe\nArtist: " + compactText(artist, 80),
		})
	}
	return trimResults(dedupeResults(out), amount), nil
}

// nekosLife fetches one SFW waifu image from nekos.life, whose v2 endpoint
// returns a single `{"url":...}` object. One request yields one result; the
// caller must not be told a full batch arrived.
func (c *Client) nekosLife(ctx context.Context) ([]Result, error) {
	var payload struct {
		URL string `json:"url"`
	}
	if err := c.getJSON(ctx, "https://nekos.life/api/v2/img/waifu", &payload); err != nil {
		return nil, err
	}
	if !httpURL(payload.URL) {
		return nil, fmt.Errorf("search: nekos.life URL tidak valid: %q", compactText(payload.URL, 80))
	}
	return []Result{{
		URL:    payload.URL,
		Source: payload.URL, // no landing page is exposed; never invent one
		Title:  "Nekos.life waifu #1",
		Body:   "Rating: safe",
	}}, nil
}

// ── openverse ───────────────────────────────────────────────────────────────

// Openverse searches CC-licensed media (v1 openverse.js:3-15). `page_size`
// caps at 20 upstream; the command layer already bounds Amount to 10.
func (c *Client) Openverse(ctx context.Context, args Args) ([]Result, error) {
	if strings.TrimSpace(args.Text) == "" {
		return nil, nil
	}
	endpoint := "https://api.openverse.org/v1/images/?" + url.Values{
		"q":         {args.Text},
		"page_size": {strconv.Itoa(args.Amount)},
		"page":      {strconv.Itoa(max(1, args.Page))},
	}.Encode()
	var payload struct {
		Results []struct {
			URL               string `json:"url"`
			ForeignLandingURL string `json:"foreign_landing_url"`
			Title             string `json:"title"`
			Provider          string `json:"provider"`
			License           string `json:"license"`
			LicenseVersion    string `json:"license_version"`
			Mature            bool   `json:"mature"`
		} `json:"results"`
	}
	if err := c.getJSON(ctx, endpoint, &payload); err != nil {
		if !hasHTTPStatus(err, http.StatusTooManyRequests) {
			return nil, err
		}
		// Openverse's anonymous quota answers 429. Wikimedia Commons needs no
		// key; return its results instead of a bare rate-limit error.
		fallback, ferr := c.commonsSearch(ctx, args)
		if ferr != nil || len(fallback) == 0 {
			return nil, err
		}
		return fallback, nil
	}
	out := make([]Result, 0, len(payload.Results))
	for _, item := range payload.Results {
		if item.URL == "" {
			continue
		}
		source := item.ForeignLandingURL
		if source == "" {
			source = item.URL
		}
		title := item.Title
		if title == "" {
			title = "Openverse image"
		}
		provider := item.Provider
		if provider == "" {
			provider = "unknown"
		}
		license := strings.TrimSpace(item.License + " " + item.LicenseVersion)
		if license == "" {
			license = "unknown"
		}
		body := fmt.Sprintf("Provider: %s\nLicense: %s", provider, license)
		if item.Mature {
			body += "\nMature: yes"
		}
		out = append(out, Result{
			URL:    item.URL,
			Source: source,
			Title:  compactText(title, 60),
			Body:   body,
		})
	}
	return trimResults(dedupeResults(out), args.Amount), nil
}

// commonsPage / commonsInfo are the Wikimedia Commons Action API shapes used
// by the Openverse rate-limit fallback.
type commonsPage struct {
	PageID    int           `json:"pageid"`
	Title     string        `json:"title"`
	ImageInfo []commonsInfo `json:"imageinfo"`
}

type commonsInfo struct {
	URL            string `json:"url"`
	ThumbURL       string `json:"thumburl"`
	DescriptionURL string `json:"descriptionurl"`
}

// commonsSearch queries Commons file pages without a key. Provenance differs
// from Openverse: results are Commons files, not Openverse's aggregated index,
// so the body names Commons instead of copying an Openverse license claim.
func (c *Client) commonsSearch(ctx context.Context, args Args) ([]Result, error) {
	amount := min(max(1, args.Amount), MaxAmount)
	endpoint := "https://commons.wikimedia.org/w/api.php?" + url.Values{
		"action":       {"query"},
		"format":       {"json"},
		"generator":    {"search"},
		"gsrsearch":    {args.Text},
		"gsrnamespace": {"6"},
		"gsrlimit":     {strconv.Itoa(amount)},
		"gsroffset":    {strconv.Itoa((max(1, args.Page) - 1) * amount)},
		"prop":         {"imageinfo"},
		"iiprop":       {"url"},
		"iiurlwidth":   {"1024"},
	}.Encode()
	var payload struct {
		Query struct {
			Pages map[string]commonsPage `json:"pages"`
		} `json:"query"`
	}
	if err := c.getJSON(ctx, endpoint, &payload); err != nil {
		return nil, err
	}
	pages := make([]commonsPage, 0, len(payload.Query.Pages))
	for _, page := range payload.Query.Pages {
		pages = append(pages, page)
	}
	// pages is a JSON object, so map order is random; pageid keeps it stable.
	sort.Slice(pages, func(i, j int) bool { return pages[i].PageID < pages[j].PageID })
	out := make([]Result, 0, len(pages))
	for _, page := range pages {
		if len(page.ImageInfo) == 0 {
			continue
		}
		info := page.ImageInfo[0]
		imageURL := info.ThumbURL
		if imageURL == "" {
			imageURL = info.URL
		}
		if imageURL == "" {
			continue
		}
		source := info.DescriptionURL
		if source == "" && page.Title != "" {
			source = "https://commons.wikimedia.org/wiki/" +
				url.PathEscape(strings.ReplaceAll(page.Title, " ", "_"))
		}
		title := strings.TrimPrefix(page.Title, "File:")
		if title == "" {
			title = "Wikimedia Commons image"
		}
		out = append(out, Result{
			URL:    imageURL,
			Source: source,
			Title:  compactText(title, 60),
			Body:   "Provider: Wikimedia Commons",
		})
	}
	return trimResults(dedupeResults(out), amount), nil
}

// hasHTTPStatus matches the "HTTP <code>" form used by the shared fetch guard
// (ai/tools) and this package's POST path. There is no typed status error to
// assert on, so the code is matched as a substring.
func hasHTTPStatus(err error, code int) bool {
	return err != nil && strings.Contains(err.Error(), "HTTP "+strconv.Itoa(code))
}

// booruTags normalizes a user query into the booru tag form v1 accepted:
// lowercase, whitespace → underscore, no flags. It does NOT translate or
// "correct" names (v1's translator did that through the AI; this port keeps
// the user's exact words, v1's usedOriginalQueryFallback path).
func booruTags(text string) string {
	clean := strings.ToLower(strings.TrimSpace(text))
	clean = strings.Join(strings.Fields(clean), " ")
	clean = strings.ReplaceAll(clean, " ", "_")
	return clean
}

// booruCandidates ports v1 buildBooruSearchCandidates (providers/utils.js:153-189)
// without the translation prefix: the joined-underscore form, the reversed
// two-word form, then a first-word wildcard. Order is preserved and
// duplicates dropped.
func booruCandidates(text string) []string {
	clean := booruTags(text)
	if clean == "" {
		return nil
	}
	words := strings.Fields(strings.ReplaceAll(clean, "_", " "))
	out := make([]string, 0, 3)
	add := func(v string) {
		if v == "" {
			return
		}
		for _, existing := range out {
			if existing == v {
				return
			}
		}
		out = append(out, v)
	}
	add(clean)
	if len(words) == 2 && !strings.Contains(clean, ":") {
		add(words[1] + "_" + words[0])
	}
	if len(words) > 0 && !strings.Contains(clean, ":") {
		add(words[0] + "*")
	}
	return out
}
