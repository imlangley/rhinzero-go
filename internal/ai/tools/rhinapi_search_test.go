package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

type rhinAPIRoundTripFunc func(*http.Request) (*http.Response, error)

func (f rhinAPIRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newRhinAPISearchTestClient(t *testing.T, rt http.RoundTripper) *rhinapi.Client {
	t.Helper()
	c, err := rhinapi.New("http://rhinapi.test:8090", "synthetic-rhinapi-key", &http.Client{Transport: rt})
	if err != nil {
		t.Fatalf("rhinapi test client: %v", err)
	}
	return c
}

func rhinAPISearchHTTPResponse(r *http.Request, status int, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Request:    r,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

const rhinAPISearchOK = `{"data":{"items":[{"title":"RhinAPI Hit","url":"https://rhin.example/page","fields":{"snippet":"rhinapi snippet","source":"synthetic"}}]},"meta":{"request_id":"req-search","provider":"synthetic","attempts":1,"cached":false,"latency_ms":5}}`

func TestRhinAPISearchPrimarySuccessNoGateway(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"title":"Primary Hit","url":"https://primary.example/page","snippet":"primary snippet"}]}`))
	})
	var calls int
	c.opts.RhinAPI = newRhinAPISearchTestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("unexpected gateway call")
	}))
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"general query"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "Primary Hit") {
		t.Fatalf("primary success = %+v, err %v", res, err)
	}
	if calls != 0 {
		t.Fatalf("gateway calls = %d, want 0", calls)
	}
}

func TestRhinAPISearchPrimaryFailureFallsBackOnce(t *testing.T) {
	c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	var calls int
	var method, path, query, rawQuery, auth string
	var hasEngine bool
	c.opts.RhinAPI = newRhinAPISearchTestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		method, path = r.Method, r.URL.Path
		query, rawQuery = r.URL.Query().Get("q"), r.URL.RawQuery
		auth = r.Header.Get("Authorization")
		hasEngine = r.URL.Query().Has("engine")
		return rhinAPISearchHTTPResponse(r, http.StatusOK, rhinAPISearchOK), nil
	}))
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"  Go   Contexts  "}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("fallback result = %+v, err %v", res, err)
	}
	if calls != 1 {
		t.Fatalf("gateway calls = %d, want 1", calls)
	}
	if method != http.MethodGet || path != "/v1/search/web" || query != "Go Contexts" {
		t.Fatalf("gateway request = %s %s q=%q", method, path, query)
	}
	if hasEngine {
		t.Fatalf("gateway unexpectedly sent engine: %q", rawQuery)
	}
	if strings.Contains(rawQuery, "synthetic-rhinapi-key") || auth != "Bearer synthetic-rhinapi-key" {
		t.Fatalf("gateway auth leak/query = auth %q query %q", auth, rawQuery)
	}
	if !strings.Contains(res.Content, "RhinAPI Hit") || !strings.Contains(res.Content, "https://rhin.example/page") ||
		!strings.Contains(res.Content, "rhinapi snippet") {
		t.Fatalf("fallback output = %q", res.Content)
	}
	primaryBodies, _ := gw.snapshot()
	if len(primaryBodies) == 0 {
		t.Fatal("primary search gateway was not attempted")
	}
}

func TestRhinAPISearchPrimaryUnconfiguredFallsBackOnce(t *testing.T) {
	var calls int
	c := NewCatalog(nil, CatalogOptions{RhinAPI: newRhinAPISearchTestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return rhinAPISearchHTTPResponse(r, http.StatusOK, rhinAPISearchOK), nil
	}))})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"general query"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "RhinAPI Hit") {
		t.Fatalf("unconfigured primary fallback = %+v, err %v", res, err)
	}
	if calls != 1 {
		t.Fatalf("gateway calls = %d, want 1", calls)
	}
}

func TestRhinAPISearchExhaustedEmptyFallsBackOnce(t *testing.T) {
	var primaryCalls int
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		primaryCalls++
		_, _ = w.Write([]byte(`{"results":[]}`))
	})
	var calls int
	var gotQuery string
	c.opts.RhinAPI = newRhinAPISearchTestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		gotQuery = r.URL.Query().Get("q")
		return rhinAPISearchHTTPResponse(r, http.StatusOK, rhinAPISearchOK), nil
	}))
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"obscurewidget manual"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "RhinAPI Hit") {
		t.Fatalf("empty exhausted fallback = %+v, err %v", res, err)
	}
	if primaryCalls == 0 {
		t.Fatal("primary was not attempted")
	}
	if calls != 1 || gotQuery != "obscurewidget manual" {
		t.Fatalf("gateway calls=%d q=%q, want one call with original query", calls, gotQuery)
	}
}

func TestRhinAPISearchCustomBackendUntouched(t *testing.T) {
	var calls int
	client := newRhinAPISearchTestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("unexpected gateway call")
	}))
	c := NewCatalog(nil, CatalogOptions{
		SearchBackend: func(context.Context, string) (string, error) { return "custom backend result", nil },
		RhinAPI:       client,
	})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"general query","search_type":"news"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "custom backend result") {
		t.Fatalf("custom backend success = %+v, err %v", res, err)
	}
	c2 := NewCatalog(nil, CatalogOptions{
		SearchBackend: func(context.Context, string) (string, error) { return "", errors.New("backend down") },
		RhinAPI:       client,
	})
	res2, _ := c2.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"general query"}`),
	})
	if !res2.IsError || !strings.Contains(res2.Content, "backend down") {
		t.Fatalf("custom backend failure = %+v", res2)
	}
	if calls != 0 {
		t.Fatalf("gateway calls = %d, want 0 for custom backend seam", calls)
	}
}

func TestRhinAPISearchCanceledNoGateway(t *testing.T) {
	cases := []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		want error
	}{
		{"canceled", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, context.Canceled},
		{"deadline", func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		}, context.DeadlineExceeded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := tc.ctx()
			defer cancel()
			c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"results":[{"title":"Should Not Run","url":"https://primary.example/page"}]}`))
			})
			var calls int
			c.opts.RhinAPI = newRhinAPISearchTestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				return rhinAPISearchHTTPResponse(r, http.StatusOK, rhinAPISearchOK), nil
			}))
			_, err := c.searchDetailed(ctx, searchOpts{Query: "general query", SearchType: "web", MaxResults: 5})
			if !errors.Is(err, tc.want) {
				t.Fatalf("searchDetailed err = %v, want %v", err, tc.want)
			}
			res, _ := c.ExecuteCall(ctx, ai.ToolContext{}, NewTurnState(), ai.ToolCall{
				Name: "web_search", Arguments: json.RawMessage(`{"query":"general query"}`),
			})
			if !res.IsError {
				t.Fatalf("canceled tool result = %+v, want error", res)
			}
			if calls != 0 {
				t.Fatalf("gateway calls = %d, want 0", calls)
			}
			primaryBodies, _ := gw.snapshot()
			if len(primaryBodies) != 0 {
				t.Fatalf("primary calls = %d, want 0 after cancel", len(primaryBodies))
			}
		})
	}
}

func TestRhinAPISearchUnsupportedOptionsNoGateway(t *testing.T) {
	cases := []struct {
		name string
		args string
	}{
		{"news", `{"query":"general query","search_type":"news"}`},
		{"finance", `{"query":"general query","search_type":"finance"}`},
		{"inferred_finance", `{"query":"harga emas hari ini"}`},
		{"inferred_news", `{"query":"berita terbaru gempa"}`},
		{"country", `{"query":"general query","country":"indonesia"}`},
		{"language", `{"query":"general query","language":"en"}`},
		{"include_domains", `{"query":"general query","include_domains":["example.com"]}`},
		{"exclude_domains", `{"query":"general query","exclude_domains":["bad.example"]}`},
		{"time_range", `{"query":"general query","time_range":"week"}`},
		{"start_date", `{"query":"general query","start_date":"2026-11-01"}`},
		{"end_date", `{"query":"general query","end_date":"2026-11-30"}`},
		{"include_answer", `{"query":"general query","include_answer":"basic"}`},
		{"include_raw", `{"query":"general query","include_raw_content":"markdown"}`},
		{"advanced_depth", `{"query":"general query","search_depth":"advanced"}`},
		{"chunks_per_source", `{"query":"general query","search_depth":"advanced","chunks_per_source":2}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, gw := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			})
			var calls int
			c.opts.RhinAPI = newRhinAPISearchTestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				return rhinAPISearchHTTPResponse(r, http.StatusOK, rhinAPISearchOK), nil
			}))
			res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
				Name: "web_search", Arguments: json.RawMessage(tc.args),
			})
			if err != nil {
				t.Fatalf("ExecuteCall err = %v", err)
			}
			if !res.IsError {
				t.Fatalf("unsupported option result = %+v, want primary error", res)
			}
			if calls != 0 {
				t.Fatalf("gateway calls = %d, want 0 for unsupported option", calls)
			}
			primaryBodies, _ := gw.snapshot()
			if len(primaryBodies) == 0 {
				t.Fatal("primary was not attempted before eligibility check")
			}
		})
	}
}

func TestRhinAPISearchMaxResultsTrimAndBasicDepth(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	var calls int
	c.opts.RhinAPI = newRhinAPISearchTestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return rhinAPISearchHTTPResponse(r, http.StatusOK, `{"data":{"items":[
			{"title":"Item One","url":"https://r.example/1","fields":{"snippet":"same snippet"}},
			{"title":"Item Two","url":"https://r.example/2","fields":{"snippet":"same snippet"}},
			{"title":"Item Three","url":"https://r.example/3","fields":{"snippet":"same snippet"}},
			{"title":"Item Four","url":"https://r.example/4","fields":{"snippet":"same snippet"}},
			{"title":"Item Five","url":"https://r.example/5","fields":{"snippet":"same snippet"}}
		]},"meta":{"request_id":"req-search","provider":"synthetic","attempts":1}}`), nil
	}))
	reg := ai.NewArtifactRegistry("chat", "sender", "turn", time.Minute)
	defer reg.Close()
	ctx := ai.WithArtifactRegistry(context.Background(), reg)
	res, err := c.ExecuteCall(ctx, ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"general query","search_depth":"basic","max_results":2}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("basic depth fallback = %+v, err %v", res, err)
	}
	if calls != 1 {
		t.Fatalf("gateway calls = %d, want 1 for basic depth", calls)
	}
	if !strings.Contains(res.Content, "Item One") || !strings.Contains(res.Content, "Item Two") {
		t.Fatalf("trimmed output missing first two items: %q", res.Content)
	}
	for _, hidden := range []string{"Item Three", "Item Four", "Item Five"} {
		if strings.Contains(res.Content, hidden) {
			t.Fatalf("output exceeded max_results with %q: %q", hidden, res.Content)
		}
	}
	urlArtifacts := 0
	for _, info := range reg.Unused("chat", "sender", time.Now()) {
		if info.Kind == ai.ArtifactURL {
			urlArtifacts++
		}
	}
	if urlArtifacts != 2 {
		t.Fatalf("artifact URLs = %d, want 2 after max_results trim", urlArtifacts)
	}
}

func TestRhinAPISearchUnsafeResultURLsFiltered(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	var calls int
	c.opts.RhinAPI = newRhinAPISearchTestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return rhinAPISearchHTTPResponse(r, http.StatusOK, `{"data":{"items":[
			{"title":"Bad JS","url":"javascript:alert(1)","fields":{"snippet":"bad"}},
			{"title":"Bad FTP","url":"ftp://bad.example/x","fields":{"snippet":"bad"}},
			{"title":"Good Result","url":"https://good.example/x","fields":{"snippet":"safe snippet"}}
		]}}`), nil
	}))
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_search", Arguments: json.RawMessage(`{"query":"general query"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("unsafe filter result = %+v, err %v", res, err)
	}
	if calls != 1 || !strings.Contains(res.Content, "Good Result") ||
		strings.Contains(res.Content, "Bad JS") || strings.Contains(res.Content, "Bad FTP") {
		t.Fatalf("unsafe URLs not filtered: %q", res.Content)
	}

	c2, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	var calls2 int
	c2.opts.RhinAPI = newRhinAPISearchTestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls2++
		return rhinAPISearchHTTPResponse(r, http.StatusOK, `{"data":{"items":[
			{"title":"Bad JS","url":"javascript:alert(1)","fields":{"snippet":"bad"}}
		]}}`), nil
	}))
	_, err = c2.searchDetailed(context.Background(), searchOpts{Query: "general query", SearchType: "web", MaxResults: 5})
	if err == nil || !errors.Is(err, errRhinAPISearchEmpty) {
		t.Fatalf("all-unsafe fallback err = %v, want no usable results", err)
	}
	if calls2 != 1 {
		t.Fatalf("all-unsafe gateway calls = %d, want 1", calls2)
	}
}

func TestRhinAPISearchGatewayErrorPreservesBothCauses(t *testing.T) {
	var calls int
	client := newRhinAPISearchTestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return rhinAPISearchHTTPResponse(r, http.StatusServiceUnavailable,
			`{"error":{"code":"upstream_unavailable","retryable":true,"outcome_unknown":false}}`), nil
	}))
	c := NewCatalog(nil, CatalogOptions{RhinAPI: client})
	_, err := c.searchDetailed(context.Background(), searchOpts{Query: "general query", SearchType: "web", MaxResults: 5})
	if err == nil {
		t.Fatal("gateway failure returned nil error")
	}
	if calls != 1 {
		t.Fatalf("gateway calls = %d, want 1", calls)
	}
	if !errors.Is(err, errSearchPermanent) {
		t.Fatalf("primary cause lost: %v", err)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable || apiErr.Code != "upstream_unavailable" {
		t.Fatalf("gateway typed error lost: %v", err)
	}
}
