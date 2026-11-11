package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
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
			backend := c.opts.SearchBackend
			if backend == nil {
				backend = defaultSearch
			}
			out, err := backend(ctx, args.Query)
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

// defaultSearch hits DuckDuckGo's HTML endpoint via SafeFetch and strips
// tags into a readable SERP. It counts as SEARCH SNIPPETS ONLY evidence.
func defaultSearch(ctx context.Context, query string) (string, error) {
	raw := "https://html.duckduckgo.com/html/?q=" + url.QueryEscape(query)
	body, _, err := SafeFetch(ctx, nil, raw, 1<<20)
	if err != nil {
		return "", err
	}
	return extractHTMLText(string(body)), nil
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
			body, _, err := SafeFetch(ctx, c.opts.HTTPClient, args.URL, 1<<20)
			if err != nil {
				return "", err
			}
			text := extractHTMLText(string(body))
			if strings.TrimSpace(text) == "" {
				return "", fmt.Errorf("page had no readable text")
			}
			return truncateRunes(text, 8000), nil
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
				var msgCount int64
				var lastSeen int64
				err := c.opts.DB.QueryRowContext(ctx,
					`SELECT msg_count, last_seen_at FROM group_member_stats WHERE group_jid = ? AND member_jid = ?`,
					tc.ChatJID, tc.SenderJID).Scan(&msgCount, &lastSeen)
				if err != nil {
					return "no group activity recorded yet", nil
				}
				return fmt.Sprintf("group activity for this member: %d messages, last seen %s",
					msgCount, time.UnixMilli(lastSeen).In(composer.JakartaLocation).Format("2006-01-02 15:04")), nil
			}
			return fmt.Sprintf("plan: %s, credits: %d, xp: %d, total AI chats: %d",
				p.Plan, p.Credits, p.XP, p.AIUsageCount), nil
		},
	}
}

// ── anime_search (MaxSuccessPerTurn=2, matching v1 webTools cap) ───────────

func newAnimeSearchTool(c *Catalog) ai.Tool {
	return webTool{
		catalog:     c,
		name:        "anime_search",
		description: "Search MyAnimeList (via Jikan) for anime info. Input: {\"query\": string}.",
		parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`),
		spec:        ai.ToolSpec{MaxSuccessPerTurn: 2},
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			var args struct {
				Query string `json:"query"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Query) == "" {
				return "", fmt.Errorf("query required")
			}
			raw := "https://api.jikan.moe/v4/anime?q=" + url.QueryEscape(args.Query) + "&limit=3"
			body, _, err := SafeFetch(ctx, c.opts.HTTPClient, raw, 1<<20)
			if err != nil {
				return "", err
			}
			var parsed struct {
				Data []struct {
					Title string  `json:"title"`
					Type  string  `json:"type"`
					Year  any     `json:"year"`
					Score float64 `json:"score"`
				} `json:"data"`
			}
			if err := json.Unmarshal(body, &parsed); err != nil {
				return "", fmt.Errorf("bad response: %w", err)
			}
			if len(parsed.Data) == 0 {
				return "No results found.", nil
			}
			var sb strings.Builder
			for i, d := range parsed.Data {
				fmt.Fprintf(&sb, "%d. %s (%s", i+1, d.Title, d.Type)
				if y, ok := d.Year.(float64); ok && y > 0 {
					fmt.Fprintf(&sb, " %d", int(y))
				}
				if d.Score > 0 {
					fmt.Fprintf(&sb, ", score %.2f", d.Score)
				}
				sb.WriteString(")\n")
			}
			return sb.String(), nil
		},
	}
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
