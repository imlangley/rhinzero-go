package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

const rhinAPILyricsFixture = `{"data":{"title":"Lagu","artist":"Artis","text":"la la","source_url":"https://example.invalid/song","fields":{"album_name":"Album X","first_release_date":"2020-01-02","track_length":125}},"meta":{"request_id":"req-lyrics","provider":"synthetic","attempts":1,"cached":false,"latency_ms":5}}`

func rhinAPINativeApp(t *testing.T, env config.Env) (*App, *captureReply) {
	t.Helper()
	cfgPath := filepath.Join(env.AuthDir, "config.json")
	fc := &config.FileConfig{BotName: "E2E Bot", Cfg: config.RuntimeCfg{Public: true}}
	if err := config.SaveFileAtomic(cfgPath, fc); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	a := New(Options{
		Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0",
		ConfigPath: cfgPath, TempRoot: filepath.Join(env.AuthDir, "tmp"),
	})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	deps.AI.Prompt.Cache = cache
	replies := &captureReply{}
	a.Dispatcher.Reply = replies
	return a, replies
}

func TestRhinAPILyricsRuntimeClientUsesRhinAPIEnv(t *testing.T) {
	var mu sync.Mutex
	var paths, queries, auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		queries = append(queries, r.URL.RawQuery)
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, rhinAPILyricsFixture)
	}))
	defer srv.Close()

	env := testEnv(t)
	env.RhinAPIBaseURL = srv.URL
	env.RhinAPIAPIKey = "rhinapi-runtime-key"
	env.APIBaseURL = "http://rhinai.invalid:9999"
	env.APIKey = "rhinai-chat-key"
	env.XTermAPIKey = "xterm-must-not-be-used"
	env.XTermAPIURL = "http://xterm.invalid"

	a, replies := rhinAPINativeApp(t, env)
	deps := a.pending.cmdDeps
	if deps.RhinAPI == nil {
		t.Fatal("runtime did not wire RhinAPI client from RHINAPI_BASE_URL")
	}
	if _, ok := deps.AI.Tools.Get("search_lyrics"); !ok {
		t.Fatal("search_lyrics not registered with configured RhinAPI")
	}
	nativeSeedUser(t, a, nativeUser)
	if got := a.HandleInboundMessage(context.Background(), dmEvent("rhinapi-manual-lyrics-1", nativeUser, nativeUser, ".lyrics Lagu Artis")); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v", got)
	}

	mu.Lock()
	gotPaths := append([]string(nil), paths...)
	gotQueries := append([]string(nil), queries...)
	gotAuths := append([]string(nil), auths...)
	mu.Unlock()
	if len(gotPaths) != 1 {
		t.Fatalf("service calls = %d, want 1", len(gotPaths))
	}
	if gotPaths[0] != "/v1/search/lyrics" {
		t.Errorf("path = %q, want /v1/search/lyrics", gotPaths[0])
	}
	q, err := url.ParseQuery(gotQueries[0])
	if err != nil || q.Get("q") != "Lagu Artis" {
		t.Errorf("query = %q (err %v), want q=Lagu Artis", gotQueries[0], err)
	}
	if strings.Contains(gotQueries[0], "rhinapi-runtime-key") || strings.Contains(gotQueries[0], "rhinai-chat-key") {
		t.Errorf("key leaked into query: %q", gotQueries[0])
	}
	if gotAuths[0] != "Bearer rhinapi-runtime-key" {
		t.Errorf("Authorization = %q, want RHINAPI bearer (not RhinAI)", gotAuths[0])
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "la la") || !strings.Contains(replies.texts[0], "Album X") {
		t.Fatalf("manual lyrics replies = %v", replies.texts)
	}
}

func TestRhinAPILyricsNativeAINativeCallback(t *testing.T) {
	env := testEnv(t)
	env.RhinAPIBaseURL = "http://rhinapi.test:8090"
	env.RhinAPIAPIKey = "rhinapi-runtime-key"
	env.APIBaseURL = "http://rhinai.invalid:9999"
	env.APIKey = "rhinai-chat-key"

	a, replies := rhinAPINativeApp(t, env)
	deps := a.pending.cmdDeps
	if deps.RhinAPI == nil {
		t.Fatal("runtime did not wire RhinAPI client from RHINAPI_BASE_URL")
	}
	if _, ok := deps.AI.Tools.Get("search_lyrics"); !ok {
		t.Fatal("search_lyrics not registered with configured RhinAPI")
	}
	var reqs []*http.Request
	fake := &http.Client{Transport: sourceURLRoundTrip(func(r *http.Request) (*http.Response, error) {
		reqs = append(reqs, r)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Request:    r,
			Body:       io.NopCloser(strings.NewReader(rhinAPILyricsFixture)),
		}, nil
	})}
	c, err := rhinapi.New("http://rhinapi.test:8090", "rhinapi-runtime-key", fake)
	if err != nil {
		t.Fatalf("rhinapi.New: %v", err)
	}
	a.pending.cmdDeps.RhinAPI = c

	nativeSeedUser(t, a, nativeUser)
	p := &scriptedToolProvider{tool: "search_lyrics", args: `{"title":"Lagu Artis"}`, reply: "ini liriknya."}
	nativeTurn(t, a, p, "rhinapi-native-lyrics-1", ".rhin carikan lirik Lagu Artis")

	if len(p.reqs) == 0 || !offeredTool(p.reqs[0], "search_lyrics") {
		t.Fatal("search_lyrics not offered by the runtime-wired tool catalog")
	}
	out := p.toolTexts()
	if len(out) != 1 || !strings.Contains(out[0], "Judul: Lagu") ||
		!strings.Contains(out[0], "Penyanyi: Artis") || !strings.Contains(out[0], "la la") {
		t.Fatalf("model tool result = %v, want canonical lyrics text", out)
	}
	if len(reqs) != 1 {
		t.Fatalf("service calls = %d, want 1", len(reqs))
	}
	r := reqs[0]
	if r.Method != http.MethodGet || r.URL.Path != "/v1/search/lyrics" {
		t.Errorf("request = %s %s", r.Method, r.URL.Path)
	}
	if got := r.URL.Query().Get("q"); got != "Lagu Artis" {
		t.Errorf("q = %q, want Lagu Artis", got)
	}
	if strings.Contains(r.URL.RawQuery, "rhinapi-runtime-key") || r.URL.Query().Has("key") {
		t.Errorf("key leaked into query: %q", r.URL.RawQuery)
	}
	if got := r.Header.Get("Authorization"); got != "Bearer rhinapi-runtime-key" {
		t.Errorf("Authorization = %q, want RHINAPI bearer (not RhinAI)", got)
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "ini liriknya") {
		t.Fatalf("replies = %v", replies.texts)
	}
	nativeAssertOneCharge(t, a)
}

func TestRhinAPILyricsNativeAIUnconfiguredNotOffered(t *testing.T) {
	env := testEnv(t)
	env.APIBaseURL = "http://rhinai.invalid:9999"
	env.APIKey = "rhinai-chat-key"
	env.XTermAPIKey = "xterm-key"
	env.XTermAPIURL = "http://xterm.invalid"

	a, replies := rhinAPINativeApp(t, env)
	deps := a.pending.cmdDeps
	if deps.RhinAPI != nil {
		t.Fatal("runtime wired RhinAPI without RHINAPI_BASE_URL")
	}
	if _, ok := deps.AI.Tools.Get("search_lyrics"); ok {
		t.Fatal("search_lyrics offered without configured RhinAPI")
	}
	nativeSeedUser(t, a, nativeUser)
	p := &scriptedToolProvider{tool: "search_lyrics", args: `{"title":"Lagu"}`, reply: "maaf, tool lirik tidak tersedia."}
	nativeTurn(t, a, p, "rhinapi-native-lyrics-off", ".rhin carikan lirik Lagu")

	if len(p.reqs) == 0 || offeredTool(p.reqs[0], "search_lyrics") {
		t.Fatal("search_lyrics offered without a configured RhinAPI backend")
	}
	out := p.toolTexts()
	if len(out) != 1 || !strings.Contains(out[0], "unknown tool") || strings.Contains(out[0], "la la") {
		t.Fatalf("unavailable tool result = %v, want honest refusal", out)
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "tidak tersedia") {
		t.Fatalf("replies = %v", replies.texts)
	}
	nativeAssertOneCharge(t, a)
}

func TestRhinAPILyricsInvalidBaseFailsBootSafely(t *testing.T) {
	env := testEnv(t)
	env.RhinAPIBaseURL = "http://user:base-secret@127.0.0.1:8090/?token=query-secret"
	env.RhinAPIAPIKey = "rhinapi-key-secret"
	cfgPath := filepath.Join(env.AuthDir, "config.json")
	if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{}); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	a := New(Options{
		Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0",
		ConfigPath: cfgPath, TempRoot: filepath.Join(env.AuthDir, "tmp"),
	})
	err := a.Boot(context.Background())
	if err == nil {
		t.Fatal("Boot accepted invalid RHINAPI_BASE_URL")
	}
	for _, secret := range []string{"base-secret", "query-secret", "rhinapi-key-secret", "127.0.0.1:8090"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("Boot error leaks %q: %v", secret, err)
		}
	}
}
