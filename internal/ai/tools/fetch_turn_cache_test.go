package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func cacheFetchCall(t *testing.T, c *Catalog, state *TurnState, args map[string]any) (ai.ToolResult, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return c.ExecuteCall(context.Background(), ai.ToolContext{}, state, ai.ToolCall{Name: "web_fetch", Arguments: raw})
}

func cacheGatewayHandler(t *testing.T, calls *atomic.Int32) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		urls, multi := body["urls"].([]any)
		if !multi {
			requested, _ := body["url"].(string)
			_, _ = fmt.Fprintf(w, `{"title":"Single","url":%q,"markdown":"body A"}`, requested)
			return
		}
		var pages []string
		for _, u := range urls {
			pages = append(pages, fmt.Sprintf(`{"title":"Page","url":%q,"markdown":"body for %s"}`, u, u))
		}
		_, _ = w.Write([]byte(`{"pages":[` + strings.Join(pages, ",") + `]}`))
	}
}

func TestFetchTurnCacheSameURLDifferentArgs(t *testing.T) {
	var calls atomic.Int32
	c, _ := newFetchCatalog(t, cacheGatewayHandler(t, &calls))
	state := NewTurnState()
	first, err := cacheFetchCall(t, c, state, map[string]any{"url": "https://a.example/a", "format": "text"})
	if err != nil || first.IsError || !strings.Contains(first.Content, "body A") {
		t.Fatalf("first = %+v err %v", first, err)
	}
	second, err := cacheFetchCall(t, c, state, map[string]any{
		"url": "https://a.example/a", "format": "markdown", "query": "different", "max_characters": 200,
	})
	if err != nil || second.IsError {
		t.Fatalf("second = %+v err %v", second, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("gateway calls = %d, want 1 (cache hit)", calls.Load())
	}
	if !strings.Contains(second.Content, "body A") || !strings.Contains(second.Content, "(cached this turn)") {
		t.Fatalf("cached result not marked: %q", second.Content)
	}
}

func TestFetchTurnCacheMixedBatchFetchesOnlyMissing(t *testing.T) {
	var calls atomic.Int32
	var lastURLs []string
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		if urls, ok := body["urls"].([]any); ok {
			for _, u := range urls {
				lastURLs = append(lastURLs, u.(string))
			}
			_, _ = w.Write([]byte(`{"pages":[{"title":"B","url":"https://b.example/b","markdown":"body B"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"title":"A","url":"https://a.example/a","markdown":"body A"}`))
	})
	state := NewTurnState()
	if res, err := cacheFetchCall(t, c, state, map[string]any{"url": "https://a.example/a"}); err != nil || res.IsError {
		t.Fatalf("prime = %+v err %v", res, err)
	}
	lastURLs = nil
	res, err := cacheFetchCall(t, c, state, map[string]any{"urls": []string{"https://a.example/a", "https://b.example/b"}})
	if err != nil || res.IsError {
		t.Fatalf("mixed = %+v err %v", res, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("gateway calls = %d, want 2 (one prime + one missing batch)", calls.Load())
	}
	if len(lastURLs) != 1 || lastURLs[0] != "https://b.example/b" {
		t.Fatalf("refetched URLs = %v, want only B", lastURLs)
	}
	if !strings.Contains(res.Content, "body A") || !strings.Contains(res.Content, "(cached this turn)") || !strings.Contains(res.Content, "body B") {
		t.Fatalf("mixed result = %q", res.Content)
	}
}

func TestFetchTurnCacheDoesNotCacheFailures(t *testing.T) {
	var calls atomic.Int32
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"markdown":"poison"}`))
			return
		}
		_, _ = w.Write([]byte(`{"title":"A","url":"https://a.example/a","markdown":"body A"}`))
	})
	state := NewTurnState()
	if res, _ := cacheFetchCall(t, c, state, map[string]any{"url": "https://a.example/a"}); !res.IsError {
		t.Fatalf("first failure = %+v", res)
	}
	res, err := cacheFetchCall(t, c, state, map[string]any{"url": "https://a.example/a"})
	if err != nil || res.IsError || !strings.Contains(res.Content, "body A") {
		t.Fatalf("retry = %+v err %v", res, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("gateway calls = %d, want 2 (failure not cached)", calls.Load())
	}
	if strings.Contains(res.Content, "(cached this turn)") {
		t.Fatalf("failure was cached: %q", res.Content)
	}
}

func TestFetchTurnCacheSkipsUnattributed(t *testing.T) {
	var calls atomic.Int32
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if calls.Load() == 1 {
			_, _ = w.Write([]byte(`{"pages":[{"title":"No URL","markdown":"anonymous body"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"title":"A","url":"https://a.example/a","markdown":"body A"}`))
	})
	state := NewTurnState()
	first, err := cacheFetchCall(t, c, state, map[string]any{"urls": []string{"https://a.example/a", "https://b.example/b"}})
	if err != nil || first.IsError || !strings.Contains(first.Content, "[url=unattributed]") {
		t.Fatalf("first = %+v err %v", first, err)
	}
	second, err := cacheFetchCall(t, c, state, map[string]any{"url": "https://a.example/a"})
	if err != nil || second.IsError {
		t.Fatalf("second = %+v err %v", second, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("gateway calls = %d, want 2 (unattributed page must not cache A)", calls.Load())
	}
	if strings.Contains(second.Content, "(cached this turn)") {
		t.Fatalf("unattributed page was cached: %q", second.Content)
	}
}

func TestFetchTurnCacheFreshStateRefetches(t *testing.T) {
	var calls atomic.Int32
	c, _ := newFetchCatalog(t, cacheGatewayHandler(t, &calls))
	first := NewTurnState()
	if res, err := cacheFetchCall(t, c, first, map[string]any{"url": "https://a.example/a"}); err != nil || res.IsError {
		t.Fatalf("first = %+v err %v", res, err)
	}
	second := NewTurnState()
	if res, err := cacheFetchCall(t, c, second, map[string]any{"url": "https://a.example/a"}); err != nil || res.IsError {
		t.Fatalf("second = %+v err %v", res, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("gateway calls = %d, want 2 (no cross-turn cache)", calls.Load())
	}
}

func TestFetchTurnCacheNormalizedKeyIsHostOnly(t *testing.T) {
	var calls atomic.Int32
	c, _ := newFetchCatalog(t, cacheGatewayHandler(t, &calls))
	state := NewTurnState()
	urls := []string{
		"https://a.example/Path?token=Foo",
		"https://a.example/path?token=Foo", // path case differs
		"https://a.example/Path?token=foo", // query case differs
		"https://www.a.example/Path?token=Foo",
	}
	for _, u := range urls {
		if res, err := cacheFetchCall(t, c, state, map[string]any{"url": u}); err != nil || res.IsError {
			t.Fatalf("fetch %s = %+v err %v", u, res, err)
		}
	}
	if calls.Load() != int32(len(urls)) {
		t.Fatalf("gateway calls = %d, want %d distinct resources", calls.Load(), len(urls))
	}
	// Scheme/hostname case alone is the same resource.
	if res, err := cacheFetchCall(t, c, state, map[string]any{"url": "HTTPS://A.EXAMPLE/Path?token=Foo"}); err != nil || res.IsError {
		t.Fatalf("host-case fetch = %+v err %v", res, err)
	}
	if calls.Load() != int32(len(urls)) {
		t.Fatalf("gateway calls = %d, host case must hit cache", calls.Load())
	}
}

func TestFetchTurnCacheReadReceiptSurvivesBodyBound(t *testing.T) {
	state := NewTurnState()
	const url = "https://a.example/long"
	state.putFetchPage(fetchPage{URL: url, Title: "Long", Content: strings.Repeat("x", 200)}, 100, 10)
	if _, ok := state.cachedFetch(url); ok {
		t.Fatal("body should not be retained under the tiny aggregate bound")
	}
	if missing := state.MissingFetchURLs([]string{url}); len(missing) != 0 {
		t.Fatalf("read URL became missing after body eviction: %v", missing)
	}
}

func TestFetchTurnCacheBatchReceiptsWhenBodiesDropped(t *testing.T) {
	var calls atomic.Int32
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		long := strings.Repeat("L", 30000)
		_, _ = w.Write([]byte(`{"pages":[
			{"title":"A","url":"https://a.example/a","markdown":"` + long + `"},
			{"title":"B","url":"https://b.example/b","markdown":"` + long + `"}
		]}`))
	})
	state := NewTurnState()
	res, err := cacheFetchCall(t, c, state, map[string]any{"urls": []string{"https://a.example/a", "https://b.example/b"}})
	if err != nil || res.IsError {
		t.Fatalf("batch = %+v err %v", res, err)
	}
	if missing := state.MissingFetchURLs([]string{"https://a.example/a", "https://b.example/b"}); len(missing) != 0 {
		t.Fatalf("read receipts lost after body bounds: %v", missing)
	}
	if calls.Load() != 1 {
		t.Fatalf("gateway calls = %d, want 1", calls.Load())
	}
}

func TestFetchTurnCacheBounds(t *testing.T) {
	state := NewTurnState()
	urls := make([]string, 0, maxFetchCacheEntries+1)
	for i := 0; i <= maxFetchCacheEntries; i++ {
		u := fmt.Sprintf("https://cap.example/%d", i)
		urls = append(urls, u)
		state.putFetchPage(fetchPage{URL: u, Content: "x"}, 100, 1_000_000)
	}
	if got := len(state.fetchCache); got != maxFetchCacheEntries {
		t.Fatalf("body entries = %d, want hard cap %d", got, maxFetchCacheEntries)
	}
	if missing := state.MissingFetchURLs(urls); len(missing) != 0 {
		t.Fatalf("body cap must not fake missing reads: %v", missing)
	}
}

func TestFetchTurnCacheReceiptsOutliveBodyCap(t *testing.T) {
	state := NewTurnState()
	urls := make([]string, 0, 120)
	for i := 0; i < 120; i++ {
		u := fmt.Sprintf("https://receipt.example/%d", i)
		urls = append(urls, u)
		state.MarkFetchRead(u)
	}
	if missing := state.MissingFetchURLs(urls); len(missing) != 0 {
		t.Fatalf("read receipts lost after body cap: %v", missing)
	}
	if len(state.fetchRead) != 120 || len(state.fetchCache) != 0 {
		t.Fatalf("receipts=%d bodies=%d", len(state.fetchRead), len(state.fetchCache))
	}
}

func TestFetchTurnCacheLongSignedURLReceipt(t *testing.T) {
	state := NewTurnState()
	u := "https://signed.example/path?token=" + strings.Repeat("x", 5000)
	state.MarkFetchRead(u)
	if missing := state.MissingFetchURLs([]string{u}); len(missing) != 0 {
		t.Fatal("long signed URL lost its read receipt")
	}
	if _, ok := state.cachedFetch(u); ok {
		t.Fatal("long URL unexpectedly retained a body")
	}
}

func TestFetchTurnCacheCancellation(t *testing.T) {
	var calls atomic.Int32
	c, _ := newFetchCatalog(t, cacheGatewayHandler(t, &calls))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw, _ := json.Marshal(map[string]any{"url": "https://a.example/a"})
	res, err := c.ExecuteCall(ctx, ai.ToolContext{}, NewTurnState(), ai.ToolCall{Name: "web_fetch", Arguments: raw})
	if err == nil && !res.IsError {
		t.Fatalf("cancel result = %+v", res)
	}
	if err != nil && !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("cancel err = %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "context canceled") {
		t.Fatalf("cancel content = %+v", res)
	}
	if calls.Load() != 0 {
		t.Fatalf("gateway called after cancel: %d", calls.Load())
	}
}
