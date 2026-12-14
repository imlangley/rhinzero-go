package tools

// web_fetch — v1 WEB_FETCH_TOOL + executeSingleWebFetch/executeWebFetch
// (webTools.js:253-294, 2146-2287). One URL or a bounded list of URLs go to
// the Rhin gateway /web/fetch; every page is attributed to its own URL and
// failures stay explicit. URL validation is stricter than v1: each original
// URL is checked before the authenticated batch (no private target is
// smuggled in among valid ones) and the direct HTML fallback uses SafeFetch's
// pinned-IP transport. A concrete upstream 5xx or transport failure is
// recovered with one bounded direct SafeFetch; gateway 4xx auth/rate-limit and
// caller cancel are never bypassed.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

const (
	webFetchDefaultModel   = "tavily"
	webFetchDefaultURLsMax = 5
	webFetchURLsMaxCap     = 8
	webFetchTotalBudget    = 45 * time.Second
	webFetchTimeoutSingle  = 20 * time.Second
	webFetchTimeoutMulti   = 45 * time.Second
	webFetchDirectTimeout  = 15 * time.Second
	webFetchGatewayMaxByte = 2 << 20
	webFetchDirectMaxByte  = 1 << 20
	webFetchDefaultContext = 16000
	webFetchMinContext     = 2000
	webFetchMaxContext     = 40000
	webFetchQueryChars     = 300
	webFetchArgsMaxByte    = 64 << 10
	webFetchMaxCharsCap    = 1 << 30
	fetchMinExcerpt        = 80
	fetchTruncMarker       = "\n\n[content truncated]"
	fetchShortMarker       = "[truncated]"
)

func (c *Catalog) webFetchModel() string {
	if m := strings.TrimSpace(c.opts.WebFetchModel); m != "" {
		return m
	}
	return webFetchDefaultModel
}

func (c *Catalog) webFetchURLsMax() int {
	if n := c.opts.FetchURLsMax; n >= 1 && n <= webFetchURLsMaxCap {
		return n
	}
	return webFetchDefaultURLsMax
}

// webFetchPageBudget is the per-page context window. Runtime wires the V1
// default independently from the general tool-result budget.
func (c *Catalog) webFetchPageBudget() int {
	if n := c.opts.WebFetchContextBudget; n >= webFetchMinContext && n <= webFetchMaxContext {
		return n
	}
	if n := c.opts.ResultBudget; n > 0 {
		return min(n, webFetchDefaultContext) // small test overrides remain useful
	}
	return webFetchDefaultContext
}

func (c *Catalog) webFetchResultBudget(multi bool) int {
	page := c.webFetchPageBudget()
	if multi {
		return page * 2
	}
	return page
}

// webFetchSchema mirrors v1 WEB_FETCH_TOOL: url or urls[] plus extraction
// knobs. Nothing is marked required because either URL form is valid.
func webFetchSchema(maxURLs int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{
	"type":"object",
	"properties":{
		"url":{"type":"string","description":"Single full URL. Use urls[] for a batch."},
		"urls":{"type":"array","items":{"type":"string"},"description":"Bounded URL list (max %d)."},
		"format":{"type":"string","enum":["markdown","text"]},
		"extract_depth":{"type":"string","enum":["basic","advanced"]},
		"query":{"type":"string"},
		"chunks_per_source":{"type":"number"},
		"max_characters":{"type":"number"}
	},
	"required":[]
}`, maxURLs))
}

type webFetchOpts struct {
	URLs            []string
	Format          string
	ExtractDepth    string
	Query           string
	ChunksPerSource int
	MaxCharacters   *int
}

type webFetchArgs struct {
	URL             string          `json:"url"`
	URLs            []string        `json:"urls"`
	Format          string          `json:"format"`
	ExtractDepth    string          `json:"extract_depth"`
	Query           string          `json:"query"`
	ChunksPerSource json.RawMessage `json:"chunks_per_source"`
	MaxCharacters   json.RawMessage `json:"max_characters"`
}

func newWebFetchTool(c *Catalog) ai.Tool {
	maxURLs := c.webFetchURLsMax()
	return webTool{
		catalog: c,
		name:    "web_fetch",
		description: fmt.Sprintf("Fetch and extract readable content from one URL or a small list of URLs (max %d) "+
			"after web_search (or user-provided links). Prefer candidates matching the user's entity/intent. "+
			"Input: {\"url\": string} or {\"urls\": [string, ...]}.", maxURLs),
		parameters: webFetchSchema(maxURLs),
		run:        runWebFetch,
	}
}

func runWebFetch(ctx context.Context, c *Catalog, _ ai.ToolContext, rawArgs json.RawMessage) (string, error) {
	// One whole-operation deadline: the batch timeout plus per-URL fallbacks
	// (each bounded again inside) can never exceed this. Caller cancel wins.
	ctx, cancel := context.WithTimeout(ctx, webFetchTotalBudget)
	defer cancel()

	if len(rawArgs) > webFetchArgsMaxByte {
		return "", fetchFail(fetchClassInvalidArgs, 0, fmt.Errorf("invalid arguments: too large"))
	}
	opts, err := normalizeWebFetchArgs(rawArgs, c.webFetchURLsMax())
	if err != nil {
		return "", fetchFail(fetchClassInvalidArgs, 0, err)
	}
	if len(opts.URLs) == 0 {
		return "", fetchFail(fetchClassInvalidArgs, 0, fmt.Errorf("url or urls required"))
	}
	// v1 executeWebFetch routes a single Jikan API URL into the dedicated
	// lookup (webTools.js executeJikanUrlFetch) before gateway credentials.
	if len(opts.URLs) == 1 {
		if out, isJikan, err := jikanURLBridge(ctx, c, opts.URLs[0]); isJikan {
			// A canceled/deadlined caller wins over the lookup path.
			if err != nil && ctx.Err() != nil {
				return out, fetchFail(ctxFailureClass(ctx.Err()), 0, err)
			}
			return out, fetchFail(fetchClassJikan, 0, err)
		}
	}
	// Validate every original URL before the authenticated batch: a private
	// target hidden between public ones is dropped, never forwarded.
	verified := make([]string, 0, len(opts.URLs))
	seen := make(map[string]bool, len(opts.URLs))
	blocked := 0
	for _, candidate := range opts.URLs {
		if err := ctx.Err(); err != nil {
			return "", fetchFail(ctxFailureClass(err), 0, fmt.Errorf("tools: %w", err))
		}
		clean, err := ValidatePublicURL(ctx, candidate, c.lookupIP)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return "", fetchFail(ctxFailureClass(cerr), 0, fmt.Errorf("tools: %w", cerr))
			}
			blocked++
			continue
		}
		key := clean.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		verified = append(verified, key)
	}
	if err := ctx.Err(); err != nil {
		return "", fetchFail(ctxFailureClass(err), 0, fmt.Errorf("tools: %w", err))
	}
	if len(verified) == 0 {
		return "", fetchFail(fetchClassBlocked, 0, fmt.Errorf("Fetch failed: URL itu diblokir demi keamanan (private/localhost/invalid).")) //nolint:staticcheck // v1 exact user-facing phrase
	}

	// A request that originally carried several URLs keeps the batch/status
	// path even when validation or the turn cache leaves one URL to fetch, so
	// blocked/unread counts stay truthful.
	multiRequest := len(opts.URLs) > 1
	if !multiRequest {
		if page, ok := turnStateFromContext(ctx).cachedFetch(verified[0]); ok {
			return formatFetchPage(page, c.webFetchResultBudget(false), true), nil
		}
	}
	cached := make(map[int]fetchPage, len(verified))
	missing := make([]string, 0, len(verified))
	if multiRequest {
		for i, u := range verified {
			if page, ok := turnStateFromContext(ctx).cachedFetch(u); ok {
				cached[i] = page
				continue
			}
			missing = append(missing, u)
		}
		if len(missing) == 0 {
			blocks, read := c.mergeFetchBlocks(verified, cached, nil)
			return c.joinFetchBlocks(blocks, verified, read, blocked), nil
		}
	}

	if strings.TrimSpace(c.opts.APIBaseURL) == "" {
		return "", fetchFail(fetchClassConfig, 0, fmt.Errorf("API belum di set: RHIN_API_BASE_URL kosong")) //nolint:staticcheck // v1 user-facing hint
	}
	if strings.TrimSpace(c.opts.APIKey) == "" {
		return "", fetchFail(fetchClassConfig, 0, fmt.Errorf("Fetch unavailable: RHIN_API_KEY not configured")) //nolint:staticcheck // v1 exact phrase
	}

	if !multiRequest {
		page, err := c.fetchSinglePage(ctx, verified[0], opts)
		if err != nil {
			return "", err
		}
		c.cacheFetchedPage(ctx, verified, page)
		return formatFetchPage(page, c.webFetchResultBudget(false), false), nil
	}

	live, err := c.fetchMultiPages(ctx, missing, opts)
	if err != nil {
		return "", err
	}
	for _, page := range live {
		c.cacheFetchedPage(ctx, missing, page)
	}
	blocks, read := c.mergeFetchBlocks(verified, cached, live)
	return c.joinFetchBlocks(blocks, verified, read, blocked), nil
}

// cacheFetchedPage stores only a readable page whose actual source matches one
// of the requested URLs. Unattributed/redirect-mismatched pages stay uncached.
func (c *Catalog) cacheFetchedPage(ctx context.Context, requested []string, page fetchPage) {
	if strings.TrimSpace(page.Content) == "" || page.URL == "" || isLikelyUnreadableFetchedContent(page.Content) {
		return
	}
	matched := false
	for _, want := range requested {
		if sameFetchURL(page.URL, want) {
			matched = true
			break
		}
	}
	if !matched {
		return
	}
	state := turnStateFromContext(ctx)
	if state == nil {
		return
	}
	budget := c.webFetchPageBudget()
	state.putFetchPage(page, budget, budget)
}

// mergeFetchBlocks orders cached/live pages by the requested URL order. Pages
// with unknown provenance are appended verbatim; they never mark a URL read.
func (c *Catalog) mergeFetchBlocks(verified []string, cached map[int]fetchPage, live []fetchPage) ([]string, []bool) {
	read := make([]bool, len(verified))
	used := make([]bool, len(live))
	blocks := make([]string, 0, len(verified)+len(live))
	for i, want := range verified {
		if page, ok := cached[i]; ok {
			blocks = append(blocks, formatFetchPage(page, c.webFetchPageBudget(), true))
			read[i] = true
			continue
		}
		for j, page := range live {
			if used[j] || page.URL == "" || !sameFetchURL(page.URL, want) {
				continue
			}
			blocks = append(blocks, formatFetchPage(page, c.webFetchPageBudget(), false))
			read[i] = true
			used[j] = true
			break
		}
	}
	for j, page := range live {
		if !used[j] {
			blocks = append(blocks, formatFetchPage(page, c.webFetchPageBudget(), false))
		}
	}
	return blocks, read
}

// formatFetchPage is the single per-page renderer. A cached page says so and
// never pretends a provider fetched it again.
func formatFetchPage(page fetchPage, max int, cached bool) string {
	title := first(page.Title, "Fetched page")
	header := "Fetched content from " + title
	if page.URL == "" {
		header += " [url=unattributed]"
	} else {
		header += " [url=" + page.URL + "]"
	}
	if cached {
		header += " (cached this turn)"
	}
	return capFetchContent(header+"\n"+strings.TrimSpace(page.Content), max)
}

func normalizeWebFetchArgs(rawArgs json.RawMessage, max int) (webFetchOpts, error) {
	var args webFetchArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return webFetchOpts{}, fmt.Errorf("invalid arguments")
	}
	opts := webFetchOpts{Format: "markdown", ExtractDepth: "basic"}
	seen := make(map[string]bool)
	add := func(v string) {
		u := normalizeWebFetchURL(v)
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		opts.URLs = append(opts.URLs, u)
	}
	for _, u := range args.URLs {
		add(u)
	}
	add(args.URL)
	if len(opts.URLs) > max {
		opts.URLs = opts.URLs[:max]
	}
	if strings.EqualFold(strings.TrimSpace(args.Format), "text") {
		opts.Format = "text"
	}
	if strings.EqualFold(strings.TrimSpace(args.ExtractDepth), "advanced") {
		opts.ExtractDepth = "advanced"
	}
	opts.Query = truncateRunes(strings.Join(strings.Fields(args.Query), " "), webFetchQueryChars)
	if f, ok := flexibleNumber(args.ChunksPerSource); ok {
		opts.ChunksPerSource = clampFloatToInt(f, 1, 5)
	}
	if f, ok := flexibleNumber(args.MaxCharacters); ok {
		n := clampFloatToInt(f, 0, webFetchMaxCharsCap)
		opts.MaxCharacters = &n
	}
	return opts, nil
}

// flexibleNumber accepts a JSON number or numeric string, mirroring v1's
// Number(...) coercion. NaN/Inf and unparsable values are treated as absent.
func flexibleNumber(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	finite := func(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return f, finite(f)
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			return f, finite(f)
		}
	}
	return 0, false
}

// clampFloatToInt clamps in float space BEFORE conversion so 1e100 cannot
// wrap to a negative int (v1 clampInt truncates, but JS has no int wrap).
func clampFloatToInt(f, min, max float64) int {
	if math.IsNaN(f) {
		return int(min)
	}
	if f < min {
		f = min
	}
	if f > max {
		f = max
	}
	return int(f)
}

// normalizeWebFetchURL ports v1 normalizeUrlForFetch (webTools.js:1354-1378):
// NFKD decomposition, strip combining marks and zero-width glyphs, fold
// typographic lookalikes, reject any remaining non-ASCII, require http(s), and
// keep the caller's spelling as the dedupe key.
var urlTypographicFold = strings.NewReplacer(
	"\u2010", "-", "\u2011", "-", "\u2012", "-", "\u2013", "-", "\u2014", "-",
	"\uff0d", "-", "\u2212", "-", "\u2018", "'", "\u2019", "'",
	"\u201c", `"`, "\u201d", `"`, "\u3002", ".", "\u2044", "/",
)

func normalizeWebFetchURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = norm.NFKD.String(s)
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\u200b', '\u200c', '\u200d', '\ufeff':
			return -1
		}
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, s)
	s = urlTypographicFold.Replace(s)
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			return ""
		}
	}
	lower := strings.ToLower(s)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) {
		return ""
	}
	return s
}

func (c *Catalog) fetchSinglePage(ctx context.Context, safeURL string, opts webFetchOpts) (fetchPage, error) {
	maxChars := 0
	if opts.MaxCharacters != nil {
		maxChars = *opts.MaxCharacters
	}
	body := map[string]any{
		"model":          c.webFetchModel(),
		"url":            safeURL,
		"format":         opts.Format,
		"extract_depth":  opts.ExtractDepth,
		"max_characters": maxChars,
	}
	if opts.Query != "" {
		body["query"] = opts.Query
	}
	if opts.ChunksPerSource > 0 {
		body["chunks_per_source"] = opts.ChunksPerSource
	}
	raw, status, err := c.webFetchPost(ctx, body, webFetchTimeoutSingle)
	if err != nil {
		// Recover a concrete upstream fault (5xx or transport failure) with one
		// bounded direct SafeFetch. Caller cancel and gateway 4xx (auth 401/403,
		// rate-limit 429, challenge/login) are never bypassed. If the fallback
		// also fails, the original gateway cause is returned unchanged.
		if fetchGatewayRecoverable(ctx, status, err) {
			if page, derr := c.fetchDirectHTMLPage(ctx, safeURL); derr == nil {
				return page, nil
			}
			if cerr := ctx.Err(); cerr != nil {
				return fetchPage{}, fetchFail(ctxFailureClass(cerr), 0, fmt.Errorf("tools: %w", cerr))
			}
		}
		return fetchPage{}, err
	}
	if err := ctx.Err(); err != nil {
		return fetchPage{}, fetchFail(ctxFailureClass(err), 0, fmt.Errorf("tools: %w", err))
	}
	if !json.Valid(raw) {
		return fetchPage{}, fetchFail(fetchClassGatewayResp, status, fmt.Errorf("fetch failed: unreadable gateway response"))
	}
	content, title, source := gatewayFetchContent(raw)
	if strings.TrimSpace(content) == "" || isLikelyUnreadableFetchedContent(content) {
		return c.fetchDirectHTMLPage(ctx, safeURL)
	}
	return fetchPage{
		URL:     first(source, safeURL),
		Title:   first(title, "Fetched page"),
		Content: strings.TrimSpace(content),
	}, nil
}

func (c *Catalog) fetchMultiPages(ctx context.Context, verified []string, opts webFetchOpts) ([]fetchPage, error) {
	body := map[string]any{
		"model":         c.webFetchModel(),
		"urls":          verified,
		"format":        opts.Format,
		"extract_depth": opts.ExtractDepth,
	}
	if opts.Query != "" {
		body["query"] = opts.Query
	}
	if opts.ChunksPerSource > 0 {
		body["chunks_per_source"] = opts.ChunksPerSource
	}
	if opts.MaxCharacters != nil {
		body["max_characters"] = *opts.MaxCharacters
	}
	raw, status, err := c.webFetchPost(ctx, body, webFetchTimeoutMulti)
	if err != nil {
		// A concrete upstream fault is recovered per URL; each retry keeps the
		// SSRF pin and its own direct fallback. If every URL still fails, the
		// original gateway cause is returned, never a generic "no content".
		if fetchGatewayRecoverable(ctx, status, err) {
			out, cerr := c.fetchEachPage(ctx, verified, opts)
			if cerr != nil {
				return nil, cerr
			}
			if len(out) > 0 {
				return out, nil
			}
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fetchFail(ctxFailureClass(err), 0, fmt.Errorf("tools: %w", err))
	}
	pages, err := extractMultiFetchPages(raw)
	if err != nil {
		return nil, fetchFail(fetchClassGatewayResp, status, fmt.Errorf("fetch failed: unreadable gateway response"))
	}
	if len(pages) == 0 {
		// v1 falls back to bounded single fetches when the batch envelope has
		// no page list. Cancel wins immediately; no successful URL repeats.
		out, cerr := c.fetchEachPage(ctx, verified, opts)
		if cerr != nil {
			return nil, cerr
		}
		if len(out) == 0 {
			return nil, fetchFail(fetchClassGatewayResp, status, fmt.Errorf("fetch returned no readable content for multi-url request"))
		}
		return out, nil
	}

	read := make([]bool, len(verified))
	out := make([]fetchPage, 0, len(pages))
	for i, rawPage := range pages {
		content, title, source := gatewayFetchContent(rawPage)
		if strings.TrimSpace(content) == "" {
			var p struct {
				RawContent string `json:"raw_content"`
			}
			if json.Unmarshal(rawPage, &p) == nil {
				content = p.RawContent
			}
		}
		content = strings.TrimSpace(content)
		if content == "" || isLikelyUnreadableFetchedContent(content) {
			continue
		}
		if title == "" {
			title = fmt.Sprintf("Page %d", i+1)
		}
		matched := -1
		if source != "" {
			for j, v := range verified {
				if sameFetchURL(source, v) {
					matched = j
					break
				}
			}
			// Never replay a source already used by an earlier page.
			if matched >= 0 && read[matched] {
				continue
			}
			if matched >= 0 {
				read[matched] = true
			}
		} else if len(verified) == 1 {
			source = verified[0]
			read[0] = true
		}
		out = append(out, fetchPage{URL: source, Title: title, Content: content})
	}
	if len(out) == 0 {
		return nil, fetchFail(fetchClassGatewayResp, status, fmt.Errorf("fetch returned no readable content for multi-url request"))
	}
	return out, nil
}

// fetchEachPage fetches each verified URL individually, skipping a URL whose
// fetch fails so one bad source does not sink the rest. Only readable pages are
// returned. A canceled/deadlined parent stops the loop and is returned as the
// cause, never as a per-URL skip.
func (c *Catalog) fetchEachPage(ctx context.Context, verified []string, opts webFetchOpts) ([]fetchPage, error) {
	out := make([]fetchPage, 0, len(verified))
	for _, one := range verified {
		if err := ctx.Err(); err != nil {
			return nil, fetchFail(ctxFailureClass(err), 0, fmt.Errorf("tools: %w", err))
		}
		page, err := c.fetchSinglePage(ctx, one, opts)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return nil, fetchFail(ctxFailureClass(cerr), 0, fmt.Errorf("tools: %w", cerr))
			}
			continue
		}
		if strings.TrimSpace(page.Content) != "" {
			out = append(out, page)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, fetchFail(ctxFailureClass(err), 0, fmt.Errorf("tools: %w", err))
	}
	return out, nil
}

// joinFetchBlocks fits excerpts plus a truthful per-source status inside the
// final tool-result budget, so registry.ExecuteCall never silently cuts a
// later URL or the truncation marker. If the budget cannot hold a usable
// excerpt per source, only one bounded partial/status line is returned -- no
// page is claimed read from output that would be discarded.
func (c *Catalog) joinFetchBlocks(blocks []string, verified []string, read []bool, blocked int) string {
	missing := make([]string, 0, len(verified))
	for i, v := range verified {
		if !read[i] {
			missing = append(missing, v)
		}
	}
	budget := c.webFetchResultBudget(true)
	status := func() string {
		var sb strings.Builder
		fmt.Fprintf(&sb, "Fetch status: %d of %d requested URLs read", len(verified)-len(missing), len(verified))
		if blocked > 0 {
			fmt.Fprintf(&sb, "; %d blocked/unavailable", blocked)
		}
		sb.WriteString("; content truncated to fit result budget.")
		for _, m := range missing {
			sb.WriteString("\nNot read: " + m)
		}
		return sb.String()
	}
	if len(blocks) == 0 {
		return fitContentToBudget(status(), budget)
	}
	summary := ""
	if len(missing) > 0 || blocked > 0 {
		summary = status()
		// Drop the truncation note when the excerpts themselves are not cut.
		summary = strings.Replace(summary, "; content truncated to fit result budget.", ".", 1)
	}
	reserve := 0
	if summary != "" {
		reserve = utf16Len(summary) + 2
	}
	per := (budget - reserve - 2*(len(blocks)-1)) / len(blocks)
	if per > c.webFetchPageBudget() {
		per = c.webFetchPageBudget()
	}
	if per < fetchMinExcerpt {
		return fitContentToBudget(status(), budget)
	}
	capped := make([]string, 0, len(blocks))
	for _, b := range blocks {
		capped = append(capped, capFetchContent(b, per))
	}
	out := strings.Join(capped, "\n\n")
	if summary != "" {
		out += "\n\n" + summary
	}
	return fitContentToBudget(out, budget)
}

// webFetchPost does one authenticated /web/fetch POST and reports the HTTP
// status so the caller can classify a recoverable upstream fault. status is 0
// when no response arrived (transport failure) and -1 for a local request build
// error; a non-2xx body is never returned as evidence.
func (c *Catalog) webFetchPost(ctx context.Context, body map[string]any, timeout time.Duration) ([]byte, int, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, -1, fetchFail(fetchClassInvalidArgs, 0, fmt.Errorf("fetch failed: invalid request"))
	}
	raw, status, err := gatewayPost(ctx, c, "/web/fetch", payload, timeout, webFetchGatewayMaxByte)
	if err != nil {
		// Keep the HTTP status and wrap the cause so errors.Is still matches
		// cancel/deadline/overflow; never echo the body or user URL. A canceled
		// caller or elapsed deadline wins over the transport/response shape;
		// the model-visible message stays byte-identical either way.
		class := fetchClassGatewayNet
		if status > 0 {
			class = fetchClassGatewayResp
		}
		switch {
		case ctx.Err() != nil:
			class = ctxFailureClass(ctx.Err())
		case errors.Is(err, context.DeadlineExceeded):
			class = fetchClassTimeout
		}
		if status > 0 {
			return nil, status, fetchFail(class, status, fmt.Errorf("fetch failed (%d): %w", status, err))
		}
		return nil, status, fetchFail(class, 0, err)
	}
	// A non-2xx body is not evidence even if it looks like a page.
	if status < 200 || status >= 300 {
		return nil, status, fetchFail(fetchClassGatewayHTTP, status, fmt.Errorf("fetch failed (%d)", status))
	}
	return raw, status, nil
}

// fetchGatewayRecoverable reports whether a gateway failure is a concrete
// upstream fault a direct SafeFetch can recover: a 5xx or a transport failure
// (status 0, no HTTP response). A canceled/deadlined parent and gateway 4xx
// (auth 401/403, rate-limit 429, challenge/login) are never recovered here.
func fetchGatewayRecoverable(ctx context.Context, status int, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if status == 0 {
		return true // no HTTP response arrived: transport failure
	}
	return status >= 500 && status <= 599
}

// fetchDirectHTMLFallback keeps the historical string form for focused tests;
// the cache path uses fetchDirectHTMLPage.
func (c *Catalog) fetchDirectHTMLFallback(ctx context.Context, safeURL string) (string, error) {
	page, err := c.fetchDirectHTMLPage(ctx, safeURL)
	if err != nil {
		return "", err
	}
	return formatFetchPage(page, c.webFetchResultBudget(false), false), nil
}

func (c *Catalog) fetchDirectHTMLPage(ctx context.Context, safeURL string) (fetchPage, error) {
	if err := ctx.Err(); err != nil {
		return fetchPage{}, fetchFail(ctxFailureClass(err), 0, fmt.Errorf("tools: %w", err))
	}
	dctx, cancel := context.WithTimeout(ctx, webFetchDirectTimeout)
	defer cancel()
	page, contentType, ferr := safeFetchHTML(dctx, c, safeURL, webFetchDirectMaxByte)
	if ferr != nil {
		// Order matters: a completed non-2xx response is the real cause and
		// keeps its origin status; a canceled caller is never called a timeout.
		var se *httpStatusError
		switch {
		case errors.As(ferr, &se):
			return fetchPage{}, fetchFail(fetchClassDirectHTTP, se.code, ferr)
		case ctx.Err() != nil:
			return fetchPage{}, fetchFail(ctxFailureClass(ctx.Err()), 0, ferr)
		case dctx.Err() != nil:
			return fetchPage{}, fetchFail(fetchClassTimeout, 0, ferr)
		default:
			return fetchPage{}, fetchFail(fetchClassDirect, 0, ferr)
		}
	}
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if ct != "" && !strings.Contains(ct, "html") && !strings.Contains(ct, "text/") {
		return fetchPage{}, fetchFail(fetchClassDirect, 0, fmt.Errorf("page had no readable content"))
	}
	text, ok := readableHTML(string(page))
	if !ok {
		return fetchPage{}, fetchFail(fetchClassDirect, 0, fmt.Errorf("page had no readable content"))
	}
	title := "Fetched page"
	if u, err := url.Parse(safeURL); err == nil && u.Hostname() != "" {
		title = u.Hostname()
	}
	return fetchPage{URL: safeURL, Title: title, Content: text}, nil
}

// sameFetchURL compares two absolute URLs with the shared fetchURLKey helper;
// used only to match a returned page to a requested source, never to invent one.
func sameFetchURL(a, b string) bool {
	ka, kb := fetchURLKey(a), fetchURLKey(b)
	return ka != "" && ka == kb
}

// extractMultiFetchPages reads the v1 response envelopes in priority order:
// pages, results, data.pages, data.results. An empty present list is returned
// as-is so the caller can apply the single-fetch fallback; malformed JSON is
// an error, never silently "no pages".
func extractMultiFetchPages(raw []byte) ([]json.RawMessage, error) {
	var env struct {
		Pages   []json.RawMessage `json:"pages"`
		Results []json.RawMessage `json:"results"`
		Data    *struct {
			Pages   []json.RawMessage `json:"pages"`
			Results []json.RawMessage `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if env.Pages != nil {
		return env.Pages, nil
	}
	if env.Results != nil {
		return env.Results, nil
	}
	if env.Data != nil {
		if env.Data.Pages != nil {
			return env.Data.Pages, nil
		}
		if env.Data.Results != nil {
			return env.Data.Results, nil
		}
	}
	return nil, nil
}

// capFetchContent bounds one block and marks a cut so truncated text is not
// presented as a complete page. Units match registry.truncateRunes (bytes,
// rune-safe cut), and the result never exceeds max.
func capFetchContent(s string, max int) string {
	if max <= 0 {
		return ""
	}
	return fitContentToBudget(s, max)
}

// fitContentToBudget returns s unchanged when it fits; otherwise a rune-safe
// prefix plus a visible marker that fits the budget exactly (or a short
// marker when the budget cannot hold the long one). Any positive budget is
// honored, so registry.ExecuteCall never truncates web_fetch output again.
func fitContentToBudget(s string, budget int) string {
	if budget <= 0 || utf16Len(s) <= budget {
		return s
	}
	if budget <= utf16Len(fetchTruncMarker) {
		if budget >= len(fetchShortMarker) {
			return fetchShortMarker
		}
		return fetchShortMarker[:budget]
	}
	return truncateRunes(s, budget-utf16Len(fetchTruncMarker)) + fetchTruncMarker
}
