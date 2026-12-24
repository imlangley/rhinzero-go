package search

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// ── remote page-window proofs (v1 lookahead would skip one item per page) ──

// orderedIDs is the known stable remote order used by the window proofs.
func orderedIDs(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out
}

// window returns ids[start:start+limit] (bounded) like a paged API would.
func window(ids []int, start, limit int) []int {
	if start >= len(ids) {
		return nil
	}
	end := start + limit
	if end > len(ids) {
		end = len(ids)
	}
	return ids[start:end]
}

// TestSafebooruPageStrideKeepsEveryItem proves canonical page 2 requests the
// next `limit` items with the same limit as page 1 (no amount+1 lookahead).
func TestSafebooruPageStrideKeepsEveryItem(t *testing.T) {
	ids := orderedIDs(12)
	var requests []url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		requests = append(requests, q)
		page, _ := strconv.Atoi(q.Get("page"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		var items []map[string]any
		for _, id := range window(ids, (page-1)*limit, limit) {
			imageURL := fmt.Sprintf("https://safebooru.org/img/%d.jpg", id)
			items = append(items, map[string]any{
				"id": strconv.Itoa(id), "title": "miku",
				"url":    fmt.Sprintf("https://safebooru.org/index.php?page=post&s=view&id=%d", id),
				"fields": map[string]any{"image_url": imageURL, "rating": 0},
			})
		}
		body, err := json.Marshal(map[string]any{
			"data": map[string]any{"items": items}, "meta": map[string]any{"provider": "safebooru"},
		})
		if err != nil {
			return nil, err
		}
		return rhinAPIJSONResponse(r, http.StatusOK, string(body)), nil
	})})

	page1, err := c.Safebooru(context.Background(), Args{Text: "miku", Amount: 5, Page: 1})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	page2, err := c.Safebooru(context.Background(), Args{Text: "miku", Amount: 5, Page: 2})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	wantWindow(t, "safebooru", page1, page2, ids, 5)
	if len(requests) != 2 || requests[0].Get("limit") != "5" || requests[1].Get("limit") != "5" {
		t.Fatalf("limits = %v, want 5 on both pages (no amount+1 lookahead)", requests)
	}
	if requests[0].Get("page") != "1" || requests[1].Get("page") != "2" {
		t.Fatalf("page = %q/%q, want 1/2", requests[0].Get("page"), requests[1].Get("page"))
	}
	for _, q := range requests {
		if q.Get("source") != "safebooru" || q.Get("safety") != "sfw" || q.Get("q") != "miku" {
			t.Fatalf("safebooru request = %v", q)
		}
	}
}

// TestDanbooruPageStrideKeepsEveryItem is the same proof for danbooru's 1-based
// `page` + `limit` through canonical search.image.
func TestDanbooruPageStrideKeepsEveryItem(t *testing.T) {
	ids := orderedIDs(12)
	var requests []url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		requests = append(requests, q)
		page, _ := strconv.Atoi(q.Get("page"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		items := make([]map[string]any, 0, limit)
		for _, id := range window(ids, (page-1)*limit, limit) {
			items = append(items, map[string]any{
				"id": strconv.Itoa(id), "title": "tag",
				"url": fmt.Sprintf("https://danbooru.donmai.us/posts/%d", id),
				"fields": map[string]any{
					"image_url": fmt.Sprintf("https://cdn.example/%d.jpg", id),
					"rating":    "g", "score": 1,
				},
			})
		}
		body, _ := json.Marshal(map[string]any{
			"data": map[string]any{"items": items},
			"meta": map[string]any{"provider": "danbooru"},
		})
		return rhinAPIJSONResponse(r, http.StatusOK, string(body)), nil
	})})
	page1, err := c.Danbooru(context.Background(), Args{Text: "miku", Amount: 5, Page: 1})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	page2, err := c.Danbooru(context.Background(), Args{Text: "miku", Amount: 5, Page: 2})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	wantWindow(t, "danbooru", page1, page2, ids, 5)
	if len(requests) != 2 || requests[0].Get("limit") != "5" || requests[1].Get("limit") != "5" {
		t.Fatalf("limits = %v, want 5 on both pages", requests)
	}
	if requests[0].Get("page") != "1" || requests[1].Get("page") != "2" {
		t.Fatalf("page = %q/%q, want 1/2", requests[0].Get("page"), requests[1].Get("page"))
	}
	if requests[0].Get("source") != "danbooru" || requests[0].Get("safety") != "" {
		t.Fatalf("danbooru options = %v", requests[0])
	}
}

// TestOpenversePageStrideKeepsEveryItem proves openverse's page/limit window
// through canonical search.image stays gap-free with the same size on both pages.
func TestOpenversePageStrideKeepsEveryItem(t *testing.T) {
	ids := orderedIDs(12)
	var requests []url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		requests = append(requests, q)
		page, _ := strconv.Atoi(q.Get("page"))
		size, _ := strconv.Atoi(q.Get("limit"))
		items := make([]map[string]any, 0, size)
		for _, id := range window(ids, (page-1)*size, size) {
			items = append(items, map[string]any{
				"title": fmt.Sprintf("item %d", id),
				"url":   fmt.Sprintf("https://src.example/%d", id),
				"fields": map[string]any{
					"image_url":       fmt.Sprintf("https://cdn.example/%d.jpg", id),
					"source_url":      fmt.Sprintf("https://src.example/%d", id),
					"provider":        "test",
					"license":         "cc0",
					"license_version": "1.0",
				},
			})
		}
		body, _ := json.Marshal(map[string]any{
			"data": map[string]any{"items": items},
			"meta": map[string]any{"provider": "openverse"},
		})
		return rhinAPIJSONResponse(r, http.StatusOK, string(body)), nil
	})})
	page1, err := c.Openverse(context.Background(), Args{Text: "sunset", Amount: 5, Page: 1})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	page2, err := c.Openverse(context.Background(), Args{Text: "sunset", Amount: 5, Page: 2})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	wantWindow(t, "openverse", page1, page2, ids, 5)
	if len(requests) != 2 || requests[0].Get("limit") != "5" || requests[1].Get("limit") != "5" {
		t.Fatalf("limit = %v, want 5 on both pages", requests)
	}
	if requests[0].Get("page") != "1" || requests[1].Get("page") != "2" {
		t.Fatalf("page = %q/%q, want 1/2", requests[0].Get("page"), requests[1].Get("page"))
	}
	if requests[0].Get("source") != "openverse" || requests[0].Has("safety") {
		t.Fatalf("openverse options = %v", requests[0])
	}
}

// TestCommonsFallbackOffsetMatchesPage proves the Openverse request keeps the
// page/limit stride and the service-owned Commons fallback is labeled honestly.
func TestCommonsFallbackOffsetMatchesPage(t *testing.T) {
	var got url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		got = r.URL.Query()
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[
			{"title":"a.jpg","url":"https://commons.example/a","fields":{"image_url":"https://commons.example/a.jpg","thumbnail_url":"https://commons.example/thumb/a.jpg","source_url":"https://commons.example/a"}},
			{"title":"b.jpg","url":"https://commons.example/b","fields":{"image_url":"https://commons.example/b.jpg","thumbnail_url":"https://commons.example/thumb/b.jpg","source_url":"https://commons.example/b"}}
		]},"meta":{"provider":"wikimedia-commons"}}`), nil
	})})
	res, err := c.Openverse(context.Background(), Args{Text: "sunset", Amount: 5, Page: 2})
	if err != nil {
		t.Fatalf("Openverse: %v", err)
	}
	if got.Get("limit") != "5" || got.Get("page") != "2" || got.Get("source") != "openverse" {
		t.Fatalf("request = %v, want page 2 limit 5 source openverse", got)
	}
	if len(res) != 2 || !strings.HasSuffix(res[0].URL, "/a.jpg") || !strings.HasSuffix(res[1].URL, "/b.jpg") {
		t.Fatalf("order = %+v, want a then b", res)
	}
	for _, r := range res {
		if r.Body != "" || strings.Contains(r.Body, "License:") {
			t.Fatalf("body = %q, want no provider attribution or Openverse license claim", r.Body)
		}
	}
}

// wantWindow asserts page2 continues page1 with no gap and no overlap.
func wantWindow(t *testing.T, label string, page1, page2 []Result, ids []int, amount int) {
	t.Helper()
	if len(page1) != amount || len(page2) != amount {
		t.Fatalf("%s page sizes = %d/%d, want %d/%d", label, len(page1), len(page2), amount, amount)
	}
	seen := make(map[string]bool, len(page1))
	for _, r := range page1 {
		seen[r.URL] = true
	}
	for _, r := range page2 {
		if seen[r.URL] {
			t.Fatalf("%s page 2 repeats %s", label, r.URL)
		}
	}
	wantSuffix := func(r Result, id int, pos string) {
		if suffix := fmt.Sprintf("/%d.jpg", id); !strings.HasSuffix(r.URL, suffix) {
			t.Fatalf("%s %s = %q, want id %d (%s)", label, pos, r.URL, id, suffix)
		}
	}
	wantSuffix(page1[0], ids[0], "page1 first")
	wantSuffix(page1[amount-1], ids[amount-1], "page1 last")
	wantSuffix(page2[0], ids[amount], "page2 first")
	wantSuffix(page2[amount-1], ids[2*amount-1], "page2 last")
}

// ── pixiv: the requested page is a FILTERED window, not a raw offset ────────
