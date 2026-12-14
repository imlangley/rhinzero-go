package tools

// web_fetch_diag_test.go — the typed, sanitized web_fetch failure metadata:
// a fixed class plus an HTTP status on failure, nothing on success, and no
// URL/body/key text anywhere in the log or the diagnostic ring.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// TestWebFetchDiagNonHTTPClass proves a validation failure carries only the
// fixed class (no status) and keeps the model-visible text unchanged.
func TestWebFetchDiagNonHTTPClass(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("blocked URL reached the gateway")
	})
	var buf bytes.Buffer
	c.opts.Logger = slog.New(slog.NewJSONHandler(&buf, nil))

	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      "web_fetch",
		Arguments: json.RawMessage(`{"url":"http://127.0.0.1/SECRET_PATH"}`),
	})
	if err != nil || !res.IsError || !strings.Contains(res.Content, "URL itu diblokir") {
		t.Fatalf("blocked fetch = %+v, %v", res, err)
	}
	ring := c.Diagnostics()
	if len(ring) != 1 || ring[0].Status != "error" || ring[0].FetchClass != "blocked" || ring[0].HTTPStatus != 0 {
		t.Fatalf("ring = %+v, want error/blocked/0", ring)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("log line invalid: %v: %s", err, buf.String())
	}
	if rec["fetch_class"] != "blocked" {
		t.Fatalf("log record = %v, want fetch_class blocked", rec)
	}
	if _, ok := rec["http_status"]; ok {
		t.Fatalf("non-HTTP failure logged http_status: %v", rec)
	}
	for _, marker := range []string{"SECRET_PATH", "127.0.0.1"} {
		if strings.Contains(buf.String(), marker) {
			t.Fatalf("log leaked %q: %s", marker, buf.String())
		}
	}
}

// TestWebFetchDiagSuccessClearsFields proves the next successful fetch (after a
// failed one) records no failure metadata at all.
func TestWebFetchDiagSuccessClearsFields(t *testing.T) {
	calls := 0
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			http.Error(w, "SECRET_BODY", http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"markdown":"The quick brown fox jumps over the lazy dog while the calm river carries small boats past the old mill and the farmers work in the fields until the evening light fades behind the distant hills and everyone returns home for supper with family and friends.","title":"ok","url":"https://a.example/ok"}`))
	})
	var buf bytes.Buffer
	c.opts.Logger = slog.New(slog.NewJSONHandler(&buf, nil))
	state := NewTurnState()

	bad, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, state, ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://a.example/fail"}`),
	})
	if err != nil || !bad.IsError || bad.Content != "Tool failed: fetch failed (429)" {
		t.Fatalf("failed fetch = %+v, %v", bad, err)
	}
	good, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, state, ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://a.example/ok"}`),
	})
	if err != nil || good.IsError {
		t.Fatalf("recovered fetch = %+v, %v", good, err)
	}

	ring := c.Diagnostics()
	if len(ring) != 2 {
		t.Fatalf("ring length = %d, want 2: %+v", len(ring), ring)
	}
	if ring[1].FetchClass != "gateway_http" || ring[1].HTTPStatus != 429 {
		t.Fatalf("failed entry = %+v, want gateway_http/429", ring[1])
	}
	if ring[0].FetchClass != "" || ring[0].HTTPStatus != 0 || ring[0].Status != "ok" {
		t.Fatalf("success entry kept failure metadata: %+v", ring[0])
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 log lines, got %d: %s", len(lines), buf.String())
	}
	var first, second map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("line 0: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("line 1: %v", err)
	}
	if first["fetch_class"] != "gateway_http" || first["http_status"] != float64(429) {
		t.Fatalf("failure log = %v", first)
	}
	if _, ok := second["fetch_class"]; ok {
		t.Fatalf("success log kept fetch_class: %v", second)
	}
	if _, ok := second["http_status"]; ok {
		t.Fatalf("success log kept http_status: %v", second)
	}
	for _, marker := range []string{"SECRET_BODY", "a.example/fail", "a.example/ok"} {
		if strings.Contains(buf.String(), marker) {
			t.Fatalf("log leaked %q: %s", marker, buf.String())
		}
	}
}

// TestWebFetchDiagCancelIsCanceled proves caller cancel is classified as a
// cancellation (not a timeout or gateway fault) and still matches errors.Is.
func TestWebFetchDiagCancelIsCanceled(t *testing.T) {
	c, _ := newFetchCatalog(t, func(http.ResponseWriter, *http.Request) {
		t.Error("canceled fetch reached the gateway")
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := c.ExecuteCall(ctx, ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://a.example/one"}`),
	})
	if err != nil || !res.IsError {
		t.Fatalf("canceled fetch = %+v, %v", res, err)
	}
	ring := c.Diagnostics()
	if len(ring) != 1 || ring[0].FetchClass != "canceled" || ring[0].HTTPStatus != 0 {
		t.Fatalf("ring = %+v, want canceled/0", ring)
	}
}

// TestWebFetchDiagDirectHTTPStatus proves the direct fallback keeps its origin
// status and class instead of collapsing into a generic direct failure.
func TestWebFetchDiagDirectHTTPStatus(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, _ *http.Request) {
		// Unreadable gateway content forces the direct fallback.
		_, _ = w.Write([]byte(`{"markdown":"Checking your browser before accessing. Enable JavaScript and cookies to continue.","title":"x","url":"https://a.example/one"}`))
	})
	gatewayRT := c.opts.HTTPClient.Transport
	c.opts.HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "127.0.0.1" {
			return gatewayRT.RoundTrip(r)
		}
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
	})}
	var buf bytes.Buffer
	c.opts.Logger = slog.New(slog.NewJSONHandler(&buf, nil))

	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://a.example/one"}`),
	})
	if err != nil || !res.IsError || !strings.Contains(res.Content, "HTTP 404") {
		t.Fatalf("direct 404 = %+v, %v", res, err)
	}
	ring := c.Diagnostics()
	if len(ring) != 1 || ring[0].FetchClass != "direct_http" || ring[0].HTTPStatus != 404 {
		t.Fatalf("ring = %+v, want direct_http/404", ring)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("log line invalid: %v: %s", err, buf.String())
	}
	if rec["fetch_class"] != "direct_http" || rec["http_status"] != float64(404) {
		t.Fatalf("log record = %v", rec)
	}
	if strings.Contains(buf.String(), "a.example/one") {
		t.Fatalf("log leaked the URL: %s", buf.String())
	}
}

// TestWebFetchDiagOtherToolCannotInject proves only web_fetch may carry fetch
// metadata into the ring, even if another tool returns the fields.
func TestWebFetchDiagOtherToolCannotInject(t *testing.T) {
	c := newTestCatalog(t, []ai.Tool{fakeTool{
		spec: ai.ToolSpec{Name: "fake_fetch"},
		exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: "boom", IsError: true, FetchClass: "gateway_http", HTTPStatus: 429}, nil
		},
	}}, CatalogOptions{})
	if _, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{Name: "fake_fetch"}); err != nil {
		t.Fatalf("call: %v", err)
	}
	ring := c.Diagnostics()
	if len(ring) != 1 || ring[0].FetchClass != "" || ring[0].HTTPStatus != 0 {
		t.Fatalf("ring = %+v, want no fetch metadata", ring)
	}
}

// TestWebFetchDiagFailureFieldsSanitized proves the sink drops an unknown class
// and an out-of-range status, and that wrapping changes neither the message nor
// the errors.Is chain.
func TestWebFetchDiagFailureFieldsSanitized(t *testing.T) {
	base := fmt.Errorf("fetch failed (429): %w", context.Canceled)
	err := fetchFail(fetchClassGatewayHTTP, 429, base)
	if err.Error() != base.Error() || !errors.Is(err, context.Canceled) {
		t.Fatalf("wrap changed message/cause: %q", err.Error())
	}
	if class, status := fetchFailureFields(err); class != "gateway_http" || status != 429 {
		t.Fatalf("fields = %q/%d", class, status)
	}
	if class, status := fetchFailureFields(fetchFail(fetchClassGatewayHTTP, 1000, base)); class != "gateway_http" || status != 0 {
		t.Fatalf("out-of-range status kept: %q/%d", class, status)
	}
	if class, status := fetchFailureFields(&fetchFailure{class: "made_up", err: base}); class != "" || status != 0 {
		t.Fatalf("unknown class kept: %q/%d", class, status)
	}
	if class, status := fetchFailureFields(errors.New("plain")); class != "" || status != 0 {
		t.Fatalf("plain error tagged: %q/%d", class, status)
	}
	if got := fetchFail(fetchClassConfig, 0, nil); got != nil {
		t.Fatalf("nil error wrapped: %v", got)
	}
}
