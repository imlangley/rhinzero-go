package tools

// AniList GraphQL client for anime_manga_lookup, ported from v1
// services/ai/animeTools.js:330-684. AniList is the primary source; the Jikan
// fallback lives in anime_lookup.go. Every query pins isAdult:false and the
// fixed graphql.anilist.co host via publicJSONRequest (dial-time public-IP pin,
// redirect revalidation, bounded body). Responses are re-checked against the
// requested type/origin and adult flag after decode, and results are bounded
// again so a lying remote limit or hostile payload cannot inflate or mislabel
// output. A Catalog-scoped breaker mirrors v1's 3-failure/90s cooldown.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// errAniListEmpty means AniList answered but had no usable media; like a
// transport failure this is eligible for the Jikan fallback (v1 throws on an
// empty list inside withAniListFallback). Semantic GraphQL errors are NOT.
var errAniListEmpty = errors.New("anilist: no results")

// errAnimeAdult marks an identified adult title: fail closed, never fall back
// to an unfiltered provider.
var errAnimeAdult = errors.New("anime failed: judul adult tidak ditampilkan")

const alSearchFields = `id idMal title { romaji english } type format status(version: 2)
  episodes chapters volumes averageScore popularity seasonYear countryOfOrigin isAdult
  startDate { year month day } genres description(asHtml: false)`

const alMediaFields = `id idMal title { romaji english native }
  description(asHtml: false) type format status(version: 2)
  episodes chapters volumes duration averageScore popularity favourites
  rankings { rank type allTime } genres source(version: 3)
  season seasonYear startDate { year month day } endDate { year month day }
  isAdult siteUrl countryOfOrigin studios(isMain: true) { nodes { name } }
  streamingEpisodes { title site url }
  relations { edges { relationType(version: 2) node { idMal type title { romaji english } } } }
  nextAiringEpisode { episode airingAt }
  stats { scoreDistribution { score amount } }`

const alDeepFields = `characters(sort: [ROLE, FAVOURITES_DESC], perPage: 10) {
    edges { role node { name { full } favourites } voiceActors(language: JAPANESE) { name { full } } }
  }
  staff(perPage: 8) { edges { role node { name { full } } } }
  recommendations(sort: RATING_DESC, perPage: 10) {
    nodes { rating mediaRecommendation { idMal type isAdult title { romaji english } averageScore } }
  }`

var (
	alSearchQuery = `query ($search: String, $type: MediaType, $perPage: Int, $country: CountryCode) {
  Page(page: 1, perPage: $perPage) {
    media(search: $search, type: $type, isAdult: false, countryOfOrigin: $country, sort: SEARCH_MATCH) { ` + alSearchFields + ` }
  }
}`
	alFullQuery = `query ($idMal: Int, $search: String, $type: MediaType) {
  Media(idMal: $idMal, search: $search, type: $type, isAdult: false) { ` + alMediaFields + ` ` + alDeepFields + ` }
}`
	alTopQuery = `query ($type: MediaType, $perPage: Int, $status: MediaStatus, $sort: [MediaSort], $country: CountryCode) {
  Page(page: 1, perPage: $perPage) {
    media(type: $type, isAdult: false, status: $status, countryOfOrigin: $country, sort: $sort) { ` + alSearchFields + ` }
  }
}`
	alSeasonalQuery = `query ($season: MediaSeason, $seasonYear: Int, $perPage: Int) {
  Page(page: 1, perPage: $perPage) {
    media(type: ANIME, isAdult: false, season: $season, seasonYear: $seasonYear, sort: POPULARITY_DESC) { ` + alSearchFields + ` }
  }
}`
)

var (
	alStatusAnime = map[string]string{"FINISHED": "Finished Airing", "RELEASING": "Currently Airing", "NOT_YET_RELEASED": "Not yet aired", "CANCELLED": "Cancelled", "HIATUS": "On Hiatus"}
	alStatusManga = map[string]string{"FINISHED": "Finished", "RELEASING": "Publishing", "NOT_YET_RELEASED": "Not yet published", "CANCELLED": "Cancelled", "HIATUS": "On Hiatus"}
	alFormatLabel = map[string]string{"TV": "TV", "TV_SHORT": "TV Short", "MOVIE": "Movie", "SPECIAL": "Special", "OVA": "OVA", "ONA": "ONA", "MUSIC": "Music", "MANGA": "Manga", "NOVEL": "Light Novel", "ONE_SHOT": "One-shot"}
	alRelation    = map[string]string{"SEQUEL": "Sequel", "PREQUEL": "Prequel", "ADAPTATION": "Adaptation", "SIDE_STORY": "Side story", "PARENT": "Parent story", "SPIN_OFF": "Spin-off"}
)

var (
	alBrTagRe   = regexp.MustCompile(`(?i)<br\s*/?\s*>`)
	alAnyTagRe  = regexp.MustCompile(`<[^>]+>`)
	alStaffRole = regexp.MustCompile(`(?i)story|art|original`)
	alHTMLRepl  = strings.NewReplacer("&quot;", `"`, "&#39;", "'", "&lt;", "<", "&gt;", ">", "&amp;", "&")
)

var alMonths = []string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}

// ── runtime: breaker + injectable clock/sleeper (no globals, no timers) ─────

const (
	animeBreakerThreshold = 3
	animeBreakerWindow    = 5 * time.Minute
	animeBreakerCooldown  = 90 * time.Second
	// v1 clamps Retry-After to <=15s and defaults to 6s when the header is
	// missing/unusable.
	animeRetryDefault = 6 * time.Second
	animeRetryMax     = 15 * time.Second
)

// animeRetryAfter parses a Retry-After seconds header using v1's numeric
// semantics: missing/invalid -> 6s default (v1 maps an invalid value to 0; we
// follow the parent-approved default), clamped to [0,15s].
func animeRetryAfter(h http.Header) time.Duration {
	raw := strings.TrimSpace(h.Get("Retry-After"))
	if raw == "" {
		return animeRetryDefault
	}
	sec, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(sec) {
		return animeRetryDefault
	}
	if sec < 0 {
		sec = 0
	}
	if sec > animeRetryMax.Seconds() {
		sec = animeRetryMax.Seconds()
	}
	return time.Duration(sec * float64(time.Second))
}

type animeBreaker struct {
	mu           sync.Mutex
	failures     int
	firstFailure time.Time
	openUntil    time.Time
}

func (b *animeBreaker) remaining(now time.Time) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.openUntil.IsZero() {
		return 0
	}
	if d := b.openUntil.Sub(now); d > 0 {
		return d
	}
	return 0
}

func (b *animeBreaker) recordFailure(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failures == 0 || now.Sub(b.firstFailure) > animeBreakerWindow {
		b.firstFailure = now
		b.failures = 0
	}
	b.failures++
	if b.failures >= animeBreakerThreshold && !now.Before(b.openUntil) {
		b.openUntil = now.Add(animeBreakerCooldown)
	}
}

func (b *animeBreaker) recordSuccess() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures = 0
	b.openUntil = time.Time{}
}

// animeRuntime carries the breaker plus injectable clock/sleeper so focused
// tests need no real 6s/90s waits. One instance is owned per tool catalog.
type animeRuntime struct {
	breaker *animeBreaker
	now     func() time.Time
	sleep   func(context.Context, time.Duration) error
}

func newAnimeRuntime() *animeRuntime {
	return &animeRuntime{breaker: &animeBreaker{}, now: time.Now, sleep: sleepContext}
}

// sleepContext is cancellation-aware and never uses time.Sleep.
func sleepContext(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ── wire types ─────────────────────────────────────────────────────────────

type alTitle struct {
	Romaji  string `json:"romaji"`
	English string `json:"english"`
	Native  string `json:"native"`
}

type alDate struct {
	Year  int `json:"year"`
	Month int `json:"month"`
	Day   int `json:"day"`
}

type alMedia struct {
	ID              int           `json:"id"`
	IDMal           int           `json:"idMal"`
	Title           alTitle       `json:"title"`
	Description     string        `json:"description"`
	Type            string        `json:"type"`
	Format          string        `json:"format"`
	Status          string        `json:"status"`
	Episodes        int           `json:"episodes"`
	Chapters        int           `json:"chapters"`
	Volumes         int           `json:"volumes"`
	Duration        int           `json:"duration"`
	AverageScore    int           `json:"averageScore"`
	Popularity      int           `json:"popularity"`
	Favourites      int           `json:"favourites"`
	Rankings        []alRanking   `json:"rankings"`
	Genres          []string      `json:"genres"`
	Source          string        `json:"source"`
	Season          string        `json:"season"`
	SeasonYear      int           `json:"seasonYear"`
	StartDate       alDate        `json:"startDate"`
	EndDate         alDate        `json:"endDate"`
	IsAdult         bool          `json:"isAdult"`
	SiteURL         string        `json:"siteUrl"`
	CountryOfOrigin string        `json:"countryOfOrigin"`
	Studios         alStudios     `json:"studios"`
	Streaming       []alStreaming `json:"streamingEpisodes"`
	Relations       alRelations   `json:"relations"`
	NextAiring      *alNextAiring `json:"nextAiringEpisode"`
	Stats           alStats       `json:"stats"`
	Characters      alCharEdges   `json:"characters"`
	Staff           alStaffEdges  `json:"staff"`
	Recommendations alRecNodes    `json:"recommendations"`
}

type alRanking struct {
	Rank    int    `json:"rank"`
	Type    string `json:"type"`
	AllTime bool   `json:"allTime"`
}

type alStudios struct {
	Nodes []struct {
		Name string `json:"name"`
	} `json:"nodes"`
}

type alStreaming struct {
	Title string `json:"title"`
	Site  string `json:"site"`
	URL   string `json:"url"`
}

type alRelations struct {
	Edges []struct {
		RelationType string `json:"relationType"`
		Node         struct {
			IDMal int     `json:"idMal"`
			Type  string  `json:"type"`
			Title alTitle `json:"title"`
		} `json:"node"`
	} `json:"edges"`
}

type alNextAiring struct {
	Episode  int   `json:"episode"`
	AiringAt int64 `json:"airingAt"`
}

type alStats struct {
	ScoreDistribution []struct {
		Score  int `json:"score"`
		Amount int `json:"amount"`
	} `json:"scoreDistribution"`
}

type alCharEdges struct {
	Edges []struct {
		Role string `json:"role"`
		Node struct {
			Name struct {
				Full string `json:"full"`
			} `json:"name"`
			Favourites int `json:"favourites"`
		} `json:"node"`
		VoiceActors []struct {
			Name struct {
				Full string `json:"full"`
			} `json:"name"`
		} `json:"voiceActors"`
	} `json:"edges"`
}

type alStaffEdges struct {
	Edges []struct {
		Role string `json:"role"`
		Node struct {
			Name struct {
				Full string `json:"full"`
			} `json:"name"`
		} `json:"node"`
	} `json:"edges"`
}

type alRecNodes struct {
	Nodes []struct {
		Rating              int `json:"rating"`
		MediaRecommendation struct {
			IDMal        int     `json:"idMal"`
			Type         string  `json:"type"`
			IsAdult      bool    `json:"isAdult"`
			Title        alTitle `json:"title"`
			AverageScore int     `json:"averageScore"`
		} `json:"mediaRecommendation"`
	} `json:"nodes"`
}

// ── transport ──────────────────────────────────────────────────────────────

// anilistCall POSTs one bounded GraphQL request and unwraps data. A 429 is
// retried once (caller-cancellable). A non-2xx status or GraphQL error is
// returned; callers decide whether it may fall back.
func anilistCall(ctx context.Context, c *Catalog, rt *animeRuntime, query string, variables map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return fmt.Errorf("anilist request: %w", err)
	}
	raw, status, header, err := publicJSONRequestHeaders(ctx, c, http.MethodPost, anilistEndpoint, body, catalogResponseBytes)
	if err != nil {
		return err
	}
	if status == http.StatusTooManyRequests {
		if serr := rt.sleep(ctx, animeRetryAfter(header)); serr != nil {
			return serr
		}
		if raw, status, _, err = publicJSONRequestHeaders(ctx, c, http.MethodPost, anilistEndpoint, body, catalogResponseBytes); err != nil {
			return err
		}
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("anilist HTTP %d: %s", status, providerErrorDetail(raw, catalogErrorBytes))
	}
	var env struct {
		Data   json.RawMessage    `json:"data"`
		Errors []providerGQLError `json:"errors"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("anilist response: %w", err)
	}
	if len(env.Errors) > 0 {
		return fmt.Errorf("%w: %s", errAniListGraphQL, sanitizeProviderDetail(env.Errors[0].Message, catalogErrorBytes))
	}
	if len(env.Data) == 0 {
		return fmt.Errorf("anilist response: missing data")
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("anilist response: %w", err)
	}
	return nil
}

func anilistSearchMedia(ctx context.Context, c *Catalog, rt *animeRuntime, query, mediaType string, limit int, origin string) ([]jikanEntry, error) {
	vars := map[string]any{"search": query, "type": strings.ToUpper(mediaType), "perPage": limit}
	if origin != "" {
		vars["country"] = strings.ToUpper(origin)
	}
	var data struct {
		Page struct {
			Media []alMedia `json:"media"`
		} `json:"Page"`
	}
	if err := anilistCall(ctx, c, rt, alSearchQuery, vars, &data); err != nil {
		return nil, err
	}
	list := alEntries(data.Page.Media, limit, mediaType, origin)
	if len(list) == 0 {
		return nil, errAniListEmpty
	}
	return list, nil
}

func anilistTopMedia(ctx context.Context, c *Catalog, rt *animeRuntime, mediaType string, limit int, filter, origin string) ([]jikanEntry, error) {
	sort, status := "SCORE_DESC", ""
	switch filter {
	case "airing":
		sort, status = "POPULARITY_DESC", "RELEASING"
	case "upcoming":
		sort, status = "POPULARITY_DESC", "NOT_YET_RELEASED"
	case "bypopularity":
		sort = "POPULARITY_DESC"
	case "favorite":
		sort = "FAVOURITES_DESC"
	}
	vars := map[string]any{"type": strings.ToUpper(mediaType), "perPage": limit, "sort": []string{sort}}
	if status != "" {
		vars["status"] = status
	}
	if origin != "" {
		vars["country"] = strings.ToUpper(origin)
	}
	var data struct {
		Page struct {
			Media []alMedia `json:"media"`
		} `json:"Page"`
	}
	if err := anilistCall(ctx, c, rt, alTopQuery, vars, &data); err != nil {
		return nil, err
	}
	list := alEntries(data.Page.Media, limit, mediaType, origin)
	if len(list) == 0 {
		return nil, errAniListEmpty
	}
	return list, nil
}

func anilistSeasonalMedia(ctx context.Context, c *Catalog, rt *animeRuntime, limit int) ([]jikanEntry, error) {
	season, year := currentAnimeSeason(rt.now())
	vars := map[string]any{"season": season, "seasonYear": year, "perPage": limit}
	var data struct {
		Page struct {
			Media []alMedia `json:"media"`
		} `json:"Page"`
	}
	if err := anilistCall(ctx, c, rt, alSeasonalQuery, vars, &data); err != nil {
		return nil, err
	}
	list := alEntries(data.Page.Media, limit, "anime", "")
	if len(list) == 0 {
		return nil, errAniListEmpty
	}
	// SEARCH_FIELDS carries seasonYear but not season; v1 passes the computed
	// season label, so stamp it on the entries the formatter reads.
	for i := range list {
		list[i].Season = strings.ToLower(season)
		if list[i].Year == 0 {
			list[i].Year = year
		}
	}
	return list, nil
}

func anilistFullMedia(ctx context.Context, c *Catalog, rt *animeRuntime, malID int, query, mediaType string) (alMedia, error) {
	if malID <= 0 && strings.TrimSpace(query) == "" {
		return alMedia{}, fmt.Errorf("anime failed: butuh mal_id atau query judul")
	}
	vars := map[string]any{"type": strings.ToUpper(mediaType)}
	if malID > 0 {
		vars["idMal"] = malID
	} else {
		vars["search"] = strings.TrimSpace(query)
	}
	var data struct {
		Media *alMedia `json:"Media"`
	}
	if err := anilistCall(ctx, c, rt, alFullQuery, vars, &data); err != nil {
		return alMedia{}, err
	}
	if data.Media == nil {
		return alMedia{}, errAniListEmpty
	}
	// Fail closed on an identified adult title before any type/origin reasoning,
	// so a type-mismatch+adult payload cannot slip into the Jikan fallback.
	if data.Media.IsAdult {
		return alMedia{}, errAnimeAdult
	}
	// A hostile/misconfigured response must not be labelled as the requested
	// type; drop it so the filtered Jikan fallback runs instead.
	if want := strings.ToUpper(mediaType); want != "" && !strings.EqualFold(data.Media.Type, want) {
		return alMedia{}, errAniListEmpty
	}
	return *data.Media, nil
}

// alEntries maps, dimension-checks and bounds a decoded page. Entries whose
// type/origin do not match the request or that are adult are dropped, so a
// hostile fixture cannot smuggle wrong-country results or adult titles in.
func alEntries(list []alMedia, limit int, wantType, wantOrigin string) []jikanEntry {
	out := make([]jikanEntry, 0, limit)
	for _, m := range list {
		if m.IsAdult {
			continue
		}
		if wantType != "" && !strings.EqualFold(m.Type, wantType) {
			continue
		}
		if wantOrigin != "" && !strings.EqualFold(m.CountryOfOrigin, wantOrigin) {
			continue
		}
		out = append(out, alEntry(m))
		if len(out) >= limit {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func alEntry(m alMedia) jikanEntry {
	manga := m.Type == "MANGA"
	statuses := alStatusAnime
	if manga {
		statuses = alStatusManga
	}
	status := statuses[m.Status]
	if status == "" {
		status = alTitleCase(m.Status)
	}
	year := m.SeasonYear
	if year == 0 {
		year = m.StartDate.Year
	}
	e := jikanEntry{
		MalID:     m.IDMal,
		AniListID: m.ID,
		Title:     m.Title.Romaji,
		TitleEng:  m.Title.English,
		Type:      alTypeLabel(m),
		Status:    status,
		Year:      year,
		Episodes:  m.Episodes,
		Chapters:  m.Chapters,
		Volumes:   m.Volumes,
		Synopsis:  alStripDescription(m.Description),
	}
	if m.AverageScore > 0 {
		e.Score = float64(m.AverageScore) / 10
	}
	for _, g := range m.Genres {
		e.Genres = append(e.Genres, jikanName{Name: g})
	}
	return e
}

func alFull(m alMedia) jikanEntry {
	e := alEntry(m)
	manga := m.Type == "MANGA"
	kind := "anime"
	if manga {
		kind = "manga"
	}
	if m.IDMal > 0 {
		e.URL = "https://myanimelist.net/" + kind + "/" + strconv.Itoa(m.IDMal)
	} else {
		e.URL = m.SiteURL
	}
	e.Source = alTitleCase(m.Source)
	if !manga && m.Duration > 0 {
		e.Duration = strconv.Itoa(m.Duration) + " min per ep"
	}
	e.ScoredBy = alTotalVoters(m)
	e.Rank = alAllTimeRank(m.Rankings, "RATED")
	e.Popularity = alAllTimeRank(m.Rankings, "POPULAR")
	e.Members = m.Popularity
	e.Favorites = m.Favourites
	if m.Season != "" {
		e.Season = strings.ToLower(m.Season)
	}
	if !manga && m.StartDate.Year > 0 {
		e.Aired.String = alDateString(m.StartDate) + " to " + alDateOrUnknown(m.EndDate)
	}
	if manga && m.StartDate.Year > 0 {
		e.Published.String = alDateString(m.StartDate) + " to " + alDateOrUnknown(m.EndDate)
	}
	if m.NextAiring != nil {
		e.Broadcast.String = "Episode " + strconv.Itoa(m.NextAiring.Episode) + " berikutnya tayang " +
			time.Unix(m.NextAiring.AiringAt, 0).UTC().Format(time.RFC3339)
	}
	for _, s := range m.Studios.Nodes {
		e.Studios = append(e.Studios, jikanName{Name: s.Name})
	}
	seen := make(map[string]bool, len(m.Streaming))
	for _, ep := range m.Streaming {
		if ep.Site == "" || seen[ep.Site] {
			continue
		}
		seen[ep.Site] = true
		e.Streaming = append(e.Streaming, jikanName{Name: ep.Site})
	}
	for _, edge := range m.Relations.Edges {
		label := alRelation[edge.RelationType]
		title := first(edge.Node.Title.English, edge.Node.Title.Romaji)
		if label == "" || title == "" {
			continue
		}
		e.Relations = append(e.Relations, jikanRelation{Relation: label, Entry: []jikanEntry{{Title: title}}})
	}
	for _, edge := range m.Staff.Edges {
		if alStaffRole.MatchString(edge.Role) && edge.Node.Name.Full != "" {
			e.Authors = append(e.Authors, jikanName{Name: edge.Node.Name.Full})
		}
	}
	return e
}

func alCharacters(m alMedia) []jikanCharacters {
	out := make([]jikanCharacters, 0, len(m.Characters.Edges))
	for _, edge := range m.Characters.Edges {
		if len(out) >= 10 {
			break
		}
		c := jikanCharacters{Favorites: edge.Node.Favourites, Role: "Supporting"}
		if edge.Role == "MAIN" {
			c.Role = "Main"
		}
		c.Character.Name = edge.Node.Name.Full
		for _, va := range edge.VoiceActors {
			c.VoiceActors = append(c.VoiceActors, jikanVoiceActor{Language: "Japanese", Person: jikanPerson{Name: va.Name.Full}})
		}
		out = append(out, c)
	}
	return out
}

func alRecommendations(m alMedia) []jikanRecommendation {
	out := make([]jikanRecommendation, 0, len(m.Recommendations.Nodes))
	for _, n := range m.Recommendations.Nodes {
		if len(out) >= 10 {
			break
		}
		mr := n.MediaRecommendation
		if mr.IsAdult {
			continue
		}
		title := first(mr.Title.English, mr.Title.Romaji)
		if mr.IDMal == 0 && title == "" {
			continue
		}
		if title == "" {
			title = "Untitled"
		}
		out = append(out, jikanRecommendation{Entry: jikanEntry{MalID: mr.IDMal, Title: title}, Votes: n.Rating})
	}
	return out
}

func alTypeLabel(m alMedia) string {
	origin := strings.ToUpper(m.CountryOfOrigin)
	switch {
	case m.Type == "MANGA" && origin == "KR":
		return "Manhwa"
	case m.Type == "MANGA" && origin == "CN":
		return "Manhua"
	case m.Type == "ANIME" && origin == "CN":
		return "Donghua"
	case m.Format == "NOVEL":
		return "Light Novel"
	}
	if v, ok := alFormatLabel[m.Format]; ok {
		return v
	}
	if s := alTitleCase(m.Format); s != "" {
		return s
	}
	return alTitleCase(m.Type)
}

func alTotalVoters(m alMedia) int {
	total := 0
	for _, b := range m.Stats.ScoreDistribution {
		total += b.Amount
	}
	return total
}

func alAllTimeRank(rankings []alRanking, kind string) int {
	for _, r := range rankings {
		if r.Type == kind && r.AllTime {
			return r.Rank
		}
	}
	return 0
}

func alStripDescription(v string) string {
	if v == "" {
		return ""
	}
	v = alBrTagRe.ReplaceAllString(v, " ")
	v = alAnyTagRe.ReplaceAllString(v, " ")
	v = alHTMLRepl.Replace(v)
	return strings.Join(strings.Fields(v), " ")
}

func alDateString(d alDate) string {
	if d.Year == 0 {
		return ""
	}
	var b strings.Builder
	if d.Month >= 1 && d.Month <= len(alMonths) {
		b.WriteString(alMonths[d.Month-1])
		b.WriteByte(' ')
	}
	if d.Day > 0 {
		b.WriteString(strconv.Itoa(d.Day))
		b.WriteString(", ")
	}
	b.WriteString(strconv.Itoa(d.Year))
	return b.String()
}

func alDateOrUnknown(d alDate) string {
	if s := alDateString(d); s != "" {
		return s
	}
	return "?"
}

// alTitleCase mirrors v1 titleCaseEnum for unmapped enum values.
func alTitleCase(v string) string {
	if v == "" {
		return ""
	}
	v = strings.ToLower(v)
	var b strings.Builder
	upNext := false
	for i := 0; i < len(v); i++ {
		ch := v[i]
		if ch == '_' {
			b.WriteByte(' ')
			upNext = true
			continue
		}
		if upNext && ch >= 'a' && ch <= 'z' {
			ch -= 'a' - 'A'
		}
		upNext = false
		b.WriteByte(ch)
	}
	s := b.String()
	if s[0] >= 'a' && s[0] <= 'z' {
		return string(s[0]-('a'-'A')) + s[1:]
	}
	return s
}

func currentAnimeSeason(now time.Time) (string, int) {
	month := int(now.UTC().Month())
	switch {
	case month <= 3:
		return "WINTER", now.UTC().Year()
	case month <= 6:
		return "SPRING", now.UTC().Year()
	case month <= 9:
		return "SUMMER", now.UTC().Year()
	default:
		return "FALL", now.UTC().Year()
	}
}

// animeLookupWithFallback is v1 withAniListFallback: transport/status failures
// and empty primary results try the Jikan fallback. A semantic GraphQL error,
// an identified adult title, or a cancelled/deadline context surfaces with its
// cause intact instead of blindly retrying.
func animeLookupWithFallback(ctx context.Context, primary, fallback func() (string, error)) (string, error) {
	out, err := primary()
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if errors.Is(err, errAniListGraphQL) || errors.Is(err, errAnimeAdult) {
		return "", err
	}
	fb, ferr := fallback()
	if ferr == nil {
		return fb, nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if errors.Is(ferr, context.Canceled) || errors.Is(ferr, context.DeadlineExceeded) || errors.Is(ferr, errAnimeAdult) {
		return "", ferr
	}
	return "", err
}

// animeFailureText mirrors v1 ANIME_FAILURE_TEXT for breaker bookkeeping.
func animeFailureText(out string) bool {
	s := strings.ToLower(strings.TrimSpace(out))
	for _, p := range []string{"anime failed", "anime error", "anime unavailable", "anilist "} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
