package search

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// This file ports public JSON providers through canonical RhinAPI contracts.

// ── safebooru ───────────────────────────────────────────────────────────────

// Safebooru uses the canonical search.image contract. The service keeps the
// original image_url and exposes sample_url separately; prefer the sample to
// avoid turning a lightweight image search into an original-file download.
func (c *Client) Safebooru(ctx context.Context, args Args) ([]Result, error) {
	if strings.TrimSpace(args.Text) == "" {
		return nil, nil
	}
	if err := c.requireRhinAPI(); err != nil {
		return nil, err
	}
	page := max(1, args.Page)
	var posts []rhinAPICanonicalItem
	for _, tags := range booruCandidates(args.Text) {
		params := url.Values{
			"q":      {tags},
			"source": {"safebooru"},
			"page":   {strconv.Itoa(page)},
			"limit":  {strconv.Itoa(args.Amount)},
			"safety": {"sfw"},
		}
		var data struct {
			Items json.RawMessage `json:"items"`
		}
		_, err := c.RhinAPI.Get(ctx, "/v1/search/image", params, int64(maxJSONBytes), &data)
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			if isRhinAPINotFound(err) {
				continue
			}
			return nil, err
		}
		var candidate []rhinAPICanonicalItem
		if err := decodeRhinAPIList(data.Items, &candidate); err != nil {
			return nil, err
		}
		if len(candidate) > len(posts) {
			posts = candidate
		}
		if len(posts) >= args.Amount {
			break
		}
	}
	out := make([]Result, 0, len(posts))
	for _, post := range posts {
		// Recheck the upstream rating before making a safety claim; missing
		// provenance is never treated as safe.
		if !safebooruSafeRating(rhinAPIFieldString(post.Fields, "rating")) {
			continue
		}
		imageURL := rhinAPIFieldString(post.Fields, "sample_url")
		if !httpURL(imageURL) {
			imageURL = rhinAPIFieldString(post.Fields, "image_url")
		}
		if !httpURL(imageURL) {
			continue
		}
		source := strings.TrimSpace(post.URL)
		if !httpURL(source) {
			if id := strings.TrimSpace(post.ID); id != "" {
				source = "https://safebooru.org/index.php?page=post&s=view&id=" + url.QueryEscape(id)
			}
		}
		title := "Safebooru"
		if id := strings.TrimSpace(post.ID); id != "" {
			title += " #" + id
		}
		out = append(out, Result{
			URL:    imageURL,
			Source: source,
			Title:  title,
			Body:   safebooruResultBody(post.Title),
		})
	}
	return trimResults(dedupeResults(out), args.Amount), nil
}

// safebooruResultBody formats the tag list on whole-tag boundaries so the
// caption never cuts a tag in the middle, and reports how many tags were left
// out instead of silently dropping them.
func safebooruResultBody(rawTags string) string {
	const maxTags = 8
	const maxRunes = 120
	tags := strings.Fields(rawTags)
	if len(tags) == 0 {
		return captionRating("safe")
	}
	shown := make([]string, 0, maxTags)
	used := 0
	limit := len(tags)
	if limit > maxTags {
		limit = maxTags
	}
	for _, tag := range tags[:limit] {
		add := len([]rune(tag))
		if len(shown) > 0 {
			add += 2 // ", "
		}
		if used+add > maxRunes {
			break
		}
		shown = append(shown, tag)
		used += add
	}
	if len(shown) == 0 {
		shown = append(shown, compactText(tags[0], maxRunes))
	}
	line := strings.Join(shown, ", ")
	if len(shown) < len(tags) {
		line += fmt.Sprintf(" (+%d lainnya)", len(tags)-len(shown))
	}
	return captionRating("safe") + "\n" + captionFact("Tag", line)
}

// safebooruSafeRating accepts the gateway's canonical SFW rating values:
// legacy numeric 0 plus the string forms emitted by the Safebooru adapter.
// Missing or unknown ratings stay fail-closed.
func safebooruSafeRating(rating string) bool {
	switch strings.ToLower(strings.TrimSpace(rating)) {
	case "0", "g", "general", "safe":
		return true
	}
	return false
}

// ── shared RhinAPI canonical helpers ────────────────────────────────────────

type rhinAPICanonicalItem struct {
	ID     string         `json:"id"`
	Title  string         `json:"title"`
	URL    string         `json:"url"`
	Poster string         `json:"poster"`
	Fields map[string]any `json:"fields"`
}

func rhinAPIFieldString(fields map[string]any, key string) string {
	v, ok := fields[key]
	if !ok {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		return ""
	}
}

func rhinAPIFieldInt64(fields map[string]any, key string) int64 {
	v, ok := fields[key]
	if !ok {
		return 0
	}
	switch x := v.(type) {
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	default:
		return 0
	}
}

func rhinAPIFieldBool(fields map[string]any, key string) (bool, bool) {
	v, ok := fields[key]
	if !ok {
		return false, false
	}
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(x))
		return b, err == nil
	default:
		return false, false
	}
}

// ── danbooru ────────────────────────────────────────────────────────────────

// danbooruRatingsAllowed is the SAFE default: only general posts leave this
// provider unless the caller opted in explicitly.
//
// Security deviation from v1 (documented, not blind parity): v1 treated
// Danbooru's single-letter "s" as safe, but modern Danbooru uses "s" for
// sensitive ("s" is safe only on Safebooru/Moebooru). Keeping "s" here could
// smuggle sensitive posts into a SAFE request, so it is deliberately excluded.
// The service currently filters SAFE Danbooru to "g" only; the bot keeps the
// broader textual general/safe forms while still failing closed.
var danbooruRatingsAllowed = map[string]bool{"g": true, "general": true, "safe": true}

// Danbooru searches via RhinAPI search.image source=danbooru. Candidate tag
// forms are query variants (exact user intent), not provider retries; the
// service owns provider fallback.
func (c *Client) Danbooru(ctx context.Context, args Args, allowNSFW bool) ([]Result, error) {
	if strings.TrimSpace(args.Text) == "" {
		return nil, nil
	}
	if err := c.requireRhinAPI(); err != nil {
		return nil, err
	}
	page := max(1, args.Page)
	var posts []rhinAPICanonicalItem
	for _, tags := range booruCandidates(args.Text) {
		q := tags
		if !allowNSFW {
			q = "rating:general " + q
		}
		params := url.Values{
			"q":      {q},
			"source": {"danbooru"},
			"page":   {strconv.Itoa(page)},
			"limit":  {strconv.Itoa(args.Amount)},
		}
		if !allowNSFW {
			params.Set("safety", "sfw")
		}
		var data struct {
			Items json.RawMessage `json:"items"`
		}
		_, err := c.RhinAPI.Get(ctx, "/v1/search/image", params, int64(maxJSONBytes), &data)
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			// Only a valid empty/not_found result may advance to another query
			// variant. Quota, transport, auth and schema failures propagate once.
			if isRhinAPINotFound(err) {
				continue
			}
			return nil, err
		}
		var candidate []rhinAPICanonicalItem
		if err := decodeRhinAPIList(data.Items, &candidate); err != nil {
			return nil, err
		}
		if len(candidate) > len(posts) {
			posts = candidate
		}
		if len(posts) >= args.Amount {
			break
		}
	}
	out := make([]Result, 0, len(posts))
	for _, post := range posts {
		rating := rhinAPIFieldString(post.Fields, "rating")
		if !allowNSFW && !danbooruRatingsAllowed[strings.ToLower(rating)] {
			continue
		}
		imageURL := rhinAPIFieldString(post.Fields, "image_url")
		if !httpURL(imageURL) {
			continue
		}
		id := strings.TrimSpace(post.ID)
		source := strings.TrimSpace(post.URL)
		if !httpURL(source) && id != "" {
			source = "https://danbooru.donmai.us/posts/" + id
		}
		title := "Danbooru #" + id
		if id == "" {
			title = "Danbooru"
		}
		out = append(out, Result{
			URL:    imageURL,
			Source: source,
			Title:  title,
			Body: strings.Join([]string{
				captionRating(ratingLabel(rating)),
				captionFact("Skor", strconv.FormatInt(rhinAPIFieldInt64(post.Fields, "score"), 10)),
				captionFact("Tag", compactText(post.Title, 110)),
			}, "\n"),
		})
	}
	return trimResults(dedupeResults(out), args.Amount), nil
}

// captionFact writes one caption line in the shared "- *Label*: value" style.
func captionFact(label, value string) string {
	return "- *" + label + "*: " + value
}

// captionRating names a content rating for readers; the raw token keeps
// driving the filters.
func captionRating(rating string) string {
	labels := map[string]string{
		"safe": "Aman", "sensitive": "Sensitif", "questionable": "Cukup dewasa",
		"explicit": "Dewasa", "nsfw": "Dewasa",
	}
	label, ok := labels[strings.ToLower(strings.TrimSpace(rating))]
	if !ok {
		label = "Tidak diketahui"
	}
	return captionFact("Konten", label)
}

// ratingLabel renders Danbooru's single-letter rating for readers. Modern
// Danbooru uses g=general, s=sensitive, q=questionable, e=explicit; "s" is NOT
// safe here (unlike Safebooru/Moebooru).
func ratingLabel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "g", "general", "safe":
		return "safe"
	case "s", "sensitive":
		return "sensitive"
	case "q", "questionable":
		return "questionable"
	case "e", "explicit":
		return "explicit"
	default:
		return "unknown"
	}
}

// ── waifu.im / neko random.item ─────────────────────────────────────────────

type rhinAPIRandomItem struct {
	Source   string         `json:"source"`
	ImageURL string         `json:"image_url"`
	URL      string         `json:"url"`
	Title    string         `json:"title"`
	Text     string         `json:"text"`
	Fields   map[string]any `json:"fields"`
}

func (c *Client) rhinAPIRandomItems(ctx context.Context, params url.Values) ([]rhinAPIRandomItem, string, error) {
	if err := c.requireRhinAPI(); err != nil {
		return nil, "", err
	}
	var raw json.RawMessage
	meta, err := c.RhinAPI.Get(ctx, "/v1/random/item", params, int64(maxJSONBytes), &raw)
	if err != nil {
		if isRhinAPINotFound(err) {
			return []rhinAPIRandomItem{}, "", nil
		}
		return nil, "", err
	}
	var env struct {
		Source   string          `json:"source"`
		ImageURL string          `json:"image_url"`
		URL      string          `json:"url"`
		Title    string          `json:"title"`
		Text     string          `json:"text"`
		Fields   map[string]any  `json:"fields"`
		Items    json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, "", errMissingData
	}
	trimmed := strings.TrimSpace(string(env.Items))
	if trimmed != "" && trimmed != "null" {
		var items []rhinAPIRandomItem
		if err := decodeRhinAPIList(env.Items, &items); err != nil {
			return nil, "", err
		}
		return items, meta.Provider, nil
	}
	if strings.TrimSpace(env.ImageURL) == "" && strings.TrimSpace(env.URL) == "" {
		return nil, "", errMissingData
	}
	return []rhinAPIRandomItem{{
		Source: env.Source, ImageURL: env.ImageURL, URL: env.URL,
		Title: env.Title, Text: env.Text, Fields: env.Fields,
	}}, meta.Provider, nil
}

func rhinAPIRandomArtist(fields map[string]any) string {
	artist := rhinAPIFieldString(fields, "artist")
	if artist == "" || strings.EqualFold(artist, "by rhinzu") || strings.EqualFold(artist, "unknown") {
		return ""
	}
	return artist
}

// rhinAPIRandomRating enforces the random.item safety contract. SFW requests
// fail closed unless the response proves a safe rating, an explicit nsfw=false
// flag, or comes from a known SFW-only provider policy. Unknown provenance is
// never labeled safe.
func rhinAPIRandomRating(fields map[string]any, provider, source string, allowNSFW bool) (string, bool) {
	rating := strings.ToLower(rhinAPIFieldString(fields, "rating"))
	nsfwFlag, hasNSFW := rhinAPIFieldBool(fields, "nsfw")
	if allowNSFW {
		if rating != "" {
			return rating, true
		}
		if hasNSFW {
			if nsfwFlag {
				return "nsfw", true
			}
			return "safe", true
		}
		return "unknown", true
	}
	if hasNSFW && nsfwFlag {
		return "", false
	}
	if rating != "" {
		if !rhinAPIRandomSafeRating(provider, source, rating) {
			return "", false
		}
		return rating, true
	}
	if hasNSFW && !nsfwFlag {
		return "safe", true
	}
	if rhinAPIRandomProviderSFW(provider, source) {
		return "safe", true
	}
	return "", false
}

// rhinAPIRandomSafeRating is intentionally separate from Danbooru's rating
// taxonomy. random.item providers expose "safe" (or an nsfw bool); Danbooru's
// "s" means sensitive there and must never be accepted as safe here either.
func rhinAPIRandomSafeRating(provider, source, rating string) bool {
	if rating != "safe" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "waifu-im":
		return source == "waifu"
	case "nekosapi":
		return source == "neko"
	case "nekos-best", "nekos-life":
		return source == "waifu" || source == "neko"
	default:
		return false
	}
}

func rhinAPIRandomProviderSFW(provider, source string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "waifu-im", "nekos-life":
		return source == "waifu"
	case "nekosapi":
		return source == "neko"
	case "nekos-best":
		return source == "waifu" || source == "neko"
	default:
		return false
	}
}

// rhinAPIRandomTitle prefers the canonical item title when the gateway sends
// one, else builds a neutral kind+id label. Gateway provider names are never
// exposed to the user.
func rhinAPIRandomTitle(item rhinAPIRandomItem, kind string, idx int) string {
	title := strings.TrimSpace(item.Title)
	if title != "" && !strings.EqualFold(title, "unknown") && !strings.EqualFold(title, "by rhinzu") {
		return compactText(title, 60)
	}
	id := strings.TrimSpace(rhinAPIFieldString(item.Fields, "id"))
	if id == "" {
		id = strconv.Itoa(idx + 1)
	}
	label := "Waifu"
	if kind == "neko" {
		label = "Neko"
	}
	return label + " #" + id
}

// WaifuIm fetches random images by tag through RhinAPI random.item source=waifu.
// An empty user tag omits `tags` so the service default (waifu) and fallback
// providers without tag support stay eligible; an explicit tag is sent exactly
// and never silently dropped by a fallback provider.
func (c *Client) WaifuIm(ctx context.Context, args Args, allowNSFW bool) ([]Result, error) {
	params := url.Values{
		"source": {"waifu"},
		"count":  {strconv.Itoa(args.Amount)},
		"nsfw":   {strconv.FormatBool(allowNSFW)},
	}
	if tag := strings.TrimSpace(args.Text); tag != "" {
		params.Set("tags", tag)
	}
	items, provider, err := c.rhinAPIRandomItems(ctx, params)
	if err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(items))
	for i, item := range items {
		imageURL := strings.TrimSpace(item.ImageURL)
		if !httpURL(imageURL) {
			continue
		}
		fields := item.Fields
		rating, ok := rhinAPIRandomRating(fields, provider, "waifu", allowNSFW)
		if !ok {
			continue
		}
		source := strings.TrimSpace(item.URL)
		if source == "" {
			source = imageURL
		}
		body := captionRating(rating)
		if artist := compactText(rhinAPIRandomArtist(fields), 80); artist != "" {
			body += "\n" + captionFact("Pembuat", artist)
		}
		out = append(out, Result{
			URL:    imageURL,
			Source: source,
			Title:  rhinAPIRandomTitle(item, "waifu", i),
			Body:   body,
		})
	}
	return trimResults(dedupeResults(out), args.Amount), nil
}

// Neko fetches safe random neko images through RhinAPI random.item source=neko;
// provider fallback (nekosapi/nekos.best/etc) is owned by the service.
func (c *Client) Neko(ctx context.Context, args Args) ([]Result, error) {
	params := url.Values{
		"source": {"neko"},
		"count":  {strconv.Itoa(args.Amount)},
	}
	items, provider, err := c.rhinAPIRandomItems(ctx, params)
	if err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(items))
	for i, item := range items {
		imageURL := strings.TrimSpace(item.ImageURL)
		if !httpURL(imageURL) {
			continue
		}
		fields := item.Fields
		rating, ok := rhinAPIRandomRating(fields, provider, "neko", false)
		if !ok {
			continue
		}
		source := strings.TrimSpace(item.URL)
		if source == "" {
			source = imageURL
		}
		body := captionRating(rating)
		if artist := compactText(rhinAPIRandomArtist(fields), 80); artist != "" {
			body += "\n" + captionFact("Pembuat", artist)
		}
		out = append(out, Result{
			URL:    imageURL,
			Source: source,
			Title:  rhinAPIRandomTitle(item, "neko", i),
			Body:   body,
		})
	}
	return trimResults(dedupeResults(out), args.Amount), nil
}

// ── openverse (+ service-owned Wikimedia Commons fallback) ─────────────────

// Openverse searches CC-licensed media through RhinAPI search.image
// source=openverse. No safety param is sent (existing Openverse has no explicit
// SFW filter). The service owns the Openverse→Wikimedia Commons fallback; the
// response meta.Provider keeps the body honest about which index answered.
func (c *Client) Openverse(ctx context.Context, args Args) ([]Result, error) {
	if strings.TrimSpace(args.Text) == "" {
		return nil, nil
	}
	if err := c.requireRhinAPI(); err != nil {
		return nil, err
	}
	params := url.Values{
		"q":      {args.Text},
		"source": {"openverse"},
		"page":   {strconv.Itoa(max(1, args.Page))},
		"limit":  {strconv.Itoa(args.Amount)},
	}
	var data struct {
		Items json.RawMessage `json:"items"`
	}
	meta, err := c.RhinAPI.Get(ctx, "/v1/search/image", params, int64(maxJSONBytes), &data)
	if err != nil {
		if isRhinAPINotFound(err) {
			return []Result{}, nil
		}
		return nil, err
	}
	var items []rhinAPICanonicalItem
	if err := decodeRhinAPIList(data.Items, &items); err != nil {
		return nil, err
	}
	wikimedia := strings.EqualFold(strings.TrimSpace(meta.Provider), "wikimedia-commons")
	out := make([]Result, 0, len(items))
	for _, item := range items {
		fields := item.Fields
		if wikimedia {
			imageURL := rhinAPIFieldString(fields, "thumbnail_url")
			if !httpURL(imageURL) {
				imageURL = rhinAPIFieldString(fields, "image_url")
			}
			if !httpURL(imageURL) {
				continue
			}
			source := strings.TrimSpace(rhinAPIFieldString(fields, "source_url"))
			if source == "" {
				source = strings.TrimSpace(item.URL)
			}
			title := strings.TrimSpace(item.Title)
			if source == "" && title != "" {
				fileTitle := title
				if !strings.HasPrefix(strings.ToLower(fileTitle), "file:") {
					fileTitle = "File:" + fileTitle
				}
				source = "https://commons.wikimedia.org/wiki/" +
					url.PathEscape(strings.ReplaceAll(fileTitle, " ", "_"))
			}
			if title == "" {
				title = "Gambar"
			}
			out = append(out, Result{
				URL:    imageURL,
				Source: source,
				Title:  compactText(title, 60),
			})
			continue
		}
		imageURL := rhinAPIFieldString(fields, "image_url")
		if !httpURL(imageURL) {
			continue
		}
		source := strings.TrimSpace(rhinAPIFieldString(fields, "source_url"))
		if source == "" {
			source = strings.TrimSpace(item.URL)
		}
		if source == "" {
			source = imageURL
		}
		title := strings.TrimSpace(item.Title)
		if title == "" {
			title = "Gambar"
		}
		license := strings.TrimSpace(strings.Join([]string{
			rhinAPIFieldString(fields, "license"),
			rhinAPIFieldString(fields, "license_version"),
		}, " "))
		if strings.EqualFold(license, "unknown") {
			license = ""
		}
		body := ""
		if license != "" {
			body = captionFact("Lisensi", license)
		}
		if mature, ok := rhinAPIFieldBool(fields, "mature"); ok && mature {
			if body != "" {
				body += "\n"
			}
			body += captionFact("Konten dewasa", "Ya")
		}
		out = append(out, Result{
			URL:    imageURL,
			Source: source,
			Title:  compactText(title, 60),
			Body:   body,
		})
	}
	return trimResults(dedupeResults(out), args.Amount), nil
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
