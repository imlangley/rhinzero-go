package tools

// search_lyrics — v1 SEARCH_LYRICS_TOOL + executeLyricsTool
// (services/ai/lyricsTool.js). The provider call stays behind the injected
// LyricsBackend (parent wires the operator lyrics service), so the tool is
// registered only when that real callback exists. No credentials or empty
// backend is reported as NOT FOUND.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

const (
	lyricsArgsMaxByte = 8 << 10
	lyricsOutputMax   = 8000
)

func newSearchLyricsTool(c *Catalog) ai.Tool {
	return webTool{
		catalog: c,
		name:    "search_lyrics",
		description: "Look up song lyrics from a lyrics database. Input a song title (append the artist when known). " +
			"Returns lyrics plus title/artist/album/release/duration/source URL, or NOT FOUND. " +
			"If NOT FOUND, use web_search/web_fetch to identify the title or find lyrics; never invent lyrics.",
		spec:       ai.ToolSpec{MaxSuccessPerTurn: 2},
		parameters: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string","description":"Song title, optionally followed by the artist."}},"required":["title"]}`),
		run: func(ctx context.Context, c *Catalog, _ ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			if len(rawArgs) > lyricsArgsMaxByte {
				return "", fmt.Errorf("invalid arguments: too large")
			}
			var args struct {
				Title string `json:"title"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil {
				return "", fmt.Errorf("invalid arguments")
			}
			title := strings.TrimSpace(args.Title)
			if title == "" {
				return "", fmt.Errorf("search_lyrics failed: missing required title")
			}
			if c.opts.LyricsBackend == nil {
				return "", fmt.Errorf("search_lyrics unavailable: lyrics backend not configured")
			}
			out, err := c.opts.LyricsBackend(ctx, title)
			if err != nil {
				return "", fmt.Errorf("search_lyrics failed: %w", err)
			}
			if strings.TrimSpace(out) == "" {
				return fmt.Sprintf("NOT FOUND: no lyrics for %q. "+
					"This exact title may not be in the lyrics database. "+
					"Use web_search to identify the correct title/artist, then retry search_lyrics; "+
					"or web_fetch a lyrics page. Do not invent or reconstruct lyrics.", title), nil
			}
			return truncateRunes(out, lyricsOutputMax), nil
		},
	}
}
