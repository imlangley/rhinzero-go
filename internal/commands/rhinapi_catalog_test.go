package commands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// ---- harness -----------------------------------------------------------

type catCall struct {
	path  string
	query url.Values
}

type catTransport struct {
	mu      sync.Mutex
	calls   []catCall
	respond func(*http.Request) (*http.Response, error)
}

func (rt *catTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.calls = append(rt.calls, catCall{path: r.URL.Path, query: r.URL.Query()})
	fn := rt.respond
	rt.mu.Unlock()
	if fn == nil {
		return rhinAPIJSONResponse(r, 200, `{"ok":true,"data":{"items":[]}}`), nil
	}
	return fn(r)
}

func (rt *catTransport) snapshot() []catCall {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]catCall(nil), rt.calls...)
}

type catHarness struct {
	t       *testing.T
	rt      *catTransport
	router  *dispatch.Router
	picker  *RhinAPIPicker
	sender  *pickerTestSender
	reply   *pickerTestMessenger
	deps    *Deps
	env     ingest.Envelope
	execErr error
	execRaw []string
}

func newCatHarness(t *testing.T, respond func(*http.Request) (*http.Response, error)) *catHarness {
	t.Helper()
	h := &catHarness{t: t, sender: &pickerTestSender{}, reply: &pickerTestMessenger{}}
	h.rt = &catTransport{respond: respond}
	client, err := rhinapi.New("http://rhinapi.invalid", "unit-key", &http.Client{Transport: h.rt})
	if err != nil {
		t.Fatalf("rhinapi.New: %v", err)
	}
	h.deps = &Deps{RhinAPI: client, InteractiveSender: h.sender}
	h.picker = NewRhinAPIPicker(h.deps)
	h.deps.RhinAPIPicker = h.picker
	reg := dispatch.NewRegistry()
	if err := RegisterRhinAPICatalogCommands(reg, h.deps); err != nil {
		t.Fatalf("register catalog: %v", err)
	}
	if err := h.picker.Register(reg); err != nil {
		t.Fatalf("register picker: %v", err)
	}
	h.router = reg.Freeze()
	h.env = pickerEnvelope("chat@g.us", "sender@s.whatsapp.net")
	h.picker.SetExecutor(func(ctx context.Context, inv dispatch.NestedInvocation) error {
		h.execRaw = append(h.execRaw, inv.RawArgs)
		route, ok := h.router.Lookup(inv.Command)
		if !ok {
			return fmt.Errorf("unknown nested command %q", inv.Command)
		}
		env := pickerEnvelope("chat@g.us", "sender@s.whatsapp.net")
		env.Command = inv.Command
		if len(inv.Args) > 0 {
			env.Args = inv.Args
		} else {
			env.RawArgs = inv.RawArgs
		}
		cc := &dispatch.CommandContext{Envelope: env, Reply: h.reply}
		err := route.Spec.Handler(ctx, cc)
		if err != nil {
			h.execErr = err
		}
		return err
	})
	return h
}

func (h *catHarness) invoke(command string, args ...string) error {
	h.t.Helper()
	route, ok := h.router.Lookup(command)
	if !ok {
		h.t.Fatalf("no route %q", command)
	}
	env := h.env
	env.Command = command
	env.Args = append([]string(nil), args...)
	env.RawArgs = strings.Join(args, " ")
	cc := &dispatch.CommandContext{Envelope: env, Reply: h.reply}
	return route.Spec.Handler(context.Background(), cc)
}

func (h *catHarness) messages() []*waE2E.Message {
	h.t.Helper()
	var out []*waE2E.Message
	for _, sent := range h.sender.sent {
		out = append(out, sent.msg)
	}
	return out
}

func (h *catHarness) bodies() []string {
	h.t.Helper()
	var out []string
	for _, msg := range h.messages() {
		out = append(out, nativeBody(h.t, msg))
	}
	return out
}

func catOK(data string) *http.Response {
	return rhinAPIJSONResponse(nil, 200, `{"ok":true,"meta":{"provider":"unit-test","request_id":"req-cat"},"data":`+data+`}`)
}

// Universal fixture: every typed struct decodes at least one known field.
const catFixture = `{"id":"x","title":"Judul","provider":"unit-test","items":[{"id":"e1","title":"Episode","number":"1","url":"https://example.invalid/a"}],"episodes":[{"id":"e1","title":"Episode","number":"1","stream_url":"https://example.invalid/s"}],"chapters":[{"id":"c1","title":"Chapter 1","number":"1"}],"pages":["https://example.invalid/p1"],"mirrors":[{"provider":"p","url":"https://example.invalid/m"}]}`

// ---- CP2: every actual route, no invented option -----------------------

func TestCatalogAllOpsRoutes(t *testing.T) {
	cases := []struct {
		cmd  string
		args []string
		path string
		want url.Values
	}{
		{"anime", []string{"search", "naruto", "--source", "otakudesu"}, "/v1/anime/search", url.Values{"q": {"naruto"}, "source": {"otakudesu"}}},
		{"anime", []string{"latest", "--source", "samehadaku"}, "/v1/anime/latest", url.Values{"source": {"samehadaku"}}},
		{"anime", []string{"schedule", "--day", "senin", "--source", "anichin"}, "/v1/anime/schedule", url.Values{"day": {"senin"}, "source": {"anichin"}}},
		{"anime", []string{"list", "--mode", "popular", "--source", "oploverz"}, "/v1/anime/list", url.Values{"mode": {"popular"}, "source": {"oploverz"}}},
		{"anime", []string{"detail", "--id", "x", "--source", "auratail"}, "/v1/anime/detail", url.Values{"id": {"x"}, "source": {"auratail"}}},
		{"anime", []string{"episode", "--id", "e1", "--source", "donghua"}, "/v1/anime/episode", url.Values{"id": {"e1"}, "source": {"donghua"}}},
		{"anime", []string{"batch", "--id", "x", "--source", "animasu"}, "/v1/anime/batch", url.Values{"id": {"x"}, "source": {"animasu"}}},
		{"anime", []string{"sources", "--title", "Naruto Shippuden", "--episode", "1", "--source", "auto"}, "/v1/anime/sources", url.Values{"title": {"Naruto Shippuden"}, "episode": {"1"}, "source": {"auto"}}},
		{"anime", []string{"trailer", "Boruto"}, "/v1/anime/trailer", url.Values{"title": {"Boruto"}}},
		{"komik", []string{"search", "manga", "--source", "komikindo"}, "/v1/comic/search", url.Values{"q": {"manga"}, "source": {"komikindo"}}},
		{"komik", []string{"list", "--mode", "latest"}, "/v1/comic/list", url.Values{"mode": {"latest"}}},
		{"komik", []string{"detail", "--id", "manga", "--source", "shinigami"}, "/v1/comic/detail", url.Values{"id": {"manga"}, "source": {"shinigami"}}},
		{"komik", []string{"chapter", "--id", "manga", "--chapter", "1"}, "/v1/comic/chapter", url.Values{"id": {"manga"}, "chapter": {"1"}}},
		{"film", []string{"search", "film", "--source", "imdb"}, "/v1/movie/search", url.Values{"q": {"film"}, "source": {"imdb"}}},
		{"film", []string{"list", "--mode", "trending"}, "/v1/movie/list", url.Values{"mode": {"trending"}}},
		{"film", []string{"detail", "--id", "123", "--source", "moviebox"}, "/v1/movie/detail", url.Values{"id": {"123"}, "source": {"moviebox"}}},
		{"film", []string{"sources", "--id", "123", "--season", "1", "--episode", "2"}, "/v1/movie/sources", url.Values{"id": {"123"}, "season": {"1"}, "episode": {"2"}}},
		{"drama", []string{"search", "drama", "--platform", "pinedrama"}, "/v1/drama/search", url.Values{"q": {"drama"}, "platform": {"pinedrama"}}},
		{"drama", []string{"trending", "--platform", "dramabox"}, "/v1/drama/trending", url.Values{"platform": {"dramabox"}}},
		{"drama", []string{"latest", "--platform", "reelshort"}, "/v1/drama/latest", url.Values{"platform": {"reelshort"}}},
		{"drama", []string{"recommended", "--platform", "shortmax"}, "/v1/drama/recommended", url.Values{"platform": {"shortmax"}}},
		{"drama", []string{"detail", "--id", "x", "--platform", "goodshort"}, "/v1/drama/detail", url.Values{"id": {"x"}, "platform": {"goodshort"}}},
	}
	if len(cases) != 22 {
		t.Fatalf("inventory has %d ops, want 22", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.cmd+"_"+strings.Join(tc.args[:1], ""), func(t *testing.T) {
			h := newCatHarness(t, func(*http.Request) (*http.Response, error) { return catOK(catFixture), nil })
			if err := h.invoke(tc.cmd, tc.args...); err != nil {
				t.Fatalf("invoke: %v", err)
			}
			calls := h.rt.snapshot()
			if len(calls) != 1 {
				t.Fatalf("calls = %d, want 1 paid fetch", len(calls))
			}
			if calls[0].path != tc.path {
				t.Fatalf("path = %s, want %s", calls[0].path, tc.path)
			}
			for k, vals := range tc.want {
				if got := calls[0].query.Get(k); got != vals[0] {
					t.Errorf("query[%s] = %q, want %q", k, got, vals[0])
				}
			}
			// No option is silently dropped: every query key was requested.
			for k := range calls[0].query {
				if _, ok := tc.want[k]; !ok {
					t.Errorf("unexpected query key %s", k)
				}
			}
			if len(h.messages())+len(h.reply.replies) != 1 {
				t.Fatalf("frames = %d, want 1 delivered text/picker", len(h.messages())+len(h.reply.replies))
			}
		})
	}
}

// ---- CP2/CP3: no-arg menu is static, delivered, and free --------------

func TestCatalogNoArgMenuStaticAndFree(t *testing.T) {
	for _, cmd := range []string{"anime", "komik", "film", "drama"} {
		t.Run(cmd, func(t *testing.T) {
			h := newCatHarness(t, func(*http.Request) (*http.Response, error) {
				t.Fatal("no-arg menu must not fetch")
				return nil, nil
			})
			err := h.invoke(cmd)
			if err != nil {
				t.Fatalf("no-arg menu = %v, want successful delivery", err)
			}
			route, ok := h.router.Lookup(cmd)
			if !ok {
				t.Fatalf("missing route %q", cmd)
			}
			wantFree := []string{"", "menu", "help", "ops"}
			if !reflect.DeepEqual(route.Spec.FreeMenuArgs, wantFree) {
				t.Fatalf("FreeMenuArgs = %v, want %v", route.Spec.FreeMenuArgs, wantFree)
			}
			if got := len(h.rt.snapshot()); got != 0 {
				t.Fatalf("fetches = %d, want 0", got)
			}
			msgs := h.messages()
			if len(msgs) != 1 {
				t.Fatalf("frames = %d, want 1", len(msgs))
			}
			rows := nativeListRowIDs(t, msgs[0])
			if len(rows) == 0 || len(rows) > rhinapiPickMaxChoices {
				t.Fatalf("choices = %d, want 1..%d", len(rows), rhinapiPickMaxChoices)
			}
			body := nativeBody(t, msgs[0])
			if !strings.Contains(body, "Pilih yang mau dilihat.") || !strings.Contains(body, "1 kredit") {
				t.Errorf("menu body missing guidance: %q", body)
			}
		})
	}
}

// ---- CP3: usage, empty and typed failures -----------------------------

func TestCatalogUsageAndTypedErrors(t *testing.T) {
	t.Run("unsupported option", func(t *testing.T) {
		h := newCatHarness(t, nil)
		err := h.invoke("anime", "search", "x", "--page", "2")
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) || !strings.Contains(usage.Message, "ga didukung") {
			t.Fatalf("err = %v, want unsupported-option usage", err)
		}
		if len(h.rt.snapshot()) != 0 {
			t.Fatal("unsupported option must not fetch")
		}
	})
	t.Run("bad enum", func(t *testing.T) {
		h := newCatHarness(t, nil)
		err := h.invoke("anime", "search", "x", "--source", "bogus")
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) || !strings.Contains(usage.Message, "nilainya ga dikenal") {
			t.Fatalf("err = %v, want enum usage", err)
		}
	})
	t.Run("movie detail rejects search-only source", func(t *testing.T) {
		h := newCatHarness(t, nil)
		err := h.invoke("film", "detail", "--id", "123", "--source", "imdb")
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) || len(h.rt.snapshot()) != 0 {
			t.Fatalf("err = %v, want pre-fetch usage", err)
		}
	})
	t.Run("private detail URL rejected before fetch", func(t *testing.T) {
		h := newCatHarness(t, nil)
		err := h.invoke("anime", "detail", "--url", "http://127.0.0.1/anime")
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) || len(h.rt.snapshot()) != 0 {
			t.Fatalf("err = %v, want pre-fetch URL usage", err)
		}
	})
	t.Run("missing required", func(t *testing.T) {
		h := newCatHarness(t, nil)
		err := h.invoke("komik", "chapter", "--id", "manga")
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) || !strings.Contains(usage.Message, "chapter") {
			t.Fatalf("err = %v, want required usage", err)
		}
	})
	t.Run("oversize query", func(t *testing.T) {
		h := newCatHarness(t, nil)
		err := h.invoke("anime", "search", strings.Repeat("x", 101))
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) {
			t.Fatalf("err = %v, want UsageError", err)
		}
	})
	t.Run("not found is empty usage", func(t *testing.T) {
		h := newCatHarness(t, func(*http.Request) (*http.Response, error) {
			return rhinAPIJSONResponse(nil, 404, `{"ok":false,"error":{"code":"not_found","message":"missing"}}`), nil
		})
		err := h.invoke("anime", "detail", "--id", "x")
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) || !strings.Contains(usage.Message, "ga nemu hasil") {
			t.Fatalf("err = %v, want empty usage", err)
		}
		if len(h.messages()) != 0 {
			t.Fatal("empty result must not deliver a picker")
		}
	})
	t.Run("empty items is usage", func(t *testing.T) {
		h := newCatHarness(t, func(*http.Request) (*http.Response, error) { return catOK(`{"items":[]}`), nil })
		err := h.invoke("anime", "search", "none")
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) {
			t.Fatalf("err = %v, want UsageError", err)
		}
	})
	t.Run("rate limit keeps cause", func(t *testing.T) {
		h := newCatHarness(t, func(*http.Request) (*http.Response, error) {
			return rhinAPIJSONResponse(nil, 429, `{"ok":false,"error":{"code":"rate_limited","message":"slow"}}`), nil
		})
		err := h.invoke("anime", "search", "x")
		var usage *dispatch.UsageError
		if errors.As(err, &usage) {
			t.Fatalf("429 must be a real error, got usage: %v", err)
		}
		var apiErr *rhinapi.Error
		if !errors.As(err, &apiErr) {
			t.Fatalf("err = %v, want *rhinapi.Error cause", err)
		}
	})
	t.Run("unconfigured is usage", func(t *testing.T) {
		reg := dispatch.NewRegistry()
		if err := RegisterRhinAPICatalogCommands(reg, &Deps{}); err != nil {
			t.Fatalf("register: %v", err)
		}
		router := reg.Freeze()
		route, ok := router.Lookup("anime")
		if !ok {
			t.Fatal("no anime route")
		}
		env := pickerEnvelope("chat@g.us", "sender@s.whatsapp.net")
		env.Command = "anime"
		env.Args = []string{"search", "x"}
		cc := &dispatch.CommandContext{Envelope: env, Reply: &pickerTestMessenger{}}
		err := route.Spec.Handler(context.Background(), cc)
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) || !strings.Contains(usage.Message, "belum nyala") {
			t.Fatalf("err = %v, want unconfigured usage", err)
		}
	})
}

// ---- CP3: picker full list vs paid detail, no replay -------------------
func TestCatalogPickerFullListPaidDetailNoReplay(t *testing.T) {
	items := make([]string, 0, 11)
	for i := 0; i < 11; i++ {
		items = append(items, fmt.Sprintf(`{"id":"id%d","title":"Judul %d","url":"https://example.invalid/i%d"}`, i, i, i))
	}
	data := `{"items":[` + strings.Join(items, ",") + `]}`
	h := newCatHarness(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/anime/detail" {
			return catOK(`{"id":"id0","title":"Judul 0","url":"https://example.invalid/i0","episodes":[{"id":"e0","title":"Episode 0","number":"1"}]}`), nil
		}
		return catOK(data), nil
	})
	if err := h.invoke("anime", "search", "x", "--source", "otakudesu"); err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(h.messages()) != 1 {
		t.Fatalf("full list frames = %d, want 1", len(h.messages()))
	}
	first := h.messages()[0]
	rows := nativeListRowIDs(t, first)
	if len(rows) != 11 {
		t.Fatalf("full list choices = %d, want 11 in one list", len(rows))
	}
	if nav := pickerQuickIDs(t, first); len(nav) != 0 {
		t.Fatalf("full list quick replies = %v, want no navigation", nav)
	}
	if got := len(h.rt.snapshot()); got != 1 {
		t.Fatalf("initial search fetches = %d, want 1", got)
	}
	detailID := rows[0]
	if _, err := pickerTap(t, h.router, h.reply, h.env, detailID); err != nil {
		t.Fatal(err)
	}
	if len(h.rt.snapshot()) != 1 || len(h.messages()) != 2 {
		t.Fatal("opening a cached record made a paid fetch")
	}
	record := h.messages()[1]
	if got := catalogCTALinks(record); len(got) != 1 || !strings.Contains(got[0], `"url":"https://example.invalid/i0"`) {
		t.Fatalf("wrong destination: %v", got)
	}
	actions := nativeListRowIDs(t, record)
	if len(actions) != 1 {
		t.Fatal("expected explicit detail fetch action")
	}
	detailID = actions[0]
	if _, err := pickerTap(t, h.router, h.reply, h.env, detailID); err != nil {
		t.Fatalf("detail tap: %v", err)
	}
	if got := len(h.rt.snapshot()); got != 2 {
		t.Fatalf("detail tap caused %d total fetches, want 2", got)
	}
	if len(h.execRaw) != 1 || !strings.HasPrefix(h.execRaw[0], "detail ") {
		t.Fatalf("nested invocations = %v, want one detail fetch", h.execRaw)
	}
	before := len(h.rt.snapshot())
	if _, err := pickerTap(t, h.router, h.reply, h.env, detailID); err == nil {
		t.Fatal("replaying consumed detail token must fail")
	}
	if got := len(h.rt.snapshot()); got != before {
		t.Fatalf("replay caused %d extra fetches", got-before)
	}
}

// ---- CP3: unsafe id/url is text-only, body keeps attribution ----------

func TestCatalogUnsafeIDTextOnlyAndAttribution(t *testing.T) {
	data := `{"items":[
		{"id":"bad id with space","title":"A","url":"https://example.invalid/a?x=1 2","api_key":"LEAK","secret":"LEAK2"},
		{"id":"safe-id","title":"B","url":"https://example.invalid/b"}
	]}`
	h := newCatHarness(t, func(*http.Request) (*http.Response, error) { return catOK(data), nil })
	if err := h.invoke("anime", "search", "x", "--source", "otakudesu"); err != nil {
		t.Fatalf("invoke: %v", err)
	}
	rows := nativeListRowIDs(t, h.messages()[0])
	if len(rows) != 1 {
		t.Fatalf("choices = %d, want 1 (unsafe row must not be offered)", len(rows))
	}
	body := strings.Join(h.bodies(), "\n")
	if _, err := pickerTap(t, h.router, h.reply, h.env, rows[0]); err != nil {
		t.Fatal(err)
	}
	if links := catalogCTALinks(h.messages()[1]); len(links) != 1 || !strings.Contains(links[0], `"url":"https://example.invalid/b"`) {
		t.Fatalf("wrong destination: %v", links)
	}
	if strings.Contains(body, "https://") {
		t.Error("raw URL in overview")
	}
	for _, banned := range []string{"unit-test", "provider", "penyedia", "sumber", "req-"} {
		if strings.Contains(strings.ToLower(body), banned) {
			t.Errorf("body leaked attribution %q: %q", banned, body)
		}
	}
	if strings.Contains(h.messages()[0].String(), "https://example.invalid/a") || !strings.Contains(body, "- A") {
		t.Errorf("unsafe URL exposed or safe title lost: %q", body)
	}
	if strings.Contains(body, "LEAK") {
		t.Errorf("body leaked secret-like field: %q", body)
	}
	if utf8.RuneCountInString(body) > rhinapiPickMaxBody {
		t.Errorf("body too long: %d", utf8.RuneCountInString(body))
	}
}

// ---- CP3: no chapter page is discarded across cached details ------------
func TestCatalogChapterPagesNotDiscarded(t *testing.T) {
	const pageCount = 6
	pages := make([]string, 0, pageCount)
	for i := 0; i < pageCount; i++ {
		pages = append(pages, fmt.Sprintf(`"https://example.invalid/page/%d/%s"`, i, strings.Repeat("x", 1900)))
	}
	data := `{"id":"c1","title":"Chapter 1","chapter":"1","pages":[` + strings.Join(pages, ",") + `]}`
	h := newCatHarness(t, func(*http.Request) (*http.Response, error) { return catOK(data), nil })
	if err := h.invoke("komik", "chapter", "--id", "manga", "--chapter", "1"); err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if len(h.messages()) != 1 {
		t.Fatalf("root frames = %d, want one full list", len(h.messages()))
	}
	root := h.messages()[0]
	if utf8.RuneCountInString(nativeBody(t, root)) > rhinapiPickMaxBody {
		t.Fatalf("root body exceeds %d", rhinapiPickMaxBody)
	}
	var detailIDs []string
	for _, row := range pickerListRows(t, root) {
		detailIDs = append(detailIDs, row.ID)
	}
	if len(detailIDs) != pageCount {
		t.Fatal("overflow chapter pages have no cached detail rows")
	}
	for _, id := range detailIDs {
		if _, err := pickerTap(t, h.router, h.reply, h.env, id); err != nil {
			t.Fatalf("cached detail tap: %v", err)
		}
	}
	seen := map[string]bool{}
	var all []string
	for _, msg := range h.messages()[1:] {
		if strings.Contains(nativeBody(t, msg), "https://") {
			t.Error("link in chapter text")
		}
		all = append(all, catalogCTALinks(msg)...)
	}
	for _, body := range all {
		if utf8.RuneCountInString(body) > rhinapiPickMaxBody {
			t.Fatalf("cached body = %d runes > %d", utf8.RuneCountInString(body), rhinapiPickMaxBody)
		}
		for i := 0; i < pageCount; i++ {
			needle := fmt.Sprintf("https://example.invalid/page/%d/", i)
			if strings.Contains(body, needle) {
				if seen[needle] {
					t.Fatalf("chapter page %d rendered twice", i)
				}
				seen[needle] = true
			}
		}
	}
	if len(seen) != pageCount {
		t.Fatalf("rendered %d/%d chapter pages", len(seen), pageCount)
	}
	if got := len(h.rt.snapshot()); got != 1 {
		t.Fatalf("cached detail taps caused %d fetches, want 1", got)
	}
}

// RhinAPI refuses a TV series (tv- id) without both season and episode.
func TestCatalogTVSeriesSourcesNeedSeasonAndEpisode(t *testing.T) {
	h := newCatHarness(t, nil)
	err := h.invoke("film", "sources", "--id", "tv-1396")
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "--season") || len(h.rt.snapshot()) != 0 {
		t.Fatalf("err = %v, want pre-fetch season/episode usage", err)
	}

	for id, want := range map[string]string{
		"tv-1396": "sources --id tv-1396 --season 1 --episode 1",
		"1396":    "sources --id 1396",
	} {
		p := catalogMovieDomain.movieDetailPage(".film ", catalogOp{name: "detail"}, rhinapi.Meta{}, nil,
			catalogMovieDetail{ID: catalogText(id), Title: "Judul"})
		var raw, text string
		for _, s := range p.segments {
			text += s.text + "\n"
			if s.choice != nil {
				raw = s.choice.RawArgs
			}
		}
		if raw != want {
			t.Errorf("%s: button args = %q, want %q", id, raw, want)
		}
		hint := ".film sources --id tv-1396 --season 2 --episode 3"
		if got := strings.Contains(text, hint); got != strings.HasPrefix(id, "tv-") {
			t.Errorf("%s: other-episode hint shown = %v in %q", id, got, text)
		}
	}
}
