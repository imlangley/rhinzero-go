package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// TestGatewaySearchTool proves web_search POSTs the Rhin gateway /search with
// the Bearer key and formats data.results like v1 (webTools.js:1611-1618).
func TestGatewaySearchTool(t *testing.T) {
	var gotPath, gotAuth, gotCT string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotCT = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"title":"One Piece","url":"https://example.com/op","snippet":"snippet here"}]}`))
	}))
	defer srv.Close()

	c := NewCatalog(nil, CatalogOptions{APIBaseURL: srv.URL, APIKey: "gate-key", HTTPClient: srv.Client()})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(),
		ai.ToolCall{Name: "web_search", Arguments: json.RawMessage(`{"query":"one piece"}`)})
	if err != nil {
		t.Fatalf("web_search: %v", err)
	}
	if res.IsError || !strings.Contains(res.Content, "1. One Piece") || !strings.Contains(res.Content, "Key points: snippet here") {
		t.Fatalf("search result = %+v", res)
	}
	if gotPath != "/search" || gotAuth != "Bearer gate-key" || !strings.Contains(gotCT, "application/json") {
		t.Fatalf("request = path %q auth %q ct %q", gotPath, gotAuth, gotCT)
	}
	if gotBody["model"] != "tavily" || gotBody["query"] != "one piece" || gotBody["search_type"] != "web" {
		t.Fatalf("search body = %+v", gotBody)
	}
}

// TestGatewayFetchTool proves web_fetch POSTs /web/fetch and returns the
// gateway's markdown content (v1 extractWebFetchContent).
func TestGatewayFetchTool(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"title":"Example","url":"https://example.com/","markdown":"# Hello world"}`))
	}))
	defer srv.Close()

	c := NewCatalog(nil, CatalogOptions{APIBaseURL: srv.URL, APIKey: "gate-key", HTTPClient: srv.Client()})
	c.lookupIP = publicTestLookup
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(),
		ai.ToolCall{Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://example.com/"}`)})
	if err != nil {
		t.Fatalf("web_fetch: %v", err)
	}
	if gotPath != "/web/fetch" || res.IsError || !strings.Contains(res.Content, "Hello world") {
		t.Fatalf("fetch result = %+v (path %q)", res, gotPath)
	}
}

// TestGatewaySearchUnsetBase proves an empty APIBaseURL reports configuration
// instead of firing a network request (item 1: "API belum di set").
func TestGatewaySearchUnsetBase(t *testing.T) {
	c := NewCatalog(nil, CatalogOptions{APIKey: "gate-key"})
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(),
		ai.ToolCall{Name: "web_search", Arguments: json.RawMessage(`{"query":"x"}`)})
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "API belum di set") {
		t.Fatalf("unset base result = %+v", res)
	}
}
