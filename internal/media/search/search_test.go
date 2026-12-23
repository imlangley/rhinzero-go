package search

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// routeFunc is a FetchFunc that answers from a URL→body table and records
// every request. It never touches the network.
type routeFunc struct {
	responses map[string]string
	status    map[string]int
	calls     []string
}

func (r *routeFunc) fetch(_ context.Context, req Request) ([]byte, error) {
	r.calls = append(r.calls, req.URL)
	if code := r.status[req.URL]; code != 0 && code >= 400 {
		return nil, errors.New("search: HTTP " + itoa(code))
	}
	for prefix, body := range r.responses {
		if strings.HasPrefix(req.URL, prefix) {
			return []byte(body), nil
		}
	}
	return nil, errors.New("search: no fixture for " + req.URL)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// ── safebooru: canonical search.image with sample + rating provenance ────────

func TestSafebooruCanonicalSearchUsesSampleAndRequiresSafeRating(t *testing.T) {
	var queries []url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/search/image" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		q := r.URL.Query()
		queries = append(queries, q)
		items := `[]`
		switch q.Get("q") {
		case "hatsune_miku":
			items = `[{"id":"first","title":"hatsune_miku","url":"https://safebooru.org/index.php?page=post&s=view&id=first","fields":{"image_url":"https://cdn.example/first.png","sample_url":"https://cdn.example/first-sample.jpg","rating":0}}]`
		case "miku_hatsune":
			items = `[
				{"id":"7296360","title":"1girl hatsune_miku vocaloid","url":"https://safebooru.org/index.php?page=post&s=view&id=7296360","fields":{"image_url":"https://cdn.example/original.png","sample_url":"https://cdn.example/sample.jpg","rating":0}},
				{"id":"7296130","title":"hatsune_miku","url":"https://safebooru.org/index.php?page=post&s=view&id=7296130","fields":{"image_url":"https://cdn.example/file-only.png","rating":"0"}},
				{"id":"unsafe","title":"untrusted rating","url":"https://safebooru.org/index.php?page=post&s=view&id=unsafe","fields":{"image_url":"https://cdn.example/unsafe.png","rating":"1"}},
				{"id":"unknown","title":"missing rating","url":"https://safebooru.org/index.php?page=post&s=view&id=unknown","fields":{"image_url":"https://cdn.example/unknown.png"}}
			]`
		}
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":`+items+`},"meta":{"provider":"safebooru"}}`), nil
	})})
	got, err := c.Safebooru(context.Background(), Args{Text: "hatsune miku", Amount: 5, Page: 2})
	if err != nil {
		t.Fatalf("Safebooru: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d results, want only the two rating-0 items", len(got))
	}
	if got[0].URL != "https://cdn.example/sample.jpg" || got[1].URL != "https://cdn.example/file-only.png" {
		t.Fatalf("sample/image preference = %+v", got)
	}
	if got[0].Source != "https://safebooru.org/index.php?page=post&s=view&id=7296360" ||
		!strings.Contains(got[0].Body, "- *Konten*: Aman") || !strings.Contains(got[0].Body, "*Tag*: 1girl, hatsune_miku, vocaloid") {
		t.Fatalf("canonical metadata/provenance = %+v", got[0])
	}
	wantQueries := []string{"hatsune_miku", "miku_hatsune", "hatsune*"}
	if len(queries) != len(wantQueries) {
		t.Fatalf("query variants = %d, want %d: %v", len(queries), len(wantQueries), queries)
	}
	for i, q := range queries {
		if q.Get("source") != "safebooru" || q.Get("q") != wantQueries[i] ||
			q.Get("page") != "2" || q.Get("limit") != "5" || q.Get("safety") != "sfw" {
			t.Fatalf("canonical request %d = %v", i, q)
		}
	}
}

func TestSafebooruResultBodyKeepsWholeTags(t *testing.T) {
	body := safebooruResultBody("1girl hatsune_miku vocaloid very_long_tag_that_still_fits absurdres blue_eyes long_hair twintails smile open_mouth")
	if !strings.Contains(body, "*Tag*: 1girl, hatsune_miku, vocaloid") {
		t.Fatalf("body = %q, want comma-separated whole tags", body)
	}
	if strings.Contains(body, "very_long_tag_that_still_fi.") || !strings.Contains(body, "lainnya)") {
		t.Fatalf("body = %q, want complete tags plus omitted count", body)
	}
}

func TestSafebooruAcceptsCanonicalSFWRatings(t *testing.T) {
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		items := `[
			{"id":"general","title":"a","url":"https://safebooru.org/index.php?page=post&s=view&id=1","fields":{"image_url":"https://cdn.example/general.jpg","rating":"general"}},
			{"id":"zero","title":"b","url":"https://safebooru.org/index.php?page=post&s=view&id=2","fields":{"image_url":"https://cdn.example/zero.jpg","rating":0}},
			{"id":"safe","title":"c","url":"https://safebooru.org/index.php?page=post&s=view&id=3","fields":{"image_url":"https://cdn.example/safe.jpg","rating":"safe"}},
			{"id":"g","title":"d","url":"https://safebooru.org/index.php?page=post&s=view&id=4","fields":{"image_url":"https://cdn.example/g.jpg","rating":"G"}},
			{"id":"questionable","title":"e","url":"https://safebooru.org/index.php?page=post&s=view&id=5","fields":{"image_url":"https://cdn.example/q.jpg","rating":"questionable"}},
			{"id":"sensitive","title":"f","url":"https://safebooru.org/index.php?page=post&s=view&id=6","fields":{"image_url":"https://cdn.example/s.jpg","rating":"sensitive"}},
			{"id":"missing","title":"g","url":"https://safebooru.org/index.php?page=post&s=view&id=7","fields":{"image_url":"https://cdn.example/m.jpg"}}
		]`
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":`+items+`},"meta":{"provider":"safebooru"}}`), nil
	})})
	got, err := c.Safebooru(context.Background(), Args{Text: "miku", Amount: 10, Page: 1})
	if err != nil {
		t.Fatalf("Safebooru: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("got %d results, want 4 canonical safe ratings", len(got))
	}
	wantURLs := []string{"https://cdn.example/general.jpg", "https://cdn.example/zero.jpg", "https://cdn.example/safe.jpg", "https://cdn.example/g.jpg"}
	for i, want := range wantURLs {
		if got[i].URL != want {
			t.Errorf("result %d URL = %q, want %q", i, got[i].URL, want)
		}
	}
}

func TestSafebooruEmptyResultsStayEmpty(t *testing.T) {
	var calls int
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[]},"meta":{"provider":"safebooru"}}`), nil
	})})
	got, err := c.Safebooru(context.Background(), Args{Text: "hatsune miku", Amount: 5, Page: 1})
	if err != nil || len(got) != 0 {
		t.Fatalf("got (%v,%v), want empty results", got, err)
	}
	if calls != 3 {
		t.Fatalf("query variants called %d times, want 3", calls)
	}
}

func TestSafebooruEmptyQueryCallsNoProvider(t *testing.T) {
	var calls int
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[]}}`), nil
	})})
	got, err := c.Safebooru(context.Background(), Args{Text: "   ", Amount: 5, Page: 1})
	if err != nil || got != nil {
		t.Fatalf("got (%v,%v)", got, err)
	}
	if calls != 0 {
		t.Fatalf("provider called for empty query: %d", calls)
	}
}

// ── danbooru: SAFE by default, filtered even when the provider ignores it ───

func TestDanbooruDropsExplicitByDefault(t *testing.T) {
	var queries []url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		queries = append(queries, r.URL.Query())
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[
			{"id":"1","title":"safe one","url":"https://danbooru.donmai.us/posts/1","fields":{"image_url":"https://cdn.example/a.jpg","rating":"g","score":10}},
			{"id":"2","title":"explicit one","url":"https://danbooru.donmai.us/posts/2","fields":{"image_url":"https://cdn.example/b.jpg","rating":"e","score":5}}
		]},"meta":{"provider":"danbooru"}}`), nil
	})})
	got, err := c.Danbooru(context.Background(), Args{Text: "hatsune miku", Amount: 5, Page: 1}, false)
	if err != nil {
		t.Fatalf("Danbooru: %v", err)
	}
	if len(got) != 1 || got[0].URL != "https://cdn.example/a.jpg" {
		t.Fatalf("SAFE filter leaked: %+v", got)
	}
	if !strings.Contains(got[0].Body, "- *Konten*: Aman") || !strings.Contains(got[0].Body, "*Skor*: 10") {
		t.Fatalf("body = %q", got[0].Body)
	}
	if len(queries) == 0 {
		t.Fatal("service not called")
	}
	for _, q := range queries {
		if q.Get("source") != "danbooru" || q.Get("safety") != "sfw" ||
			!strings.HasPrefix(q.Get("q"), "rating:general ") || q.Get("page") != "1" || q.Get("limit") != "5" {
			t.Fatalf("safe request = %v", q)
		}
	}
}

func TestDanbooruExplicitOptInKeepsExplicit(t *testing.T) {
	var queries []url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		queries = append(queries, r.URL.Query())
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[
			{"id":"1","title":"safe one","url":"https://danbooru.donmai.us/posts/1","fields":{"image_url":"https://cdn.example/a.jpg","rating":"g","score":10}},
			{"id":"2","title":"explicit one","url":"https://danbooru.donmai.us/posts/2","fields":{"image_url":"https://cdn.example/b.jpg","rating":"e","score":5}}
		]},"meta":{"provider":"danbooru"}}`), nil
	})})
	got, err := c.Danbooru(context.Background(), Args{Text: "hatsune miku", Amount: 5, Page: 1}, true)
	if err != nil {
		t.Fatalf("Danbooru: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("explicit opt-in dropped posts: %+v", got)
	}
	if len(queries) == 0 || queries[0].Has("safety") || strings.Contains(queries[0].Get("q"), "rating:general") {
		t.Fatalf("opt-in request still pinned safety: %v", queries)
	}
	if !strings.Contains(got[1].Body, "*Konten*: Dewasa") {
		t.Fatalf("explicit rating label = %q", got[1].Body)
	}
}

// ── waifu.im: canonical random.item; nsfw items never leak without opt-in ───

const waifuServiceItems = `{"data":{"source":"waifu","items":[
 {"image_url":"https://cdn.waifu.im/a.png","url":"https://pixiv.net/a","fields":{"source":"waifu","artist":"Artist A","id":"1","nsfw":false}},
 {"image_url":"https://cdn.waifu.im/b.png","fields":{"source":"waifu","artist":"by rhinzu","id":"2","nsfw":true}}
],"returned":2},"meta":{"provider":"waifu-im"}}`

func TestWaifuImFiltersNsfwByDefault(t *testing.T) {
	var query url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		query = r.URL.Query()
		return rhinAPIJSONResponse(r, http.StatusOK, waifuServiceItems), nil
	})})
	got, err := c.WaifuIm(context.Background(), Args{Text: "waifu", Amount: 5}, false)
	if err != nil {
		t.Fatalf("WaifuIm: %v", err)
	}
	if len(got) != 1 || got[0].URL != "https://cdn.waifu.im/a.png" {
		t.Fatalf("nsfw leak: %+v", got)
	}
	if query.Get("source") != "waifu" || query.Get("count") != "5" || query.Get("nsfw") != "false" || query.Get("tags") != "waifu" {
		t.Errorf("random.item request = %v", query)
	}
}

// A provider that ignores nsfw=false must still be filtered by response.
func TestWaifuImResponseFilterEvenWhenProviderLeaks(t *testing.T) {
	var query url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		query = r.URL.Query()
		return rhinAPIJSONResponse(r, http.StatusOK, waifuServiceItems), nil
	})})
	got, err := c.WaifuIm(context.Background(), Args{Text: "waifu", Amount: 5}, true)
	if err != nil {
		t.Fatalf("WaifuIm: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("explicit opt-in dropped items: %+v", got)
	}
	if query.Get("nsfw") != "true" {
		t.Errorf("request not NSFW: %v", query)
	}
	if strings.Contains(got[1].Body, "by rhinzu") || strings.Contains(got[1].Body, "Artist:") ||
		strings.Contains(got[1].Body, "Pembuat") || !strings.Contains(got[1].Body, "*Konten*: Dewasa") {
		t.Errorf("nsfw metadata = %q", got[1].Body)
	}
}

func TestWaifuImFallsBackToNekosBest(t *testing.T) {
	var query url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		query = r.URL.Query()
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"source":"waifu","items":[
			{"image_url":"https://nekos.best/api/v2/neko/x.png","url":"https://pixiv.net/a","fields":{"source":"waifu","artist":"フィア"}}
		],"returned":1},"meta":{"provider":"nekos-best"}}`), nil
	})})
	got, err := c.WaifuIm(context.Background(), Args{Amount: 5}, false)
	if err != nil {
		t.Fatalf("WaifuIm fallback: %v", err)
	}
	if len(got) != 1 || got[0].URL != "https://nekos.best/api/v2/neko/x.png" {
		t.Fatalf("fallback results = %+v", got)
	}
	if got[0].Title != "Waifu #1" || strings.Contains(got[0].Title, "Nekos") {
		t.Errorf("title must not expose fallback provider: %q", got[0].Title)
	}
	if query.Has("tags") {
		t.Errorf("default waifu request must omit tags so fallback stays eligible: %v", query)
	}
}

func TestWaifuImFallsBackToNekosLife(t *testing.T) {
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"source":"waifu","image_url":"https://cdn.nekos.life/waifu/x.jpg","fields":{"source":"waifu"}},"meta":{"provider":"nekos-life"}}`), nil
	})})
	got, err := c.WaifuIm(context.Background(), Args{Amount: 1}, false)
	if err != nil {
		t.Fatalf("WaifuIm second fallback: %v", err)
	}
	if len(got) != 1 || got[0].URL != "https://cdn.nekos.life/waifu/x.jpg" {
		t.Fatalf("nekos.life results = %+v", got)
	}
	if got[0].Title != "Waifu #1" || got[0].Body != "- *Konten*: Aman" {
		t.Errorf("nekos.life mapping = title %q body %q", got[0].Title, got[0].Body)
	}
}

func TestWaifuImNSFWDoesNotFallback(t *testing.T) {
	var calls int
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Query().Get("nsfw") != "true" {
			t.Errorf("nsfw request = %v", r.URL.Query())
		}
		return rhinAPIJSONResponse(r, http.StatusServiceUnavailable, `{"error":{"code":"upstream_unavailable","retryable":true,"outcome_unknown":false}}`), nil
	})})
	if _, err := c.WaifuIm(context.Background(), Args{Text: "waifu", Amount: 5}, true); err == nil {
		t.Fatal("NSFW service error was swallowed")
	}
	if calls != 1 {
		t.Fatalf("service calls = %d, want 1 (no client fallback/retry)", calls)
	}
}

func TestWaifuImNekosLifeRejectsMalformedURL(t *testing.T) {
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"source":"waifu","image_url":"javascript:alert(1)","fields":{"source":"waifu"}},"meta":{"provider":"nekos-life"}}`), nil
	})})
	got, err := c.WaifuIm(context.Background(), Args{Amount: 1}, false)
	if err != nil {
		t.Fatalf("malformed URL mapping err = %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("malformed URL accepted: %+v", got)
	}
}

func TestWaifuImAllFallbacksFailKeepsCause(t *testing.T) {
	var calls int
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return rhinAPIJSONResponse(r, http.StatusServiceUnavailable, `{"error":{"code":"upstream_unavailable","retryable":true,"outcome_unknown":false}}`), nil
	})})
	_, err := c.WaifuIm(context.Background(), Args{Amount: 5}, false)
	if err == nil {
		t.Fatal("all providers failed but no error returned")
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "upstream_unavailable" {
		t.Fatalf("typed service cause lost: %v", err)
	}
	if calls != 1 {
		t.Fatalf("service calls = %d, want 1", calls)
	}
}

// ── neko: canonical random.item; provider fallback owned by service ─────────

func TestNekoPrimaryFallback(t *testing.T) {
	var query url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		query = r.URL.Query()
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"source":"neko","items":[
			{"image_url":"https://cdn.nekosapi.com/a.webp","url":"https://pixiv.net/a","fields":{"source":"neko","rating":"safe","artist":"Artist N"}}
		],"returned":1},"meta":{"provider":"nekosapi"}}`), nil
	})})
	got, err := c.Neko(context.Background(), Args{Amount: 3})
	if err != nil {
		t.Fatalf("Neko: %v", err)
	}
	if len(got) != 1 || got[0].URL != "https://cdn.nekosapi.com/a.webp" || got[0].Title != "Neko #1" {
		t.Fatalf("primary not used: %+v", got)
	}
	if !strings.Contains(got[0].Body, "- *Konten*: Aman") || !strings.Contains(got[0].Body, "*Pembuat*: Artist N") {
		t.Fatalf("neko body = %q", got[0].Body)
	}
	if query.Get("source") != "neko" || query.Get("count") != "3" || query.Has("tags") || query.Has("nsfw") {
		t.Fatalf("neko request = %v", query)
	}
}

func TestNekoFallsBackWhenPrimaryEmpty(t *testing.T) {
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"source":"neko","items":[
			{"image_url":"https://nekos.best/api/v2/neko/x.png","url":"https://pixiv.net/a","fields":{"source":"neko","artist":"フィア"}}
		],"returned":1},"meta":{"provider":"nekos-best"}}`), nil
	})})
	got, err := c.Neko(context.Background(), Args{Amount: 3})
	if err != nil {
		t.Fatalf("Neko: %v", err)
	}
	if len(got) != 1 || len(got[0].URL) == 0 || got[0].Title != "Neko #1" {
		t.Fatalf("fallback empty: %+v", got)
	}
}

// ── openverse: canonical search.image; Commons fallback via meta.Provider ────

func TestOpenverseParsesRealShape(t *testing.T) {
	var query url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		query = r.URL.Query()
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[
			{"title":"Orange sunset","url":"https://flickr.com/x","fields":{"image_url":"https://live.staticflickr.com/x.jpg","source_url":"https://flickr.com/x","provider":"flickr","license":"by-nc-sa","license_version":"2.0","mature":false}}
		]},"meta":{"provider":"openverse"}}`), nil
	})})
	got, err := c.Openverse(context.Background(), Args{Text: "sunset", Amount: 5, Page: 1})
	if err != nil {
		t.Fatalf("Openverse: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d", len(got))
	}
	if got[0].Source != "https://flickr.com/x" || strings.Contains(got[0].Body, "Provider:") ||
		strings.Contains(got[0].Body, "flickr") ||
		!strings.Contains(got[0].Body, "by-nc-sa 2.0") {
		t.Fatalf("result = %+v", got[0])
	}
	if query.Get("source") != "openverse" || query.Get("q") != "sunset" || query.Get("page") != "1" ||
		query.Get("limit") != "5" || query.Has("safety") {
		t.Fatalf("openverse request = %v", query)
	}
}

func TestOpenverse429FallsBackToCommons(t *testing.T) {
	var query url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		query = r.URL.Query()
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[
			{"title":"Sunset.jpg","url":"https://commons.wikimedia.org/wiki/File:Sunset.jpg","fields":{"image_url":"https://upload.wikimedia.org/a.jpg","thumbnail_url":"https://upload.wikimedia.org/thumb/a.jpg","source_url":"https://commons.wikimedia.org/wiki/File:Sunset.jpg"}}
		]},"meta":{"provider":"wikimedia-commons"}}`), nil
	})})
	got, err := c.Openverse(context.Background(), Args{Text: "sunset", Amount: 5, Page: 1})
	if err != nil {
		t.Fatalf("Openverse fallback: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d results", len(got))
	}
	if got[0].URL != "https://upload.wikimedia.org/thumb/a.jpg" {
		t.Errorf("thumburl preference = %q", got[0].URL)
	}
	if got[0].Source != "https://commons.wikimedia.org/wiki/File:Sunset.jpg" {
		t.Errorf("source = %q", got[0].Source)
	}
	if got[0].Body != "" {
		t.Errorf("body must not name fallback provider or claim an Openverse license: %q", got[0].Body)
	}
	if query.Get("source") != "openverse" || query.Has("safety") {
		t.Fatalf("openverse request = %v", query)
	}
}

func TestOpenverse429KeepsOriginalErrorWhenCommonsEmpty(t *testing.T) {
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusTooManyRequests, `{"error":{"code":"rate_limited","retryable":true,"outcome_unknown":false}}`), nil
	})})
	got, err := c.Openverse(context.Background(), Args{Text: "sunset", Amount: 5, Page: 1})
	if got != nil {
		t.Fatalf("empty service fabricated results: %+v", got)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests || apiErr.Code != "rate_limited" {
		t.Fatalf("typed service error not preserved: %v", err)
	}
}

// ── RhinAPI search providers: canonical envelopes ──────────────────────────

func TestPinterestParsesDataArray(t *testing.T) {
	var gotPath, gotQuery, gotSource, gotPage, gotLimit, gotAuth string
	var hasSafety, hasKey bool
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		gotPath, gotQuery = r.URL.Path, r.URL.Query().Get("q")
		gotSource, gotPage, gotLimit = r.URL.Query().Get("source"), r.URL.Query().Get("page"), r.URL.Query().Get("limit")
		hasSafety = r.URL.Query().Has("safety")
		hasKey = r.URL.Query().Has("key")
		gotAuth = r.Header.Get("Authorization")
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[
			{"title":"A","url":"https://i.pinimg.com/a.jpg","fields":{"image_url":"https://i.pinimg.com/a.jpg"}},
			{"title":"B","url":"https://i.pinimg.com/b.jpg","fields":{"image_url":"https://i.pinimg.com/b.jpg"}}
		]}}`), nil
	})})
	got, err := c.Pinterest(context.Background(), "anime")
	if err != nil {
		t.Fatalf("Pinterest: %v", err)
	}
	if len(got) != 2 || got[0] != "https://i.pinimg.com/a.jpg" || got[1] != "https://i.pinimg.com/b.jpg" {
		t.Fatalf("got %v", got)
	}
	if gotPath != "/v1/search/image" || gotQuery != "anime" || gotSource != "pinterest" ||
		gotPage != "1" || gotLimit != "50" || hasSafety || hasKey {
		t.Fatalf("request params wrong: path=%q q=%q source=%q page=%q limit=%q safety=%t key=%t",
			gotPath, gotQuery, gotSource, gotPage, gotLimit, hasSafety, hasKey)
	}
	if gotAuth != "Bearer synthetic-rhinapi-key" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
}

func TestPinterestVideosAndDownload(t *testing.T) {
	var paths, queries, auths []string
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		queries = append(queries, r.URL.RawQuery)
		auths = append(auths, r.Header.Get("Authorization"))
		if r.URL.Path == "/v1/search/video" {
			if r.URL.Query().Get("q") != "anime" || r.URL.Query().Get("platform") != "pinterest" {
				t.Errorf("video params = %q", r.URL.RawQuery)
			}
			return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[{"title":"a pin","url":"https://pin.it/x"}]}}`), nil
		}
		if r.URL.Path == "/v1/download/social" {
			if r.URL.Query().Get("platform") != "pinterest" || r.URL.Query().Get("url") != "https://pin.it/x" {
				t.Errorf("download params = %q", r.URL.RawQuery)
			}
			return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"platform":"pinterest","medias":[
				{"type":"audio","url":"https://cdn.example/a.mp3"},
				{"type":"video","format":"mp4","url":"https://cdn.example/v.mp4"}
			]}}`), nil
		}
		return rhinAPIJSONResponse(r, http.StatusNotFound, `{"error":{"code":"not_found"}}`), nil
	})})
	pins, err := c.PinterestVideos(context.Background(), "anime")
	if err != nil || len(pins) != 1 || pins[0].Link != "https://pin.it/x" || pins[0].Title != "a pin" {
		t.Fatalf("PinterestVideos: %v %+v", err, pins)
	}
	url, err := c.PinterestVideoDownload(context.Background(), pins[0].Link)
	if err != nil || url != "https://cdn.example/v.mp4" {
		t.Fatalf("download url = %q err=%v", url, err)
	}
	if len(paths) != 2 || paths[0] != "/v1/search/video" || paths[1] != "/v1/download/social" {
		t.Fatalf("service calls = %v", paths)
	}
	for i := range paths {
		if strings.Contains(queries[i], "synthetic-rhinapi-key") || auths[i] != "Bearer synthetic-rhinapi-key" {
			t.Fatalf("call %d leaked/missing key: query=%q auth=%q", i, queries[i], auths[i])
		}
	}
}

func TestGoogleImagesMissingDataIsError(t *testing.T) {
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"ok":true}}`), nil
	})})
	_, err := c.GoogleImages(context.Background(), "cat")
	if !errors.Is(err, errMissingData) {
		t.Fatalf("want errMissingData, got %v", err)
	}
}

func TestGoogleImagesEmptyQueryCallsNoProvider(t *testing.T) {
	var calls int
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[]}}`), nil
	})})
	if _, err := c.GoogleImages(context.Background(), "  "); err != nil {
		t.Fatalf("err = %v", err)
	}
	if calls != 0 {
		t.Fatalf("called for empty query: %d", calls)
	}
}

func TestXTermUnconfiguredFailsTruthfully(t *testing.T) {
	c := NewClient(ClientOptions{Fetch: (&routeFunc{}).fetch})
	_, err := c.Pinterest(context.Background(), "anime")
	if !errors.Is(err, ErrProviderUnavailable) || !errors.Is(err, rhinapi.ErrNotConfigured) {
		t.Fatalf("want ErrProviderUnavailable + rhinapi.ErrNotConfigured, got %v", err)
	}
}

// ── trust boundary: keys never leak through a transport error ──────────────

func TestSecretRedactedFromProviderError(t *testing.T) {
	c := NewClient(ClientOptions{
		Fetch: func(context.Context, Request) ([]byte, error) {
			return nil, errors.New("boom key=secret-key")
		},
		PixivRefreshToken: "secret-key",
	})
	_, err := c.Image(context.Background(), "https://example.test/x.jpg")
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "secret-key") {
		t.Fatalf("secret leaked: %v", err)
	}
}

// ── default SafeFetch: SSRF guard, headerless, size bounded ─────────────────

func TestSafeFetchBlocksPrivateLiteral(t *testing.T) {
	// Literal private IPs are rejected without any DNS lookup.
	for _, raw := range []string{"http://127.0.0.1/x", "http://169.254.169.254/latest"} {
		if _, err := SafeFetch(context.Background(), Request{URL: raw, MaxBytes: 1024}); !errors.Is(err, aitools.ErrPrivateAddress) {
			t.Errorf("SafeFetch(%q) err = %v, want ErrPrivateAddress", raw, err)
		}
	}
}

func TestSafeFetchNonGETNeedsPublicURL(t *testing.T) {
	_, err := SafeFetch(context.Background(), Request{
		URL: "http://127.0.0.1/steal", Method: http.MethodPost, Body: []byte("x"), MaxBytes: 1024,
	})
	if !errors.Is(err, aitools.ErrPrivateAddress) {
		t.Fatalf("guarded POST did not block private host: %v", err)
	}
}

// ── context cancellation ────────────────────────────────────────────────────

func TestProviderHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := NewClient(ClientOptions{Fetch: func(ctx context.Context, req Request) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return []byte("[]"), nil
	}})
	if _, err := c.Safebooru(ctx, Args{Text: "x", Amount: 5, Page: 1}); err == nil {
		t.Fatal("canceled context did not surface")
	}
}

// SafeFetch is the default FetchFunc for a client with no injected fetcher and
// no parent HTTP client. It implements NO SSRF policy of its own: GET delegates
// to ai/tools.SafeFetch and POST to postGuarded, both using the shared
// ai/tools SSRF plumbing (single URL + redirect guard, shared secured client
// factory). No pinnedDial/BlockedIP policy is duplicated here.
func SafeFetch(ctx context.Context, req Request) ([]byte, error) {
	return fetchWith(ctx, nil, req)
}
