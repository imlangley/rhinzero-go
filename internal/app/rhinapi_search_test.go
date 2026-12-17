package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

const rhinAPISearchRuntimeFixture = `{"data":{"items":[{"title":"RhinAPI Runtime Hit","url":"https://rhin.example/runtime","fields":{"snippet":"runtime fallback snippet","source":"synthetic"}}]},"meta":{"request_id":"req-search","provider":"synthetic","attempts":1,"cached":false,"latency_ms":5}}`

func TestRhinAPISearchRuntimeSharedInjectionFallback(t *testing.T) {
	var mu sync.Mutex
	var primaryCalls int
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		primaryCalls++
		mu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer primary.Close()

	var searchPaths, searchQueries, searchAuths []string
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		searchPaths = append(searchPaths, r.Method+" "+r.URL.Path)
		searchQueries = append(searchQueries, r.URL.RawQuery)
		searchAuths = append(searchAuths, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, rhinAPISearchRuntimeFixture)
	}))
	defer svc.Close()

	env := testEnv(t)
	env.APIBaseURL = primary.URL
	env.APIKey = "rhinai-chat-key"
	env.RhinAPIBaseURL = svc.URL
	env.RhinAPIAPIKey = "rhinapi-runtime-key"

	a, replies := rhinAPINativeApp(t, env)
	if a.pending.cmdDeps.RhinAPI == nil {
		t.Fatal("runtime did not wire RhinAPI client from RHINAPI_BASE_URL")
	}
	nativeSeedUser(t, a, nativeUser)
	p := &scriptedToolProvider{tool: "web_search", args: `{"query":"golang context timeout"}`, reply: "hasil fallback."}
	nativeTurn(t, a, p, "rhinapi-search-fallback-1", ".rhin cari info golang context timeout")

	out := p.toolTexts()
	if len(out) != 1 || !strings.Contains(out[0], "RhinAPI Runtime Hit") ||
		!strings.Contains(out[0], "https://rhin.example/runtime") {
		t.Fatalf("model tool result = %v, want RhinAPI fallback SERP", out)
	}
	if len(p.reqs) == 0 || !offeredTool(p.reqs[0], "web_search") {
		t.Fatal("web_search not offered by the runtime-wired tool catalog")
	}

	mu.Lock()
	gotPaths := append([]string(nil), searchPaths...)
	gotQueries := append([]string(nil), searchQueries...)
	gotAuths := append([]string(nil), searchAuths...)
	gotPrimaryCalls := primaryCalls
	mu.Unlock()
	if gotPrimaryCalls == 0 {
		t.Fatal("primary search gateway was not attempted")
	}
	if len(gotPaths) != 1 {
		t.Fatalf("RhinAPI service calls = %d, want 1", len(gotPaths))
	}
	if gotPaths[0] != "GET /v1/search/web" {
		t.Errorf("RhinAPI request = %q, want GET /v1/search/web", gotPaths[0])
	}
	q, err := url.ParseQuery(gotQueries[0])
	if err != nil || q.Get("q") != "golang context timeout" {
		t.Errorf("RhinAPI query = %q (err %v), want q=golang context timeout", gotQueries[0], err)
	}
	if strings.Contains(gotQueries[0], "rhinapi-runtime-key") || strings.Contains(gotQueries[0], "rhinai-chat-key") {
		t.Errorf("key leaked into query: %q", gotQueries[0])
	}
	if gotAuths[0] != "Bearer rhinapi-runtime-key" {
		t.Errorf("Authorization = %q, want RHINAPI bearer (not RhinAI)", gotAuths[0])
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "hasil fallback") {
		t.Fatalf("replies = %v", replies.texts)
	}
	nativeAssertOneCharge(t, a)
}
