package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// TestAIParityAnimeActions drives every v1 action through the AniList primary
// path and asserts the real evidence plus the GraphQL query/variables that
// enforce type, country, sort/status, isAdult:false and the decode bound.
func TestAIParityAnimeActions(t *testing.T) {
	const searchEntry = `{"id":21,"idMal":21,"title":{"romaji":"One Piece","english":"One Piece"},"type":"ANIME","format":"TV","status":"RELEASING","episodes":1100,"averageScore":87,"popularity":250000,"seasonYear":1999,"countryOfOrigin":"JP","genres":["Action"],"description":"<p>Pirate <b>king</b></p>"}`
	const fullAnime = `{"id":21,"idMal":21,"title":{"romaji":"One Piece","english":"One Piece"},"description":"<p>Pirate <b>king</b></p>","type":"ANIME","format":"TV","status":"FINISHED","episodes":1000,"duration":24,"averageScore":87,"popularity":250000,"favourites":5000,"rankings":[{"rank":1,"type":"RATED","allTime":true},{"rank":2,"type":"POPULAR","allTime":true}],"genres":["Action"],"source":"MANGA","season":"FALL","seasonYear":1999,"startDate":{"year":1999,"month":10,"day":20},"endDate":{"year":2001,"month":3,"day":1},"isAdult":false,"siteUrl":"https://anilist.co/anime/21","countryOfOrigin":"JP","studios":{"nodes":[{"name":"Toei"}]},"streamingEpisodes":[{"site":"Crunchyroll"}],"relations":{"edges":[{"relationType":"SEQUEL","node":{"idMal":22,"title":{"romaji":"Two"}}}]},"stats":{"scoreDistribution":[{"score":90,"amount":1000},{"score":80,"amount":500}]},"staff":{"edges":[{"role":"Story","node":{"name":{"full":"Eiichiro Oda"}}}]}}`
	const fullManga = `{"id":7,"idMal":7,"title":{"romaji":"Berserk"},"type":"MANGA","format":"MANGA","status":"RELEASING","chapters":380,"volumes":42,"averageScore":94,"startDate":{"year":1989,"month":8,"day":25},"endDate":{"year":0},"isAdult":false,"siteUrl":"https://anilist.co/manga/7","countryOfOrigin":"JP","genres":["Action"]}`

	cases := []struct {
		name       string
		args       string
		respond    string
		wants      []string
		vars       map[string]any
		absentVars []string
		query      []string
	}{
		{
			name:    "search anime",
			args:    `{"action":"search","query":"one piece","limit":3}`,
			respond: `{"data":{"Page":{"media":[` + searchEntry + `]}}}`,
			wants:   []string{"One Piece", "mal_id 21", "score 8.70", "Pirate king"},
			vars:    map[string]any{"search": "one piece", "type": "ANIME", "perPage": float64(3)},
			query:   []string{"isAdult: false", "sort: SEARCH_MATCH", "countryOfOrigin: $country"},
		},
		{
			name:    "search anime origin cn",
			args:    `{"action":"search","query":"donghua","origin":"cn"}`,
			respond: `{"data":{"Page":{"media":[{"id":3,"idMal":3,"title":{"romaji":"Link Click"},"type":"ANIME","format":"ONA","countryOfOrigin":"CN"}]}}}`,
			wants:   []string{"DONGHUA SEARCH", "Link Click"},
			vars:    map[string]any{"country": "CN", "type": "ANIME"},
			query:   []string{"countryOfOrigin: $country"},
		},
		{
			name:    "search manga origin kr",
			args:    `{"action":"search","query":"solo","media_type":"manga","origin":"kr"}`,
			respond: `{"data":{"Page":{"media":[{"id":2,"idMal":2,"title":{"romaji":"Solo Leveling"},"type":"MANGA","format":"MANGA","countryOfOrigin":"KR","chapters":179}]}}}`,
			wants:   []string{"MANHWA SEARCH", "Manhwa", "mal_id 2"},
			vars:    map[string]any{"country": "KR", "type": "MANGA"},
			query:   []string{"countryOfOrigin: $country"},
		},
		{
			name:    "info anime",
			args:    `{"action":"info","mal_id":21}`,
			respond: `{"data":{"Media":` + fullAnime + `}}`,
			wants:   []string{"ANIME INFO", "mal_id 21", "Score: 8.70", "Toei", "Eiichiro Oda", "Streaming legal: Crunchyroll", "Relasi: Sequel: Two"},
			vars:    map[string]any{"idMal": float64(21), "type": "ANIME"},
			query:   []string{"isAdult: false", "characters(sort"},
		},
		{
			name:    "info manga",
			args:    `{"action":"info","mal_id":7,"media_type":"manga"}`,
			respond: `{"data":{"Media":` + fullManga + `}}`,
			wants:   []string{"MANGA INFO", "42 vol 380 ch", "mal_id 7"},
			vars:    map[string]any{"idMal": float64(7), "type": "MANGA"},
			query:   []string{"isAdult: false"},
		},
		{
			name:       "top anime default",
			args:       `{"action":"top","limit":5}`,
			respond:    `{"data":{"Page":{"media":[` + searchEntry + `]}}}`,
			wants:      []string{"[TOP ANIME]", "One Piece"},
			vars:       map[string]any{"type": "ANIME", "sort": []any{"SCORE_DESC"}},
			absentVars: []string{"status"},
			query:      []string{"sort: $sort", "isAdult: false"},
		},
		{
			name:    "top anime airing",
			args:    `{"action":"top","filter":"airing"}`,
			respond: `{"data":{"Page":{"media":[` + searchEntry + `]}}}`,
			wants:   []string{"[TOP ANIME (airing)]"},
			vars:    map[string]any{"status": "RELEASING", "sort": []any{"POPULARITY_DESC"}},
			query:   []string{"status: $status"},
		},
		{
			name:    "top anime origin jp",
			args:    `{"action":"top","origin":"jp"}`,
			respond: `{"data":{"Page":{"media":[` + searchEntry + `]}}}`,
			wants:   []string{"[TOP ANIME]"},
			vars:    map[string]any{"country": "JP", "type": "ANIME"},
			query:   []string{"countryOfOrigin: $country"},
		},
		{
			name:    "characters",
			args:    `{"action":"characters","mal_id":21}`,
			respond: `{"data":{"Media":{"type":"ANIME","characters":{"edges":[{"role":"MAIN","node":{"name":{"full":"Luffy"},"favourites":500},"voiceActors":[{"name":{"full":"Mayumi Tanaka"}}]}]}}}}`,
			wants:   []string{"ANIME CHARACTERS", "Main", "Luffy", "Mayumi Tanaka"},
			vars:    map[string]any{"idMal": float64(21), "type": "ANIME"},
			query:   []string{"characters(sort", "isAdult: false"},
		},
		{
			name:    "recommendations",
			args:    `{"action":"recommendations","mal_id":21}`,
			respond: `{"data":{"Media":{"type":"ANIME","recommendations":{"nodes":[{"rating":42,"mediaRecommendation":{"idMal":9,"title":{"romaji":"Similar Show"}}}]}}}}`,
			wants:   []string{"ANIME RECOMMENDATIONS", "Similar Show", "42 votes"},
			vars:    map[string]any{"idMal": float64(21), "type": "ANIME"},
			query:   []string{"recommendations(sort", "isAdult: false"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gql []byte
			jikanHits := 0
			c := animeHTTP(t, func(r *http.Request) (int, string) {
				if r.URL.Hostname() == "graphql.anilist.co" {
					gql, _ = io.ReadAll(r.Body)
					return 200, tc.respond
				}
				jikanHits++
				return 503, `{}`
			})
			out, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(tc.args))
			if err != nil {
				t.Fatalf("lookup: %v", err)
			}
			if jikanHits != 0 {
				t.Fatalf("AniList primary must not call Jikan, hits=%d", jikanHits)
			}
			for _, w := range tc.wants {
				if !strings.Contains(out, w) {
					t.Fatalf("output missing %q:\n%s", w, out)
				}
			}
			var sent struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			if err := json.Unmarshal(gql, &sent); err != nil {
				t.Fatalf("request body: %v", err)
			}
			for _, q := range tc.query {
				if !strings.Contains(sent.Query, q) {
					t.Fatalf("query missing %q:\n%s", q, sent.Query)
				}
			}
			for k, v := range tc.vars {
				if !reflect.DeepEqual(sent.Variables[k], v) {
					t.Fatalf("variable %s = %#v, want %#v", k, sent.Variables[k], v)
				}
			}
			for _, k := range tc.absentVars {
				if _, ok := sent.Variables[k]; ok {
					t.Fatalf("variable %s must be absent: %#v", k, sent.Variables[k])
				}
			}
		})
	}
}

func TestAnimeSeasonalAniList(t *testing.T) {
	season, year := currentAnimeSeason(time.Now())
	var vars map[string]any
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			raw, _ := io.ReadAll(r.Body)
			var sent struct {
				Variables map[string]any `json:"variables"`
			}
			_ = json.Unmarshal(raw, &sent)
			vars = sent.Variables
			return 200, `{"data":{"Page":{"media":[{"id":5,"idMal":5,"title":{"romaji":"Season Show"},"type":"ANIME","format":"TV","season":"` + season + `","seasonYear":` + strconv.Itoa(year) + `}]}}}`
		}
		return 503, `{}`
	})
	out, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"seasonal","limit":2}`))
	if err != nil {
		t.Fatalf("seasonal: %v", err)
	}
	want := "ANIME SEASON NOW " + season + " " + strconv.Itoa(year)
	if !strings.Contains(out, want) {
		t.Fatalf("seasonal label missing %q:\n%s", want, out)
	}
	if vars["season"] != season || vars["seasonYear"] != float64(year) {
		t.Fatalf("seasonal vars = %#v", vars)
	}
}

func TestAnimeSearchBoundsRemoteCount(t *testing.T) {
	var media []string
	for i := 1; i <= 12; i++ {
		media = append(media, `{"id":`+strconv.Itoa(i)+`,"idMal":`+strconv.Itoa(i)+`,"title":{"romaji":"Show `+strconv.Itoa(i)+`"},"type":"ANIME","format":"TV"}`)
	}
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 200, `{"data":{"Page":{"media":[` + strings.Join(media, ",") + `]}}}`
		}
		return 503, `{}`
	})
	out, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x","limit":2}`))
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if !strings.Contains(out, "1. Show 1") || !strings.Contains(out, "2. Show 2") {
		t.Fatalf("missing bounded results:\n%s", out)
	}
	if strings.Contains(out, "3. Show 3") {
		t.Fatalf("remote count not bounded to limit:\n%s", out)
	}
}

func TestAnimeAdultFixtureDropped(t *testing.T) {
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 200, `{"data":{"Page":{"media":[
				{"id":1,"idMal":1,"title":{"romaji":"Adult Only"},"type":"ANIME","format":"TV","isAdult":true},
				{"id":2,"idMal":2,"title":{"romaji":"Safe Show"},"type":"ANIME","format":"TV","isAdult":false}
			]}}}`
		}
		return 503, `{}`
	})
	out, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`))
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if strings.Contains(out, "Adult Only") {
		t.Fatalf("adult entry leaked:\n%s", out)
	}
	if !strings.Contains(out, "Safe Show") {
		t.Fatalf("safe entry missing:\n%s", out)
	}
}

func TestAnimeMangaInfoUsesMangaEndpoint(t *testing.T) {
	var jikanPaths []string
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 500, `{}`
		}
		jikanPaths = append(jikanPaths, r.URL.Path)
		if r.URL.Path == "/v4/manga/7/full" {
			return 200, `{"data":{"mal_id":7,"title":"Berserk","type":"Manga","chapters":380,"volumes":42,"status":"Publishing"}}`
		}
		return 404, `{}`
	})
	out, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"info","mal_id":7,"media_type":"manga"}`))
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if !strings.Contains(out, "MANGA INFO") || !strings.Contains(out, "Berserk") {
		t.Fatalf("manga info missing:\n%s", out)
	}
	for _, p := range jikanPaths {
		if strings.HasPrefix(p, "/v4/anime") {
			t.Fatalf("manga info must not use an anime endpoint: %v", jikanPaths)
		}
	}
}

func TestAnimeGraphQLErrorDoesNotFallBack(t *testing.T) {
	jikanHits := 0
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 200, `{"errors":[{"message":"semantic query error"}]}`
		}
		jikanHits++
		return 200, `{"data":[{"mal_id":1,"title":"Fallback"}]}`
	})
	_, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "semantic query error") {
		t.Fatalf("GraphQL error must surface, err=%v", err)
	}
	if jikanHits != 0 {
		t.Fatalf("GraphQL error must not fall back to Jikan, hits=%d", jikanHits)
	}
}

// ── correction 1: cancellation cause survives, no extra requests ──────────

func TestAnimeOriginCancellationPreservesCause(t *testing.T) {
	for _, action := range []string{"search", "top"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			jikanHits := 0
			c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Hostname() == "graphql.anilist.co" {
					cancel()
					<-r.Context().Done()
					return nil, r.Context().Err()
				}
				jikanHits++
				return &http.Response{StatusCode: 200, Body: respBody(`{"data":[]}`), Header: make(http.Header)}, nil
			}))
			args := `{"action":"` + action + `","query":"x","origin":"kr"}`
			_, err := runAnimeLookup(ctx, c, ai.ToolContext{}, json.RawMessage(args))
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("origin %s cancellation cause lost: %v", action, err)
			}
			if jikanHits != 0 {
				t.Fatalf("origin %s must not call Jikan after cancel, hits=%d", action, jikanHits)
			}
		})
	}
}

func TestAnimeFallbackCancellationPreservesCause(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	anilistHits, jikanHits := 0, 0
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			anilistHits++
			return &http.Response{StatusCode: 500, Body: respBody(`{}`), Header: make(http.Header)}, nil
		}
		jikanHits++
		cancel()
		<-r.Context().Done()
		return nil, r.Context().Err()
	}))
	_, err := runAnimeLookup(ctx, c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("fallback cancellation cause lost: %v", err)
	}
	if anilistHits != 1 || jikanHits != 1 {
		t.Fatalf("unexpected requests anilist=%d jikan=%d", anilistHits, jikanHits)
	}
}

// ── correction 2: adult fail-closed + dimension checks ────────────────────

func TestAnimeAdultFullFailsClosedNoFallback(t *testing.T) {
	jikanHits := 0
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 200, `{"data":{"Media":{"type":"ANIME","isAdult":true,"title":{"romaji":"Adult Show"}}}}`
		}
		jikanHits++
		return 200, `{"data":{"mal_id":1,"title":"Adult Show"}}`
	})
	_, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"info","mal_id":1}`))
	if !errors.Is(err, errAnimeAdult) {
		t.Fatalf("adult full must fail closed, err=%v", err)
	}
	if jikanHits != 0 {
		t.Fatalf("adult full must not fall back to unfiltered Jikan, hits=%d", jikanHits)
	}
}

func TestAnimeAdultRecommendationFiltered(t *testing.T) {
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 200, `{"data":{"Media":{"type":"ANIME","recommendations":{"nodes":[
				{"rating":5,"mediaRecommendation":{"idMal":2,"title":{"romaji":"Safe Rec"}}},
				{"rating":9,"mediaRecommendation":{"idMal":3,"isAdult":true,"title":{"romaji":"Adult Rec"}}}
			]}}}}`
		}
		return 500, `{}`
	})
	out, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"recommendations","mal_id":1}`))
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if strings.Contains(out, "Adult Rec") {
		t.Fatalf("adult recommendation leaked:\n%s", out)
	}
	if !strings.Contains(out, "Safe Rec") {
		t.Fatalf("safe recommendation missing:\n%s", out)
	}
}

func TestAnimeOriginMismatchNotLabelled(t *testing.T) {
	// Request origin=cn but AniList answers with a JP title: must not be
	// relabelled Donghua; the filtered result is empty.
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 200, `{"data":{"Page":{"media":[{"id":1,"idMal":1,"type":"ANIME","countryOfOrigin":"JP","title":{"romaji":"Japanese Show"}}]}}}`
		}
		return 500, `{}`
	})
	out, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x","origin":"cn"}`))
	if err == nil || !strings.Contains(err.Error(), "no result") {
		t.Fatalf("filtered lookup must be an explicit no-result, got out=%q err=%v", out, err)
	}
	if strings.Contains(out, "Donghua") || strings.Contains(out, "Japanese Show") {
		t.Fatalf("wrong-origin result leaked/labelled:\n%s", out)
	}
}

func TestAnimeMangaTypeMismatchUsesMangaFallback(t *testing.T) {
	var jikanPaths []string
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			// Hostile: answers an ANIME Media for a manga request.
			return 200, `{"data":{"Media":{"type":"ANIME","title":{"romaji":"Wrong Type"}}}}`
		}
		jikanPaths = append(jikanPaths, r.URL.Path)
		return 200, `{"data":{"mal_id":7,"title":"Berserk","type":"Manga","chapters":380}}`
	})
	out, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"info","mal_id":7,"media_type":"manga"}`))
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if strings.Contains(out, "Wrong Type") || !strings.Contains(out, "Berserk") {
		t.Fatalf("type mismatch not dropped:\n%s", out)
	}
	for _, p := range jikanPaths {
		if strings.HasPrefix(p, "/v4/anime") {
			t.Fatalf("manga request used anime endpoint: %v", jikanPaths)
		}
	}
}

// ── correction 3: Jikan fallback arrays bounded after decode ──────────────

func TestAnimeJikanSearchBoundsRemoteCount(t *testing.T) {
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 500, `{}`
		}
		return 200, jikanList(12)
	})
	out, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x","limit":2}`))
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if !strings.Contains(out, "1. Show 1") || !strings.Contains(out, "2. Show 2") || strings.Contains(out, "3. Show 3") {
		t.Fatalf("Jikan search not bounded:\n%s", out)
	}
}

func TestAnimeJikanTopBoundsRemoteCount(t *testing.T) {
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 500, `{}`
		}
		return 200, jikanList(12)
	})
	out, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"top","limit":3}`))
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if !strings.Contains(out, "3. Show 3") || strings.Contains(out, "4. Show 4") {
		t.Fatalf("Jikan top not bounded:\n%s", out)
	}
}

func jikanList(n int) string {
	var rows []string
	for i := 1; i <= n; i++ {
		rows = append(rows, `{"mal_id":`+strconv.Itoa(i)+`,"title":"Show `+strconv.Itoa(i)+`","type":"TV"}`)
	}
	return `{"data":[` + strings.Join(rows, ",") + `]}`
}

// ── correction 4: Catalog-scoped breaker ──────────────────────────────────

func breakerTestRuntime(now *time.Time) *animeRuntime {
	return &animeRuntime{
		breaker: &animeBreaker{},
		now:     func() time.Time { return *now },
		sleep:   func(context.Context, time.Duration) error { return nil },
	}
}

func TestAnimeBreakerOpensAfterThreeFailures(t *testing.T) {
	now := time.Unix(1000, 0)
	rt := breakerTestRuntime(&now)
	hits := 0
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		return &http.Response{StatusCode: 500, Body: respBody(`{}`), Header: make(http.Header)}, nil
	}))
	call := func() (string, error) {
		return runAnimeLookupRuntime(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`), rt)
	}
	for i := 0; i < 3; i++ {
		if _, err := call(); err == nil {
			t.Fatalf("failure %d must error", i)
		}
	}
	before := hits
	_, err := call()
	if err == nil || !strings.Contains(err.Error(), "anime unavailable") {
		t.Fatalf("breaker must return an explicit unavailable error, err=%v", err)
	}
	if hits != before {
		t.Fatalf("breaker must not call HTTP, hits %d->%d", before, hits)
	}
	now = now.Add(animeBreakerCooldown + time.Second)
	if _, err := call(); err == nil {
		t.Fatal("breaker must allow requests after cooldown")
	}
	if hits == before {
		t.Fatal("breaker did not reopen after cooldown")
	}
}

func TestAnimeBreakerSuccessResets(t *testing.T) {
	now := time.Unix(2000, 0)
	rt := breakerTestRuntime(&now)
	fail := true
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if fail {
			return &http.Response{StatusCode: 500, Body: respBody(`{}`), Header: make(http.Header)}, nil
		}
		if r.URL.Hostname() == "graphql.anilist.co" {
			return &http.Response{StatusCode: 200, Body: respBody(`{"data":{"Page":{"media":[{"id":1,"idMal":1,"type":"ANIME","title":{"romaji":"Ok"}}]}}}`), Header: make(http.Header)}, nil
		}
		return &http.Response{StatusCode: 500, Body: respBody(`{}`), Header: make(http.Header)}, nil
	}))
	call := func() {
		_, _ = runAnimeLookupRuntime(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`), rt)
	}
	call() // fail 1
	call() // fail 2
	fail = false
	call() // success resets
	fail = true
	call() // fail 1
	call() // fail 2
	if d := rt.breaker.remaining(now); d != 0 {
		t.Fatalf("success must reset failure count, open for %v", d)
	}
}

func TestAnimeBreakerIgnoresCancellation(t *testing.T) {
	now := time.Unix(3000, 0)
	rt := breakerTestRuntime(&now)
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 500, Body: respBody(`{}`), Header: make(http.Header)}, nil
	}))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runAnimeLookupRuntime(canceled, c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`), rt); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled call err=%v", err)
	}
	for i := 0; i < 2; i++ {
		_, _ = runAnimeLookupRuntime(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`), rt)
	}
	if d := rt.breaker.remaining(now); d != 0 {
		t.Fatalf("cancellation must not count toward breaker, open for %v", d)
	}
}

// ── correction 5: 429 retried once, cancellable ───────────────────────────

func TestAnime429RetriesOnce(t *testing.T) {
	now := time.Unix(4000, 0)
	sleeps := 0
	rt := &animeRuntime{breaker: &animeBreaker{}, now: func() time.Time { return now }, sleep: func(context.Context, time.Duration) error {
		sleeps++
		return nil
	}}
	anilistHits := 0
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			anilistHits++
			if anilistHits == 1 {
				return &http.Response{StatusCode: 429, Body: respBody(`{}`), Header: make(http.Header)}, nil
			}
			return &http.Response{StatusCode: 200, Body: respBody(`{"data":{"Page":{"media":[{"id":1,"idMal":1,"type":"ANIME","title":{"romaji":"One Piece"}}]}}}`), Header: make(http.Header)}, nil
		}
		return &http.Response{StatusCode: 500, Body: respBody(`{}`), Header: make(http.Header)}, nil
	}))
	out, err := runAnimeLookupRuntime(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`), rt)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if anilistHits != 2 || sleeps != 1 {
		t.Fatalf("429 retry once: hits=%d sleeps=%d", anilistHits, sleeps)
	}
	if !strings.Contains(out, "One Piece") {
		t.Fatalf("retry result missing:\n%s", out)
	}
}

func TestAnime429RetriesOnlyOnce(t *testing.T) {
	now := time.Unix(5000, 0)
	sleeps := 0
	rt := &animeRuntime{breaker: &animeBreaker{}, now: func() time.Time { return now }, sleep: func(context.Context, time.Duration) error {
		sleeps++
		return nil
	}}
	anilistHits := 0
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			anilistHits++
		}
		return &http.Response{StatusCode: 429, Body: respBody(`{}`), Header: make(http.Header)}, nil
	}))
	_, err := runAnimeLookupRuntime(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`), rt)
	if err == nil {
		t.Fatal("double 429 must error")
	}
	if anilistHits != 2 || sleeps != 1 {
		t.Fatalf("must retry exactly once: hits=%d sleeps=%d", anilistHits, sleeps)
	}
}

func TestAnime429RetryCancellable(t *testing.T) {
	now := time.Unix(6000, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt := &animeRuntime{breaker: &animeBreaker{}, now: func() time.Time { return now }, sleep: func(context.Context, time.Duration) error {
		cancel()
		return ctx.Err()
	}}
	anilistHits := 0
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		anilistHits++
		return &http.Response{StatusCode: 429, Body: respBody(`{}`), Header: make(http.Header)}, nil
	}))
	_, err := runAnimeLookupRuntime(ctx, c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`), rt)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("retry wait cancellation lost: %v", err)
	}
	if anilistHits != 1 {
		t.Fatalf("must not retry after cancel, hits=%d", anilistHits)
	}
}

func TestAnimeJikanFullAdultFailsClosed(t *testing.T) {
	// No AniList source adult flag: the direct Jikan full record must still be
	// rejected on its rating/genre before any output is produced.
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 500, `{}`
		}
		return 200, `{"data":{"mal_id":1,"title":"Secret","rating":"Rx - Hentai","genres":[{"name":"Hentai"}]}}`
	})
	_, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"info","mal_id":1}`))
	if !errors.Is(err, errAnimeAdult) {
		t.Fatalf("Jikan adult full must fail closed, err=%v", err)
	}
}

// ── correction: breaker ordering / usage faults / error semantics ─────────

func TestAnimeBreakerOpenCancellationWins(t *testing.T) {
	now := time.Unix(7000, 0)
	rt := breakerTestRuntime(&now)
	for i := 0; i < 3; i++ {
		rt.breaker.recordFailure(now)
	}
	if rt.breaker.remaining(now) == 0 {
		t.Fatal("breaker must be open")
	}
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("cancelled call must not reach HTTP: %s", r.URL.Host)
		return nil, nil
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := runAnimeLookupRuntime(ctx, c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`), rt)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("open breaker must not mask caller cancellation, err=%v", err)
	}
}

func TestAnimeInvalidArgsDoNotTripBreaker(t *testing.T) {
	now := time.Unix(7100, 0)
	rt := breakerTestRuntime(&now)
	hits := 0
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		return &http.Response{StatusCode: 500, Body: respBody(`{}`), Header: make(http.Header)}, nil
	}))
	for _, args := range []string{`{"action":"bogus"}`, `{"action":"search"}`, `not json`} {
		for i := 0; i < 3; i++ {
			if _, err := runAnimeLookupRuntime(context.Background(), c, ai.ToolContext{}, json.RawMessage(args), rt); err == nil {
				t.Fatalf("args %s must error", args)
			}
		}
	}
	if rt.breaker.remaining(now) != 0 {
		t.Fatal("zero-HTTP usage faults must not trip the breaker")
	}
	if hits != 0 {
		t.Fatalf("usage faults must not make HTTP calls, hits=%d", hits)
	}
}

func TestAnimeBreakerShortCircuitIsErrorNotSuccess(t *testing.T) {
	hits := 0
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		hits++
		return 500, `{}`
	})
	state := NewTurnState()
	for i := 0; i < 3; i++ {
		args := fmt.Sprintf(`{"action":"search","query":"q%d"}`, i)
		res, _ := c.ExecuteCall(context.Background(), ai.ToolContext{}, state, ai.ToolCall{Name: "anime_manga_lookup", Arguments: json.RawMessage(args)})
		if !res.IsError {
			t.Fatalf("provider failure %d must be IsError", i)
		}
	}
	before := hits
	res, _ := c.ExecuteCall(context.Background(), ai.ToolContext{}, state, ai.ToolCall{Name: "anime_manga_lookup", Arguments: json.RawMessage(`{"action":"search","query":"q9"}`)})
	if !res.IsError || !strings.Contains(strings.ToLower(res.Content), "unavailable") {
		t.Fatalf("open breaker must return an error result: %+v", res)
	}
	if hits != before {
		t.Fatalf("open breaker must not call HTTP, hits %d->%d", before, hits)
	}
	if n := state.Successes("anime_manga_lookup"); n != 0 {
		t.Fatalf("unavailable must not count as success, got %d", n)
	}
}

// ── correction: adult ordering / child endpoints / no word inference ──────

func TestAnimeTypeMismatchAdultNeverFallback(t *testing.T) {
	jikanHits := 0
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 200, `{"data":{"Media":{"type":"ANIME","isAdult":true,"title":{"romaji":"Adult"}}}}`
		}
		jikanHits++
		return 200, `{"data":{"mal_id":7,"title":"Adult"}}`
	})
	_, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"info","mal_id":7,"media_type":"manga"}`))
	if !errors.Is(err, errAnimeAdult) {
		t.Fatalf("type-mismatch adult must fail closed, err=%v", err)
	}
	if jikanHits != 0 {
		t.Fatalf("adult must not fall back, hits=%d", jikanHits)
	}
}

func TestAnimeJikanAdultTargetNoChildren(t *testing.T) {
	for _, action := range []string{"characters", "recommendations"} {
		t.Run(action, func(t *testing.T) {
			var paths []string
			c := animeHTTP(t, func(r *http.Request) (int, string) {
				if r.URL.Hostname() == "graphql.anilist.co" {
					return 500, `{}`
				}
				paths = append(paths, r.URL.Path)
				if strings.HasSuffix(r.URL.Path, "/full") {
					return 200, `{"data":{"mal_id":1,"title":"Secret","rating":"Rx - Hentai"}}`
				}
				return 200, `{"data":[]}`
			})
			_, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"`+action+`","mal_id":1}`))
			if !errors.Is(err, errAnimeAdult) {
				t.Fatalf("%s adult target must fail closed, err=%v", action, err)
			}
			for _, p := range paths {
				if strings.HasSuffix(p, "/characters") || strings.HasSuffix(p, "/recommendations") {
					t.Fatalf("%s must not reach child endpoint %s", action, p)
				}
			}
		})
	}
}

func TestAnimeJikanListAdultDropped(t *testing.T) {
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 500, `{}`
		}
		return 200, `{"data":[{"mal_id":1,"title":"Adult Jikan","rating":"Rx - Hentai"},{"mal_id":2,"title":"Safe Jikan","rating":"PG-13"}]}`
	})
	out, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`))
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if strings.Contains(out, "Adult Jikan") {
		t.Fatalf("adult Jikan entry leaked:\n%s", out)
	}
	if !strings.Contains(out, "Safe Jikan") {
		t.Fatalf("safe Jikan entry missing:\n%s", out)
	}
}

func TestAnimeRecommendationTitleWordsNotAdult(t *testing.T) {
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 200, `{"data":{"Media":{"type":"ANIME","recommendations":{"nodes":[{"rating":3,"mediaRecommendation":{"idMal":5,"title":{"romaji":"Hentai Club"}}}]}}}}`
		}
		return 500, `{}`
	})
	out, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"recommendations","mal_id":1}`))
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if !strings.Contains(out, "Hentai Club") {
		t.Fatalf("must not infer adult from title words:\n%s", out)
	}
}

// ── correction: Retry-After header semantics ──────────────────────────────

func TestAnimeRetryAfterHeader(t *testing.T) {
	cases := []struct {
		name   string
		header string
		set    bool
		want   time.Duration
	}{
		{"header2", "2", true, 2 * time.Second},
		{"header999", "999", true, 15 * time.Second},
		{"invalid", "abc", true, 6 * time.Second},
		{"missing", "", false, 6 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(8000, 0)
			var got time.Duration
			rt := &animeRuntime{breaker: &animeBreaker{}, now: func() time.Time { return now }, sleep: func(_ context.Context, d time.Duration) error {
				got = d
				return nil
			}}
			n := 0
			c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Hostname() == "graphql.anilist.co" {
					n++
					h := make(http.Header)
					if tc.set {
						h.Set("Retry-After", tc.header)
					}
					if n == 1 {
						return &http.Response{StatusCode: 429, Body: respBody(`{}`), Header: h}, nil
					}
					return &http.Response{StatusCode: 200, Body: respBody(`{"data":{"Page":{"media":[{"id":1,"idMal":1,"type":"ANIME","title":{"romaji":"Ok"}}]}}}`), Header: make(http.Header)}, nil
				}
				return &http.Response{StatusCode: 500, Body: respBody(`{}`), Header: make(http.Header)}, nil
			}))
			if _, err := runAnimeLookupRuntime(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`), rt); err != nil {
				t.Fatalf("lookup: %v", err)
			}
			if got != tc.want {
				t.Fatalf("retry wait = %v, want %v", got, tc.want)
			}
		})
	}
}
