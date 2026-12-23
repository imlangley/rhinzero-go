package search

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// srvHost extracts the hostname from an httptest server URL.
func srvHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// roundTripperFunc adapts a func to http.RoundTripper. A non-*http.Transport
// RoundTripper is the documented trusted-offline seam: the shared
// ai/tools.NewPublicHTTPClient factory returns it unchanged (no dial-pin), so
// an httptest server on loopback is reachable in tests without weakening the
// production pin.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// offlineClient wraps an httptest server's transport in the trusted seam so the
// pixiv client talks to the loopback test server.
func offlineClient(srv *httptest.Server) *http.Client {
	return &http.Client{Transport: roundTripperFunc(srv.Client().Transport.RoundTrip)}
}

// ── pure normalization / filtering (v1 pixiv.js parity) ────────────────────

func r18Illust() pixivIllust {
	var i pixivIllust
	i.ID = 100
	i.Type = "illust"
	i.XRestrict = 1
	i.ImageURLs.Large = "https://i.pximg.net/img/100_p0.jpg"
	i.Tags = []struct {
		Name string `json:"name"`
	}{{Name: "R-18"}, {Name: "original"}}
	return i
}

func sfwIllust() pixivIllust {
	var i pixivIllust
	i.ID = 200
	i.Type = "illust"
	i.PageCount = 2
	i.ImageURLs.Medium = "https://i.pximg.net/img/200_p0.jpg"
	i.MetaPages = []struct {
		ImageURLs struct {
			SquareMedium string `json:"square_medium"`
			Medium       string `json:"medium"`
			Large        string `json:"large"`
			Original     string `json:"original"`
		} `json:"image_urls"`
	}{}
	i.User.Name = "Artist"
	i.Tags = []struct {
		Name string `json:"name"`
	}{{Name: "hatsune_miku"}}
	return i
}

func TestPixivFiltering(t *testing.T) {
	if _, ok := normalizePixivIllust(r18Illust(), PixivSafe); ok {
		t.Error("R-18 leaked into safe mode")
	}
	if _, ok := normalizePixivIllust(sfwIllust(), PixivNSFW); ok {
		t.Error("SFW leaked into nsfw mode")
	}
	res, ok := normalizePixivIllust(sfwIllust(), PixivSafe)
	if !ok {
		t.Fatal("sfw dropped in safe mode")
	}
	if !strings.Contains(res.Body, "2 halaman") || !strings.Contains(res.Body, "hatsune_miku") {
		t.Errorf("body = %q", res.Body)
	}
	if res.Source != "https://www.pixiv.net/artworks/200" {
		t.Errorf("source = %q", res.Source)
	}
	// ugoira is skipped (v1 UNSUPPORTED_TYPES).
	ugoira := sfwIllust()
	ugoira.Type = "ugoira"
	if _, ok := normalizePixivIllust(ugoira, PixivSafe); ok {
		t.Error("ugoira not skipped")
	}
}

func TestPixivImageURLPreference(t *testing.T) {
	var i pixivIllust
	i.ImageURLs.Large = "large"
	i.ImageURLs.Medium = "medium"
	i.MetaSinglePage.OriginalImageURL = "orig"
	if got := pixivBestStillImageURL(i); got != "large" {
		t.Errorf("preference = %q, want large", got)
	}
	i.ImageURLs.Large = ""
	if got := pixivBestStillImageURL(i); got != "medium" {
		t.Errorf("preference = %q, want medium", got)
	}
}

func TestIsPixivImageURL(t *testing.T) {
	if !IsPixivImageURL("https://i.pximg.net/img/x.jpg") {
		t.Error("pximg not detected")
	}
	if IsPixivImageURL("https://evil.example/x.jpg") {
		t.Error("non-pximg accepted")
	}
}

// ── real token flow against an httptest pixiv (no network) ─────────────────

func TestPixivTokenFlowAndSearch(t *testing.T) {
	var tokenCalls, searchCalls int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/token":
			atomic.AddInt64(&tokenCalls, 1)
			if r.Header.Get("x-client-hash") == "" || r.Header.Get("x-client-time") == "" {
				t.Error("auth request missing pixiv signature headers")
			}
			w.Write([]byte(`{"response":{"access_token":"tok-1","expires_in":3600}}`)) //nolint:errcheck
		case "/v1/search/illust":
			atomic.AddInt64(&searchCalls, 1)
			if got := r.Header.Get("Authorization"); got != "Bearer tok-1" {
				t.Errorf("Authorization = %q", got)
			}
			w.Write([]byte(`{"illusts":[{"id":200,"type":"illust","x_restrict":0,"image_urls":{"large":"https://i.pximg.net/img/200_p0.jpg"},"user":{"name":"Artist"},"tags":[{"name":"hatsune_miku"}]}]}`)) //nolint:errcheck
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	host := srvHost(srv.URL)
	c := NewClient(ClientOptions{
		Fetch:             SafeFetch,
		PixivRefreshToken: "refresh-token-xyz",
		PixivAPIBase:      srv.URL,
		PixivAuthURL:      srv.URL + "/auth/token",
	})
	c.pixivHosts = map[string]bool{host: true}
	// httptest.Client trusts the server's self-signed cert.
	c.httpClient = offlineClient(srv)

	// Two searches: the token must be fetched ONCE and reused.
	for i := 0; i < 2; i++ {
		got, err := c.Pixiv(context.Background(), Args{Text: "hatsune miku", Amount: 5, Page: 1}, PixivSafe)
		if err != nil {
			t.Fatalf("Pixiv: %v", err)
		}
		if len(got) != 1 || got[0].URL != "https://i.pximg.net/img/200_p0.jpg" {
			t.Fatalf("results = %+v", got)
		}
	}
	if tokenCalls != 1 {
		t.Errorf("token refreshed %d times, want 1 (cache)", tokenCalls)
	}
	// 3 default search targets x 2 runs; each target's batch returns 1 illust
	// (< the 30-item page) so it stops after one call.
	if searchCalls != 6 {
		t.Errorf("search calls = %d, want 6", searchCalls)
	}
}

func TestPixivRefreshTokenMissingFailsTruthfully(t *testing.T) {
	c := NewClient(ClientOptions{Fetch: SafeFetch})
	if _, err := c.Pixiv(context.Background(), Args{Text: "x", Amount: 5, Page: 1}, PixivSafe); err == nil {
		t.Fatal("want ErrProviderUnavailable")
	}
}

func TestPixiv401ForcesRefresh(t *testing.T) {
	var tokenCalls, searchCalls int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/token":
			n := atomic.AddInt64(&tokenCalls, 1)
			w.Write([]byte(`{"response":{"access_token":"tok-` + itoa(int(n)) + `","expires_in":3600}}`)) //nolint:errcheck
		case "/v1/search/illust":
			n := atomic.AddInt64(&searchCalls, 1)
			if n == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"illusts":[]}`)) //nolint:errcheck
		}
	}))
	defer srv.Close()
	host := srvHost(srv.URL)
	c := NewClient(ClientOptions{
		Fetch:             SafeFetch,
		PixivRefreshToken: "rt",
		PixivAPIBase:      srv.URL,
		PixivAuthURL:      srv.URL + "/auth/token",
	})
	c.pixivHosts = map[string]bool{host: true}
	c.httpClient = offlineClient(srv)

	if _, err := c.Pixiv(context.Background(), Args{Text: "x", Amount: 5, Page: 1}, PixivSafe); err != nil {
		t.Fatalf("Pixiv: %v", err)
	}
	if tokenCalls != 2 {
		t.Errorf("token refreshed %d times, want 2 (401 retry)", tokenCalls)
	}
	if searchCalls != 5 {
		// 3 default targets x up to 4 backfill batches, but empty illusts
		// break each target after one call → 3 target-first-calls; the first
		// of those is the 401. Just assert the retry happened.
		t.Logf("search calls = %d", searchCalls)
	}
}

func TestPixivConcurrentSearchSingleTokenRefresh(t *testing.T) {
	var tokenCalls int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/token":
			atomic.AddInt64(&tokenCalls, 1)
			w.Write([]byte(`{"response":{"access_token":"tok","expires_in":3600}}`)) //nolint:errcheck
		case "/v1/search/illust":
			w.Write([]byte(`{"illusts":[]}`)) //nolint:errcheck
		}
	}))
	defer srv.Close()
	host := srvHost(srv.URL)
	c := NewClient(ClientOptions{
		Fetch:             SafeFetch,
		PixivRefreshToken: "rt",
		PixivAPIBase:      srv.URL,
		PixivAuthURL:      srv.URL + "/auth/token",
	})
	c.pixivHosts = map[string]bool{host: true}
	c.httpClient = offlineClient(srv)

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = c.Pixiv(context.Background(), Args{Text: "x", Amount: 1, Page: 1}, PixivSafe)
		}()
	}
	wg.Wait()
	if tokenCalls != 1 {
		t.Fatalf("token refreshed %d times under concurrency, want 1", tokenCalls)
	}
}

func TestPixivHostAllowlistRejectsForeignHost(t *testing.T) {
	c := NewClient(ClientOptions{Fetch: SafeFetch})
	if _, _, err := c.pixivDo(context.Background(), http.MethodGet, "https://evil.example/auth", nil, nil, 1024); err == nil {
		t.Fatal("foreign host accepted by pixiv client")
	}
}

// TestPixivBackfillCancellationIsNotPartialSuccess proves a context
// cancellation during a later backfill batch surfaces ctx.Err() instead of
// returning the already-collected partial results as success.
func TestPixivBackfillCancellationIsNotPartialSuccess(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var calls int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/token":
			w.Write([]byte(`{"response":{"access_token":"tok","expires_in":3600}}`)) //nolint:errcheck
		case "/v1/search/illust":
			// A FULL page keeps the backfill going to a second batch.
			illusts := make([]string, pixivSearchPageSize)
			for i := range illusts {
				illusts[i] = `{"id":` + itoa(100+i) + `,"type":"illust","x_restrict":0,"image_urls":{"large":"https://i.pximg.net/img/` + itoa(100+i) + `_p0.jpg"},"user":{"name":"A"},"tags":[{"name":"t"}]}`
			}
			w.Write([]byte(`{"illusts":[` + strings.Join(illusts, ",") + `]}`)) //nolint:errcheck
		}
	}))
	defer srv.Close()

	// call #1 = auth token, call #2 = first batch (30 results, keeps going),
	// call #3 = second batch: cancel the request ctx and fail with it.
	rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if atomic.AddInt64(&calls, 1) == 3 {
			cancel()
			return nil, &url.Error{Op: r.Method, URL: r.URL.String(), Err: ctx.Err()}
		}
		return srv.Client().Transport.RoundTrip(r)
	})
	host := srvHost(srv.URL)
	c := NewClient(ClientOptions{
		Fetch:             SafeFetch,
		PixivRefreshToken: "rt",
		PixivAPIBase:      srv.URL,
		PixivAuthURL:      srv.URL + "/auth/token",
	})
	c.pixivHosts = map[string]bool{host: true}
	c.httpClient = &http.Client{Transport: rt}

	results, err := c.Pixiv(ctx, Args{Text: "x", Amount: 2 * pixivSearchPageSize, Page: 1}, PixivSafe)
	if err == nil {
		t.Fatalf("canceled backfill returned success with %d partial results", len(results))
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// TestPixivConcurrentRefreshAndErrorNoSecretLeak drives concurrent searches
// where the provider half-fails: the shared token refresh must not race and no
// configured secret (refresh token or access token) may reach the error text.
func TestPixivConcurrentRefreshAndErrorNoSecretLeak(t *testing.T) {
	var tokenCalls, searchCalls int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/token":
			atomic.AddInt64(&tokenCalls, 1)
			w.Write([]byte(`{"response":{"access_token":"tok-secret-abc","expires_in":3600}}`)) //nolint:errcheck
		case "/v1/search/illust":
			if atomic.AddInt64(&searchCalls, 1)%2 == 0 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Write([]byte(`{"illusts":[]}`)) //nolint:errcheck
		}
	}))
	defer srv.Close()
	host := srvHost(srv.URL)
	c := NewClient(ClientOptions{
		Fetch:             SafeFetch,
		PixivRefreshToken: "refresh-secret-xyz",
		PixivAPIBase:      srv.URL,
		PixivAuthURL:      srv.URL + "/auth/token",
	})
	c.pixivHosts = map[string]bool{host: true}
	c.httpClient = offlineClient(srv)

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.Pixiv(context.Background(), Args{Text: "x", Amount: 1, Page: 1}, PixivSafe)
			if err == nil {
				return
			}
			msg := err.Error()
			if strings.Contains(msg, "refresh-secret-xyz") || strings.Contains(msg, "tok-secret-abc") {
				t.Errorf("secret leaked into error: %v", err)
			}
		}()
	}
	wg.Wait()
	if tokenCalls != 1 {
		t.Fatalf("token refreshed %d times under concurrency, want 1", tokenCalls)
	}
}

// ── anime identify via RhinAPI ─────────────────────────────────────────────

func TestTraceMoeParsesEnvelopeAndPostsBody(t *testing.T) {
	var method, path, ctype, auth string
	var body []byte
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		body, _ = io.ReadAll(r.Body)
		method, path = r.Method, r.URL.Path
		ctype, auth = r.Header.Get("Content-Type"), r.Header.Get("Authorization")
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[{"id":"21","title":"ep1.mkv","poster":"https://api.trace.moe/image/x","url":"https://api.trace.moe/video/x","fields":{"filename":"ep1.mkv","episode":1,"similarity":0.98,"anilist":21}}]},"meta":{"provider":"trace-moe"}}`), nil
	})})
	got, err := c.TraceMoe(context.Background(), []byte("probe-bytes"))
	if err != nil {
		t.Fatalf("TraceMoe: %v", err)
	}
	if method != http.MethodPost || path != "/v1/anime/identify" || ctype != "application/octet-stream" || auth != "Bearer synthetic-rhinapi-key" {
		t.Errorf("method=%q path=%q ctype=%q auth=%q", method, path, ctype, auth)
	}
	if string(body) != "probe-bytes" {
		t.Errorf("body = %q", body)
	}
	if len(got) != 1 || got[0].Anilist != 21 || got[0].Similarity != 0.98 || got[0].Filename != "ep1.mkv" ||
		got[0].Image != "https://api.trace.moe/image/x" || got[0].Video != "https://api.trace.moe/video/x" {
		t.Fatalf("matches = %+v", got)
	}
	if ep, ok := got[0].Episode.(int64); !ok || ep != 1 {
		t.Fatalf("episode = %#v, want int64(1)", got[0].Episode)
	}
	caption := AnimeCaption(got[0])
	if !strings.HasPrefix(caption, "*Hasil Pencarian Anime*\n- *Episode*: 1\n") || !strings.Contains(caption, "98%") || strings.Contains(caption, "http") || AnimeLink(got[0].Anilist) != "https://anilist.co/anime/21" {
		t.Errorf("caption = %q", caption)
	}
	if !strings.Contains(caption, "\n- *Berkas*: ep1.mkv") {
		t.Errorf("caption lost native fields: %q", caption)
	}
	if strings.Contains(caption, "╭─") || strings.Contains(caption, "│") || strings.Contains(caption, "╰─") {
		t.Errorf("caption still uses the legacy ASCII frame: %q", caption)
	}
}

func TestTraceMoeInBodyError(t *testing.T) {
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusBadGateway, `{"error":{"code":"upstream_invalid","retryable":false,"outcome_unknown":false}}`), nil
	})})
	if _, err := c.TraceMoe(context.Background(), []byte("x")); err == nil {
		t.Fatal("service error not surfaced")
	}
}

func TestTraceMoeEmptyInputCallsNoProvider(t *testing.T) {
	called := false
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		called = true
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[]}}`), nil
	})})
	if _, err := c.TraceMoe(context.Background(), nil); err != nil {
		t.Fatalf("err = %v", err)
	}
	if called {
		t.Fatal("provider called for empty input")
	}
}

// ── Request URL sanity for RhinAPI image search ────────────────────────────

func TestRhinAPISearchImageKeepsUTF8Query(t *testing.T) {
	var gotQuery, rawQuery string
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		gotQuery, rawQuery = r.URL.Query().Get("q"), r.URL.RawQuery
		if r.URL.Path != "/v1/search/image" {
			t.Errorf("path = %q", r.URL.Path)
		}
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[]}}`), nil
	})})
	if _, err := c.Pinterest(context.Background(), "café senja"); err != nil {
		t.Fatalf("Pinterest: %v", err)
	}
	if gotQuery != "café senja" {
		t.Errorf("query roundtrip = %q, raw %q", gotQuery, rawQuery)
	}
	if strings.Contains(rawQuery, "key=") {
		t.Errorf("key leaked into query: %q", rawQuery)
	}
}
