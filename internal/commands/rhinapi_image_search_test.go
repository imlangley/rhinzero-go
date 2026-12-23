package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// cgHarness keeps the gateway, the guarded SearchClient and the carousel
// transport separate so each test can assert which one was actually called.
type cgHarness struct {
	router *dispatch.Router
	deps   *Deps
	client *fakeSearchClient
	media  *carouselMedia
	sent   []*waE2E.Message
	reqs   []url.Values
	paths  []string
}

func newCgHarness(t *testing.T, respond func(url.Values) (int, string)) *cgHarness {
	t.Helper()
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	h := &cgHarness{
		client: &fakeSearchClient{imageBytes: tinySearchPNG(t)},
		media:  &carouselMedia{fakeMedia: &fakeMedia{}},
	}
	h.deps = &Deps{
		Media: h.media,
		RhinAPI: newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			h.paths = append(h.paths, r.URL.Path)
			q := r.URL.Query()
			h.reqs = append(h.reqs, q)
			status, body := respond(q)
			return rhinAPIJSONResponse(r, status, body), nil
		})),
	}
	withPagerSender(h.deps, &h.sent, nil)
	reg := dispatch.NewRegistry()
	if err := RegisterRhinAPIImageSearchCommands(reg, h.deps, h.client); err != nil {
		t.Fatalf("RegisterRhinAPIImageSearchCommands: %v", err)
	}
	h.router = reg.Freeze()
	return h
}

func runCg(t *testing.T, h *cgHarness, raw string, opts ...func(*ingest.Envelope, *dispatch.CommandContext)) (*dispatch.CommandContext, error) {
	t.Helper()
	route, ok := h.router.Lookup(carigambarRoute)
	if !ok {
		t.Fatal("carigambar route not registered")
	}
	env := ingest.Envelope{
		MessageID: "m-cg",
		ChatJID:   userJID,
		SenderJID: userJID,
		Command:   carigambarRoute,
		RawArgs:   raw,
		Args:      strings.Fields(raw),
	}
	cc := &dispatch.CommandContext{Envelope: env, Reply: h.media}
	for _, opt := range opts {
		opt(&cc.Envelope, cc)
	}
	return cc, route.Spec.Handler(context.Background(), cc)
}

func cgEnvelope(items string) string {
	// Deliberately omits returned/has_more: these fixtures exercise the legacy
	// full-page fallback. Tests that prove has_more/returned build their own body.
	return `{"data":{"items":` + items +
		`},"meta":{"request_id":"cg","provider":"synthetic","attempts":1}}`
}

func cgItemJSON(t *testing.T, title, imageURL, sourceURL, rating string, extra map[string]any) string {
	t.Helper()
	fields := map[string]any{"image_url": imageURL, "source_url": sourceURL}
	if rating != "" {
		fields["rating"] = rating
	}
	for k, v := range extra {
		fields[k] = v
	}
	b, err := json.Marshal(map[string]any{"title": title, "url": sourceURL, "fields": fields})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func cgOKItem(t *testing.T, n int, rating string) string {
	t.Helper()
	return cgItemJSON(t, fmt.Sprintf("item-%d", n),
		fmt.Sprintf("https://cdn.example/%d.jpg", n),
		fmt.Sprintf("https://page.example/%d", n), rating, nil)
}

func cgRequireUsage(t *testing.T, err error, emptyOK bool) {
	t.Helper()
	var u *dispatch.UsageError
	if !errors.As(err, &u) {
		t.Fatalf("err = %v, want *dispatch.UsageError", err)
	}
	if !emptyOK && u.Message == "" {
		t.Fatal("usage message unexpectedly empty")
	}
}

// CP1/CP4: the route is registered under the canonical word, and the no-arg
// picker is one static, free reply with no gateway or guarded-image work.
func TestCarigambarNoArgPickerIsFree(t *testing.T) {
	h := newCgHarness(t, func(url.Values) (int, string) {
		t.Fatal("no-arg picker must not call the gateway")
		return 0, ""
	})
	h.deps.RhinAPIPicker = NewRhinAPIPicker(h.deps)
	route, ok := h.router.Lookup(carigambarRoute)
	if !ok {
		t.Fatal("carigambar route missing")
	}
	wantFree := []string{"", "bing", "wallpaper", "yande", "konachan", "google", "pinterest", "auto"}
	if got := route.Spec.FreeMenuArgs; len(got) != len(wantFree) {
		t.Fatalf("FreeMenuArgs = %v, want %v", got, wantFree)
	} else {
		for i := range wantFree {
			if got[i] != wantFree[i] {
				t.Fatalf("FreeMenuArgs = %v, want %v", got, wantFree)
			}
		}
	}
	// No query at all: usage text, not a list.
	_, err := runCg(t, h, "")
	cgRequireUsage(t, err, false)
	if len(h.reqs) != 0 || h.client.imageCalls != 0 || len(h.sent) != 0 {
		t.Fatalf("no-arg work: gateway=%d imageRequests=%d sent=%d, want 0/0/0", len(h.reqs), h.client.imageCalls, len(h.sent))
	}
	// A query without a source: one free list.
	_, err = runCg(t, h, "kucing")
	cgRequireUsage(t, err, true)
	if len(h.reqs) != 0 || h.client.imageCalls != 0 || len(h.sent) != 1 {
		t.Fatalf("query picker: gateway=%d imageRequests=%d sent=%d, want 0/0/1", len(h.reqs), h.client.imageCalls, len(h.sent))
	}
}

// CP2/CP3: every approved source reaches the same route with q/source/page/
// limit and exactly one gateway call. safety=sfw is sent only for rated booru
// sources (yande/konachan) that can enforce it; bing/wallpaper must omit it.
func TestCarigambarRequestParamsForAllSources(t *testing.T) {
	for _, source := range carigambarSources {
		t.Run(source, func(t *testing.T) {
			h := newCgHarness(t, func(url.Values) (int, string) {
				rating := "g"
				if carigambarMoebooruSources[source] {
					rating = "s"
				}
				return http.StatusOK, cgEnvelope(`[` + cgOKItem(t, 1, rating) + `]`)
			})
			if _, err := runCg(t, h, source+" pemandangan --geser 3 --page 4"); err != nil {
				t.Fatalf("handler: %v", err)
			}
			if len(h.paths) != 1 || h.paths[0] != "/v1/search/image" {
				t.Fatalf("gateway paths = %v, want one /v1/search/image", h.paths)
			}
			q := h.reqs[0]
			for key, want := range map[string]string{
				"q": "pemandangan", "source": source, "page": "4", "limit": "3",
			} {
				if got := q.Get(key); got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
			if carigambarMoebooruSources[source] {
				if got := q.Get("safety"); got != "sfw" {
					t.Errorf("safety = %q, want sfw for rated booru source %s", got, source)
				}
			} else if q.Has("safety") {
				t.Errorf("safety = %q, want omitted for %s (no provider can enforce it)", q.Get("safety"), source)
			}
			if h.client.imageCalls != 1 {
				t.Fatalf("imageRequests = %d, want one guarded fetch", h.client.imageCalls)
			}
		})
	}
}

// Default amount is one, not the library default of five.
func TestCarigambarDefaultAmountIsOne(t *testing.T) {
	h := newCgHarness(t, func(url.Values) (int, string) {
		return http.StatusOK, cgEnvelope(`[` + cgOKItem(t, 1, "safe") + `]`)
	})
	if _, err := runCg(t, h, "bing sakura"); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if got := h.reqs[0].Get("limit"); got != "1" {
		t.Fatalf("limit = %q, want 1", got)
	}
	if got := h.reqs[0].Get("page"); got != "1" {
		t.Fatalf("page = %q, want 1", got)
	}
}

// CP3 safety: yande/konachan use the proven Moebooru "s"=safe marker (service
// adapter image_extra.go:914); bing/wallpaper reject "s" and accept only
// g/general/safe. q/e, questionable/sensitive/explicit, nsfw=true and unsafe
// URLs never reach the image client.
func TestCarigambarSafetyFilters(t *testing.T) {
	// Both s and safe are explicit; q/e/missing stay blocked.
	for _, source := range []string{"yande", "konachan"} {
		t.Run(source+"_s_accepted", func(t *testing.T) {
			items := []string{
				cgOKItem(t, 1, "s"),
				cgOKItem(t, 2, "q"),
				cgOKItem(t, 3, "e"),
				cgOKItem(t, 4, ""),
				cgOKItem(t, 5, "safe"),
				cgOKItem(t, 6, "s"),
			}
			h := newCgHarness(t, func(url.Values) (int, string) {
				return http.StatusOK, cgEnvelope("[" + strings.Join(items, ",") + "]")
			})
			if _, err := runCg(t, h, source+" miku --geser 10"); err != nil {
				t.Fatalf("handler: %v", err)
			}
			if h.client.imageCalls != 3 {
				t.Fatalf("%s imageRequests = %d, want only s and safe", source, h.client.imageCalls)
			}
			if h.media.leaves != 3 || len(h.media.images) != 0 {
				t.Fatalf("prepared leaves = %d, bubble images = %d, want 3/0", h.media.leaves, len(h.media.images))
			}
		})
	}

	// bing/wallpaper: "s" is not safe here; g/safe/unrated pass; the rest drop.
	for _, source := range []string{"bing", "wallpaper"} {
		t.Run(source+"_s_rejected", func(t *testing.T) {
			items := []string{
				cgOKItem(t, 1, "g"),
				cgOKItem(t, 2, "safe"),
				cgOKItem(t, 3, ""),
				cgOKItem(t, 4, "s"),
				cgOKItem(t, 5, "questionable"),
				cgOKItem(t, 6, "sensitive"),
				cgOKItem(t, 7, "explicit"),
				cgItemJSON(t, "nsfw", "https://cdn.example/8.jpg", "https://page.example/8", "g", map[string]any{"nsfw": true}),
				cgItemJSON(t, "javascript", "javascript:alert(1)", "https://page.example/9", "g", nil),
				cgItemJSON(t, "no-host", "/relative.jpg", "https://page.example/10", "g", nil),
			}
			h := newCgHarness(t, func(url.Values) (int, string) {
				return http.StatusOK, cgEnvelope("[" + strings.Join(items, ",") + "]")
			})
			if _, err := runCg(t, h, source+" miku --geser 10"); err != nil {
				t.Fatalf("handler: %v", err)
			}
			if h.client.imageCalls != 3 {
				t.Fatalf("%s imageRequests = %d, want 3 (g/safe/unrated)", source, h.client.imageCalls)
			}
			if h.media.leaves != 3 || len(h.media.images) != 0 {
				t.Fatalf("prepared leaves = %d, bubble images = %d, want 3/0", h.media.leaves, len(h.media.images))
			}
		})
	}

	// Explicit NSFW flags are rejected, not silently dropped.
	h2 := newCgHarness(t, func(url.Values) (int, string) {
		t.Fatal("--nsfw must not reach the gateway")
		return 0, ""
	})
	_, err := runCg(t, h2, "yande miku --nsfw --confirm")
	cgRequireUsage(t, err, false)
	if len(h2.reqs) != 0 {
		t.Fatal("NSFW flag produced a gateway call")
	}
}

// The pure mapping keeps a missing rating honest (no "safe" label) and never
// delivers a relative or non-http(s) URL. Missing rating is allowed on bing.
func TestCarigambarResultsDedupeAndMissingRating(t *testing.T) {
	got := carigambarResults("bing", []carigambarItem{
		{Title: "a", URL: "https://cdn.example/a.jpg"},
		{Title: "b", URL: "https://cdn.example/a.jpg"},
		{Title: "c", URL: "ftp://cdn.example/c.jpg"},
	}, 10)
	if len(got) != 1 || got[0].Title != "a" {
		t.Fatalf("results = %+v, want only the first safe http(s) URL", got)
	}
	if got[0].Body != "" {
		t.Fatalf("unrated item body = %q, want empty (no false SFW label)", got[0].Body)
	}
}

// Reported score/creator/license (required attribution) stay in the caption.
func TestCarigambarPreservesAttribution(t *testing.T) {
	got := carigambarResults("bing", []carigambarItem{{
		Title: "art",
		Fields: map[string]any{
			"image_url": "https://cdn.example/a.jpg",
			"rating":    "g",
			"score":     float64(12),
			"creator":   "artist-name",
			"license":   "by",
		},
	}}, 10)
	if len(got) != 1 {
		t.Fatalf("results = %+v, want 1", got)
	}
	for _, want := range []string{"*Skor*: 12", "artist-name", "by"} {
		if !strings.Contains(got[0].Body, want) {
			t.Fatalf("body = %q, missing %q", got[0].Body, want)
		}
	}
	// An attribution list is joined rather than dropped.
	list := carigambarResults("bing", []carigambarItem{{
		Title: "art2",
		Fields: map[string]any{
			"image_url": "https://cdn.example/b.jpg",
			"rating":    "safe",
			"creator":   []any{"a1", "a2"},
			"license":   []any{"by", "sa"},
		},
	}}, 10)
	if len(list) != 1 || !strings.Contains(list[0].Body, "a1, a2") || !strings.Contains(list[0].Body, "by, sa") {
		t.Fatalf("list attribution body = %+v", list)
	}
}

// CP3: gateway and preparation failures keep their cause, are not replayed,
// and never leave a second reply behind. not_found is a no-work UsageError.
func TestCarigambarGatewayFailures(t *testing.T) {
	t.Run("nil gateway", func(t *testing.T) {
		h := newCgHarness(t, func(url.Values) (int, string) { return 0, "" })
		h.deps.RhinAPI = nil
		_, err := runCg(t, h, "bing x")
		cgRequireUsage(t, err, false)
		if len(h.sent) != 0 {
			t.Fatal("unavailable command must not send")
		}
	})

	t.Run("quota", func(t *testing.T) {
		h := newCgHarness(t, func(url.Values) (int, string) {
			return http.StatusTooManyRequests, `{"error":{"code":"quota_exceeded"}}`
		})
		cc, err := runCg(t, h, "bing x")
		if err == nil || !strings.Contains(err.Error(), "carigambar") {
			t.Fatalf("err = %v, want wrapped gateway failure", err)
		}
		if !cc.MediaFailed() {
			t.Fatal("quota failure lost its media-failure contract")
		}
		if len(h.sent) != 0 {
			t.Fatal("provider failure must not send a result")
		}
	})

	t.Run("malformed items", func(t *testing.T) {
		h := newCgHarness(t, func(url.Values) (int, string) {
			return http.StatusOK, `{"data":{"items":{"oops":true}}}`
		})
		if _, err := runCg(t, h, "bing x"); err == nil {
			t.Fatal("malformed items must fail")
		}
		if len(h.sent) != 0 {
			t.Fatal("malformed items must not send")
		}
	})

	t.Run("not found", func(t *testing.T) {
		h := newCgHarness(t, func(url.Values) (int, string) {
			return http.StatusNotFound, `{"error":{"code":"not_found"}}`
		})
		_, err := runCg(t, h, "bing x")
		cgRequireUsage(t, err, false)
		if len(h.sent) != 0 {
			t.Fatal("not_found must not send")
		}
	})

	t.Run("all candidates fail", func(t *testing.T) {
		h := newCgHarness(t, func(url.Values) (int, string) {
			return http.StatusOK, cgEnvelope(`[` + cgOKItem(t, 1, "g") + `]`)
		})
		h.client.imageErr = errors.New("guarded image fetch failed")
		_, err := runCg(t, h, "bing x")
		if err == nil || !strings.Contains(err.Error(), "carigambar") {
			t.Fatalf("err = %v, want wrapped image failure", err)
		}
		if len(h.sent) != 0 {
			t.Fatal("failed preparation must not send")
		}
	})
}

// CP2/CP3: the last-card "Lagi" carries the source in its ID. A tap rebuilds
// ".carigambar <source> <query> ..." and triggers a fresh gateway page request.
func TestCarigambarNextTapPreservesSource(t *testing.T) {
	h := newCgHarness(t, func(url.Values) (int, string) {
		return http.StatusOK, cgEnvelope(`[` + cgOKItem(t, 1, "s") + `,` + cgOKItem(t, 2, "s") + `]`)
	})
	if _, err := runCg(t, h, "konachan miku --geser 2", pagerOpts); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	nextID := carouselNextIDOf(t, carouselCards(t, h.sent[0]))
	if want := ".carigambar konachan miku --geser 2 --page 2"; nextID != want {
		t.Fatalf("nextID = %q, want %q", nextID, want)
	}
	if _, err := runCg(t, h, strings.TrimPrefix(nextID, "."+carigambarRoute+" ")); err != nil {
		t.Fatalf("tapped next: %v", err)
	}
	if len(h.reqs) != 2 {
		t.Fatalf("gateway calls = %d, want two (initial + tap)", len(h.reqs))
	}
	if got := h.reqs[1].Get("source"); got != "konachan" {
		t.Fatalf("tap source = %q, want konachan", got)
	}
	if got := h.reqs[1].Get("page"); got != "2" {
		t.Fatalf("tap page = %q, want 2", got)
	}
}

// CP3: an ambiguous first send stops the line. No second gateway call and no
// guarded-image refetch after the send outcome became unknown.
func TestCarigambarAmbiguousSendDoesNotRetry(t *testing.T) {
	h := newCgHarness(t, func(url.Values) (int, string) {
		return http.StatusOK, cgEnvelope(`[` + cgOKItem(t, 1, "g") + `,` + cgOKItem(t, 2, "g") + `]`)
	})
	withPagerSender(h.deps, &h.sent, errors.New("send outcome unknown"))
	_, err := runCg(t, h, "bing x --geser 2")
	if err == nil {
		t.Fatal("ambiguous send must surface an error")
	}
	if len(h.reqs) != 1 || h.client.imageCalls != 2 {
		t.Fatalf("retry after ambiguous send: gateway=%d imageRequests=%d, want 1/2",
			len(h.reqs), h.client.imageCalls)
	}
}

// CP4: unknown sources never reach the gateway.
func TestCarigambarUnknownSource(t *testing.T) {
	h := newCgHarness(t, func(url.Values) (int, string) {
		t.Fatal("unknown source must not reach the gateway")
		return 0, ""
	})
	_, err := runCg(t, h, "miku -danbooru")
	cgRequireUsage(t, err, false)
	if len(h.reqs) != 0 {
		t.Fatal("unknown source produced a gateway call")
	}
}

// A tap on a source row runs the search for the typed query.
func TestCarigambarPickerRowTapSearches(t *testing.T) {
	h := newCgHarness(t, func(url.Values) (int, string) {
		t.Fatal("building the list must not call the gateway")
		return 0, ""
	})
	picker := NewRhinAPIPicker(h.deps)
	h.deps.RhinAPIPicker = picker
	reg := dispatch.NewRegistry()
	if err := RegisterRhinAPIImageSearchCommands(reg, h.deps, h.client); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := picker.Register(reg); err != nil {
		t.Fatalf("register picker: %v", err)
	}
	router := reg.Freeze()
	route, ok := router.Lookup(carigambarRoute)
	if !ok {
		t.Fatal("carigambar not registered")
	}
	env := ingest.Envelope{MessageID: "m-pick", ChatJID: userJID, SenderJID: userJID, Command: carigambarRoute, Prefix: ".", RawArgs: "kucing lucu --geser 2", Kind: ingest.KindMessage}
	cc := &dispatch.CommandContext{Envelope: env, Reply: h.media}
	if err := route.Spec.Handler(context.Background(), cc); err == nil {
		t.Fatal("the picker must return the empty usage refund")
	}
	if len(h.sent) != 1 {
		t.Fatalf("picker sends = %d, want 1", len(h.sent))
	}
	rows := nativeListRowIDs(t, h.sent[0])
	if len(rows) != len(carigambarOffered) {
		t.Fatalf("picker rows = %d, want %d", len(rows), len(carigambarOffered))
	}
	var got dispatch.NestedInvocation
	picker.SetExecutor(func(_ context.Context, inv dispatch.NestedInvocation) error {
		got = inv
		return nil
	})
	if _, err := pickerTap(t, router, h.media, env, rows[0]); err != nil {
		t.Fatalf("picker tap: %v", err)
	}
	if got.Command != carigambarRoute || got.RawArgs != "kucing lucu --geser 2 -bing" {
		t.Fatalf("tap invoked %q %q", got.Command, got.RawArgs)
	}
}

// Both spellings search directly, without offering a list.
func TestCarigambarNamedSourceSearchesDirectly(t *testing.T) {
	for _, raw := range []string{"kucing lucu -bing", "bing kucing lucu"} {
		h := newCgHarness(t, func(url.Values) (int, string) {
			return http.StatusOK, cgEnvelope(`[` + cgOKItem(t, 1, "g") + `]`)
		})
		if _, err := runCg(t, h, raw); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if len(h.reqs) != 1 || h.reqs[0].Get("source") != "bing" || h.reqs[0].Get("q") != "kucing lucu" {
			t.Fatalf("%s: requests = %v", raw, h.reqs)
		}
	}
}

// CP2: a query over the service max (100 runes) is rejected BEFORE any fetch
// instead of silently truncated.
func TestCarigambarOversizeQueryRejectedBeforeFetch(t *testing.T) {
	h := newCgHarness(t, func(url.Values) (int, string) {
		t.Fatal("oversize query must not reach the gateway")
		return 0, ""
	})
	long := strings.Repeat("a", carigambarMaxQ+1)
	_, err := runCg(t, h, "bing "+long)
	cgRequireUsage(t, err, false)
	if len(h.reqs) != 0 {
		t.Fatal("oversize query produced a gateway call")
	}
}

// CP2: has_more is authoritative. A full page with has_more:false offers no
// dead "Lagi"; has_more:true offers it even on a short page.
func TestCarigambarHasMoreControlsNext(t *testing.T) {
	t.Run("false_no_next", func(t *testing.T) {
		h := newCgHarness(t, func(url.Values) (int, string) {
			return http.StatusOK, `{"data":{"items":[` + cgOKItem(t, 1, "g") + `,` + cgOKItem(t, 2, "g") + `],"returned":2,"has_more":false},"meta":{}}`
		})
		if _, err := runCg(t, h, "bing miku --geser 2", pagerOpts); err != nil {
			t.Fatalf("handler: %v", err)
		}
		if len(h.sent) != 1 {
			t.Fatalf("sends = %d, want one carousel", len(h.sent))
		}
		cards := carouselCards(t, h.sent[0])
		if next := cardButtonNames(t, cards[len(cards)-1])["quick_reply"]; next != "" {
			t.Fatalf("dead Lagi offered with has_more=false: %s", next)
		}
	})

	t.Run("true_next", func(t *testing.T) {
		h := newCgHarness(t, func(url.Values) (int, string) {
			return http.StatusOK, `{"data":{"items":[` + cgOKItem(t, 1, "g") + `,` + cgOKItem(t, 2, "g") + `],"returned":2,"has_more":true},"meta":{}}`
		})
		if _, err := runCg(t, h, "bing miku --geser 2", pagerOpts); err != nil {
			t.Fatalf("handler: %v", err)
		}
		cards := carouselCards(t, h.sent[0])
		if next := carouselNextIDOf(t, cards); next != ".carigambar bing miku --geser 2 --page 2" {
			t.Fatalf("next id = %q", next)
		}
	})
}

// CP2/CP4: real dispatcher + real credits. The exact free words (no-arg picker
// and source-only guidance) open the handler at zero balance and never touch
// the gateway; a real query still costs 2 and is refused with insufficient
// credits before any API call.
func TestCarigambarDispatcherFreeMenuAndPaidFetch(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.deps.DB.GetOrCreateProfile(ctx, userJID, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := h.deps.DB.SetDailyCredits(ctx, userJID, 0, credits.WIBWindow(time.Now()).Key); err != nil {
		t.Fatal(err)
	}
	gwCalls := 0
	h.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		gwCalls++
		return rhinAPIJSONResponse(r, http.StatusOK, cgEnvelope(`[`+cgOKItem(t, 1, "g")+`]`)), nil
	}))
	h.deps.Media = &fakeMedia{}
	h.deps.RhinAPIPicker = NewRhinAPIPicker(h.deps)
	var sent []*waE2E.Message
	withPagerSender(h.deps, &sent, nil)

	client := &fakeSearchClient{imageBytes: tinySearchPNG(t)}
	reg := dispatch.NewRegistry()
	if err := RegisterRhinAPIImageSearchCommands(reg, h.deps, client); err != nil {
		t.Fatalf("register: %v", err)
	}
	d := &dispatch.Dispatcher{
		Router: reg.Freeze(), Credits: h.deps.Credits, DB: h.deps.DB,
		Deduper: ingest.NewDeduper(0, 0, 0), Reply: h.msgr,
		Owner:         func(jid, _ string) bool { return jid == ownerJID },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
		Logger:        slog.New(slog.DiscardHandler),
	}
	env := func(id, raw string) ingest.Envelope {
		return ingest.Envelope{
			MessageID: id, ChatJID: userJID, SenderJID: userJID,
			Timestamp: time.Now(), Kind: ingest.KindMessage,
			Prefix: ".", Command: carigambarRoute, RawArgs: raw, Args: strings.Fields(raw),
		}
	}

	if cost := credits.CommandCost(carigambarRoute).Cost; cost != 2 {
		t.Fatalf("carigambar cost = %d, want 2", cost)
	}
	if got := d.Dispatch(ctx, env("cg-menu", ""), time.Now()); got != dispatch.ResultOK {
		t.Fatalf("no-arg dispatch = %v, want OK (free menu)", got)
	}
	if got := d.Dispatch(ctx, env("cg-src", "bing"), time.Now()); got != dispatch.ResultOK {
		t.Fatalf("source-only dispatch = %v, want OK (free guidance)", got)
	}
	if got := d.Dispatch(ctx, env("cg-paid", "bing sakura"), time.Now()); got != dispatch.ResultInsufficientCredits {
		t.Fatalf("paid fetch dispatch = %v, want InsufficientCredits", got)
	}
	if gwCalls != 0 || client.imageCalls != 0 {
		t.Fatalf("zero-balance/no-query made API calls: gateway=%d image=%d", gwCalls, client.imageCalls)
	}
}
