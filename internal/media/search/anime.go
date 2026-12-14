package search

import (
	"context"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// trace.moe anime-from-image search — port of helpers/Events/search.js:725-790.
// The request goes to the official trace.moe API (api.trace.moe, the host v1
// hardcoded). The exact response envelope (`result[]`, then
// anilist/filename/episode/similarity/video/image) is taken from the
// trace.moe-api source (src/search.ts, res.json at the end of the handler).

// traceMoeURL is the v1 endpoint (search.js:749).
const traceMoeURL = "https://api.trace.moe/search"

// MaxAnimeImageBytes bounds the probe image. Trace.moe's own multer limit is
// 25 MiB; this pipeline is stricter by contract (the caller already capped the
// source at MaxImageBytes, so the probe never needs to be wider).
const MaxAnimeImageBytes = media.MaxAnimeBytes

// AnimeMatch is one trace.moe result.
type AnimeMatch struct {
	Anilist    int64   `json:"anilist"`
	Filename   string  `json:"filename"`
	Episode    any     `json:"episode"` // number or string
	Similarity float64 `json:"similarity"`
	Video      string  `json:"video"`
	Image      string  `json:"image"`
}

// TraceMoe searches trace.moe for the anime frame in imageBytes. It POSTs the
// raw bytes (trace.moe's documented image path) so the caller never has to
// host the probe image on a third-party CDN.
func (c *Client) TraceMoe(ctx context.Context, imageBytes []byte) ([]AnimeMatch, error) {
	if len(imageBytes) == 0 {
		return nil, nil
	}
	if len(imageBytes) > MaxAnimeImageBytes {
		return nil, fmt.Errorf("search: %w", media.TooLarge(uint64(len(imageBytes)), MaxAnimeImageBytes))
	}
	body, err := c.post(ctx, traceMoeURL, "application/octet-stream", imageBytes, maxJSONBytes)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Result []AnimeMatch `json:"result"`
		Error  string       `json:"error"`
	}
	if err := unmarshalJSON(body, &payload); err != nil {
		return nil, err
	}
	// trace.moe answers HTTP 200 with an in-body `error` string for bad input.
	if strings.TrimSpace(payload.Error) != "" {
		return nil, fmt.Errorf("search: trace.moe: %s", compactText(payload.Error, 120))
	}
	return payload.Result, nil
}

// AnimeCaption renders the trace.moe match as the shared framed card (v1's
// emoji caption at search.js:762-768 is replaced). The frame is inlined because
// this package cannot import the commands theme without a cycle.
func AnimeCaption(match AnimeMatch) string {
	episode := "Unknown"
	if match.Episode != nil {
		if s := strings.TrimSpace(fmt.Sprint(match.Episode)); s != "" && s != "<nil>" {
			episode = s
		}
	}
	filename := match.Filename
	if filename == "" {
		filename = "Unknown"
	}
	return fmt.Sprintf("╭─ *ANIME FOUND*\n│ Episode: %s\n│ Similarity: %.2f%%\n│ Source: %s\n│ Preview Video: `%s`\n│ Anilist Link: `%s`\n╰─",
		episode, match.Similarity*100, filename, match.Video, anilistLink(match.Anilist))
}

// anilistLink builds the v1 AniList URL (search.js:768).
func anilistLink(id int64) string {
	if id <= 0 {
		return "https://anilist.co/"
	}
	return fmt.Sprintf("https://anilist.co/anime/%d", id)
}
