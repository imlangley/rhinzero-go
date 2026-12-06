package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func animeHTTP(t *testing.T, handler func(r *http.Request) (int, string)) *Catalog {
	t.Helper()
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {})
	c.opts.HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		status, body := handler(r)
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    r,
		}, nil
	})}
	return c
}

func TestAnimeLookupActionMatrix(t *testing.T) {
	var paths []string
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		paths = append(paths, r.URL.Path+"?"+r.URL.RawQuery)
		switch {
		case r.URL.Path == "/v4/anime" && r.URL.Query().Get("q") != "":
			return 200, `{"data":[{"mal_id":1,"title":"One Piece","title_english":"One Piece","type":"TV","year":1999,"score":8.7,"scored_by":1000,"rank":10,"synopsis":"pirate"}]}`
		case r.URL.Path == "/v4/anime/1/full":
			return 200, `{"data":{"mal_id":1,"title":"One Piece","type":"TV","episodes":1000,"status":"Currently Airing","score":8.7,"rank":10,"scored_by":1000,"members":2000,"studios":[{"name":"Toei"}],"genres":[{"name":"Action"}],"synopsis":"pirate king"}}`
		case r.URL.Path == "/v4/top/manga":
			return 200, `{"data":[{"mal_id":2,"title":"Solo Leveling","type":"Manhwa","score":8.2,"rank":3}]}`
		case r.URL.Path == "/v4/seasons/now":
			return 200, `{"data":[{"mal_id":3,"title":"Season Show","season":"fall","year":2026,"score":7.9}]}`
		case r.URL.Path == "/v4/anime/1/characters":
			return 200, `{"data":[{"role":"Main","favorites":5,"character":{"name":"Luffy"},"voice_actors":[{"language":"Japanese","person":{"name":"Mayumi Tanaka"}}]}]}`
		case r.URL.Path == "/v4/anime/1/recommendations":
			return 200, `{"data":[{"entry":{"mal_id":9,"title":"Similar Show"},"votes":42}]}`
		}
		return 404, `{}`
	})

	cases := []struct {
		args string
		want string
	}{
		{`{"action":"search","query":"one piece"}`, "One Piece"},
		{`{"action":"info","mal_id":1}`, "Sinopsis: pirate king"},
		{`{"action":"top","media_type":"manga","origin":"kr"}`, "Solo Leveling"},
		{`{"action":"seasonal"}`, "ANIME SEASON NOW"},
		{`{"action":"characters","mal_id":1}`, "Mayumi Tanaka"},
		{`{"action":"recommendations","mal_id":1}`, "Similar Show"},
	}
	for _, tc := range cases {
		res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
			Name: "anime_manga_lookup", Arguments: json.RawMessage(tc.args),
		})
		if err != nil || res.IsError || !strings.Contains(res.Content, tc.want) {
			t.Fatalf("%s = %+v, err %v", tc.args, res, err)
		}
	}
	found := false
	for _, p := range paths {
		if strings.HasPrefix(p, "/v4/top/manga?") && strings.Contains(p, "type=manhwa") {
			found = true
		}
	}
	if !found {
		t.Fatalf("manga origin filter missing: %v", paths)
	}
}

func TestAnimeLookupOriginAnimeSearchNoUnfiltered(t *testing.T) {
	// Origin-filtered anime search is AniList-only too; a Jikan fallback would
	// silently drop the country filter, so it must not run.
	jikanHits := 0
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 503, `{}`
		}
		jikanHits++
		return 200, `{"data":[{"mal_id":1,"title":"Unfiltered"}]}`
	})
	_, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x","origin":"kr"}`))
	if err == nil || !strings.Contains(err.Error(), "tidak punya filter negara untuk anime") {
		t.Fatalf("origin anime search must fail explicitly, err=%v", err)
	}
	if jikanHits != 0 {
		t.Fatalf("origin anime search must not fall back to Jikan, hits=%d", jikanHits)
	}
}

func TestAnimeLookupOriginAnimeTopFails(t *testing.T) {
	// AniList origin-filtered anime top is the only source; when it fails the
	// tool must fail explicitly instead of returning unfiltered Jikan data.
	jikanHits := 0
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 500, `{}`
		}
		jikanHits++
		return 200, `{"data":[{"mal_id":1,"title":"Unfiltered"}]}`
	})
	_, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"top","origin":"jp","media_type":"anime"}`))
	if err == nil || !strings.Contains(err.Error(), "tidak punya filter negara untuk anime") {
		t.Fatalf("origin anime top must fail explicitly, err=%v", err)
	}
	if jikanHits != 0 {
		t.Fatalf("origin anime top must not fall back to Jikan, hits=%d", jikanHits)
	}
}

func TestAnimeLookupNon2xxCancelUnknownAndCap(t *testing.T) {
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		return 503, `{"data":[{"mal_id":1}]}`
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "anime_manga_lookup", Arguments: json.RawMessage(`{"action":"search","query":"x"}`),
	})
	if err == nil && !res.IsError {
		t.Fatalf("non-2xx must fail: %+v", res)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runAnimeLookup(ctx, c, ai.ToolContext{}, json.RawMessage(`{"action":"search","query":"x"}`)); err == nil {
		t.Fatal("canceled lookup must error")
	}

	if _, err := runAnimeLookup(context.Background(), c, ai.ToolContext{}, json.RawMessage(`{"action":"bogus"}`)); err == nil {
		t.Fatal("unknown action must fail")
	}

	good := animeHTTP(t, func(r *http.Request) (int, string) {
		return 200, `{"data":[{"mal_id":1,"title":"T"}]}`
	})
	state := NewTurnState()
	for i := 0; i < 2; i++ {
		q := fmt.Sprintf(`{"action":"search","query":"x%d"}`, i)
		if res, _ := good.ExecuteCall(context.Background(), ai.ToolContext{}, state, ai.ToolCall{Name: "anime_manga_lookup", Arguments: json.RawMessage(q)}); res.IsError {
			t.Fatalf("call %d failed: %+v", i, res)
		}
	}
	res, _ = good.ExecuteCall(context.Background(), ai.ToolContext{}, state, ai.ToolCall{Name: "anime_manga_lookup", Arguments: json.RawMessage(`{"action":"search","query":"x3"}`)})
	if !res.IsError || !strings.Contains(res.Content, "capped") {
		t.Fatalf("MaxSuccessPerTurn not enforced: %+v", res)
	}
	if _, ok := good.Get("anime_search"); !ok {
		t.Fatal("anime_search compatibility alias missing")
	}
}

func TestAnimeNoResultIsNotSuccess(t *testing.T) {
	// A provider answer with no entries is reported as a failed tool, not a
	// successful one: every no-result formatter returns "Anime failed: ..." with
	// a nil error, so the wrapper must still mark IsError and skip the counter.
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 200, `{"data":{"Page":{"media":[]}}}`
		}
		return 200, `{"data":[]}` // Jikan: empty result set
	})
	for _, args := range []string{
		`{"action":"search","query":"judul yang tidak ada xyz"}`,
		`{"action":"top"}`,
		`{"action":"seasonal"}`,
	} {
		state := NewTurnState()
		res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, state, ai.ToolCall{
			Name: "anime_manga_lookup", Arguments: json.RawMessage(args),
		})
		if err != nil {
			t.Fatalf("%s: execute err %v", args, err)
		}
		if !res.IsError || !strings.Contains(strings.ToLower(res.Content), "anime failed") {
			t.Fatalf("%s: no-result must be IsError with safe text, got %+v", args, res)
		}
		if n := state.Successes("anime_manga_lookup"); n != 0 {
			t.Fatalf("%s: no-result counted as %d successes", args, n)
		}
	}
}

func TestWebFetchJikanURLBridge(t *testing.T) {
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if r.URL.Path != "/v4/anime/1/full" {
			return 404, `{}`
		}
		return 200, `{"data":{"mal_id":1,"title":"One Piece","type":"TV","score":8.7,"synopsis":"pirate king"}}`
	})
	c.opts.APIBaseURL = "" // bridge must not need gateway credentials
	c.opts.APIKey = ""
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://api.jikan.moe/v4/anime/1/full"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "Sinopsis: pirate king") {
		t.Fatalf("jikan bridge = %+v, err %v", res, err)
	}

	c2, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("gateway must not be used for Jikan bridge")
	})
	res, _ = c2.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://api.jikan.moe/v4/bogus/x"}`),
	})
	if !res.IsError {
		t.Fatalf("unsupported Jikan endpoint must fail: %+v", res)
	}
	if bodies, _ := gw.snapshot(); len(bodies) != 0 {
		t.Fatalf("gateway calls = %d", len(bodies))
	}
}

func TestAnimeLookupAniListPrimarySearch(t *testing.T) {
	// Source parity: AniList is primary (Page.media), Jikan only on failure.
	c := animeHTTP(t, func(r *http.Request) (int, string) {
		if strings.HasPrefix(r.URL.Path, "/v4/") {
			return 503, `{}`
		}
		if r.URL.Hostname() == "graphql.anilist.co" {
			return 200, `{"data":{"Page":{"media":[{"id":21,"idMal":21,"type":"ANIME","title":{"romaji":"One Piece","english":"One Piece"},"format":"TV","seasonYear":1999,"averageScore":87,"siteUrl":"https://anilist.co/anime/21"}]}}}`
		}
		return 404, `{}`
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "anime_manga_lookup", Arguments: json.RawMessage(`{"action":"search","query":"one piece"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "One Piece") || !strings.Contains(res.Content, "mal_id 21") {
		t.Fatalf("AniList primary = %+v, err %v", res, err)
	}
	if _, ok := c.Get("anime_search"); !ok {
		t.Fatal("legacy AniList/Kitsu alias missing")
	}
}
