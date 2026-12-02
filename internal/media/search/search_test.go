package search

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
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

func (r *routeFunc) called(substr string) bool {
	for _, u := range r.calls {
		if strings.Contains(u, substr) {
			return true
		}
	}
	return false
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

func newTestClient(r *routeFunc) *Client {
	return NewClient(ClientOptions{
		Fetch:    r.fetch,
		XTermURL: "https://xterm.test",
		XTermKey: "secret-key",
	})
}

// ── safebooru: real dapi shape (fixture trimmed from a live response) ───────

const safebooruFixture = `[
 {"id":7296360,"file_url":"https://safebooru.org/images/88/a.jpg","sample_url":"https://safebooru.org/samples/88/s.jpg",
  "width":3133,"height":4432,"rating":"general","tags":"1girl hatsune_miku vocaloid"},
 {"id":7296130,"file_url":"","sample_url":"https://safebooru.org/samples/88/b.jpg",
  "rating":"general","tags":"hatsune_miku"},
 {"id":7296120,"file_url":"https://safebooru.org/images/88/c.png","sample_url":"",
  "rating":"general","tags":"hatsune_miku"}
]`

func TestSafebooruParsesRealShape(t *testing.T) {
	r := &routeFunc{responses: map[string]string{"https://safebooru.org/index.php": safebooruFixture}}
	c := newTestClient(r)
	got, err := c.Safebooru(context.Background(), Args{Text: "hatsune miku", Amount: 5, Page: 1})
	if err != nil {
		t.Fatalf("Safebooru: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d results, want 3", len(got))
	}
	// Both URLs present → the sample wins: file_url is often a huge original.
	if got[0].URL != "https://safebooru.org/samples/88/s.jpg" {
		t.Errorf("sample preference = %q", got[0].URL)
	}
	// sample_url empty → falls back to file_url (never invented).
	if got[1].URL != "https://safebooru.org/samples/88/b.jpg" {
		t.Errorf("sample fallback = %q", got[1].URL)
	}
	if got[2].URL != "https://safebooru.org/images/88/c.png" {
		t.Errorf("file-only fallback = %q", got[2].URL)
	}
	if !strings.Contains(got[0].Body, "Rating: safe") {
		t.Errorf("body = %q", got[0].Body)
	}
}

func TestSafebooruEmptyQueryCallsNoProvider(t *testing.T) {
	r := &routeFunc{}
	c := newTestClient(r)
	got, err := c.Safebooru(context.Background(), Args{Text: "   ", Amount: 5, Page: 1})
	if err != nil || got != nil {
		t.Fatalf("got (%v,%v)", got, err)
	}
	if len(r.calls) != 0 {
		t.Fatalf("provider called for empty query: %v", r.calls)
	}
}

// ── danbooru: SAFE by default, filtered even when the provider ignores it ───

// maliciousDanbooru returns explicit posts even though a rating filter was
// requested — the SAFE default must still drop them.
const maliciousDanbooru = `[
 {"id":1,"file_url":"https://cdn.example/a.jpg","rating":"g","score":10,"tag_string":"safe one"},
 {"id":2,"file_url":"https://cdn.example/b.jpg","rating":"e","score":5,"tag_string":"explicit one"}
]`

func TestDanbooruDropsExplicitByDefault(t *testing.T) {
	r := &routeFunc{responses: map[string]string{"https://danbooru.donmai.us/posts.json": maliciousDanbooru}}
	c := newTestClient(r)
	got, err := c.Danbooru(context.Background(), Args{Text: "hatsune miku", Amount: 5, Page: 1}, false)
	if err != nil {
		t.Fatalf("Danbooru: %v", err)
	}
	if len(got) != 1 || got[0].URL != "https://cdn.example/a.jpg" {
		t.Fatalf("SAFE filter leaked: %+v", got)
	}
	// The request must carry an explicit general-rating tag.
	if !r.called("rating%3Ageneral") && !r.called("rating:general") {
		t.Errorf("no rating:general in request: %v", r.calls)
	}
}

func TestDanbooruExplicitOptInKeepsExplicit(t *testing.T) {
	r := &routeFunc{responses: map[string]string{"https://danbooru.donmai.us/posts.json": maliciousDanbooru}}
	c := newTestClient(r)
	got, err := c.Danbooru(context.Background(), Args{Text: "hatsune miku", Amount: 5, Page: 1}, true)
	if err != nil {
		t.Fatalf("Danbooru: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("explicit opt-in dropped posts: %+v", got)
	}
	// The explicit path must NOT pin rating:general.
	if r.called("rating%3Ageneral") || r.called("rating:general") {
		t.Errorf("opt-in path still pinned rating:general: %v", r.calls)
	}
}

// ── waifu.im: real items envelope; nsfw items never leak without opt-in ─────

const waifuFixture = `{"items":[
 {"id":1,"url":"https://cdn.waifu.im/a.png","source":"https://pixiv.net/a","isNsfw":false,"artists":[{"name":"Artist A"}]},
 {"id":2,"url":"https://cdn.waifu.im/b.png","isNsfw":true,"artists":[]}
]}`

func TestWaifuImFiltersNsfwByDefault(t *testing.T) {
	r := &routeFunc{responses: map[string]string{"https://api.waifu.im/images": waifuFixture}}
	c := newTestClient(r)
	got, err := c.WaifuIm(context.Background(), Args{Text: "waifu", Amount: 5}, false)
	if err != nil {
		t.Fatalf("WaifuIm: %v", err)
	}
	if len(got) != 1 || got[0].URL != "https://cdn.waifu.im/a.png" {
		t.Fatalf("nsfw leak: %+v", got)
	}
	if !r.called("is_nsfw=false") {
		t.Errorf("request not SFW: %v", r.calls)
	}
}

// A provider that ignores is_nsfw=false must still be filtered by response.
func TestWaifuImResponseFilterEvenWhenProviderLeaks(t *testing.T) {
	r := &routeFunc{responses: map[string]string{"https://api.waifu.im/images": waifuFixture}}
	c := newTestClient(r)
	got, err := c.WaifuIm(context.Background(), Args{Text: "waifu", Amount: 5}, true)
	if err != nil {
		t.Fatalf("WaifuIm: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("explicit opt-in dropped items: %+v", got)
	}
	if !r.called("is_nsfw=true") {
		t.Errorf("request not NSFW: %v", r.calls)
	}
}

func TestWaifuImFallsBackToNekosBest(t *testing.T) {
	// Only nekos.best answers: the waifu.im call fails (missing fixture), and
	// the SFW path must still return real nekos.best waifu results.
	r := &routeFunc{responses: map[string]string{"https://nekos.best": nekosBestFixture}}
	c := newTestClient(r)
	got, err := c.WaifuIm(context.Background(), Args{Text: "waifu", Amount: 5}, false)
	if err != nil {
		t.Fatalf("WaifuIm fallback: %v", err)
	}
	if len(got) != 1 || got[0].URL != "https://nekos.best/api/v2/neko/x.png" {
		t.Fatalf("fallback results = %+v", got)
	}
	if !r.called("nekos.best/api/v2/waifu") {
		t.Errorf("wrong fallback category: %v", r.calls)
	}
	if !strings.Contains(got[0].Title, "Nekos.best waifu") {
		t.Errorf("title does not name fallback provider: %q", got[0].Title)
	}
	if r.called("nekos.life") {
		t.Errorf("second fallback hit despite nekos.best success: %v", r.calls)
	}
}

// nekos.life answers one URL per call; its real v2 shape is a bare object.
const nekosLifeFixture = `{"url":"https://cdn.nekos.life/waifu/x.jpg"}`

func TestWaifuImFallsBackToNekosLife(t *testing.T) {
	r := &routeFunc{
		// nekos.best blocks some ASNs with 403 (seen live from the VPS).
		status:    map[string]int{"https://nekos.best/api/v2/waifu?amount=5": http.StatusForbidden},
		responses: map[string]string{"https://nekos.life": nekosLifeFixture},
	}
	c := newTestClient(r)
	got, err := c.WaifuIm(context.Background(), Args{Text: "waifu", Amount: 5}, false)
	if err != nil {
		t.Fatalf("WaifuIm second fallback: %v", err)
	}
	// One upstream URL means one honest result, not a padded batch of 5.
	if len(got) != 1 || got[0].URL != "https://cdn.nekos.life/waifu/x.jpg" {
		t.Fatalf("nekos.life results = %+v", got)
	}
	if !strings.Contains(got[0].Title, "Nekos.life") {
		t.Errorf("title does not name fallback provider: %q", got[0].Title)
	}
	if !r.called("nekos.life/api/v2/img/waifu") {
		t.Errorf("nekos.life endpoint not called: %v", r.calls)
	}
}

func TestWaifuImNSFWDoesNotFallback(t *testing.T) {
	r := &routeFunc{responses: map[string]string{"https://nekos.best": nekosBestFixture}}
	c := newTestClient(r)
	if _, err := c.WaifuIm(context.Background(), Args{Text: "waifu", Amount: 5}, true); err == nil {
		t.Fatal("NSFW primary error was swallowed by a fallback")
	}
	if r.called("nekos.best") || r.called("nekos.life") {
		t.Errorf("NSFW path called SFW fallback: %v", r.calls)
	}
}

func TestWaifuImNekosLifeRejectsMalformedURL(t *testing.T) {
	r := &routeFunc{responses: map[string]string{
		"https://nekos.life": `{"url":"javascript:alert(1)"}`,
	}}
	c := newTestClient(r)
	got, err := c.WaifuIm(context.Background(), Args{Text: "waifu", Amount: 5}, false)
	if err == nil || got != nil {
		t.Fatalf("malformed fallback URL accepted: (%+v, %v)", got, err)
	}
	if !strings.Contains(err.Error(), "URL tidak valid") {
		t.Errorf("error does not name the bad URL: %v", err)
	}
}

func TestWaifuImAllFallbacksFailKeepsCause(t *testing.T) {
	r := &routeFunc{}
	c := newTestClient(r)
	if _, err := c.WaifuIm(context.Background(), Args{Text: "waifu", Amount: 5}, false); err == nil {
		t.Fatal("all providers failed but no error returned")
	} else {
		// errors.Join keeps every cause, so a DNS/403 distinction stays visible.
		for _, want := range []string{"api.waifu.im", "nekos.best", "nekos.life"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error lost %s cause: %v", want, err)
			}
		}
	}
}

// ── neko: nekosapi primary, nekos.best fallback (both real shapes) ──────────

const nekosAPIFixture = `[{"id":12782,"url":"https://cdn.nekosapi.com/a.webp","rating":"safe","artist_name":null,"source_url":null}]`

const nekosBestFixture = `{"results":[{"artist_name":"フィア","artist_href":"https://pixiv.net/u","source_url":"https://pixiv.net/a","url":"https://nekos.best/api/v2/neko/x.png"}]}`

func TestNekoPrimaryFallback(t *testing.T) {
	r := &routeFunc{responses: map[string]string{
		"https://api.nekosapi.com": nekosAPIFixture,
		"https://nekos.best":       nekosBestFixture,
	}}
	c := newTestClient(r)
	got, err := c.Neko(context.Background(), Args{Amount: 3})
	if err != nil {
		t.Fatalf("Neko: %v", err)
	}
	if len(got) != 1 || got[0].URL != "https://cdn.nekosapi.com/a.webp" {
		t.Fatalf("primary not used: %+v", got)
	}
	if r.called("nekos.best") {
		t.Errorf("fallback hit despite primary success")
	}
}

func TestNekoFallsBackWhenPrimaryEmpty(t *testing.T) {
	r := &routeFunc{responses: map[string]string{
		"https://api.nekosapi.com": "[]",
		"https://nekos.best":       nekosBestFixture,
	}}
	c := newTestClient(r)
	got, err := c.Neko(context.Background(), Args{Amount: 3})
	if err != nil {
		t.Fatalf("Neko: %v", err)
	}
	if len(got) != 1 || len(got[0].URL) == 0 {
		t.Fatalf("fallback empty: %+v", got)
	}
}

// ── openverse: real response shape ──────────────────────────────────────────

const openverseFixture = `{"result_count":240,"page_count":240,"page_size":1,"page":1,"results":[
 {"id":"x","title":"Orange sunset","foreign_landing_url":"https://flickr.com/x",
  "url":"https://live.staticflickr.com/x.jpg","provider":"flickr","license":"by-nc-sa","license_version":"2.0","mature":false}]}`

func TestOpenverseParsesRealShape(t *testing.T) {
	r := &routeFunc{responses: map[string]string{"https://api.openverse.org/v1/images/": openverseFixture}}
	c := newTestClient(r)
	got, err := c.Openverse(context.Background(), Args{Text: "sunset", Amount: 5, Page: 1})
	if err != nil {
		t.Fatalf("Openverse: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d", len(got))
	}
	if got[0].Source != "https://flickr.com/x" || !strings.Contains(got[0].Body, "flickr") {
		t.Fatalf("result = %+v", got[0])
	}
}

// Commons Action API shape: pages is an object; thumburl preferred over url.
const commonsFixture = `{"query":{"pages":{
 "42":{"pageid":42,"title":"File:Sunset.jpg","imageinfo":[
   {"url":"https://upload.wikimedia.org/a.jpg","thumburl":"https://upload.wikimedia.org/thumb/a.jpg",
    "descriptionurl":"https://commons.wikimedia.org/wiki/File:Sunset.jpg"}]}}}}`

func openverse429Client(commonsBody string) *Client {
	return NewClient(ClientOptions{Fetch: func(_ context.Context, req Request) ([]byte, error) {
		switch {
		case strings.HasPrefix(req.URL, "https://api.openverse.org"):
			return nil, errors.New("search: HTTP 429")
		case strings.HasPrefix(req.URL, "https://commons.wikimedia.org"):
			return []byte(commonsBody), nil
		default:
			return nil, errors.New("unexpected provider " + req.URL)
		}
	}})
}

func TestOpenverse429FallsBackToCommons(t *testing.T) {
	c := openverse429Client(commonsFixture)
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
	if !strings.Contains(got[0].Body, "Wikimedia Commons") {
		t.Errorf("body must name real provider: %q", got[0].Body)
	}
}

func TestOpenverse429KeepsOriginalErrorWhenCommonsEmpty(t *testing.T) {
	c := openverse429Client(`{"query":{"pages":{}}}`)
	got, err := c.Openverse(context.Background(), Args{Text: "sunset", Amount: 5, Page: 1})
	if got != nil {
		t.Fatalf("empty Commons fabricated results: %+v", got)
	}
	if err == nil || !strings.Contains(err.Error(), "HTTP 429") {
		t.Fatalf("original 429 not preserved: %v", err)
	}
}

// ── XTerm providers: real v1 envelopes ─────────────────────────────────────

func TestPinterestParsesDataArray(t *testing.T) {
	r := &routeFunc{responses: map[string]string{"https://xterm.test/api/search/pinterest-image": `{"data":["https://i.pinimg.com/a.jpg","https://i.pinimg.com/b.jpg"]}`}}
	c := newTestClient(r)
	got, err := c.Pinterest(context.Background(), "anime")
	if err != nil {
		t.Fatalf("Pinterest: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d", len(got))
	}
	if !r.called("key=secret-key") || !r.called("query=anime") {
		t.Errorf("request params wrong: %v", r.calls)
	}
}

func TestPinterestVideosAndDownload(t *testing.T) {
	r := &routeFunc{responses: map[string]string{
		"https://xterm.test/api/search/pinterest-video": `{"data":{"pins":[{"link":"https://pin.it/x","title":"a pin"}]}}`,
		"https://xterm.test/api/downloader/pinterest":   `{"data":{"videos":{"v1":{"url":"https://cdn.example/v.mp4"}}}}`,
	}}
	c := newTestClient(r)
	pins, err := c.PinterestVideos(context.Background(), "anime")
	if err != nil || len(pins) != 1 {
		t.Fatalf("PinterestVideos: %v %+v", err, pins)
	}
	url, err := c.PinterestVideoDownload(context.Background(), pins[0].Link)
	if err != nil || url != "https://cdn.example/v.mp4" {
		t.Fatalf("download url = %q err=%v", url, err)
	}
}

func TestGoogleImagesMissingDataIsError(t *testing.T) {
	r := &routeFunc{responses: map[string]string{"https://xterm.test/api/search/google-image": `{"ok":true}`}}
	c := newTestClient(r)
	_, err := c.GoogleImages(context.Background(), "cat")
	if !errors.Is(err, errMissingData) {
		t.Fatalf("want errMissingData, got %v", err)
	}
}

func TestGoogleImagesEmptyQueryCallsNoProvider(t *testing.T) {
	r := &routeFunc{}
	c := newTestClient(r)
	if _, err := c.GoogleImages(context.Background(), "  "); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(r.calls) != 0 {
		t.Fatalf("called for empty query: %v", r.calls)
	}
}

func TestXTermUnconfiguredFailsTruthfully(t *testing.T) {
	c := NewClient(ClientOptions{Fetch: (&routeFunc{}).fetch, XTermURL: "://bad"})
	if _, err := c.Pinterest(context.Background(), "anime"); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("want ErrProviderUnavailable, got %v", err)
	}
}

// ── trust boundary: keys never leak through a transport error ──────────────

func TestSecretRedactedFromProviderError(t *testing.T) {
	c := NewClient(ClientOptions{
		Fetch: func(context.Context, Request) ([]byte, error) {
			return nil, errors.New("boom key=secret-key")
		},
		XTermURL: "https://xterm.test",
		XTermKey: "secret-key",
	})
	_, err := c.Pinterest(context.Background(), "anime")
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
