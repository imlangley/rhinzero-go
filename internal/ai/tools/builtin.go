package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
)

// injectBuiltins registers the built-in safe tools into the catalog.
func (c *Catalog) injectBuiltins() {
	builtins := []ai.Tool{
		newWebSearchTool(c),
		newWebFetchTool(c),
		newTimeWIBTool(),
		newUserStatsTool(c),
		newChecklistTool(c),
		newAnimeSearchTool(c),
	}
	for _, t := range builtins {
		c.tools[t.Spec().Name] = t
	}
}

// ── web_search ─────────────────────────────────────────────────────────────

func newWebSearchTool(c *Catalog) ai.Tool {
	return webTool{
		catalog:     c,
		name:        "web_search",
		description: "Search the web for real-time information. Returns SERP titles, URLs, and snippets. Input: {\"query\": string}. Craft investigator keywords, not chat sentences.",
		parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			var args struct {
				Query string `json:"query"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Query) == "" {
				return "", fmt.Errorf("query required")
			}
			var out string
			var err error
			if backend := c.opts.SearchBackend; backend != nil {
				out, err = backend(ctx, args.Query)
			} else {
				out, err = gatewaySearch(ctx, c, args.Query)
			}
			if err != nil {
				return "", err
			}
			if strings.TrimSpace(out) == "" {
				return "", fmt.Errorf("empty SERP for %q", args.Query)
			}
			return truncateRunes(out, 4000), nil
		},
	}
}

// gatewaySearch POSTs the Rhin gateway /search the way v1 does
// (webTools.js:1924-1958): Bearer key, Tavily-shaped body, `data.results` back,
// formatted as SERP text (v1 formatWebResultEntry:1611-1618).
func gatewaySearch(ctx context.Context, c *Catalog, query string) (string, error) {
	if strings.TrimSpace(c.opts.APIBaseURL) == "" {
		return "", fmt.Errorf("API belum di set: RHIN_API_BASE_URL kosong") //nolint:staticcheck // user-facing v1-style hint
	}
	if strings.TrimSpace(c.opts.APIKey) == "" {
		//nolint:staticcheck // v1 exact user-facing phrase
		return "", fmt.Errorf("Search unavailable: RHIN_API_KEY not configured")
	}
	body, err := json.Marshal(map[string]any{
		"model": "tavily", "query": query, "search_type": "web", "max_results": 8,
	})
	if err != nil {
		return "", fmt.Errorf("search encode: %w", err)
	}
	raw, status, err := gatewayPost(ctx, c, "/search", body, 15*time.Second, 1<<20)
	if err != nil {
		if status > 0 {
			//nolint:staticcheck // v1 exact user-facing phrase
			return "", fmt.Errorf("Search failed (%d)", status)
		}
		return "", err
	}
	var parsed struct {
		Results []gatewaySearchResult `json:"results"`
		Data    *struct {
			Results []gatewaySearchResult `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("bad search response: %w", err)
	}
	results := parsed.Results
	if len(results) == 0 && parsed.Data != nil {
		results = parsed.Data.Results
	}
	if len(results) == 0 {
		return "", fmt.Errorf("no useful web results found for %q", query)
	}
	var sb strings.Builder
	for i, r := range results {
		title := strings.TrimSpace(first(r.Title, r.Name, "Result"))
		u := strings.TrimSpace(first(r.URL, r.Link))
		snippet := strings.TrimSpace(first(r.KeyPoints, r.Content, r.Snippet, r.Description))
		fmt.Fprintf(&sb, "%d. %s\n", i+1, title)
		if u != "" {
			fmt.Fprintf(&sb, "   URL: %s\n", u)
		}
		if snippet != "" {
			fmt.Fprintf(&sb, "   Key points: %s\n", snippet)
		}
	}
	return sb.String(), nil
}

type gatewaySearchResult struct {
	Title       string `json:"title"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Link        string `json:"link"`
	KeyPoints   string `json:"key_points"`
	Content     string `json:"content"`
	Snippet     string `json:"snippet"`
	Description string `json:"description"`
}

// gatewayPost does one authenticated POST to the Rhin gateway. The key rides in
// an Authorization header, so errors must never echo URL or body. Returns the
// bounded body and status (0 when no response arrived).
func gatewayPost(ctx context.Context, c *Catalog, path string, body []byte, timeout time.Duration, maxBytes int64) ([]byte, int, error) {
	base := strings.TrimRight(c.opts.APIBaseURL, "/")
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("gateway request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.opts.APIKey)
	client := c.opts.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, resp.StatusCode, fmt.Errorf("gateway response exceeds %d bytes", maxBytes)
	}
	return raw, resp.StatusCode, nil
}

// gatewayFetchContent ports v1 extractWebFetchContent (webTools.js:1801-1811):
// markdown/text/html, plain or nested under content/data, then title+url.
func gatewayFetchContent(raw []byte) (content, title, source string) {
	var d struct {
		Markdown string          `json:"markdown"`
		Text     string          `json:"text"`
		HTML     string          `json:"html"`
		Content  json.RawMessage `json:"content"`
		Title    string          `json:"title"`
		URL      string          `json:"url"`
		Data     *struct {
			Markdown string          `json:"markdown"`
			Text     string          `json:"text"`
			HTML     string          `json:"html"`
			Content  json.RawMessage `json:"content"`
			Title    string          `json:"title"`
			URL      string          `json:"url"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return "", "", ""
	}
	content = first(d.Markdown, d.Text, d.HTML, nestedContent(d.Content))
	if d.Data != nil {
		content = first(content, d.Data.Markdown, d.Data.Text, d.Data.HTML, nestedContent(d.Data.Content))
		title, source = d.Data.Title, d.Data.URL
	}
	title = first(title, d.Title)
	source = first(source, d.URL)
	return content, title, source
}

// nestedContent reads a content field that is either a plain string or an
// object with markdown/text/html (v1 webTools.js:1802-1803,1808-1809).
func nestedContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		Markdown string `json:"markdown"`
		Text     string `json:"text"`
		HTML     string `json:"html"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return first(o.Markdown, o.Text, o.HTML)
	}
	return ""
}

// first returns the first non-empty value (v1 `||` chains).
func first(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ── web_fetch ──────────────────────────────────────────────────────────────

func newWebFetchTool(c *Catalog) ai.Tool {
	return webTool{
		catalog:     c,
		name:        "web_fetch",
		description: "Fetch a web page and return its readable text (tags, scripts, and styles stripped). Input: {\"url\": string}. Use for pages the user shared or the best search hit.",
		parameters:  json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"}},"required":["url"]}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			var args struct {
				URL string `json:"url"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.URL) == "" {
				return "", fmt.Errorf("url required")
			}
			if strings.TrimSpace(c.opts.APIBaseURL) == "" {
				return "", fmt.Errorf("API belum di set: RHIN_API_BASE_URL kosong")
			}
			if strings.TrimSpace(c.opts.APIKey) == "" {
				//nolint:staticcheck // v1 exact user-facing phrase
				return "", fmt.Errorf("Fetch unavailable: RHIN_API_KEY not configured")
			}
			if _, err := ValidatePublicURL(ctx, args.URL, nil); err != nil {
				return "", err
			}
			body, _ := json.Marshal(map[string]any{
				"url": args.URL, "format": "markdown", "max_characters": 0,
			})
			raw, status, err := gatewayPost(ctx, c, "/web/fetch", body, 20*time.Second, 2<<20)
			if err != nil {
				if status > 0 {
					//nolint:staticcheck // v1 exact user-facing phrase
					return "", fmt.Errorf("Fetch failed (%d)", status)
				}
				return "", err
			}
			content, title, source := gatewayFetchContent(raw)
			if strings.TrimSpace(content) != "" {
				out := "Fetched content from " + title + " [url=" + source + "]\n" + content
				return truncateRunes(out, 8000), nil
			}
			// v1 fetchDirectHtmlFallback (webTools.js:1813-1829): gateway gave no
			// readable content, fall back to a direct guarded fetch.
			page, _, ferr := SafeFetch(ctx, c.opts.HTTPClient, args.URL, 1<<20)
			if ferr == nil {
				if text := strings.TrimSpace(extractHTMLText(string(page))); text != "" {
					return truncateRunes(text, 8000), nil
				}
			}
			return "", fmt.Errorf("page had no readable content")
		},
	}
}

// ── get_time_wib ───────────────────────────────────────────────────────────

func newTimeWIBTool() ai.Tool {
	return webTool{
		name:        "get_time_wib",
		description: "Get the current date and time in WIB (Asia/Jakarta). Input: {} (no arguments).",
		parameters:  json.RawMessage(`{"type":"object"}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			now := time.Now().In(composer.JakartaLocation)
			return fmt.Sprintf("Current time: %s (WIB / Asia/Jakarta)", now.Format("2006-01-02 15:04:05 Monday")), nil
		},
	}
}

// ── get_user_stats (DM vs Group privacy boundary) ──────────────────────────

func newUserStatsTool(c *Catalog) ai.Tool {
	return webTool{
		catalog:     c,
		name:        "get_user_stats",
		description: "Get usage statistics for the CURRENT speaker only: XP, total AI chats, and (DM only) plan/credits. Never exposes another user's data. Input: {} (no arguments).",
		parameters:  json.RawMessage(`{"type":"object"}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			if c.opts.DB == nil {
				return "stats unavailable", nil
			}
			p, err := c.opts.DB.GetProfile(ctx, tc.SenderJID)
			if err != nil {
				return "no stats yet for this user", nil
			}
			if tc.IsGroup {
				// Group privacy boundary: only group-local activity is shown;
				// plan/credits/XP never leak into a group chat (v1 boundary).
				var msgCount, commands, stickers int64
				var lastSeen int64
				err := c.opts.DB.QueryRowContext(ctx,
					`SELECT msg_count, commands, stickers, last_seen_at FROM group_member_stats WHERE group_jid = ? AND member_jid = ?`,
					tc.ChatJID, tc.SenderJID).Scan(&msgCount, &commands, &stickers, &lastSeen)
				if err != nil {
					return "no group activity recorded yet", nil
				}
				return fmt.Sprintf("group activity for this member: %d messages, %d commands, %d stickers, last seen %s",
					msgCount, commands, stickers, time.UnixMilli(lastSeen).In(composer.JakartaLocation).Format("2006-01-02 15:04")), nil
			}
			return fmt.Sprintf("plan: %s, credits: %d, xp: %d, total AI chats: %d",
				p.Plan, p.Credits, p.XP, p.AIUsageCount), nil
		},
	}
}

// ── checklist (owner-scoped persistent lists) ─────────────────────────────

var (
	checklistDisplayOnlyRe = regexp.MustCompile(`(?i)\b(draf|draft|preview|cuma tampil|hanya tampil|biar (?:gue|gua|aku) li(?:a|h)at|buat (?:aku|gue|gua) li(?:a|h)at|jangan (?:di)?simpan|jangan simpen|jangan save|tidak disimpan|ga disimpan|gak disimpan|ga usah simpan|gak usah simpan)\b`)
	checklistPersistentRe  = regexp.MustCompile(`(?i)\b(todo|to-do|disimpan|simpan|simpen|save|centang|dicentang|ditandai selesai|dipantau|cek nanti|check nanti|packing list)\b`)
)

func newChecklistTool(c *Catalog) ai.Tool {
	return webTool{
		name:        "checklist",
		description: "HANYA untuk checklist PERSISTEN yang mau disimpan dan dicentang nanti (todo, daftar belanja yang mau dipantau, packing list). Kalau user cuma minta list ditampilkan di chat, jawab teks biasa dan jangan gunakan tool. Ekstrak judul dan item konkret; jika tidak ada item, jangan buat checklist kosong.",
		parameters:  json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"},"items":{"type":"array","items":{"type":"string"}}},"required":["title","items"]}`),
		run: func(ctx context.Context, _ *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			if c.opts.DB == nil {
				return "checklist unavailable", fmt.Errorf("checklist store unavailable")
			}
			if checklistDisplayOnlyRe.MatchString(tc.UserText) || !checklistPersistentRe.MatchString(tc.UserText) {
				return "display-only request: do not persist; answer with a plain-text list", nil
			}
			var args struct {
				Title string   `json:"title"`
				Items []string `json:"items"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil {
				return "invalid checklist arguments", fmt.Errorf("invalid checklist arguments")
			}
			args.Title = strings.TrimSpace(args.Title)
			for i := range args.Items {
				args.Items[i] = strings.TrimSpace(args.Items[i])
			}
			if args.Title == "" || len([]rune(args.Title)) > 120 || len(args.Items) == 0 || len(args.Items) > 50 {
				return "invalid checklist title or items", fmt.Errorf("invalid checklist title or items")
			}
			for _, item := range args.Items {
				if item == "" || len([]rune(item)) > 200 {
					return "invalid checklist item", fmt.Errorf("invalid checklist item")
				}
			}
			list, err := c.opts.DB.CreateChecklist(ctx, tc.SenderJID, args.Title, args.Items, time.Now().UnixMilli())
			if err != nil {
				return "checklist could not be saved", err
			}
			return fmt.Sprintf("saved checklist %s", list.ChecklistID), nil
		},
	}
}

// ── anime_search (AniList primary, Kitsu fallback) ─────────────────────────

// Provider endpoints are constants: runtime config must not be able to point
// these authenticated-looking tool calls at another host. Tests inject a
// RoundTripper + package-private lookupIP only; redirects stay SSRF-guarded.
const (
	anilistEndpoint      = "https://graphql.anilist.co"
	kitsuEndpoint        = "https://kitsu.io/api/edge"
	catalogTimeout       = 15 * time.Second
	catalogResponseBytes = 256 << 10
	catalogErrorBytes    = 4 << 10
	catalogMaxResults    = 6
)

// errAniListGraphQL marks semantic GraphQL errors: unlike a transport/status
// failure those are reported, not hidden behind a provider fallback.
var errAniListGraphQL = errors.New("anilist GraphQL error")

// v1 anilistSearchMedia: Page(perPage:3), isAdult:false, SEARCH_MATCH.
const anilistSearchQuery = `query ($search: String) {
  anime: Page(perPage:3) { media(search: $search, type: ANIME, isAdult:false, sort:SEARCH_MATCH) { id title { romaji english } format seasonYear startDate { year } averageScore siteUrl } }
  manga: Page(perPage:3) { media(search: $search, type: MANGA, isAdult:false, sort:SEARCH_MATCH) { id title { romaji english } format seasonYear startDate { year } averageScore siteUrl } }
}`

func newAnimeSearchTool(c *Catalog) ai.Tool {
	return webTool{
		catalog:     c,
		name:        "anime_search",
		description: "Search anime or manga using AniList, with Kitsu fallback. Input: {\"query\": string}.",
		parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`),
		spec:        ai.ToolSpec{MaxSuccessPerTurn: 2},
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			var args struct {
				Query string `json:"query"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Query) == "" {
				return "", fmt.Errorf("query required")
			}
			results, err := searchAniList(ctx, c, args.Query)
			if errors.Is(err, errAniListGraphQL) {
				return "", err
			}
			if err == nil && len(results) > 0 {
				return formatAnimeResults(results), nil
			}
			// Transport/status failures fall back (v1 withAniListFallback).
			kitsuResults, kitsuErr := searchKitsu(ctx, c, args.Query)
			if len(kitsuResults) > 0 {
				return formatAnimeResults(kitsuResults), nil
			}
			var errs []error
			if err != nil {
				errs = append(errs, fmt.Errorf("anilist: %w", err))
			}
			if kitsuErr != nil {
				errs = append(errs, fmt.Errorf("kitsu: %w", kitsuErr))
			}
			if len(errs) > 0 {
				return "", errors.Join(errs...)
			}
			return "No results found.", nil
		},
	}
}

type animeResult struct {
	title, kind, year, score, url string
}

type providerGQLError struct {
	Message string `json:"message"`
}

type anilistMedia struct {
	ID    int `json:"id"`
	Title struct {
		Romaji  string `json:"romaji"`
		English string `json:"english"`
	} `json:"title"`
	Format     string `json:"format"`
	SeasonYear *int   `json:"seasonYear"`
	StartDate  struct {
		Year *int `json:"year"`
	} `json:"startDate"`
	AverageScore *int   `json:"averageScore"`
	SiteURL      string `json:"siteUrl"`
}

func searchAniList(ctx context.Context, c *Catalog, query string) ([]animeResult, error) {
	body, _ := json.Marshal(map[string]any{
		"query":     anilistSearchQuery,
		"variables": map[string]string{"search": query},
	})
	resp, status, err := publicJSONRequest(ctx, c, http.MethodPost, anilistEndpoint, body, catalogResponseBytes)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("anilist HTTP %d: %s", status, providerErrorDetail(resp, catalogErrorBytes))
	}
	var wire struct {
		Data struct {
			Anime *struct {
				Media []anilistMedia `json:"media"`
			} `json:"anime"`
			Manga *struct {
				Media []anilistMedia `json:"media"`
			} `json:"manga"`
		} `json:"data"`
		Errors []providerGQLError `json:"errors"`
	}
	if err := json.Unmarshal(resp, &wire); err != nil {
		return nil, fmt.Errorf("anilist response: %w", err)
	}
	if len(wire.Errors) > 0 {
		return nil, fmt.Errorf("%w: %s", errAniListGraphQL, sanitizeProviderDetail(wire.Errors[0].Message, catalogErrorBytes))
	}
	var out []animeResult
	if x := wire.Data.Anime; x != nil {
		out = append(out, anilistResults(x.Media, "anime")...)
	}
	if x := wire.Data.Manga; x != nil {
		out = append(out, anilistResults(x.Media, "manga")...)
	}
	if len(out) > catalogMaxResults {
		out = out[:catalogMaxResults]
	}
	return out, nil
}

func anilistResults(media []anilistMedia, kind string) []animeResult {
	var out []animeResult
	for _, m := range media {
		if len(out) >= catalogMaxResults/2 {
			break
		}
		title := first(m.Title.Romaji, m.Title.English)
		if title == "" {
			continue
		}
		year := ""
		if m.SeasonYear != nil {
			year = strconv.Itoa(*m.SeasonYear)
		}
		if year == "" && m.StartDate.Year != nil {
			year = strconv.Itoa(*m.StartDate.Year)
		}
		score := ""
		if m.AverageScore != nil {
			score = score010(float64(*m.AverageScore))
		}
		label := strings.ToLower(m.Format)
		if label == "" {
			label = kind
		}
		out = append(out, animeResult{title: title, kind: label, year: year, score: score, url: m.SiteURL})
	}
	return out
}

func searchKitsu(ctx context.Context, c *Catalog, query string) ([]animeResult, error) {
	var out []animeResult
	var errs []error
	for _, kind := range []string{"anime", "manga"} {
		u := kitsuEndpoint + "/" + kind + "?filter[text]=" + url.QueryEscape(query) + "&page[limit]=3"
		reqCtx, cancel := context.WithTimeout(ctx, catalogTimeout)
		body, status, err := publicJSONRequest(reqCtx, c, http.MethodGet, u, nil, catalogResponseBytes)
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("kitsu %s: %w", kind, err))
			continue
		}
		if status < 200 || status >= 300 {
			errs = append(errs, fmt.Errorf("kitsu %s HTTP %d: %s", kind, status, providerErrorDetail(body, catalogErrorBytes)))
			continue
		}
		var wire struct {
			Data []struct {
				ID         string `json:"id"`
				Attributes struct {
					Title         string `json:"canonicalTitle"`
					StartDate     string `json:"startDate"`
					EpisodeCount  *int   `json:"episodeCount"`
					ChapterCount  *int   `json:"chapterCount"`
					AverageRating string `json:"averageRating"`
					Slug          string `json:"slug"`
				} `json:"attributes"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			errs = append(errs, fmt.Errorf("kitsu %s response: %w", kind, err))
			continue
		}
		for _, d := range wire.Data {
			title := strings.TrimSpace(d.Attributes.Title)
			if title == "" || len(out) >= catalogMaxResults {
				continue
			}
			y := ""
			if len(d.Attributes.StartDate) >= 4 {
				y = d.Attributes.StartDate[:4]
			}
			r := animeResult{title: title, kind: kind, year: y, score: score010(parseKitsuScore(d.Attributes.AverageRating))}
			if kind == "anime" && d.Attributes.EpisodeCount != nil {
				r.kind += fmt.Sprintf(" · %d eps", *d.Attributes.EpisodeCount)
			}
			if kind == "manga" && d.Attributes.ChapterCount != nil {
				r.kind += fmt.Sprintf(" · %d ch", *d.Attributes.ChapterCount)
			}
			r.url = kitsuURL(kind, d.ID, d.Attributes.Slug)
			out = append(out, r)
		}
	}
	if len(out) > 0 {
		return out, nil
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return nil, errors.New("kitsu returned no usable result")
}

var kitsuSlugRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,120}$`)

func kitsuURL(kind, id, slug string) string {
	if kitsuSlugRe.MatchString(slug) {
		return "https://kitsu.io/" + kind + "/" + slug
	}
	if n, err := strconv.ParseUint(id, 10, 64); err == nil && n > 0 {
		return "https://kitsu.io/" + kind + "/" + id
	}
	return ""
}

// parseKitsuScore returns Kitsu's 0..100 averageRating unchanged; no score
// (empty, malformed, out of range) stays empty rather than becoming 0.0.
func parseKitsuScore(raw string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || v <= 0 || v > 100 {
		return 0
	}
	return v
}

// score010 converts a 0..100 provider score to a 0..10 one-decimal string.
func score010(v float64) string {
	if v <= 0 || v > 100 {
		return ""
	}
	return strconv.FormatFloat(v/10, 'f', 1, 64)
}

// publicJSONRequest is the shared bounded GET/POST for the fixed anime hosts.
// It uses the public client factory (dial-time public-IP pin, proxy/TLS dial
// disabled) and re-validates every redirect with the same policy plus the
// package-private lookup seam. Non-2xx bodies come back for bounded error
// detail; no URL or raw body is echoed.
func publicJSONRequest(ctx context.Context, c *Catalog, method, rawURL string, body []byte, maxBytes int) ([]byte, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, fmt.Errorf("anime: %w", err)
	}
	if _, err := ValidatePublicURL(ctx, rawURL, c.lookupIP); err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bytes.NewReader(body))
	if err != nil {
		return nil, 0, errors.New("anime: invalid request URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	client := NewPublicHTTPClient(c.opts.HTTPClient)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > MaxRedirectHops {
			return fmt.Errorf("tools: redirect chain exceeded %d hops", MaxRedirectHops)
		}
		_, err := ValidatePublicURL(req.Context(), req.URL.String(), c.lookupIP)
		return err
	}
	defer closeOwnedTransport(client.Transport)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("anime request: %w", sanitizeURLError(err))
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("anime read: %w", err)
	}
	if len(out) > maxBytes {
		return nil, resp.StatusCode, fmt.Errorf("anime response exceeded %d bytes", maxBytes)
	}
	return out, resp.StatusCode, nil
}

// providerErrorDetail reads only known error fields, never the raw body, and
// bounds/collapses the text so an upstream cannot inject a huge error string.
func providerErrorDetail(raw []byte, max int) string {
	var d struct {
		Errors  []providerGQLError `json:"errors"`
		Message string             `json:"message"`
		Title   string             `json:"title"`
		Detail  string             `json:"detail"`
	}
	if json.Unmarshal(raw, &d) == nil {
		if len(d.Errors) > 0 && d.Errors[0].Message != "" {
			return sanitizeProviderDetail(d.Errors[0].Message, max)
		}
		if s := first(d.Message, d.Title, d.Detail); s != "" {
			return sanitizeProviderDetail(s, max)
		}
	}
	return "provider gave no error detail"
}

func sanitizeProviderDetail(s string, max int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > max {
		r = r[:max]
	}
	return string(r)
}

func formatAnimeResults(results []animeResult) string {
	var b strings.Builder
	for i, r := range results {
		fmt.Fprintf(&b, "%d. %s (%s", i+1, r.title, r.kind)
		if r.year != "" {
			fmt.Fprintf(&b, " %s", r.year)
		}
		if r.score != "" {
			fmt.Fprintf(&b, ", score %s", r.score)
		}
		b.WriteString(")")
		if r.url != "" {
			fmt.Fprintf(&b, "\n   %s", r.url)
		}
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

// ── shared plumbing ────────────────────────────────────────────────────────

// webTool is the shared shape for the built-in tools: spec + run function
// bound to the owning Catalog (for HTTP client / search backend / budget).
type webTool struct {
	catalog     *Catalog
	name        string
	description string
	parameters  json.RawMessage
	spec        ai.ToolSpec
	run         func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error)
}

// Spec implements ai.Tool.
func (w webTool) Spec() ai.ToolSpec {
	s := ai.ToolSpec{
		Name:        w.name,
		Description: w.description,
		Parameters:  w.parameters,
		SafeBroadly: true,
	}
	if w.spec.MaxSuccessPerTurn > 0 {
		s.MaxSuccessPerTurn = w.spec.MaxSuccessPerTurn
	}
	return s
}

// Execute implements ai.Tool. Errors become IsError tool results (the model
// sees the failure; the PEL loop keeps running).
func (w webTool) Execute(ctx context.Context, tc ai.ToolContext, rawArgs json.RawMessage) (ai.ToolResult, error) {
	out, err := w.run(ctx, w.catalog, tc, rawArgs)
	if err != nil {
		return ai.ToolResult{Content: "Tool failed: " + err.Error(), IsError: true}, nil
	}
	return ai.ToolResult{Content: out}, nil
}

// ── HTML text extraction (pure stdlib, v1 tag-stripper port) ───────────────

var (
	scriptRe = regexp.MustCompile(`(?is)<(script|style|noscript)\b[^>]*>.*?</script\s*>|<(script|style|noscript)\b[^>]*/>`)
	tagRe    = regexp.MustCompile(`<[^>]*>`)
	spaceRe  = regexp.MustCompile(`[ \t]{2,}`)
	nlRe     = regexp.MustCompile(`\n{3,}`)
)

func extractHTMLText(page string) string {
	page = scriptRe.ReplaceAllString(page, " ")
	page = tagRe.ReplaceAllString(page, " ")
	page = html.UnescapeString(page)
	page = strings.ReplaceAll(page, "\r", "")
	page = nlRe.ReplaceAllString(page, "\n\n")
	page = spaceRe.ReplaceAllString(page, " ")
	return strings.TrimSpace(page)
}
