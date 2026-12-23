package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// ── SSRF tests ─────────────────────────────────────────────────────────────

func TestValidatePublicURLBlocksPrivate(t *testing.T) {
	ctx := context.Background()
	for _, raw := range []string{
		"http://127.0.0.1/x",
		"http://127.3.4.5/x",
		"http://10.0.0.1/x",
		"http://172.16.5.4/x",
		"http://192.168.1.1/x",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.64.0.1/x", // CGNAT
		"http://[::1]/x",      // IPv6 loopback
		"http://[fe80::1]/x",  // IPv6 link-local
		"http://localhost/x",
		"file:///etc/passwd",
		"ftp://example.com/x",
	} {
		if _, err := ValidatePublicURL(ctx, raw, nil); !errors.Is(err, ErrPrivateAddress) {
			t.Errorf("ValidatePublicURL(%q) err=%v, want ErrPrivateAddress", raw, err)
		}
	}
	// Public literal + resolvable public host pass.
	if _, err := ValidatePublicURL(ctx, "https://example.com/page", func(ctx context.Context, _ string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}); err != nil {
		t.Fatalf("public URL rejected: %v", err)
	}
	// DNS resolving into a private range must be blocked.
	if _, err := ValidatePublicURL(ctx, "http://evil.example.com/x", func(ctx context.Context, _ string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("192.168.0.9")}, nil
	}); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("DNS to private IP not blocked: %v", err)
	}
}

func TestSafeFetchRedirectToLoopbackBlocked(t *testing.T) {
	// hop2 is loopback: the redirect must be re-validated and blocked.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1/steal", http.StatusFound)
	}))
	defer srv.Close()

	_, _, err := SafeFetch(context.Background(), srv.Client(), srv.URL, 4096)
	if !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("redirect to loopback not blocked: %v", err)
	}
}

func TestSafeFetchHappyPath(t *testing.T) {
	// Injected transport: no network. SafeFetch gets a valid public URL and
	// returns stripped HTML.
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200, Header: make(http.Header),
			Body: respBody("<html><body><h1>halo</h1><script>alert(1)</script></body></html>"),
		}, nil
	})}
	body, _, err := SafeFetchWithLookup(context.Background(), client, "https://example.com/page", 4096, fixedLookup("93.184.216.34"))
	if err != nil {
		t.Fatalf("safe fetch: %v", err)
	}
	got := extractHTMLText(string(body))
	if !strings.Contains(got, "halo") || strings.Contains(got, "alert") {
		t.Fatalf("extract = %q", got)
	}
}

// ── fake tools for registry tests ──────────────────────────────────────────

type fakeTool struct {
	spec ai.ToolSpec
	exec func(ctx context.Context, tc ai.ToolContext, rawArgs json.RawMessage) (ai.ToolResult, error)
}

func (f fakeTool) Spec() ai.ToolSpec { return f.spec }
func (f fakeTool) Execute(ctx context.Context, tc ai.ToolContext, rawArgs json.RawMessage) (ai.ToolResult, error) {
	return f.exec(ctx, tc, rawArgs)
}

func newTestCatalog(t *testing.T, extra []ai.Tool, opts CatalogOptions) *Catalog {
	t.Helper()
	return NewCatalog(extra, opts)
}

func TestPermissionFilteringAndRuntimeRejection(t *testing.T) {
	ownerTool := fakeTool{spec: ai.ToolSpec{Name: "owner_tool", OwnerOnly: true}, exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
		return ai.ToolResult{Content: "owner data"}, nil
	}}
	mediaTool := fakeTool{spec: ai.ToolSpec{Name: "media_tool", RequiresMedia: true}, exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
		return ai.ToolResult{Content: "media done"}, nil
	}}
	c := newTestCatalog(t, []ai.Tool{ownerTool, mediaTool}, CatalogOptions{})

	user := ai.ToolContext{ChatJID: "chat", SenderJID: "u"}
	got := c.AvailableTools(user)
	for _, s := range got {
		if s.Name == "owner_tool" {
			t.Fatal("owner tool leaked to non-owner")
		}
		if s.Name == "media_tool" {
			t.Fatal("media tool leaked without media")
		}
	}
	ownerMedia := ai.ToolContext{IsOwner: true, HasMedia: true}
	byName := map[string]bool{}
	for _, s := range c.AvailableTools(ownerMedia) {
		byName[s.Name] = true
	}
	if !byName["owner_tool"] || !byName["media_tool"] {
		t.Fatalf("owner+media filter missing tools: %v", byName)
	}

	// Runtime rejection: LLM hallucinates a call to a filtered tool.
	state := NewTurnState()
	if _, err := c.ExecuteCall(context.Background(), user, state, ai.ToolCall{Name: "owner_tool"}); !errors.Is(err, ErrToolNotAllowed) {
		t.Fatalf("runtime permission not enforced: %v", err)
	}
	if _, err := c.ExecuteCall(context.Background(), user, state, ai.ToolCall{Name: "media_tool"}); !errors.Is(err, ErrToolNotAllowed) {
		t.Fatalf("runtime media gate not enforced: %v", err)
	}
	// Unknown tool.
	if _, err := c.ExecuteCall(context.Background(), user, state, ai.ToolCall{Name: "nope"}); !errors.Is(err, ErrUnknownTool) {
		t.Fatalf("unknown tool not flagged: %v", err)
	}
}

func TestCanonicalKeyStableAcrossReorderedNestedJSON(t *testing.T) {
	a := json.RawMessage(`{"query":"  go   vs rust ","opts":{"b":2,"a":[{"y":1,"x":2}]},"url":"HTTPS://Example.TEST/Path"}`)
	b := json.RawMessage(`{"url":"HTTPS://Example.TEST/Path","opts":{"a":[{"x":2,"y":1}],"b":2},"query":"go vs rust"}`)
	if ka, kb := canonicalKey("search_thing", a), canonicalKey("search_thing", b); ka != kb {
		t.Fatalf("reordered nested args produced different keys:\n%s\n%s", ka, kb)
	}
}

func TestDuplicateToolCallBlocked(t *testing.T) {
	calls := 0
	c := newTestCatalog(t, []ai.Tool{fakeTool{
		spec: ai.ToolSpec{Name: "search_thing"},
		exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			calls++
			return ai.ToolResult{Content: "results"}, nil
		},
	}}, CatalogOptions{})

	state := NewTurnState()
	ctx := context.Background()
	call := ai.ToolCall{Name: "search_thing", Arguments: json.RawMessage(`{"query":"go vs rust"}`)}
	if _, err := c.ExecuteCall(ctx, ai.ToolContext{}, state, call); err != nil {
		t.Fatalf("first call: %v", err)
	}
	// Same args, different whitespace/key order → still a duplicate.
	dup := ai.ToolCall{Name: "search_thing", Arguments: json.RawMessage(`{"query":"  go   vs rust "}`)}
	if _, err := c.ExecuteCall(ctx, ai.ToolContext{}, state, dup); !errors.Is(err, ErrDuplicateToolCall) {
		t.Fatalf("duplicate not blocked: %v", err)
	}
	if calls != 1 {
		t.Fatalf("executions = %d, want 1", calls)
	}
	// Different args pass.
	fresh := ai.ToolCall{Name: "search_thing", Arguments: json.RawMessage(`{"query":"other topic"}`)}
	if _, err := c.ExecuteCall(ctx, ai.ToolContext{}, state, fresh); err != nil {
		t.Fatalf("distinct args blocked: %v", err)
	}
	if calls != 2 {
		t.Fatalf("executions = %d, want 2", calls)
	}
	// Failed call must NOT lock dedupe (retry same args allowed).
	failTool := fakeTool{spec: ai.ToolSpec{Name: "flaky"}, exec: func(_ context.Context, _ ai.ToolContext, raw json.RawMessage) (ai.ToolResult, error) {
		if calls < 4 {
			calls++
			return ai.ToolResult{Content: "boom", IsError: true}, nil
		}
		calls++
		return ai.ToolResult{Content: "ok"}, nil
	}}
	c2 := newTestCatalog(t, []ai.Tool{failTool}, CatalogOptions{})
	state2 := NewTurnState()
	flaky := ai.ToolCall{Name: "flaky", Arguments: json.RawMessage(`{"q":"1"}`)}
	if _, err := c2.ExecuteCall(ctx, ai.ToolContext{}, state2, flaky); err != nil {
		t.Fatalf("failed call should not error out: %v", err)
	}
	if _, err := c2.ExecuteCall(ctx, ai.ToolContext{}, state2, flaky); err != nil {
		t.Fatalf("retry after failure blocked: %v", err)
	}
}

func TestAnimeCapTwoPerTurn(t *testing.T) {
	// Drive ExecuteCall with a stubbed network layer: the two successes go
	// through; the third is capped.
	var hits int
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		if r.URL.Host != "graphql.anilist.co" {
			t.Fatalf("AniList host = %q", r.URL.Host)
		}
		return &http.Response{StatusCode: 200, Body: respBody(`{"data":{"anime":{"media":[{"title":{"romaji":"One Piece","english":"One Piece"},"seasonYear":1999,"averageScore":87,"format":"TV","siteUrl":"https://anilist.co/anime/21"}]},"manga":{"media":[]}}}`), Header: make(http.Header)}, nil
	}))
	tool, ok := c.Get("anime_search")
	if !ok {
		t.Fatal("anime_search missing")
	}
	if tool.Spec().MaxSuccessPerTurn != 2 {
		t.Fatalf("MaxSuccessPerTurn = %d, want 2", tool.Spec().MaxSuccessPerTurn)
	}

	state := NewTurnState()
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		call := ai.ToolCall{Name: "anime_search", Arguments: json.RawMessage(fmt.Sprintf(`{"query":"q%d"}`, i))}
		res, err := c.ExecuteCall(ctx, ai.ToolContext{}, state, call)
		if i < 2 {
			if err != nil || res.IsError {
				t.Fatalf("call %d failed: %v (%+v)", i+1, err, res)
			}
		} else if !res.IsError || !strings.Contains(res.Content, "capped at 2") {
			t.Fatalf("third anime call not capped: %+v", res)
		}
	}
	if hits != 2 {
		t.Fatalf("network hits = %d, want 2", hits)
	}
}

func TestAnimeFallsBackToKitsu(t *testing.T) {
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			return &http.Response{StatusCode: 503, Body: respBody(`{"errors":[{"message":"rate limited"}]}`), Header: make(http.Header)}, nil
		}
		if r.URL.Host != "kitsu.io" {
			t.Fatalf("Kitsu host = %q", r.URL.Host)
		}
		if r.URL.Path == "/api/edge/anime" {
			return &http.Response{StatusCode: 200, Body: respBody(`{"data":[{"id":"1","attributes":{"canonicalTitle":"Naruto: Shippuuden","slug":"naruto-shippuuden","startDate":"2007-02-15","episodeCount":500,"averageRating":"85.2"}}]}`), Header: make(http.Header)}, nil
		}
		return &http.Response{StatusCode: 200, Body: respBody(`{"data":[]}`), Header: make(http.Header)}, nil
	}))
	tool, _ := c.Get("anime_search")
	res, err := tool.Execute(context.Background(), ai.ToolContext{}, json.RawMessage(`{"query":"naruto"}`))
	if err != nil || res.IsError || !strings.Contains(res.Content, "Naruto: Shippuuden") || !strings.Contains(res.Content, "500 eps") {
		t.Fatalf("fallback result=%+v err=%v", res, err)
	}
}

// newAnimeTestCatalog injects only a RoundTripper and a DNS seam. Provider
// hostnames stay the production constants; no runtime option can change them.
func newAnimeTestCatalog(t *testing.T, rt http.RoundTripper) *Catalog {
	t.Helper()
	c := newTestCatalog(t, nil, CatalogOptions{HTTPClient: &http.Client{Transport: rt}})
	c.lookupIP = fixedLookup("93.184.216.34")
	return c
}

func TestAniListQueryAndPrimaryParse(t *testing.T) {
	var body []byte
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "graphql.anilist.co" || r.Method != http.MethodPost {
			t.Fatalf("AniList request = %s %s%s", r.Method, r.URL.Host, r.URL.Path)
		}
		if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 16*time.Second {
			t.Fatalf("AniList request has no <=15s deadline: %v %v", deadline, ok)
		}
		body, _ = io.ReadAll(r.Body)
		return &http.Response{StatusCode: 200, Body: respBody(`{"data":{"anime":{"media":[
			{"title":{"romaji":"Naruto"},"format":"TV","seasonYear":2002,"averageScore":87,"siteUrl":"https://anilist.co/anime/20"},
			{"title":{"english":"One Piece"},"format":"TV","startDate":{"year":1999},"averageScore":null,"siteUrl":"https://anilist.co/anime/21"}
		]},"manga":{"media":[
			{"title":{"romaji":"Naruto manga"},"format":"MANGA","startDate":{"year":1997},"averageScore":85,"siteUrl":"https://anilist.co/manga/20"}
		]}}}`), Header: make(http.Header)}, nil
	}))
	results, err := searchAniList(context.Background(), c, "naruto")
	if err != nil {
		t.Fatalf("searchAniList: %v", err)
	}
	var sent struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatalf("request body: %v", err)
	}
	for _, want := range []string{"Page(perPage:3)", "isAdult:false", "sort:SEARCH_MATCH"} {
		if !strings.Contains(sent.Query, want) {
			t.Fatalf("GraphQL query missing %q: %s", want, sent.Query)
		}
	}
	if sent.Variables["search"] != "naruto" {
		t.Fatalf("variables=%v", sent.Variables)
	}
	if len(results) != 3 || results[0].score != "8.7" || results[1].score != "" || results[1].year != "1999" || results[2].score != "8.5" {
		t.Fatalf("results=%+v", results)
	}
}

func TestAniListGraphQLErrorBoundAndDoesNotFallBack(t *testing.T) {
	hits := 0
	long := strings.Repeat("q", catalogErrorBytes+100)
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		payload := fmt.Sprintf(`{"errors":[{"message":"%s"}]}`, long)
		return &http.Response{StatusCode: 200, Body: respBody(payload), Header: make(http.Header)}, nil
	}))
	_, err := searchAniList(context.Background(), c, "x")
	if !errors.Is(err, errAniListGraphQL) {
		t.Fatalf("err=%v, want errAniListGraphQL", err)
	}
	if len(err.Error()) > catalogErrorBytes+100 {
		t.Fatalf("error detail not bounded: %d chars", len(err.Error()))
	}
	tool, _ := c.Get("anime_search")
	hits = 0
	res, _ := tool.Execute(context.Background(), ai.ToolContext{}, json.RawMessage(`{"query":"x"}`))
	if !res.IsError || !strings.Contains(res.Content, "anilist GraphQL error") {
		t.Fatalf("tool result=%+v, want reported GraphQL error", res)
	}
	if hits != 1 {
		t.Fatalf("provider hits=%d, want 1 (no silent Kitsu fallback)", hits)
	}
}

func TestAniListNon2xxUsesBoundedErrorDetail(t *testing.T) {
	c := newAnimeTestCatalog(t, roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 503, Body: respBody(`{"errors":[{"message":"upstream rate limited"}]}`), Header: make(http.Header)}, nil
	}))
	_, err := searchAniList(context.Background(), c, "x")
	if err == nil || !strings.Contains(err.Error(), "anilist HTTP 503") || !strings.Contains(err.Error(), "upstream rate limited") {
		t.Fatalf("err=%v, want bounded 503 detail", err)
	}
	if strings.Contains(err.Error(), "graphql.anilist.co") {
		t.Fatalf("error echoed endpoint: %v", err)
	}
}

func TestKitsuCollectsBothTypesWithSlugURLsAndScores(t *testing.T) {
	paths := map[string]int{}
	c := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		paths[r.URL.Path]++
		if r.URL.Host != "kitsu.io" {
			t.Fatalf("Kitsu host = %q", r.URL.Host)
		}
		if r.URL.Path == "/api/edge/anime" {
			return &http.Response{StatusCode: 200, Body: respBody(`{"data":[
				{"id":"9","attributes":{"canonicalTitle":"Naruto","slug":"naruto","startDate":"2002-10-03","averageRating":"85.27","episodeCount":220}},
				{"id":"123","attributes":{"canonicalTitle":"Bleach","slug":"bad slug!","startDate":"2004","averageRating":""}},
				{"id":"4","attributes":{"canonicalTitle":"","slug":"no-title"}}
			]}`), Header: make(http.Header)}, nil
		}
		return &http.Response{StatusCode: 200, Body: respBody(`{"data":[
			{"id":"7","attributes":{"canonicalTitle":"Naruto manga","slug":"naruto-manga","averageRating":"88.8","chapterCount":700}}
		]}`), Header: make(http.Header)}, nil
	}))
	results, err := searchKitsu(context.Background(), c, "naruto")
	if err != nil {
		t.Fatalf("searchKitsu: %v", err)
	}
	if paths["/api/edge/anime"] != 1 || paths["/api/edge/manga"] != 1 {
		t.Fatalf("paths=%v, want both types requested once", paths)
	}
	if len(results) != 3 || len(results) > catalogMaxResults {
		t.Fatalf("results=%+v", results)
	}
	if results[0].url != "https://kitsu.io/anime/naruto" || results[0].score != "8.5" {
		t.Fatalf("anime result=%+v", results[0])
	}
	if results[1].url != "https://kitsu.io/anime/123" || results[1].score != "" {
		t.Fatalf("numeric-id fallback=%+v", results[1])
	}
	if results[2].url != "https://kitsu.io/manga/naruto-manga" || results[2].score != "8.9" {
		t.Fatalf("manga result=%+v", results[2])
	}
}

func TestCatalogResponseCapsAndCanceledContext(t *testing.T) {
	capped := newAnimeTestCatalog(t, roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: respBody(strings.Repeat("x", catalogResponseBytes+1)), Header: make(http.Header)}, nil
	}))
	if _, err := searchKitsu(context.Background(), capped, "x"); err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("oversize response err=%v, want exceeded", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	offline := newAnimeTestCatalog(t, roundTripperFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("no request may be issued after cancellation")
		return nil, nil
	}))
	if _, err := searchAniList(ctx, offline, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("AniList canceled err=%v", err)
	}
	if _, err := searchKitsu(ctx, offline, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Kitsu canceled err=%v", err)
	}
}

func TestAnimeProvidersRejectPrivateDNSAndRedirect(t *testing.T) {
	private := newAnimeTestCatalog(t, roundTripperFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("private DNS must be refused before any request")
		return nil, nil
	}))
	private.lookupIP = fixedLookup("192.168.1.9")
	if _, err := searchAniList(context.Background(), private, "x"); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("private DNS err=%v", err)
	}

	hits := 0
	redirect := newAnimeTestCatalog(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"http://127.0.0.1/steal"}}, Body: http.NoBody, Request: r}, nil
	}))
	_, err := searchAniList(context.Background(), redirect, "x")
	if !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("private redirect err=%v, want ErrPrivateAddress", err)
	}
	if hits != 1 {
		t.Fatalf("redirect hits=%d, want 1 (second hop not issued)", hits)
	}
}

func TestToolResultBudgetTruncation(t *testing.T) {
	c := newTestCatalog(t, []ai.Tool{fakeTool{
		spec: ai.ToolSpec{Name: "big"},
		exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: strings.Repeat("x", 50000)}, nil
		},
	}}, CatalogOptions{ResultBudget: 100})
	state := NewTurnState()
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, state, ai.ToolCall{Name: "big"})
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	if len(res.Content) != 100 {
		t.Fatalf("content len = %d, want 100", len(res.Content))
	}
}

func TestToolResultTruncationMarked(t *testing.T) {
	const budget = 100
	c := newTestCatalog(t, []ai.Tool{fakeTool{
		spec: ai.ToolSpec{Name: "big"},
		exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: strings.Repeat("x", 50000)}, nil
		},
	}}, CatalogOptions{ResultBudget: budget})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{Name: "big"})
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	if !strings.HasSuffix(res.Content, resultTruncMarker) {
		t.Fatalf("truncated result missing marker")
	}
	if n := ai.UTF16Len(res.Content); n > budget {
		t.Fatalf("marked result %d units exceeds budget %d", n, budget)
	}

	// A result that fits is returned untouched, so small structured output
	// (e.g. a memory_save status line) never grows a marker.
	doc := `{"ok":true,"status":"saved"}`
	c2 := newTestCatalog(t, []ai.Tool{fakeTool{
		spec: ai.ToolSpec{Name: "small"},
		exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: doc}, nil
		},
	}}, CatalogOptions{ResultBudget: budget})
	res2, _ := c2.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{Name: "small"})
	if res2.Content != doc {
		t.Fatalf("fitting JSON altered: %q", res2.Content)
	}
}

func TestWebToolPreservesSafeContentOnError(t *testing.T) {
	c := NewCatalog(nil, CatalogOptions{})
	tool := webTool{catalog: c, name: "probe", run: func(context.Context, *Catalog, ai.ToolContext, json.RawMessage) (string, error) {
		return "safe tool message", errors.New("RAW_INTERNAL")
	}}
	res, err := tool.Execute(context.Background(), ai.ToolContext{}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !res.IsError || res.Content != "safe tool message" {
		t.Fatalf("safe content discarded: %+v", res)
	}
	if strings.Contains(res.Content, "RAW_INTERNAL") {
		t.Fatalf("raw error leaked: %q", res.Content)
	}
	// Empty out still surfaces the authored error text the model needs.
	hint := webTool{catalog: c, name: "probe2", run: func(context.Context, *Catalog, ai.ToolContext, json.RawMessage) (string, error) {
		return "", errors.New("API belum di set")
	}}
	res2, _ := hint.Execute(context.Background(), ai.ToolContext{}, json.RawMessage(`{}`))
	if !res2.IsError || !strings.Contains(res2.Content, "API belum di set") {
		t.Fatalf("authored hint lost: %+v", res2)
	}
}

func TestToolCallDiagnosticsSingleRecord(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	c := newTestCatalog(t, []ai.Tool{fakeTool{
		spec: ai.ToolSpec{Name: "diag"},
		exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: "CONTENT_SHOULD_NOT_LEAK"}, nil
		},
	}}, CatalogOptions{Logger: logger})
	state := NewTurnState()
	call := ai.ToolCall{Name: "diag", Arguments: json.RawMessage(`{"q":"secret-arg"}`)}
	if _, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, state, call); err != nil {
		t.Fatalf("first call: %v", err)
	}
	if _, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, state, call); !errors.Is(err, ErrDuplicateToolCall) {
		t.Fatalf("second call: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want one diagnostic record per invocation, got %d: %s", len(lines), buf.String())
	}
	if strings.Contains(buf.String(), "secret-arg") || strings.Contains(buf.String(), "CONTENT_SHOULD_NOT_LEAK") {
		t.Fatalf("diagnostics leaked args/content: %s", buf.String())
	}
	wantStatus := []string{"ok", "duplicate"}
	for i, ln := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("record %d invalid: %v", i, err)
		}
		if m["msg"] != "ai_tool_call" || m["tool"] != "diag" || m["status"] != wantStatus[i] {
			t.Fatalf("record %d fields = %v", i, m)
		}
		if _, ok := m["duration_ms"]; !ok {
			t.Fatalf("record %d missing duration_ms", i)
		}
		if _, ok := m["truncated"]; !ok {
			t.Fatalf("record %d missing truncated", i)
		}
	}
}

func TestShortReplyDetection(t *testing.T) {
	yes := []string{"we", "oi", "p", "ok", "oke", "sip", "ya", "y", "wkwk", "wk", "hm", "anjir", "gatau"}
	for _, s := range yes {
		if !IsShortReply(s) {
			t.Errorf("IsShortReply(%q) = false", s)
		}
	}
	no := []string{"menu", "afk", "halo bang gmna kabar", "cariin gambar kucing", "oke sip mantap gan"}
	for _, s := range no {
		if IsShortReply(s) {
			t.Errorf("IsShortReply(%q) = true, want false", s)
		}
	}
}

func TestUserStatsPrivacyBoundary(t *testing.T) {
	db, err := store.Open(context.Background(), store.Options{AppDataPath: t.TempDir() + "\\app.sqlite"})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if _, err := db.GetOrCreateProfile(ctx, "62811@s.whatsapp.net", "Rhin"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := db.RecordAITurn(ctx, "62811@s.whatsapp.net", 3); err != nil {
		t.Fatalf("record turn: %v", err)
	}

	builtin := newTestCatalog(t, nil, CatalogOptions{DB: db})
	state := NewTurnState()
	res, err := builtin.ExecuteCall(ctx, ai.ToolContext{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net",
	}, state, ai.ToolCall{Name: "get_user_stats", Arguments: json.RawMessage(`{}`)})
	if err != nil || res.IsError {
		t.Fatalf("dm stats: %v %+v", err, res)
	}
	if !strings.Contains(res.Content, "plan") || !strings.Contains(res.Content, "xp") {
		t.Fatalf("dm stats content: %q", res.Content)
	}

	// Group context: no plan/credits leak.
	resG, _ := builtin.ExecuteCall(ctx, ai.ToolContext{
		ChatJID: "group@g.us", SenderJID: "62811@s.whatsapp.net", IsGroup: true,
	}, state, ai.ToolCall{Name: "get_user_stats", Arguments: json.RawMessage(`{}`)})
	if strings.Contains(resG.Content, "plan") || strings.Contains(resG.Content, "xp") {
		t.Fatalf("privacy leak in group: %q", resG.Content)
	}
}

// ── helpers ────────────────────────────────────────────────────────────────

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func respBody(s string) io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }
