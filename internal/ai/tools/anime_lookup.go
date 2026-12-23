package tools

// anime_manga_lookup — v1 ANIME_MANGA_LOOKUP_TOOL + executeAnimeLookup
// (services/ai/animeTools.js:686-916). AniList GraphQL is the primary source
// with Jikan/MAL as the automatic fallback, matching v1 withAniListFallback:
// transport/status failures and empty primary results fall back, semantic
// GraphQL errors surface. Origin-filtered ANIME search/top are AniList-only
// because Jikan/MAL has no country filter for anime, so they fail explicitly
// rather than return unfiltered data.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

const (
	jikanBaseURL      = "https://api.jikan.moe/v4"
	animeResultLimit  = 10
	animeSynopsisMax  = 900
	animeBgMax        = 400
	animeInfoMax      = 4000
	animeListMax      = 3000
	animeMaxBytes     = 2 << 20
	animeArgsMaxBytes = 32 << 10
)

var animeOriginJikanType = map[string]string{"jp": "manga", "kr": "manhwa", "cn": "manhua"}

type animeArgs struct {
	Action    string          `json:"action"`
	Query     string          `json:"query"`
	MalID     json.RawMessage `json:"mal_id"`
	MediaType string          `json:"media_type"`
	Limit     json.RawMessage `json:"limit"`
	Filter    string          `json:"filter"`
	Origin    string          `json:"origin"`
}

type jikanEntry struct {
	MalID      int     `json:"mal_id"`
	AniListID  int     `json:"-"`
	URL        string  `json:"url"`
	Title      string  `json:"title"`
	TitleEng   string  `json:"title_english"`
	Type       string  `json:"type"`
	Status     string  `json:"status"`
	Year       int     `json:"year"`
	Score      float64 `json:"score"`
	ScoredBy   int     `json:"scored_by"`
	Rank       int     `json:"rank"`
	Popularity int     `json:"popularity"`
	Members    int     `json:"members"`
	Favorites  int     `json:"favorites"`
	Synopsis   string  `json:"synopsis"`
	Background string  `json:"background"`
	Episodes   int     `json:"episodes"`
	Volumes    int     `json:"volumes"`
	Chapters   int     `json:"chapters"`
	Duration   string  `json:"duration"`
	Rating     string  `json:"rating"`
	Source     string  `json:"source"`
	Season     string  `json:"season"`
	Aired      struct {
		String string `json:"string"`
	} `json:"aired"`
	Published struct {
		String string `json:"string"`
	} `json:"published"`
	Broadcast struct {
		String string `json:"string"`
	} `json:"broadcast"`
	Genres         []jikanName     `json:"genres"`
	Themes         []jikanName     `json:"themes"`
	Demographics   []jikanName     `json:"demographics"`
	Studios        []jikanName     `json:"studios"`
	Authors        []jikanName     `json:"authors"`
	Serializations []jikanName     `json:"serializations"`
	Streaming      []jikanName     `json:"streaming"`
	Relations      []jikanRelation `json:"relations"`
}

type jikanName struct {
	Name string `json:"name"`
}

type jikanRelation struct {
	Relation string       `json:"relation"`
	Entry    []jikanEntry `json:"entry"`
}

type jikanEnvelope[T any] struct {
	Data []T `json:"data"`
}

type jikanCharacters struct {
	Role      string `json:"role"`
	Favorites int    `json:"favorites"`
	Character struct {
		Name string `json:"name"`
	} `json:"character"`
	VoiceActors []jikanVoiceActor `json:"voice_actors"`
}

type jikanVoiceActor struct {
	Language string      `json:"language"`
	Person   jikanPerson `json:"person"`
}

type jikanPerson struct {
	Name string `json:"name"`
}

type jikanRecommendation struct {
	Entry jikanEntry `json:"entry"`
	Votes int        `json:"votes"`
}

func newAnimeLookupTool(c *Catalog) ai.Tool {
	rt := newAnimeRuntime()
	return webTool{
		catalog: c,
		name:    "anime_manga_lookup",
		description: "Look up anime/manga/manhwa/manhua/donghua/light-novel data from AniList (primary) with automatic MyAnimeList/Jikan fallback: " +
			"score/rank/popularity, synopsis, status, episode/chapter counts, genres, studios, authors, " +
			"characters + seiyuu, top charts, current season, and recommendations. " +
			"Use origin: jp=Japan, kr=manhwa, cn=manhua/donghua. Never invent absent scores/statistics.",
		spec: ai.ToolSpec{MaxSuccessPerTurn: 2},
		parameters: json.RawMessage(`{"type":"object","properties":{
			"action":{"type":"string","enum":["search","info","top","seasonal","characters","recommendations"],"description":"search: find titles. info: full title detail. top: chart. seasonal: current anime season. characters: cast + seiyuu. recommendations: similar titles."},
			"query":{"type":"string","description":"Title (required for search; fallback identifier for info/characters/recommendations)."},
			"mal_id":{"type":"number","description":"MyAnimeList ID; preferred for info/characters/recommendations."},
			"media_type":{"type":"string","enum":["anime","manga"],"description":"Default anime. manga includes manhwa/manhua/light novel, distinguished by origin."},
			"limit":{"type":"number","description":"Results 1-10 (default 5) for search/top/seasonal."},
			"filter":{"type":"string","enum":["airing","upcoming","bypopularity","favorite"],"description":"Optional for action=top."},
			"origin":{"type":"string","enum":["jp","kr","cn"],"description":"jp=Japan, kr=manhwa, cn=manhua/donghua."}
		},"required":["action"]}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			return runAnimeLookupRuntime(ctx, c, tc, rawArgs, rt)
		},
	}
}

// runAnimeLookup is the breaker-less entry for direct callers and tests.
func runAnimeLookup(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
	return runAnimeLookupRuntime(ctx, c, tc, rawArgs, newAnimeRuntime())
}

// errAnimeUsage marks zero-HTTP request/validation faults: they surface to the
// model as failures but must never trip the provider breaker.
var errAnimeUsage = errors.New("anime: usage")

// errAnimeNoResult marks a provider answer that carried no usable entry ("Anime
// failed: tidak ada hasil..."). The safe text is kept as the result content but
// the call must not be counted as a success.
var errAnimeNoResult = errors.New("anime: no result")

type animeUsageErr struct{ msg string }

func (e *animeUsageErr) Error() string { return e.msg }
func (e *animeUsageErr) Is(target error) bool {
	return target == errAnimeUsage
}

func animeUsage(format string, args ...any) error {
	return &animeUsageErr{msg: fmt.Sprintf(format, args...)}
}

// animeAction is a validated, normalized request ready for dispatch.
type animeAction struct {
	action, mediaType, origin, query, filter, typeLabel string
	malID, limit                                        int
}

// parseAnimeArgs validates before any breaker bookkeeping so bad arguments can
// never open the provider circuit without a single HTTP request.
func parseAnimeArgs(rawArgs json.RawMessage) (animeAction, error) {
	if len(rawArgs) > animeArgsMaxBytes {
		return animeAction{}, animeUsage("invalid arguments: too large")
	}
	var args animeArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return animeAction{}, animeUsage("invalid arguments")
	}
	a := animeAction{action: strings.ToLower(strings.TrimSpace(args.Action)), mediaType: "anime", limit: 5}
	if strings.EqualFold(strings.TrimSpace(args.MediaType), "manga") {
		a.mediaType = "manga"
	}
	if origin := strings.ToLower(strings.TrimSpace(args.Origin)); origin == "jp" || origin == "kr" || origin == "cn" {
		a.origin = origin
	}
	if f, ok := flexibleNumber(args.Limit); ok {
		a.limit = clampFloatToInt(f, 1, animeResultLimit)
	}
	a.query = strings.TrimSpace(args.Query)
	if f, ok := flexibleNumber(args.MalID); ok {
		a.malID = clampFloatToInt(f, 0, 1<<30)
	}
	if filter := strings.ToLower(strings.TrimSpace(args.Filter)); filter == "airing" || filter == "upcoming" || filter == "bypopularity" || filter == "favorite" {
		a.filter = filter
	}
	a.typeLabel = a.mediaType
	switch {
	case a.origin == "kr" && a.mediaType == "manga":
		a.typeLabel = "Manhwa"
	case a.origin == "kr":
		a.typeLabel = "Anime (KR)"
	case a.origin == "cn" && a.mediaType == "manga":
		a.typeLabel = "Manhua"
	case a.origin == "cn":
		a.typeLabel = "Donghua"
	case a.mediaType == "manga":
		a.typeLabel = "Manga"
	}
	switch a.action {
	case "search":
		if a.query == "" {
			return animeAction{}, animeUsage("anime failed: action=search butuh query judul")
		}
	case "info", "recommendations":
		if a.malID == 0 && a.query == "" {
			return animeAction{}, animeUsage("anime failed: butuh mal_id atau query judul")
		}
	case "characters":
		if a.mediaType == "manga" {
			return animeAction{}, animeUsage("anime failed: action=characters hanya untuk anime")
		}
		if a.malID == 0 && a.query == "" {
			return animeAction{}, animeUsage("anime failed: butuh mal_id atau query judul")
		}
	case "top", "seasonal":
	default:
		return animeAction{}, animeUsage("anime failed: action tidak dikenal (search/info/top/seasonal/characters/recommendations)")
	}
	return a, nil
}

// runAnimeLookupRuntime validates and honors caller cancellation first, checks
// the Catalog-scoped breaker, then runs the action. Only real provider failures
// (HTTP/semantic/empty upstream) count toward the breaker; usage faults and
// identified adult titles do not.
func runAnimeLookupRuntime(ctx context.Context, c *Catalog, _ ai.ToolContext, rawArgs json.RawMessage, rt *animeRuntime) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	a, err := parseAnimeArgs(rawArgs)
	if err != nil {
		return "", err
	}
	now := rt.now()
	if d := rt.breaker.remaining(now); d > 0 {
		mins := int((d + time.Minute - 1) / time.Minute)
		if mins < 1 {
			mins = 1
		}
		// Fail as an error (IsError true) so the source-unavailable text is not
		// counted as a successful tool call or deduped as a real answer.
		return "", fmt.Errorf("anime unavailable: AniList dan Jikan/MAL lagi error beruntun. Coba lagi dalam ~%d menit", mins)
	}
	out, err := runAnimeLookupAction(ctx, c, a, rt)
	if ctx.Err() != nil {
		return out, err
	}
	switch {
	case err == nil:
		if animeFailureText(out) {
			rt.breaker.recordFailure(rt.now())
			// No-result/failure text is never a successful tool answer: keep the
			// safe message but signal IsError so it is not counted as success.
			err = errAnimeNoResult
		} else {
			rt.breaker.recordSuccess()
		}
	case errors.Is(err, errAnimeUsage), errors.Is(err, errAnimeAdult):
		// Policy/usage outcome: leave breaker counters unchanged.
	default:
		rt.breaker.recordFailure(rt.now())
	}
	return out, err
}

func runAnimeLookupAction(ctx context.Context, c *Catalog, a animeAction, rt *animeRuntime) (string, error) {
	action := a.action
	mediaType := a.mediaType
	origin := a.origin
	limit := a.limit
	query := a.query
	malID := a.malID
	filter := a.filter
	typeLabel := a.typeLabel

	switch action {
	case "search":
		if query == "" {
			return "", fmt.Errorf("anime failed: action=search butuh query judul")
		}
		jikanSearch := func() (string, error) {
			params := url.Values{"q": {query}, "limit": {strconv.Itoa(limit)}, "sfw": {"true"}}
			if mediaType == "manga" && origin != "" {
				params.Set("type", animeOriginJikanType[origin])
			}
			var env jikanEnvelope[jikanEntry]
			if err := jikanGet(ctx, c, "/"+mediaType, params, &env); err != nil {
				return "", err
			}
			return formatAnimeSearch(capJikanEntries(env.Data, limit), mediaType, query, typeLabel), nil
		}
		if origin != "" && mediaType == "anime" {
			// v1 can only filter anime by country on AniList; Jikan/MAL has no
			// equivalent, so never fall back to unfiltered anime.
			list, err := anilistSearchMedia(ctx, c, rt, query, mediaType, limit, origin)
			if errors.Is(err, errAniListEmpty) {
				return formatAnimeSearch(nil, mediaType, query, typeLabel), nil
			}
			if err != nil {
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				return "", fmt.Errorf("anime failed: search anime origin %s tidak tersedia saat ini (%w). Jikan/MAL tidak punya filter negara untuk anime", strings.ToUpper(origin), err)
			}
			return formatAnimeSearch(list, mediaType, query, typeLabel), nil
		}
		return animeLookupWithFallback(ctx,
			func() (string, error) {
				list, err := anilistSearchMedia(ctx, c, rt, query, mediaType, limit, origin)
				if err != nil {
					return "", err
				}
				return formatAnimeSearch(list, mediaType, query, typeLabel), nil
			}, jikanSearch)
	case "info":
		return animeLookupWithFallback(ctx,
			func() (string, error) {
				media, err := anilistFullMedia(ctx, c, rt, malID, query, mediaType)
				if err != nil {
					return "", err
				}
				if media.IsAdult {
					return "", errAnimeAdult
				}
				return formatAnimeInfo(alFull(media), mediaType), nil
			},
			func() (string, error) {
				id, others, err := resolveAnimeID(ctx, c, malID, query, mediaType)
				if err != nil {
					return "", err
				}
				var single struct {
					Data jikanEntry `json:"data"`
				}
				if err := jikanGet(ctx, c, "/"+mediaType+"/"+strconv.Itoa(id)+"/full", nil, &single); err != nil {
					return "", err
				}
				if jikanAdult(single.Data) {
					return "", errAnimeAdult
				}
				out := formatAnimeInfo(single.Data, mediaType)
				if malID == 0 && len(others) > 1 {
					lines := []string{out, "", fmt.Sprintf("[Hasil search lain untuk %q]", query)}
					for i, entry := range others[1:animeMin(4, len(others))] {
						lines = append(lines, formatAnimeEntry(entry, i+1))
					}
					out = capAnime(strings.Join(lines, "\n"), animeInfoMax)
				}
				return out, nil
			})
	case "top":
		jikanTop := func() (string, error) {
			params := url.Values{"limit": {strconv.Itoa(limit)}, "sfw": {"true"}}
			if filter != "" {
				params.Set("filter", filter)
			}
			if mediaType == "manga" && origin != "" {
				params.Set("type", animeOriginJikanType[origin])
			}
			var env jikanEnvelope[jikanEntry]
			if err := jikanGet(ctx, c, "/top/"+mediaType, params, &env); err != nil {
				return "", err
			}
			return formatAnimeTop(capJikanEntries(env.Data, limit), typeLabel, filter), nil
		}
		if origin != "" && mediaType == "anime" {
			list, err := anilistTopMedia(ctx, c, rt, mediaType, limit, filter, origin)
			if errors.Is(err, errAniListEmpty) {
				return "Anime failed: top " + strings.ToLower(typeLabel) + " kosong.", nil
			}
			if err != nil {
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				return "", fmt.Errorf("anime failed: top %s tidak tersedia saat ini (%w). Jikan/MAL tidak punya filter negara untuk anime", strings.ToLower(typeLabel), err)
			}
			return formatAnimeTop(list, typeLabel, filter), nil
		}
		return animeLookupWithFallback(ctx,
			func() (string, error) {
				list, err := anilistTopMedia(ctx, c, rt, mediaType, limit, filter, origin)
				if err != nil {
					return "", err
				}
				return formatAnimeTop(list, typeLabel, filter), nil
			}, jikanTop)
	case "seasonal":
		return animeLookupWithFallback(ctx,
			func() (string, error) {
				list, err := anilistSeasonalMedia(ctx, c, rt, limit)
				if err != nil {
					return "", err
				}
				return formatAnimeSeasonal(list), nil
			},
			func() (string, error) {
				var env jikanEnvelope[jikanEntry]
				if err := jikanGet(ctx, c, "/seasons/now", url.Values{"limit": {strconv.Itoa(limit)}, "sfw": {"true"}}, &env); err != nil {
					return "", err
				}
				return formatAnimeSeasonal(capJikanEntries(env.Data, limit)), nil
			})
	case "characters":
		if mediaType == "manga" {
			return "", fmt.Errorf("anime failed: action=characters hanya untuk anime")
		}
		return animeLookupWithFallback(ctx,
			func() (string, error) {
				media, err := anilistFullMedia(ctx, c, rt, malID, query, "anime")
				if err != nil {
					return "", err
				}
				if media.IsAdult {
					return "", errAnimeAdult
				}
				return formatAnimeCharacters(alCharacters(media)), nil
			},
			func() (string, error) {
				id, _, err := resolveAnimeID(ctx, c, malID, query, "anime")
				if err != nil {
					return "", err
				}
				if adult, err := jikanTargetAdult(ctx, c, "anime", id); err != nil {
					return "", err
				} else if adult {
					return "", errAnimeAdult
				}
				var chars jikanEnvelope[jikanCharacters]
				if err := jikanGet(ctx, c, "/anime/"+strconv.Itoa(id)+"/characters", nil, &chars); err != nil {
					return "", err
				}
				return formatAnimeCharacters(capJikanCharacters(chars.Data, 10)), nil
			})
	case "recommendations":
		return animeLookupWithFallback(ctx,
			func() (string, error) {
				media, err := anilistFullMedia(ctx, c, rt, malID, query, mediaType)
				if err != nil {
					return "", err
				}
				if media.IsAdult {
					return "", errAnimeAdult
				}
				return formatAnimeRecommendations(alRecommendations(media)), nil
			},
			func() (string, error) {
				id, _, err := resolveAnimeID(ctx, c, malID, query, mediaType)
				if err != nil {
					return "", err
				}
				if adult, err := jikanTargetAdult(ctx, c, mediaType, id); err != nil {
					return "", err
				} else if adult {
					return "", errAnimeAdult
				}
				var recs jikanEnvelope[jikanRecommendation]
				if err := jikanGet(ctx, c, "/"+mediaType+"/"+strconv.Itoa(id)+"/recommendations", nil, &recs); err != nil {
					return "", err
				}
				return formatAnimeRecommendations(capJikanRecommendations(recs.Data, 10)), nil
			})
	default:
		return "", fmt.Errorf("anime failed: action tidak dikenal (search/info/top/seasonal/characters/recommendations)")
	}
}

func resolveAnimeID(ctx context.Context, c *Catalog, malID int, query, mediaType string) (int, []jikanEntry, error) {
	if malID > 0 {
		return malID, nil, nil
	}
	if query == "" {
		return 0, nil, fmt.Errorf("anime failed: butuh mal_id atau query judul")
	}
	var env jikanEnvelope[jikanEntry]
	if err := jikanGet(ctx, c, "/"+mediaType, url.Values{"q": {query}, "limit": {"5"}, "sfw": {"true"}}, &env); err != nil {
		return 0, nil, err
	}
	env.Data = capJikanEntries(env.Data, 5)
	if len(env.Data) == 0 || env.Data[0].MalID == 0 {
		return 0, nil, fmt.Errorf("anime failed: tidak ada hasil %s untuk %q", mediaType, query)
	}
	return env.Data[0].MalID, env.Data, nil
}

// capJikanEntries bounds a decoded Jikan list to the requested limit and drops
// adult titles even if the upstream ignored sfw. Bounded after decode so a
// 2 MiB hostile body cannot inflate the formatted output.
func capJikanEntries(list []jikanEntry, limit int) []jikanEntry {
	if limit <= 0 || limit > animeResultLimit {
		limit = animeResultLimit
	}
	out := make([]jikanEntry, 0, limit)
	for _, e := range list {
		if jikanAdult(e) {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func capJikanCharacters(list []jikanCharacters, limit int) []jikanCharacters {
	if len(list) > limit {
		return list[:limit]
	}
	return list
}

func capJikanRecommendations(list []jikanRecommendation, limit int) []jikanRecommendation {
	// Jikan recommendation entries usually carry only id/title (no rating or
	// genres), so per-entry adult identity is not always available; we still
	// drop any entry that does expose adult flags and never infer adult status
	// from title words. The target title's adult status is enforced separately
	// via jikanTargetAdult before this endpoint is called.
	out := make([]jikanRecommendation, 0, limit)
	for _, r := range list {
		if jikanAdult(r.Entry) {
			continue
		}
		out = append(out, r)
		if len(out) >= limit {
			break
		}
	}
	return out
}

// jikanTargetAdult fetches the target's full record to enforce adult policy
// before serving child endpoints (characters/recommendations) whose own JSON
// carries no reliable adult flag.
func jikanTargetAdult(ctx context.Context, c *Catalog, mediaType string, id int) (bool, error) {
	var single struct {
		Data jikanEntry `json:"data"`
	}
	if err := jikanGet(ctx, c, "/"+mediaType+"/"+strconv.Itoa(id)+"/full", nil, &single); err != nil {
		return false, err
	}
	return jikanAdult(single.Data), nil
}

// jikanAdult flags a direct Jikan record whose rating/genres identify adult
// content (MAL "Rx - Hentai"); used when no source isAdult flag is available.
func jikanAdult(e jikanEntry) bool {
	rating := strings.ToLower(e.Rating)
	if strings.Contains(rating, "hentai") || strings.Contains(rating, "rx") {
		return true
	}
	for _, g := range e.Genres {
		if strings.EqualFold(g.Name, "Hentai") {
			return true
		}
	}
	return false
}

func jikanGet(ctx context.Context, c *Catalog, path string, params url.Values, out any) error {
	u := jikanBaseURL + path
	if len(params) > 0 {
		u += "?" + params.Encode()
	}
	raw, status, err := publicJSONRequest(ctx, c, "GET", u, nil, animeMaxBytes)
	if err != nil {
		return fmt.Errorf("anime unavailable: %w", err)
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("anime failed (%d): Jikan/MAL", status)
	}
	if !json.Valid(raw) {
		return fmt.Errorf("anime failed: unreadable Jikan response")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("anime failed: unreadable Jikan response")
	}
	return nil
}

func formatAnimeEntry(e jikanEntry, index int) string {
	title := first(e.TitleEng, e.Title, "Untitled")
	year := ""
	if e.Year > 0 {
		year = strconv.Itoa(e.Year)
	}
	meta := strings.Join(nonEmpty(e.Type, year, e.Status), ", ")
	stats := make([]string, 0, 3)
	if e.Score > 0 {
		stats = append(stats, fmt.Sprintf("score %.2f", e.Score))
	}
	if e.ScoredBy > 0 {
		stats = append(stats, "by "+fmtCount(e.ScoredBy))
	}
	if e.Rank > 0 {
		stats = append(stats, "rank #"+strconv.Itoa(e.Rank))
	}
	line := fmt.Sprintf("%d. %s", index+1, title)
	if e.Title != "" && e.TitleEng != "" && e.Title != e.TitleEng {
		line += " (" + e.Title + ")"
	}
	if meta != "" {
		line += " [" + meta + "]"
	}
	if len(stats) > 0 {
		line += " - " + strings.Join(stats, " ")
	}
	if tag := animeIDLabel(e); tag != "" {
		line += " | " + tag
	}
	return line
}

func formatAnimeSearch(list []jikanEntry, mediaType, query, label string) string {
	if len(list) == 0 {
		return fmt.Sprintf("Anime failed: tidak ada hasil %s untuk %q.", mediaType, query)
	}
	lines := []string{fmt.Sprintf("[%s SEARCH %q - %d hasil. Pakai action=info dengan mal_id untuk detail lengkap.]", strings.ToUpper(label), query, len(list))}
	for i, e := range list {
		lines = append(lines, formatAnimeEntry(e, i))
		if s := capAnime(e.Synopsis, 220); s != "" {
			lines = append(lines, "   "+s)
		}
	}
	return capAnime(strings.Join(lines, "\n"), animeListMax)
}

func formatAnimeInfo(d jikanEntry, mediaType string) string {
	label := "ANIME INFO"
	if mediaType == "manga" {
		label = "MANGA INFO"
	}
	title := first(d.TitleEng, d.Title, "Anime")
	lines := []string{fmt.Sprintf("[%s] %s", label, title)}
	if d.Title != "" && d.TitleEng != "" && d.Title != d.TitleEng {
		lines[0] += " (" + d.Title + ")"
	}
	mal := first(d.URL, "https://myanimelist.net/"+mediaType+"/"+strconv.Itoa(d.MalID))
	malLine := mal
	if tag := animeIDLabel(d); tag != "" {
		malLine += " | " + tag
	}
	lines = append(lines, malLine)
	meta := nonEmpty(d.Type, volumeMeta(d, mediaType), d.Status, first(d.Aired.String, d.Published.String))
	if len(meta) > 0 {
		lines = append(lines, strings.Join(meta, " | "))
	}
	stats := make([]string, 0, 4)
	if d.Score > 0 {
		s := fmt.Sprintf("Score: %.2f", d.Score)
		if d.Rank > 0 {
			s += fmt.Sprintf(" (rank #%d)", d.Rank)
		}
		s += " dari " + fmtCount(d.ScoredBy) + " user"
		stats = append(stats, s)
	}
	if d.Popularity > 0 {
		stats = append(stats, fmt.Sprintf("Popularity: #%d", d.Popularity))
	}
	if d.Members > 0 {
		stats = append(stats, "Members: "+fmtCount(d.Members))
	}
	if mediaType == "anime" && d.Favorites > 0 {
		stats = append(stats, "Favorites: "+fmtCount(d.Favorites))
	}
	if len(stats) > 0 {
		lines = append(lines, strings.Join(stats, " | "))
	}
	if d.Rating != "" {
		lines = append(lines, "Age rating: "+d.Rating)
	}
	genres := nonEmpty(joinAnimeNames(d.Genres, 8), joinAnimeNames(d.Themes, 4), joinAnimeNames(d.Demographics, 3))
	if len(genres) > 0 {
		lines = append(lines, "Genre/Tema: "+strings.Join(genres, " | "))
	}
	prod := nonEmpty(joinAnimeNames(d.Studios, 3), d.Source, d.Duration, joinAnimeNames(d.Authors, 4), joinAnimeNames(d.Serializations, 3))
	if len(prod) > 0 {
		lines = append(lines, strings.Join(prod, " | "))
	}
	if d.Broadcast.String != "" {
		lines = append(lines, "Jadwal tayang: "+d.Broadcast.String)
	} else if d.Season != "" {
		lines = append(lines, "Musim: "+strings.TrimSpace(d.Season+" "+strconv.Itoa(d.Year)))
	}
	if s := joinAnimeNames(d.Streaming, 10); s != "" {
		lines = append(lines, "Streaming legal: "+s)
	}
	relations := make([]string, 0, 6)
	for _, rel := range d.Relations {
		if !strings.Contains(strings.ToLower(rel.Relation), "sequel") && !strings.Contains(strings.ToLower(rel.Relation), "prequel") &&
			!strings.Contains(strings.ToLower(rel.Relation), "adaptation") && !strings.Contains(strings.ToLower(rel.Relation), "side story") {
			continue
		}
		if names := joinAnimeEntries(rel.Entry, 4); names != "" {
			relations = append(relations, rel.Relation+": "+names)
		}
	}
	if len(relations) > 0 {
		lines = append(lines, "Relasi: "+strings.Join(relations, " | "))
	}
	if s := capAnime(d.Synopsis, animeSynopsisMax); s != "" {
		lines = append(lines, "Sinopsis: "+s)
	}
	if s := capAnime(d.Background, animeBgMax); s != "" {
		lines = append(lines, "Background: "+s)
	}
	return capAnime(strings.Join(lines, "\n"), animeInfoMax)
}

func volumeMeta(d jikanEntry, mediaType string) string {
	if mediaType == "manga" {
		return strings.Join(nonEmpty(countMeta(d.Volumes, "vol"), countMeta(d.Chapters, "ch")), " ")
	}
	if d.Episodes > 0 {
		return fmt.Sprintf("%d eps", d.Episodes)
	}
	if strings.EqualFold(d.Status, "Currently Airing") {
		return "ongoing"
	}
	return ""
}

func countMeta(n int, unit string) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf("%d %s", n, unit)
}

func formatAnimeTop(list []jikanEntry, typeLabel, filter string) string {
	if len(list) == 0 {
		return "Anime failed: top " + strings.ToLower(typeLabel) + " kosong."
	}
	head := "[TOP " + strings.ToUpper(typeLabel)
	if filter != "" {
		head += " (" + filter + ")"
	}
	head += "]"
	lines := []string{head}
	for i, e := range list {
		lines = append(lines, formatAnimeEntry(e, i))
	}
	return capAnime(strings.Join(lines, "\n"), animeListMax)
}

func formatAnimeSeasonal(list []jikanEntry) string {
	if len(list) == 0 {
		return "Anime failed: daftar anime musim ini kosong."
	}
	label := "ANIME SEASON NOW"
	if list[0].Season != "" && list[0].Year > 0 {
		label += " " + strings.ToUpper(list[0].Season+" "+strconv.Itoa(list[0].Year))
	}
	lines := []string{"[" + label + "]"}
	for i, e := range list {
		lines = append(lines, formatAnimeEntry(e, i))
	}
	return capAnime(strings.Join(lines, "\n"), animeListMax)
}

func formatAnimeCharacters(list []jikanCharacters) string {
	if len(list) == 0 {
		return "Anime failed: tidak ada data karakter."
	}
	lines := []string{"[ANIME CHARACTERS] (peran - karakter - seiyuu JP)"}
	for i, item := range list {
		if i >= 10 {
			break
		}
		va := ""
		for _, v := range item.VoiceActors {
			if v.Language == "Japanese" {
				va = v.Person.Name
				break
			}
		}
		if va == "" && len(item.VoiceActors) > 0 {
			va = item.VoiceActors[0].Person.Name
		}
		line := fmt.Sprintf("- %s - %s", first(item.Role, "?"), first(item.Character.Name, "?"))
		if va != "" {
			line += " - " + va
		}
		if item.Favorites > 0 {
			line += " (fav " + fmtCount(item.Favorites) + ")"
		}
		lines = append(lines, line)
	}
	return capAnime(strings.Join(lines, "\n"), animeListMax)
}

func formatAnimeRecommendations(list []jikanRecommendation) string {
	if len(list) == 0 {
		return "Anime failed: tidak ada rekomendasi untuk judul ini."
	}
	lines := []string{"[ANIME RECOMMENDATIONS] (judul mirip - jumlah vote user MAL)"}
	for i, item := range list {
		if i >= animeResultLimit {
			break
		}
		line := fmt.Sprintf("%d. %s", i+1, first(item.Entry.Title, "Untitled"))
		if tag := animeIDLabel(item.Entry); tag != "" {
			line += " | " + tag
		}
		if item.Votes > 0 {
			line += " - " + fmtCount(item.Votes) + " votes"
		}
		lines = append(lines, line)
	}
	return capAnime(strings.Join(lines, "\n"), animeListMax)
}

func joinAnimeNames(names []jikanName, max int) string {
	out := make([]string, 0, max)
	for _, n := range names {
		if strings.TrimSpace(n.Name) == "" {
			continue
		}
		out = append(out, n.Name)
		if len(out) >= max {
			break
		}
	}
	return strings.Join(out, ", ")
}

func nonEmpty(vals ...string) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

func fmtCount(n int) string {
	if n <= 0 {
		return ""
	}
	s := strconv.Itoa(n)
	out := make([]byte, 0, len(s)+len(s)/3)
	for i, ch := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, ch)
	}
	return string(out)
}

func animeMin(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func joinAnimeEntries(entries []jikanEntry, max int) string {
	out := make([]string, 0, max)
	for _, e := range entries {
		if strings.TrimSpace(e.Title) == "" {
			continue
		}
		out = append(out, e.Title)
		if len(out) >= max {
			break
		}
	}
	return strings.Join(out, ", ")
}

func capAnime(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if ai.UTF16Len(s) <= max {
		return s
	}
	cut := max - 1
	return strings.TrimRight(ai.CutUTF16(s, cut), " ") + "."
}

// jikanURLBridge ports v1 executeJikanUrlFetch: a single api.jikan.moe/v4 URL
// passed to web_fetch is parsed by the dedicated lookup, not raw-scraped.
// Returns isJikan=false for other hosts so the normal fetch path continues.
func jikanURLBridge(ctx context.Context, c *Catalog, raw string) (out string, isJikan bool, err error) {
	u, perr := url.Parse(strings.TrimSpace(raw))
	if perr != nil || !strings.EqualFold(u.Hostname(), "api.jikan.moe") {
		return "", false, nil
	}
	segments := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segments) < 2 || segments[0] != "v4" {
		return "", true, fmt.Errorf("anime failed: hanya Jikan v4 yang didukung")
	}
	resource := segments[1]
	if (resource == "anime" || resource == "manga") && len(segments) >= 3 {
		id, _ := strconv.Atoi(segments[2])
		if id > 0 {
			action := "info"
			if len(segments) >= 4 {
				switch segments[3] {
				case "characters":
					action = "characters"
				case "recommendations":
					action = "recommendations"
				}
			}
			args, _ := json.Marshal(map[string]any{"action": action, "mal_id": id, "media_type": resource})
			out, err := runAnimeTool(ctx, c, args)
			return out, true, err
		}
	}
	if resource == "top" && len(segments) >= 3 && (segments[2] == "anime" || segments[2] == "manga") {
		args, _ := json.Marshal(map[string]any{"action": "top", "media_type": segments[2], "limit": u.Query().Get("limit")})
		out, err := runAnimeTool(ctx, c, args)
		return out, true, err
	}
	if resource == "seasons" && len(segments) >= 3 && segments[2] == "now" {
		args, _ := json.Marshal(map[string]any{"action": "seasonal", "limit": u.Query().Get("limit")})
		out, err := runAnimeTool(ctx, c, args)
		return out, true, err
	}
	return "", true, fmt.Errorf("anime failed: endpoint Jikan ini tidak didukung lewat web_fetch; pakai anime_manga_lookup")
}

// runAnimeTool reuses the registered tool's captured runtime so the web_fetch
// bridge shares the same Catalog-scoped breaker without a Catalog field.
func runAnimeTool(ctx context.Context, c *Catalog, args json.RawMessage) (string, error) {
	if t, ok := c.Get("anime_manga_lookup"); ok {
		if wt, ok := t.(webTool); ok && wt.run != nil {
			return wt.run(ctx, c, ai.ToolContext{}, args)
		}
	}
	return runAnimeLookup(ctx, c, ai.ToolContext{}, args)
}

// animeIDLabel names whichever catalogue ID the evidence really carries.
// AniList entries without idMal must not claim a fabricated mal_id 0.
func animeIDLabel(e jikanEntry) string {
	if e.MalID > 0 {
		return "mal_id " + strconv.Itoa(e.MalID)
	}
	if e.AniListID > 0 {
		return "anilist_id " + strconv.Itoa(e.AniListID)
	}
	return ""
}
