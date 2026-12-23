package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// publicTestLookup keeps URL validation offline: every hostname resolves to a
// public address, while literal private IPs are still rejected by BlockedIP.
func publicTestLookup(context.Context, string) ([]net.IP, error) {
	return []net.IP{net.ParseIP("93.184.216.34")}, nil
}

type fetchGateway struct {
	mu     sync.Mutex
	bodies []map[string]any
	paths  []string
}

func newFetchCatalog(t *testing.T, h http.HandlerFunc) (*Catalog, *fetchGateway) {
	t.Helper()
	gw := &fetchGateway{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		gw.mu.Lock()
		gw.bodies = append(gw.bodies, body)
		gw.paths = append(gw.paths, r.URL.Path)
		gw.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	c := NewCatalog(nil, CatalogOptions{
		APIBaseURL: srv.URL,
		APIKey:     "gate-key",
		HTTPClient: srv.Client(),
	})
	c.lookupIP = publicTestLookup
	return c, gw
}

func (g *fetchGateway) snapshot() ([]map[string]any, []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]map[string]any(nil), g.bodies...), append([]string(nil), g.paths...)
}

func TestWebFetchMultiURLsWireAndAttribution(t *testing.T) {
	c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		// Out-of-order response with its own urls: each page must keep its own
		// url, never the request position.
		_, _ = w.Write([]byte(`{"pages":[
			{"title":"Two","url":"https://b.example/two","markdown":"second body"},
			{"title":"One","url":"https://a.example/one","markdown":"first body"}
		]}`))
	})

	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["https://a.example/one","https://b.example/two","https://a.example/one"],"url":"https://a.example/one","format":"text","extract_depth":"advanced","query":"  one   piece  ","max_characters":1234}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("multi fetch = %+v, err %v", res, err)
	}
	if !strings.Contains(res.Content, "first body") || !strings.Contains(res.Content, "second body") {
		t.Fatalf("multi content missing pages: %q", res.Content)
	}
	if !strings.Contains(res.Content, "[url=https://a.example/one]") || !strings.Contains(res.Content, "[url=https://b.example/two]") {
		t.Fatalf("multi attribution wrong: %q", res.Content)
	}
	if strings.Contains(res.Content, "Not read:") || strings.Contains(res.Content, "requested URLs read") {
		t.Fatalf("out-of-order pages must all count as read: %q", res.Content)
	}
	bodies, paths := gw.snapshot()
	if len(bodies) != 1 || paths[0] != "/web/fetch" {
		t.Fatalf("gateway calls = %v %v", paths, bodies)
	}
	b := bodies[0]
	urls, _ := b["urls"].([]any)
	if len(urls) != 2 || urls[0] != "https://a.example/one" || urls[1] != "https://b.example/two" {
		t.Fatalf("urls body = %#v", b["urls"])
	}
	if _, hasSingle := b["url"]; hasSingle {
		t.Fatalf("multi body must use urls[], not url: %#v", b)
	}
	if b["model"] != "tavily" || b["format"] != "text" || b["extract_depth"] != "advanced" ||
		b["query"] != "one piece" || b["chunks_per_source"] != nil {
		t.Fatalf("multi body = %#v", b)
	}
	if b["max_characters"] != float64(1234) {
		t.Fatalf("max_characters = %#v", b["max_characters"])
	}
}

func TestWebFetchMultiEmptyPagesFallsBackPerURL(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["urls"]; ok {
			_, _ = w.Write([]byte(`{"pages":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"title":"Single","url":"` + body["url"].(string) + `","markdown":"single body"}`))
	})

	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["https://a.example/one","https://b.example/two"]}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("fallback fetch = %+v, err %v", res, err)
	}
	if !strings.Contains(res.Content, "single body") || !strings.Contains(res.Content, "[url=https://a.example/one]") ||
		!strings.Contains(res.Content, "[url=https://b.example/two]") {
		t.Fatalf("fallback content = %q", res.Content)
	}
	bodies, _ := gw.snapshot()
	if calls != 3 || len(bodies) != 3 {
		t.Fatalf("calls = %d bodies = %d, want 1 multi + 2 single", calls, len(bodies))
	}
	for _, b := range bodies[1:] {
		if b["model"] != "tavily" || b["url"] == nil {
			t.Fatalf("single fallback body = %#v", b)
		}
	}
}

func TestWebFetchDataResultsEnvelope(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"results":[{"url":"https://a.example/one","raw_content":"raw page"}]}}`))
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["https://a.example/one","https://b.example/two"]}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "raw page") || !strings.Contains(res.Content, "[url=https://a.example/one]") {
		t.Fatalf("data.results fetch = %+v, err %v", res, err)
	}
}

func TestWebFetchBlocksPrivateAmongValid(t *testing.T) {
	c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"pages":[{"url":"https://a.example/one","markdown":"ok"}]}`))
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["https://a.example/one","http://127.0.0.1/secret","http://[::1]/x"]}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("mixed fetch = %+v, err %v", res, err)
	}
	bodies, _ := gw.snapshot()
	if len(bodies) != 1 {
		t.Fatalf("gateway calls = %d", len(bodies))
	}
	urls, _ := bodies[0]["urls"].([]any)
	if len(urls) != 1 || urls[0] != "https://a.example/one" {
		t.Fatalf("private URLs forwarded: %#v", bodies[0]["urls"])
	}
	if !strings.Contains(res.Content, "2 blocked/unavailable") || strings.Contains(res.Content, "127.0.0.1") || strings.Contains(res.Content, "::1") {
		t.Fatalf("blocked summary leaked or missing: %q", res.Content)
	}
}

func TestWebFetchAllBlockedNoGateway(t *testing.T) {
	c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("gateway must not be called for all-blocked input")
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["http://127.0.0.1/x","http://169.254.169.254/meta"]}`),
	})
	if err == nil && !res.IsError {
		t.Fatalf("all-blocked must fail, got %+v", res)
	}
	if bodies, _ := gw.snapshot(); len(bodies) != 0 {
		t.Fatalf("gateway calls = %d", len(bodies))
	}
}

func TestWebFetchModelConfig(t *testing.T) {
	c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"title":"x","url":"https://a.example/one","markdown":"body"}`))
	})
	c.opts.WebFetchModel = "custom-extract"
	_, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://a.example/one"}`),
	})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	bodies, _ := gw.snapshot()
	if len(bodies) != 1 || bodies[0]["model"] != "custom-extract" || bodies[0]["url"] != "https://a.example/one" {
		t.Fatalf("single body = %#v", bodies)
	}
	if bodies[0]["max_characters"] != float64(0) || bodies[0]["format"] != "markdown" || bodies[0]["extract_depth"] != "basic" {
		t.Fatalf("single defaults = %#v", bodies[0])
	}
}

func TestWebFetchMalformedResponseFails(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"pages":`))
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["https://a.example/one","https://b.example/two"]}`),
	})
	if err == nil && !res.IsError {
		t.Fatalf("malformed JSON must not count as success: %+v", res)
	}
}

func TestWebFetchCancelledContextNoGateway(t *testing.T) {
	c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("gateway must not be reached after cancel")
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := c.ExecuteCall(ctx, ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://a.example/one"}`),
	})
	if err == nil && !res.IsError {
		t.Fatalf("cancel must fail, got %+v", res)
	}
	if bodies, _ := gw.snapshot(); len(bodies) != 0 {
		t.Fatalf("gateway calls = %d", len(bodies))
	}
}

func TestWebFetchMaxURLsDefaultBound(t *testing.T) {
	c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, multi := body["urls"]; multi {
			_, _ = w.Write([]byte(`{"pages":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"title":"Single","url":"https://a.example/1","markdown":"body"}`))
	})
	args := map[string]any{"urls": []string{
		"https://a.example/1", "https://a.example/2", "https://a.example/3",
		"https://a.example/4", "https://a.example/5", "https://a.example/6",
		"https://a.example/7", "https://a.example/8", "https://a.example/9",
	}}
	raw, _ := json.Marshal(args)
	_, _ = c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{Name: "web_fetch", Arguments: raw})
	bodies, _ := gw.snapshot()
	if len(bodies) == 0 {
		t.Fatal("gateway not called")
	}
	urls, _ := bodies[0]["urls"].([]any)
	if len(urls) != 5 {
		t.Fatalf("default max urls = %d, want 5", len(urls))
	}
}

// TestWebFetchDirectHTMLFallback proves a gateway response without readable
// content falls back to one bounded, pinned SafeFetch (trusted offline
// RoundTripper on a literal public IP), attributed to the URL.
func TestWebFetchDirectHTMLFallback(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	gatewayRT := c.opts.HTTPClient.Transport
	c.opts.HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "127.0.0.1" {
			return gatewayRT.RoundTrip(r)
		}
		if r.URL.Hostname() != "93.184.216.34" {
			t.Errorf("direct fetch must target the validated IP, got %q", r.URL.Hostname())
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`<html><head><title>T</title></head><body><p>direct html body</p></body></html>`)),
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})}
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"http://93.184.216.34/page"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "direct html body") || !strings.Contains(res.Content, "[url=http://93.184.216.34/page]") {
		t.Fatalf("fallback result = %+v, err %v", res, err)
	}
}

// TestWebFetchSparseResponseNoBorrowedURL proves a sparse page list without
// its own url does not get attributed to a different requested URL by position.
func TestWebFetchSparseResponseNoBorrowedURL(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"pages":[{"title":"Solo","markdown":"only page"}]}`))
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["https://a.example/one","https://b.example/two"]}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "only page") {
		t.Fatalf("sparse fetch = %+v, err %v", res, err)
	}
	if strings.Contains(res.Content, "[url=https://a.example") || strings.Contains(res.Content, "[url=https://b.example") {
		t.Fatalf("sparse page borrowed an unrelated URL: %q", res.Content)
	}
	if !strings.Contains(res.Content, "[url=unattributed]") ||
		!strings.Contains(res.Content, "0 of 2 requested URLs read") ||
		!strings.Contains(res.Content, "Not read: https://a.example/one") ||
		!strings.Contains(res.Content, "Not read: https://b.example/two") {
		t.Fatalf("sparse status not explicit: %q", res.Content)
	}
}

func TestWebFetchNon2xxRejected(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"title":"x","url":"https://a.example/one","markdown":"POISON BODY"}`))
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://a.example/one"}`),
	})
	if err != nil || !res.IsError {
		t.Fatalf("non-2xx must fail: %+v, err %v", res, err)
	}
	if strings.Contains(res.Content, "POISON BODY") {
		t.Fatalf("non-2xx body used as evidence: %q", res.Content)
	}
}

func TestWebFetchPostPreservesCancelCause(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := c.webFetchPost(ctx, map[string]any{"url": "https://a.example/one"}, time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("webFetchPost cause = %v, want context.Canceled", err)
	}
}

func TestWebFetchDirectFallbackPreservesCancelCause(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.fetchDirectHTMLPage(ctx, "https://a.example/one")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("direct fallback cause = %v, want context.Canceled", err)
	}
}

func TestWebFetchLastFallbackCancelBeatsEarlierSuccess(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var singles int32
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, multi := body["urls"]; multi {
			_, _ = w.Write([]byte(`{"pages":[]}`))
			return
		}
		if atomic.AddInt32(&singles, 1) == 1 {
			_, _ = w.Write([]byte(`{"title":"First","url":"https://a.example/one","markdown":"first"}`))
			return
		}
		cancel() // cancel during the LAST fallback request
		_, _ = w.Write([]byte(`{"title":"Second","url":"https://b.example/two","markdown":"second"}`))
	})
	res, err := c.ExecuteCall(ctx, ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["https://a.example/one","https://b.example/two"]}`),
	})
	if err == nil && !res.IsError {
		t.Fatalf("cancel must not return earlier success: %+v", res)
	}
	if !strings.Contains(res.Content, "context canceled") {
		t.Fatalf("cancel cause lost: %q", res.Content)
	}
}

func TestWebFetchMissingPageExplicit(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"pages":[{"title":"B","url":"https://b.example/two","markdown":"b body"}]}`))
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["https://a.example/one","https://b.example/two"]}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "b body") {
		t.Fatalf("partial fetch = %+v, err %v", res, err)
	}
	if !strings.Contains(res.Content, "1 of 2 requested URLs read") ||
		!strings.Contains(res.Content, "Not read: https://a.example/one") {
		t.Fatalf("missing source not explicit: %q", res.Content)
	}
}

func TestWebFetchResultBudgetKeepsSourcesAndMarker(t *testing.T) {
	big := strings.Repeat("x", 12000)
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"pages":[
			{"title":"1","url":"https://a.example/1","markdown":"` + big + `"},
			{"title":"2","url":"https://a.example/2","markdown":"` + big + `"},
			{"title":"3","url":"https://a.example/3","markdown":"` + big + `"}
		]}`))
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["https://a.example/1","https://a.example/2","https://a.example/3"]}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("budget fetch = %+v, err %v", res, err)
	}
	if ai.UTF16Len(res.Content) > 2*webFetchDefaultContext {
		t.Fatalf("result %d exceeds fetch batch budget %d", ai.UTF16Len(res.Content), 2*webFetchDefaultContext)
	}
	for _, u := range []string{"https://a.example/1", "https://a.example/2", "https://a.example/3"} {
		if strings.Count(res.Content, "[url="+u+"]") != 1 {
			t.Fatalf("source %s lost or duplicated: %q", u, res.Content)
		}
	}
	if !strings.Contains(res.Content, "[content truncated]") {
		t.Fatalf("truncation marker missing after final budget: %q", res.Content[:200])
	}
}

func TestWebFetchUsesDedicatedContextBudget(t *testing.T) {
	const budget = 16000
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"title":"long","url":"https://a.example/one","markdown":"` + strings.Repeat("x", 20000) + `"}`))
	})
	c.opts.ResultBudget = DefaultResultBudget
	c.opts.WebFetchContextBudget = budget
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://a.example/one"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("fetch = %+v, err %v", res, err)
	}
	if got := ai.UTF16Len(res.Content); got > budget || got <= DefaultResultBudget {
		t.Fatalf("fetch result units=%d, want >%d and <=%d", got, DefaultResultBudget, budget)
	}

	other := NewCatalog([]ai.Tool{fakeTool{
		spec: ai.ToolSpec{Name: "other"},
		exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: strings.Repeat("x", 20000)}, nil
		},
	}}, CatalogOptions{ResultBudget: DefaultResultBudget, WebFetchContextBudget: budget})
	result, err := other.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{Name: "other"})
	if err != nil || ai.UTF16Len(result.Content) > DefaultResultBudget {
		t.Fatalf("non-fetch result units=%d err=%v, want <=%d", ai.UTF16Len(result.Content), err, DefaultResultBudget)
	}
}

func TestWebFetchNumericOverflowNoWrap(t *testing.T) {
	c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"title":"x","url":"https://a.example/one","markdown":"body"}`))
	})
	_, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://a.example/one","chunks_per_source":1e100,"max_characters":1e100}`),
	})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	bodies, _ := gw.snapshot()
	if len(bodies) != 1 {
		t.Fatalf("gateway calls = %d", len(bodies))
	}
	if bodies[0]["chunks_per_source"] != float64(5) {
		t.Fatalf("chunks = %#v, want 5", bodies[0]["chunks_per_source"])
	}
	if bodies[0]["max_characters"] != float64(1<<30) {
		t.Fatalf("max_characters = %#v, want cap", bodies[0]["max_characters"])
	}
}

func TestWebFetchSchemaReflectsConfiguredMax(t *testing.T) {
	custom := NewCatalog(nil, CatalogOptions{FetchURLsMax: 8})
	spec, ok := custom.Get("web_fetch")
	if !ok {
		t.Fatal("web_fetch missing")
	}
	text := string(spec.Spec().Parameters) + " " + spec.Spec().Description
	if !strings.Contains(text, "max 8") {
		t.Fatalf("configured max not reflected: %s", text)
	}
	def := NewCatalog(nil, CatalogOptions{})
	if s, _ := def.Get("web_fetch"); !strings.Contains(string(s.Spec().Parameters), "max 5") {
		t.Fatalf("default max not reflected: %s", s.Spec().Parameters)
	}
}

// Equal-length responses without page URLs must not be positionally credited:
// only an actual URL match proves a requested source was read.
func TestWebFetchEqualLengthNoURLStillUnattributed(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"pages":[{"title":"P1","markdown":"one"},{"title":"P2","markdown":"two"}]}`))
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["https://a.example/one","https://b.example/two"]}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("fetch = %+v, err %v", res, err)
	}
	if strings.Count(res.Content, "[url=unattributed]") != 2 || !strings.Contains(res.Content, "0 of 2 requested URLs read") {
		t.Fatalf("positional attribution fabricated provenance: %q", res.Content)
	}
}

func TestWebFetchBudgetTinyMultiBounded(t *testing.T) {
	for _, budget := range []int{1, 16, 40, 64, 128} {
		c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"pages":[
				{"title":"1","url":"https://a.example/1","markdown":"` + strings.Repeat("x", 5000) + `"},
				{"title":"2","url":"https://a.example/2","markdown":"` + strings.Repeat("y", 5000) + `"}
			]}`))
		})
		c.opts.ResultBudget = budget
		res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
			Name:      "web_fetch",
			Arguments: json.RawMessage(`{"urls":["https://a.example/1","https://a.example/2"]}`),
		})
		if err != nil {
			t.Fatalf("budget %d: %v", budget, err)
		}
		// A multi-URL fetch may use twice the per-page context budget (V1
		// WEB_FETCH_CONTEXT_CHAR_BUDGET * 2 for a batch).
		if len(res.Content) > 2*budget {
			t.Fatalf("budget %d: result %d bytes overruns the batch cap", budget, len(res.Content))
		}
		if !utf8.ValidString(res.Content) {
			t.Fatalf("budget %d: invalid UTF-8", budget)
		}
		if budget >= 40 && !strings.Contains(strings.ToLower(res.Content), "truncat") {
			t.Fatalf("budget %d: no visible truncation status: %q", budget, res.Content)
		}
	}
}

func TestWebFetchSingleHonorsResultBudget(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"title":"x","url":"https://a.example/one","markdown":"` + strings.Repeat("x", 5000) + `"}`))
	})
	c.opts.ResultBudget = 64
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://a.example/one"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("single = %+v, err %v", res, err)
	}
	if len(res.Content) > 64 {
		t.Fatalf("single result %d overruns budget 64", len(res.Content))
	}
	if !strings.Contains(strings.ToLower(res.Content), "truncated") {
		t.Fatalf("single truncation marker lost: %q", res.Content)
	}
}

func TestWebFetchLongStatusBounded(t *testing.T) {
	longA := "https://a.example/" + strings.Repeat("a", 400)
	longB := "https://b.example/" + strings.Repeat("b", 400)
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"pages":[{"title":"B","url":"` + longB + `","markdown":"b body"}]}`))
	})
	c.opts.ResultBudget = 200
	args, _ := json.Marshal(map[string]any{"urls": []string{longA, longB}})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{Name: "web_fetch", Arguments: args})
	if err != nil {
		t.Fatalf("long status: %v", err)
	}
	if len(res.Content) > 400 || !utf8.ValidString(res.Content) {
		t.Fatalf("budget 200: len=%d valid=%v", len(res.Content), utf8.ValidString(res.Content))
	}
	if !strings.Contains(strings.ToLower(res.Content), "truncated") {
		t.Fatalf("truncation/status marker lost under long summary: %q", res.Content)
	}
}

func TestWebFetchLookupCancelCause(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {})
	ctx, cancel := context.WithCancel(context.Background())
	c.lookupIP = func(lctx context.Context, host string) ([]net.IP, error) {
		cancel()
		<-lctx.Done()
		return nil, lctx.Err()
	}
	_, err := runWebFetch(ctx, c, ai.ToolContext{}, json.RawMessage(`{"url":"https://a.example/one"}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup cause = %v, want context.Canceled", err)
	}
}

func TestWebFetchSingleCancelAfterBodyWins(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		cancel()
		_, _ = w.Write([]byte(`{"title":"x","url":"https://a.example/one","markdown":"body"}`))
	})
	_, err := runWebFetch(ctx, c, ai.ToolContext{}, json.RawMessage(`{"url":"https://a.example/one"}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel during body cause = %v, want context.Canceled", err)
	}
}

func TestNormalizeWebFetchURLNFKD(t *testing.T) {
	cases := map[string]string{
		"https://example.com/caf\u00e9":                                        "https://example.com/cafe",
		"https://example.com/\uff56\uff4f\uff4c\uff55\uff4d\uff45\uff12\uff13": "https://example.com/volume23",
		"https://example.com/a\u2011b":                                         "https://example.com/a-b",
		"https://example.com/\u041f\u0440\u0438":                               "",
	}
	for in, want := range cases {
		if got := normalizeWebFetchURL(in); got != want {
			t.Errorf("normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

// web_crawl was never a real provider capability for this project: it must not
// be offered, and calling it stays an unknown-tool error.
func TestWebCrawlNotOffered(t *testing.T) {
	c := NewCatalog(nil, CatalogOptions{})
	if _, ok := c.Get("web_crawl"); ok {
		t.Fatal("web_crawl must not be in the catalog")
	}
	_, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(),
		ai.ToolCall{Name: "web_crawl", Arguments: json.RawMessage(`{"url":"https://a.example/"}`)})
	if !errors.Is(err, ErrUnknownTool) {
		t.Fatalf("web_crawl error = %v, want ErrUnknownTool", err)
	}
	for _, name := range []string{"web_fetch", "web_search", "time_current_time", "get_time_wib"} {
		if _, ok := c.Get(name); !ok {
			t.Errorf("%s missing from catalog", name)
		}
	}
}

// installDirectFetch routes gateway (127.0.0.1) requests to the real httptest
// transport and serves direct SafeFetch GETs offline: a host in pages returns a
// readable HTML 200, any other host returns 404 (stays unread). It returns a
// counter of direct (non-gateway) attempts so a test can prove a fallback did or
// did not happen.
func installDirectFetch(t *testing.T, c *Catalog, pages map[string]string) *int32 {
	t.Helper()
	gatewayRT := c.opts.HTTPClient.Transport
	var direct int32
	c.opts.HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "127.0.0.1" {
			return gatewayRT.RoundTrip(r)
		}
		atomic.AddInt32(&direct, 1)
		body, ok := pages[r.URL.Hostname()]
		if !ok {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     http.Header{"Content-Type": []string{"text/html"}},
			Request:    r,
		}, nil
	})}
	return &direct
}

// TestWebFetchRecoversGateway5xxViaDirect proves a concrete upstream 5xx is
// recovered by one bounded direct SafeFetch, attributed to the requested URL.
func TestWebFetchRecoversGateway5xxViaDirect(t *testing.T) {
	c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	calls := installDirectFetch(t, c, map[string]string{
		"a.example": `<html><head><title>Recovered</title></head><body><p>recovered direct article body</p></body></html>`,
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://a.example/one"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("5xx recovery = %+v, err %v", res, err)
	}
	if !strings.Contains(res.Content, "recovered direct article body") || !strings.Contains(res.Content, "[url=https://a.example/one]") {
		t.Fatalf("recovery content = %q", res.Content)
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Fatalf("direct attempts = %d, want 1", n)
	}
	if bodies, _ := gw.snapshot(); len(bodies) != 1 {
		t.Fatalf("gateway calls = %d, want 1", len(bodies))
	}
}

// TestWebFetchRecoversGatewayTransportFailureViaDirect proves a transport
// failure (no HTTP response) is recovered the same way.
func TestWebFetchRecoversGatewayTransportFailureViaDirect(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("gateway handler must not be reached when the transport fails")
	})
	var direct int32
	c.opts.HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "127.0.0.1" {
			return nil, errors.New("gateway unreachable")
		}
		atomic.AddInt32(&direct, 1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`<html><body><article><p>transport recovered article body</p></article></body></html>`)),
			Header:     http.Header{"Content-Type": []string{"text/html"}},
			Request:    r,
		}, nil
	})}
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://a.example/one"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("transport recovery = %+v, err %v", res, err)
	}
	if !strings.Contains(res.Content, "transport recovered article body") || !strings.Contains(res.Content, "[url=https://a.example/one]") {
		t.Fatalf("transport recovery content = %q", res.Content)
	}
	if n := atomic.LoadInt32(&direct); n != 1 {
		t.Fatalf("direct attempts = %d, want 1", n)
	}
}

// TestWebFetchNoFallbackOnGatewayAuthOrRateLimit proves 401/403/429 are never
// bypassed with a direct fetch: only concrete upstream faults are recovered.
func TestWebFetchNoFallbackOnGatewayAuthOrRateLimit(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
			})
			calls := installDirectFetch(t, c, map[string]string{
				"a.example": `<html><body><p>must not be reached</p></body></html>`,
			})
			res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
				Name:      "web_fetch",
				Arguments: json.RawMessage(`{"url":"https://a.example/one"}`),
			})
			if err != nil || !res.IsError {
				t.Fatalf("status %d must fail, got %+v err %v", status, res, err)
			}
			if n := atomic.LoadInt32(calls); n != 0 {
				t.Fatalf("status %d triggered %d direct attempt(s)", status, n)
			}
		})
	}
}

// TestWebFetchGatewayFailureCancelNoFallback proves a caller cancel during a
// gateway failure wins and never becomes a direct fallback.
func TestWebFetchGatewayFailureCancelNoFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		cancel()
		w.WriteHeader(http.StatusInternalServerError)
	})
	gatewayRT := c.opts.HTTPClient.Transport
	var direct int32
	c.opts.HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "127.0.0.1" {
			return gatewayRT.RoundTrip(r)
		}
		atomic.AddInt32(&direct, 1)
		return nil, errors.New("direct must not run after cancel")
	})}
	res, err := c.ExecuteCall(ctx, ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://a.example/one"}`),
	})
	if err == nil && !res.IsError {
		t.Fatalf("cancel during gateway failure must fail: %+v", res)
	}
	if n := atomic.LoadInt32(&direct); n != 0 {
		t.Fatalf("canceled request triggered %d direct attempt(s)", n)
	}
}

// TestWebFetchDirectFallbackBlocksPrivateRedirect proves the direct fallback
// still revalidates each redirect hop and never dials a private target.
func TestWebFetchDirectFallbackBlocksPrivateRedirect(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	gatewayRT := c.opts.HTTPClient.Transport
	var privateHits int32
	c.opts.HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		host := r.URL.Hostname()
		if host == "127.0.0.1" {
			return gatewayRT.RoundTrip(r)
		}
		if host == "10.0.0.5" {
			atomic.AddInt32(&privateHits, 1)
			return nil, errors.New("private redirect must be blocked before dial")
		}
		return &http.Response{
			StatusCode: http.StatusFound,
			Body:       io.NopCloser(strings.NewReader("")),
			Header:     http.Header{"Location": []string{"http://10.0.0.5/secret"}},
			Request:    r,
		}, nil
	})}
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"https://a.example/one"}`),
	})
	if err == nil && !res.IsError {
		t.Fatalf("private redirect must fail: %+v", res)
	}
	if n := atomic.LoadInt32(&privateHits); n != 0 {
		t.Fatalf("private redirect target was dialed %d time(s)", n)
	}
	if strings.Contains(res.Content, "secret") {
		t.Fatalf("private body leaked: %q", res.Content)
	}
}

// TestWebFetchMultiGateway5xxPartialTruthful proves a failed batch is recovered
// per URL: readable pages are returned, the failed URL stays explicitly unread,
// and the status count reflects exactly what was read.
func TestWebFetchMultiGateway5xxPartialTruthful(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	calls := installDirectFetch(t, c, map[string]string{
		"a.example": `<html><body><article><p>alpha readable paragraph content here</p></article></body></html>`,
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["https://a.example/one","https://b.example/two"]}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("multi recovery = %+v, err %v", res, err)
	}
	if !strings.Contains(res.Content, "alpha readable paragraph content here") || !strings.Contains(res.Content, "[url=https://a.example/one]") {
		t.Fatalf("partial content = %q", res.Content)
	}
	if !strings.Contains(res.Content, "1 of 2 requested URLs read") || !strings.Contains(res.Content, "Not read: https://b.example/two") {
		t.Fatalf("partial status not truthful: %q", res.Content)
	}
	if n := atomic.LoadInt32(calls); n != 2 {
		t.Fatalf("direct attempts = %d, want 2 (one per URL)", n)
	}
}

// TestWebFetchMultiGateway5xxAllFailKeepsCause proves a fully failed recovery
// returns the real gateway cause, not a generic "no readable content" success.
func TestWebFetchMultiGateway5xxAllFailKeepsCause(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	installDirectFetch(t, c, nil) // every direct host 404s
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"urls":["https://a.example/one","https://b.example/two"]}`),
	})
	if err != nil || !res.IsError {
		t.Fatalf("all-failed recovery must fail: %+v err %v", res, err)
	}
	if !strings.Contains(res.Content, "502") {
		t.Fatalf("gateway cause not preserved: %q", res.Content)
	}
}
