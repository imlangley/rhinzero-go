package search

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// trace.moe anime-from-image search now goes through the shared RhinAPI
// canonical anime.identify capability (POST /v1/anime/identify raw bytes,
// max 8 MiB). The old direct trace.moe request is gone.

// rhinAPIAnimeIdentifyMaxInput is the service capability upload cap.
const rhinAPIAnimeIdentifyMaxInput = 8 << 20

// MaxAnimeImageBytes bounds the probe image (same 8 MiB service cap; callers
// already guard the source image before invoking the search).
const MaxAnimeImageBytes = media.MaxAnimeBytes

// AnimeMatch is one canonical anime.identify result.
type AnimeMatch struct {
	Anilist    int64   `json:"anilist"`
	Filename   string  `json:"filename"`
	Episode    any     `json:"episode"` // number or string
	Similarity float64 `json:"similarity"`
	Video      string  `json:"video"`
	Image      string  `json:"image"`
}

// TraceMoe identifies the anime frame in imageBytes through RhinAPI. It POSTs
// the raw bytes once (no retry, no host/staging of the probe image).
func (c *Client) TraceMoe(ctx context.Context, imageBytes []byte) ([]AnimeMatch, error) {
	if len(imageBytes) == 0 {
		return nil, nil
	}
	limit := MaxAnimeImageBytes
	if limit > rhinAPIAnimeIdentifyMaxInput {
		limit = rhinAPIAnimeIdentifyMaxInput
	}
	if len(imageBytes) > limit {
		return nil, fmt.Errorf("search: %w", media.TooLarge(uint64(len(imageBytes)), int64(limit)))
	}
	if err := c.requireRhinAPI(); err != nil {
		return nil, err
	}
	var data struct {
		Items json.RawMessage `json:"items"`
	}
	_, err := c.RhinAPI.Post(ctx, "/v1/anime/identify", nil, imageBytes,
		int64(rhinAPIAnimeIdentifyMaxInput), int64(maxJSONBytes), &data)
	if err != nil {
		return nil, err
	}
	var items []struct {
		ID     string         `json:"id"`
		Title  string         `json:"title"`
		Poster string         `json:"poster"`
		URL    string         `json:"url"`
		Fields map[string]any `json:"fields"`
	}
	if err := decodeRhinAPIList(data.Items, &items); err != nil {
		return nil, err
	}
	out := make([]AnimeMatch, 0, len(items))
	for _, item := range items {
		fields := item.Fields
		filename := animeFieldString(fields["filename"])
		if filename == "" {
			filename = strings.TrimSpace(item.Title)
		}
		anilist := animeFieldInt64(fields["anilist"])
		if anilist == 0 {
			anilist = animeFieldInt64(item.ID)
		}
		video := strings.TrimSpace(item.URL)
		image := strings.TrimSpace(item.Poster)
		similarity, ok := animeFieldFloat64OK(fields["similarity"])
		if !ok || similarity < 0 || similarity > 1 {
			continue
		}
		if anilist <= 0 && filename == "" && video == "" && image == "" {
			continue
		}
		out = append(out, AnimeMatch{
			Anilist:    anilist,
			Filename:   filename,
			Episode:    animeEpisodeValue(fields["episode"]),
			Similarity: similarity,
			Video:      video,
			Image:      image,
		})
	}
	if len(items) > 0 && len(out) == 0 {
		return nil, errMissingData
	}
	return out, nil
}

func animeFieldString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return ""
	}
}

func animeFieldInt64(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	default:
		return 0
	}
}

func animeFieldFloat64OK(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case int64:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func animeEpisodeValue(v any) any {
	switch x := v.(type) {
	case float64:
		if i := int64(x); float64(i) == x {
			return i
		}
		return x
	case int64:
		return x
	case string:
		if s := strings.TrimSpace(x); s != "" {
			return s
		}
	}
	return nil
}

// AnimeCaption renders the match in the shared WhatsApp-native card style
// (bold heading + "- Label: value" bullets) without importing the commands
// theme (which would create an import cycle).
func AnimeCaption(match AnimeMatch) string {
	episode := "Tidak diketahui"
	if match.Episode != nil {
		if s := strings.TrimSpace(fmt.Sprint(match.Episode)); s != "" && s != "<nil>" {
			episode = s
		}
	}
	filename := match.Filename
	if filename == "" {
		filename = "Tidak diketahui"
	}
	percent := strings.TrimSuffix(fmt.Sprintf("%.1f", match.Similarity*100), ".0")
	return fmt.Sprintf("*Hasil Pencarian Anime*\n- *Episode*: %s\n- *Kemiripan gambar*: %s%%\n- *Berkas*: %s", episode, strings.Replace(percent, ".", ",", 1), filename)
}

// AnimeLink returns a specific title, never the directory homepage.
func AnimeLink(id int64) string {
	if id <= 0 {
		return ""
	}
	return fmt.Sprintf("https://anilist.co/anime/%d", id)
}
