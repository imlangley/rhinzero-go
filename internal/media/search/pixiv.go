package search

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Pixiv search — direct port of toolkit/providers/pixiv.js. Everything here is
// source-derived: the auth endpoint, the client credentials pixiv's own iOS
// app ships, the md5 request signature, the search endpoint and its query
// parameters all come from pixiv.js:225-303.
//
// The refresh token is NEVER a source constant: it arrives from
// PIXIV_REFRESH_TOKEN via Client.PixivRefreshToken (config/env.go), so the
// token flow is real but unconfigured deployments fail truthfully.

const (
	pixivClientID     = "MOBrBDS8blbauoSck0ZfDbtuzpyT"
	pixivClientSecret = "lsACyCD94FhDUtGTXi3QzcFE2uU1hqtDaKeqrdwj"
	pixivHashSecret   = "28c1fdd170a5204386cb1313c7077b34f83e4aaf4aa829ce78c231e05b0bae2c"
	pixivUserAgent    = "PixivIOSApp/7.13.3 (iOS 14.6; iPhone13,2)"
	pixivReferer      = "https://www.pixiv.net/"
)

// PixivMode selects the rating filter v1 applies after search.
type PixivMode string

const (
	// PixivSafe keeps only SFW artwork (x_restrict < 1 and no R-18 tag).
	PixivSafe PixivMode = "safe"
	// PixivNSFW keeps only R-18 artwork. Callers must gate this behind an
	// explicit opt-in.
	PixivNSFW PixivMode = "nsfw"
)

// pixivSearchTargets are v1's accepted `search_target` values (pixiv.js:14).
var pixivSearchTargets = map[string]bool{
	"partial_match_for_tags": true,
	"exact_match_for_tags":   true,
	"title_and_caption":      true,
}

// pixivDefaultTargets is v1's fallback target order (pixiv.js:160-165).
var pixivDefaultTargets = []string{
	"exact_match_for_tags",
	"partial_match_for_tags",
	"title_and_caption",
}

// pixivIllust is the subset of /v1/search/illust's `illusts[]` v1 reads
// (pixiv.js:42-119).
type pixivIllust struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Type      string `json:"type"`
	PageCount int    `json:"page_count"`
	XRestrict int    `json:"x_restrict"`
	Restrict  int    `json:"restrict"`
	ImageURLs struct {
		SquareMedium string `json:"square_medium"`
		Medium       string `json:"medium"`
		Large        string `json:"large"`
	} `json:"image_urls"`
	MetaSinglePage struct {
		OriginalImageURL string `json:"original_image_url"`
	} `json:"meta_single_page"`
	MetaPages []struct {
		ImageURLs struct {
			SquareMedium string `json:"square_medium"`
			Medium       string `json:"medium"`
			Large        string `json:"large"`
			Original     string `json:"original"`
		} `json:"image_urls"`
	} `json:"meta_pages"`
	Tags []struct {
		Name string `json:"name"`
	} `json:"tags"`
	User struct {
		Name    string `json:"name"`
		Account string `json:"account"`
	} `json:"user"`
}

// pixivR18Tags is v1 R18_TAGS (pixiv.js:17).
var pixivR18Tags = map[string]bool{"r-18": true, "r-18g": true}

// Pixiv searches pixiv for still artworks.
//
// v1 semantics preserved:
//   - `offset = (page-1)*amount` (getPixivSearchOffset, pixiv.js:34-38) is the
//     requested window, applied to the FILTERED stream here (v1 applied it to
//     the raw stream, so a filtered-out item made page 2 repeat page 1)
//   - up to pixivMaxBackfillBatches of 30-item batches per (target, query)
//   - ugoira is skipped (isSupportedPixivStillArtwork)
//   - SAFE drops R-18, NSFW keeps ONLY R-18 (pixiv.js:348-349)
//   - results dedupe on source+url
//
// Deviations, recorded because parity is not claimed:
//   - No AI query translation (v1 translated through RHIN_API_KEY first), and
//     therefore no `R-18` query fallback for NSFW mode: the caller's exact
//     words are searched.
//   - `sort` is v1's default popular_desc; the env override
//     (PIXIV_SEARCH_SORT) is not read here.
func (c *Client) Pixiv(ctx context.Context, args Args, mode PixivMode) ([]Result, error) {
	text := strings.TrimSpace(args.Text)
	if text == "" {
		return nil, nil
	}
	if strings.TrimSpace(c.PixivRefreshToken) == "" {
		return nil, fmt.Errorf("%w: PIXIV_REFRESH_TOKEN kosong", ErrProviderUnavailable)
	}
	if mode != PixivNSFW {
		mode = PixivSafe
	}
	limit := args.Amount
	if limit < 1 {
		limit = DefaultAmount
	}
	offset := (max(1, args.Page) - 1) * limit
	// v1 applied `offset` to the RAW pixiv stream and filtered afterwards, so
	// page 2 repeated a page-1 artwork whenever a filtered-out (R-18/ugoira)
	// item sat before it. Here the page is a window of the FILTERED stream:
	// scan from raw 0, count kept items, skip the first `offset`. Bounded by
	// v1's per-target cap (pixivMaxBackfillBatches x 30 raw items).
	skip := offset

	// v1 NSFW mode narrows the search targets (helpers/Events/search.js:1341).
	targets := pixivDefaultTargets
	if mode == PixivNSFW {
		targets = []string{"partial_match_for_tags", "title_and_caption"}
	}

	results := make([]Result, 0, limit)
	seen := make(map[string]struct{}, limit)
	for _, target := range targets {
		if !pixivSearchTargets[target] {
			continue
		}
		for batch := 0; batch < pixivMaxBackfillBatches && len(results) < limit; batch++ {
			params := url.Values{
				"word":                           {text},
				"search_target":                  {target},
				"sort":                           {"popular_desc"},
				"filter":                         {"for_ios"},
				"offset":                         {strconv.Itoa(batch * pixivSearchPageSize)},
				"merge_plain_keyword_results":    {"true"},
				"include_translated_tag_results": {"true"},
			}
			body, err := c.pixivSearchIllust(ctx, params)
			if err != nil {
				// Cancellation/deadline is never a partial success: it must
				// surface so the caller aborts (and refunds) truthfully.
				if ctx.Err() != nil {
					return nil, fmt.Errorf("search: pixiv search dibatalkan: %w", ctx.Err())
				}
				if len(results) > 0 {
					// A provider fault in a later batch: the partial results
					// already satisfy the user, so keep them.
					return results, nil
				}
				return nil, err
			}
			var payload struct {
				Illusts []pixivIllust `json:"illusts"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				if ctx.Err() != nil {
					return nil, fmt.Errorf("search: pixiv search dibatalkan: %w", ctx.Err())
				}
				if len(results) > 0 {
					return results, nil
				}
				return nil, fmt.Errorf("search: pixiv response tidak valid: %w", err)
			}
			if len(payload.Illusts) < 1 {
				break
			}
			for _, illust := range payload.Illusts {
				result, ok := normalizePixivIllust(illust, mode)
				if !ok {
					continue
				}
				key := result.Source + "::" + result.URL
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
				if skip > 0 {
					skip--
					continue
				}
				results = append(results, result)
				if len(results) >= limit {
					break
				}
			}
			if len(payload.Illusts) < pixivSearchPageSize {
				break
			}
		}
		if len(results) >= limit {
			break
		}
	}
	return results, nil
}

// normalizePixivIllust ports v1 normalizePixivIllust (pixiv.js:97-119) plus
// the mode filter. ok=false means "skip this illust".
func normalizePixivIllust(illust pixivIllust, mode PixivMode) (Result, bool) {
	if strings.EqualFold(illust.Type, "ugoira") {
		return Result{}, false
	}
	isR18 := isPixivR18(illust)
	if mode == PixivSafe && isR18 {
		return Result{}, false
	}
	if mode == PixivNSFW && !isR18 {
		return Result{}, false
	}
	imageURL := pixivBestStillImageURL(illust)
	if imageURL == "" || illust.ID == 0 {
		return Result{}, false
	}
	tags := pixivTagNames(illust)
	artist := illust.User.Name
	if artist == "" {
		artist = illust.User.Account
	}
	if artist == "" {
		artist = "Tidak diketahui"
	}
	kind := map[string]string{"manga": "Manga"}[illust.Type]
	if kind == "" {
		kind = "Ilustrasi"
	}
	title := "Pixiv #" + strconv.FormatInt(illust.ID, 10)
	if illust.Title != "" {
		title = illust.Title
	}
	if illust.PageCount > 1 {
		kind += fmt.Sprintf(" (%d halaman)", illust.PageCount)
	}
	body := captionFact("Pembuat", compactText(artist, 80)) + "\n" + captionFact("Jenis", kind)
	if len(tags) > 0 {
		body += "\n" + captionFact("Tag", compactText(strings.Join(tags, ", "), 140))
	}
	return Result{
		URL:    imageURL,
		Source: "https://www.pixiv.net/artworks/" + strconv.FormatInt(illust.ID, 10),
		Title:  title,
		Body:   body,
	}, true
}

// isPixivR18 ports v1 isPixivR18 (pixiv.js:51-54).
func isPixivR18(illust pixivIllust) bool {
	if illust.XRestrict >= 1 || illust.Restrict >= 1 {
		return true
	}
	for _, tag := range pixivTagNames(illust) {
		if pixivR18Tags[strings.ToLower(tag)] {
			return true
		}
	}
	return false
}

// pixivTagNames ports v1 getPixivTags.
func pixivTagNames(illust pixivIllust) []string {
	out := make([]string, 0, len(illust.Tags))
	for _, tag := range illust.Tags {
		if name := strings.TrimSpace(tag.Name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// pixivBestStillImageURL ports v1 getBestStillImageUrl's default (non-original)
// preference order (pixiv.js:84-90).
func pixivBestStillImageURL(illust pixivIllust) string {
	if u := illust.ImageURLs.Large; u != "" {
		return u
	}
	for _, page := range illust.MetaPages {
		if u := page.ImageURLs.Large; u != "" {
			return u
		}
	}
	if u := illust.ImageURLs.Medium; u != "" {
		return u
	}
	if u := illust.MetaSinglePage.OriginalImageURL; u != "" {
		return u
	}
	for _, page := range illust.MetaPages {
		if u := page.ImageURLs.Original; u != "" {
			return u
		}
	}
	return illust.ImageURLs.SquareMedium
}

// IsPixivImageURL reports whether raw points at pixiv's image CDN. Such URLs
// need the Referer header, so callers must fetch them through PixivImage
// rather than a plain image download.
func IsPixivImageURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), "i.pximg.net")
}

// PixivImage downloads one i.pximg.net image with the required Referer. Any
// non-pixiv URL is refused: the guarded pipeline must be used for those.
func (c *Client) PixivImage(ctx context.Context, rawURL string) ([]byte, error) {
	if !IsPixivImageURL(rawURL) {
		return nil, fmt.Errorf("%w: bukan URL i.pximg.net", ErrUnsupportedMedia)
	}
	return c.pixivImage(ctx, rawURL)
}
