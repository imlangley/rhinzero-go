// rhinapi_image_search.go - .carigambar <source> <query> through RhinAPI
// search.image. The SFW source set follows the gateway contract (bing,
// wallpaper, yande, konachan, google, pinterest, auto) and keeps the local
// rating filter; the existing RhinAI-first image commands stay untouched.
//
// Contract (plans/rhinapi-contract-specs-20261216.json):
//
//	GET /v1/search/image?q=&source=bing|wallpaper|yande|konachan&page=&limit=[&safety=sfw]
//	data.items[]{title,url,poster,fields{image_url,thumbnail_url,source_url,rating,nsfw,...}}
//
// One gateway call per command. Candidate bytes still go through the shared
// guarded SearchClient.Image + normalization used by every other image family;
// no direct provider fetch and no Termai/public fallback.
package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

const (
	carigambarRoute     = "carigambar"
	carigambarUsageText = "Cari gambar dari berbagai sumber"
	carigambarMaxQ      = 100 // search.image q max_len in the contract spec
	carigambarMaxJSON   = 4 << 20
)

// Fixed, in picker order. Google/Pinterest/Auto are part of the gateway's
// search.image contract and use the same local SFW rating policy as bing.
var carigambarSources = []string{"bing", "wallpaper", "yande", "konachan", "google", "pinterest", "auto"}

// carigambarOffered is what the picker lists. konachan stays typeable but is
// not offered: the service's requests to it have repeatedly been refused.
var carigambarOffered = []string{"bing", "google", "pinterest", "wallpaper", "yande", "auto"}

var carigambarSourceSet = func() map[string]bool {
	m := make(map[string]bool, len(carigambarSources))
	for _, s := range carigambarSources {
		m[s] = true
	}
	return m
}()

// RegisterRhinAPIImageSearchCommands registers the single .carigambar route.
// The parent calls it once from RegisterAll with the same live SearchClient the
// search family uses; the gateway is deps.RhinAPI, so no SearchClient method is
// added and no shared file is edited. Route cost (2) is owned by
// credits.CommandCost / the parent; the exact no-fetch words are declared via
// FreeMenuArgs below.
func RegisterRhinAPIImageSearchCommands(reg *dispatch.Registry, deps *Deps, client SearchClient) error {
	sc := &searchCmds{deps: deps, client: client, mem: newSearchMemory()}
	return reg.Register(dispatch.RouteSpec{
		Name:        carigambarRoute,
		Category:    "search",
		Description: carigambarUsageText,
		// Exact no-fetch words only: the empty trigger (picker) and each source
		// alone (no query -> guidance). A real query never matches and still
		// costs the approved 2 credits.
		FreeMenuArgs: []string{"", "bing", "wallpaper", "yande", "konachan", "google", "pinterest", "auto"},
		Handler:      sc.carigambarCmd(),
	})
}

func (sc *searchCmds) carigambarCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		source, rest := splitCarigambarSource(cc.Envelope.RawArgs)
		prefix := menuPrefix(cc.Envelope.Prefix)
		if source != "" && !carigambarSourceSet[source] {
			return &dispatch.UsageError{Message: carigambarUsage(prefix)}
		}
		// search.ParseArgs is the shared parser: --geser clamps into 1..MaxAmount
		// and --page into 1..MaxPage. The fallback amount is ONE, not the
		// library default of five (approved new-source contract).
		q := search.ParseArgs(stripBatchFlags(rest), 1)
		if q.Text == "" {
			return &dispatch.UsageError{Message: carigambarUsage(prefix)}
		}
		// This route is SFW-only. Reject the flags explicitly instead of
		// silently dropping a user's NSFW request, and reuse no consent guard.
		if q.NSFW || q.Confirm {
			return &dispatch.UsageError{Message: "carigambar cuma nampilin gambar yang aman ya. coba lagi tanpa opsi tambahan itu."}
		}
		if utf8.RuneCountInString(q.Text) > carigambarMaxQ {
			return &dispatch.UsageError{Message: fmt.Sprintf("kata kuncinya kepanjangan: maksimal %d karakter ya.", carigambarMaxQ)}
		}
		if source == "" {
			return sc.carigambarPicker(ctx, cc, q.Text, rest)
		}
		if !sc.ready() || sc.deps.RhinAPI == nil {
			return unavailable()
		}
		params := url.Values{
			"q":      {q.Text},
			"source": {source},
			"page":   {strconv.Itoa(q.Page)},
			"limit":  {strconv.Itoa(q.Amount)},
		}
		// Rated booru providers can enforce the safe rating server-side. Bing
		// and wallpaper have no provider that can honor safety=sfw, so sending it
		// guarantees a 400; the local rating filter below stays fail-closed.
		if carigambarMoebooruSources[source] {
			params.Set("safety", "sfw")
		}
		var data struct {
			Items    json.RawMessage `json:"items"`
			HasMore  *bool           `json:"has_more"`
			Returned *int            `json:"returned"`
		}
		if _, err := sc.deps.RhinAPI.Get(ctx, "/v1/search/image", params, carigambarMaxJSON, &data); err != nil {
			if errors.Is(err, rhinapi.ErrNotConfigured) {
				return unavailable()
			}
			var apiErr *rhinapi.Error
			if errors.As(err, &apiErr) && apiErr.Code == "not_found" {
				return &dispatch.UsageError{Message: "ga nemu gambar yang cocok."}
			}
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("carigambar: %w", err))
		}
		trimmed := bytes.TrimSpace(data.Items)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || trimmed[0] != '[' {
			cc.MarkMediaFailed()
			return errors.New("carigambar: items hasil tidak valid")
		}
		var items []carigambarItem
		if err := json.Unmarshal(trimmed, &items); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("carigambar: items hasil tidak valid: %w", err)
		}
		results := carigambarResults(source, items, q.Amount)
		if len(results) == 0 {
			return &dispatch.UsageError{Message: "gambarnya belum bisa gua ambil. coba ubah kata kunci atau ulangi nanti ya."}
		}

		// The service reports an actual end; a full-looking page must not offer
		// a dead "Lagi". Prefer has_more, then returned, and only fall back to
		// the legacy full-page heuristic when neither field is present.
		hasNext := len(results) >= q.Amount
		if data.HasMore != nil {
			hasNext = *data.HasMore
		} else if data.Returned != nil {
			hasNext = *data.Returned >= q.Amount
		}

		// The source is part of pager.text so both the carousel's last-card
		// "Lagi" and the album pager rebuild the same source+query invocation.
		// Without it a tap would silently re-run the default source.
		pager := searchPager{text: source + " " + q.Text, amount: q.Amount, page: q.Page}
		// One gateway call has happened; a later failure must not be replayed.
		cc.MarkNoRetry()
		if _, _, err := sc.sendImageBatchWithStyle(ctx, cc, "", "Gambar dari "+labelFor(imageSourceLabels, source).title, q.Text,
			results, 0, pager, hasNext, 0); err != nil {
			return providerFailureNote(fmt.Errorf("carigambar: %w", err))
		}
		return nil
	}
}

// carigambarPicker offers the sources for an already typed query: each row
// runs the search itself. The empty UsageError refunds the menu silently.
func (sc *searchCmds) carigambarPicker(ctx context.Context, cc *dispatch.CommandContext, query, rawQuery string) error {
	prefix := menuPrefix(cc.Envelope.Prefix)
	if sc.deps == nil || sc.deps.RhinAPIPicker == nil {
		return &dispatch.UsageError{Message: carigambarUsage(prefix)}
	}
	choices := make([]RhinAPIChoice, 0, len(carigambarOffered))
	for _, source := range carigambarOffered {
		label := labelFor(imageSourceLabels, source)
		choices = append(choices, RhinAPIChoice{
			Title:       label.title,
			Description: label.purpose,
			Command:     carigambarRoute,
			RawArgs:     strings.TrimSpace(rawQuery) + " -" + source,
		})
	}
	if err := sc.deps.RhinAPIPicker.Offer(ctx, cc, "Cari Gambar", "Pilih sumber untuk mencari "+uiCommand(query)+".", choices); err != nil {
		return err
	}
	return &dispatch.UsageError{Message: ""}
}

// carigambarUsage shows both ways to search and names every source.
func carigambarUsage(prefix string) string {
	names := make([]string, 0, len(carigambarSources))
	for _, name := range carigambarSources {
		names = append(names, uiCommand(name))
	}
	return uiJoin(
		commandUsage(carigambarUsageText+".",
			prefix+"carigambar <kata kunci> (pilih sumber dari daftar)",
			prefix+"carigambar <kata kunci> -bing",
			prefix+"carigambar pemandangan -bing --geser 3 (tampilkan 3 gambar)"),
		uiFact("Sumber", strings.Join(names, ", ")),
	)
}

// splitCarigambarSource reads "-source" anywhere, or a leading source word (the
// pager's own form). No source means the whole text is the query.
func splitCarigambarSource(raw string) (source, rest string) {
	fields := strings.Fields(raw)
	for i, field := range fields {
		if len(field) > 1 && field[0] == '-' && field[1] != '-' {
			return strings.ToLower(field[1:]), strings.Join(slices.Delete(fields, i, i+1), " ")
		}
	}
	if len(fields) > 0 && carigambarSourceSet[strings.ToLower(fields[0])] {
		return strings.ToLower(fields[0]), strings.Join(fields[1:], " ")
	}
	return "", strings.Join(fields, " ")
}

// carigambarItem is the service's canonical item shape (contract schema).
type carigambarItem struct {
	Title  string         `json:"title"`
	URL    string         `json:"url"`
	Poster string         `json:"poster"`
	Fields map[string]any `json:"fields"`
}

// carigambarMoebooruSources are the two Moebooru sources. Their service adapter
// (providers/image_extra.go:914: `if sfw && rating != "s" continue`) keeps only
// rating "s" for a safe query, so "s" is the Moebooru SAFE marker here -
// distinct from Danbooru, where "s" is sensitive. Proven by the actual service
// adapter, not inferred from Danbooru.
var carigambarMoebooruSources = map[string]bool{"yande": true, "konachan": true}

// carigambarResults maps typed canonical items onto search.Result and applies
// the safety filter before any image is fetched. Rated Moebooru requests carry
// safety=sfw; bing/wallpaper/google/pinterest/auto omit it because no provider
// can enforce it, while the local rating policy below still fails closed.
//
// Rating policy (fail closed):
//   - yande/konachan: "s" (Moebooru safe) or an explicit safe/general rating; a missing or other
//     rating is dropped rather than guessed safe.
//   - bing/wallpaper/google/pinterest/auto: g/general/safe or a missing rating;
//     "s" is NOT safe here and is dropped, as are q/questionable, sensitive
//     and explicit.
//   - nsfw=true and non-http(s) image URLs are always dropped.
//
// A missing rating is never labelled "safe" in the caption; reported metadata
// (rating, score, creator, license) is preserved as attribution.
func carigambarResults(source string, items []carigambarItem, limit int) []search.Result {
	out := make([]search.Result, 0, min(limit, len(items)))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		f := item.Fields
		if carigambarFieldTrue(f, "nsfw") {
			continue
		}
		rating := carigambarFieldString(f, "rating")
		if !carigambarSafeRating(source, rating) {
			continue
		}
		imageURL := carigambarHTTPURL(carigambarFieldString(f, "image_url"))
		if imageURL == "" {
			imageURL = carigambarHTTPURL(carigambarFieldString(f, "thumbnail_url"))
		}
		if imageURL == "" {
			imageURL = carigambarHTTPURL(item.Poster)
		}
		if imageURL == "" {
			// url may be the source page: use it only when it is not the same
			// page the service named in source_url.
			candidate := carigambarHTTPURL(item.URL)
			if candidate == "" || candidate == carigambarHTTPURL(carigambarFieldString(f, "source_url")) {
				continue
			}
			imageURL = candidate
		}
		if _, dup := seen[imageURL]; dup {
			continue
		}
		seen[imageURL] = struct{}{}

		pageURL := carigambarHTTPURL(carigambarFieldString(f, "source_url"))
		if pageURL == "" {
			pageURL = carigambarHTTPURL(item.URL)
		}
		title := strings.TrimSpace(item.Title)
		if title == "" {
			title = fmt.Sprintf("Gambar %d", len(out)+1)
		}
		out = append(out, search.Result{URL: imageURL, Source: pageURL, Title: title, Body: carigambarBody(f)})
		if len(out) >= limit {
			break
		}
	}
	return out
}

func carigambarSafeRating(source, rating string) bool {
	lr := strings.ToLower(strings.TrimSpace(rating))
	if carigambarMoebooruSources[source] {
		return lr == "s" || lr == "safe" || lr == "general" || lr == "g"
	}
	switch lr {
	case "", "g", "general", "safe":
		return true
	default:
		return false
	}
}

// carigambarBody renders reported attribution (rating/score/creator/license)
// without dropping required credit. Empty fields are omitted.
func carigambarBody(fields map[string]any) string {
	parts := make([]string, 0, 4)
	if score := carigambarFieldString(fields, "score"); score != "" {
		parts = append(parts, uiFact("Skor", uiMetric(score)))
	}
	if creator := carigambarFieldText(fields, "creator"); creator != "" {
		parts = append(parts, "Oleh: "+creator)
	}
	if license := carigambarFieldText(fields, "license"); license != "" {
		parts = append(parts, "Lisensi: "+license)
	}
	return strings.Join(parts, " · ")
}

// carigambarFieldText renders a string or an array of strings (some sources
// report creator/license as a list) joined with ", ".
func carigambarFieldText(fields map[string]any, key string) string {
	switch v := fields[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case []any:
		parts := make([]string, 0, len(v))
		for _, e := range v {
			if s, ok := e.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					parts = append(parts, s)
				}
			}
		}
		return strings.Join(parts, ", ")
	default:
		return ""
	}
}

func carigambarFieldString(fields map[string]any, key string) string {
	switch v := fields[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case json.Number:
		return v.String()
	default:
		return ""
	}
}

func carigambarFieldTrue(fields map[string]any, key string) bool {
	switch v := fields[key].(type) {
	case bool:
		return v
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(v))
		return b
	default:
		return false
	}
}

// carigambarHTTPURL returns only an absolute http(s) URL with a host. Any
// other scheme, a userinfo or a relative value is rejected before it can
// reach the guarded image client.
func carigambarHTTPURL(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return raw
	default:
		return ""
	}
}
