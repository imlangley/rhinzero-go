package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

type mediaPerfToolsRT func(*http.Request) (*http.Response, error)

func (f mediaPerfToolsRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mediaPerfToolsClient(b *testing.B, handler func(*http.Request) (*http.Response, error)) *rhinapi.Client {
	b.Helper()
	rc, err := rhinapi.New("http://rhinapi.perf.test", "perf-key", &http.Client{
		Transport: mediaPerfToolsRT(handler),
	})
	if err != nil {
		b.Fatalf("rhinapi client: %v", err)
	}
	return rc
}

func mediaPerfToolsJSON(r *http.Request, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     h,
		Request:    r,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func BenchmarkRhinAPIPerfWebSearchFallback(b *testing.B) {
	const okBody = `{"data":{"items":[{"title":"RhinAPI Hit","url":"https://rhin.example/page","fields":{"snippet":"rhinapi snippet","source":"synthetic"}}]},"meta":{"request_id":"req-search","provider":"synthetic","attempts":1,"cached":false,"latency_ms":5}}`
	cases := []struct {
		name string
		args string
	}{
		{"general", `{"query":"general query"}`},
		{"trimmed_query", `{"query":"  Go   Contexts  "}`},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			calls := 0
			c := NewCatalog(nil, CatalogOptions{
				RhinAPI: mediaPerfToolsClient(b, func(r *http.Request) (*http.Response, error) {
					calls++
					return mediaPerfToolsJSON(r, okBody), nil
				}),
			})
			call := ai.ToolCall{Name: "web_search", Arguments: json.RawMessage(tc.args)}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), call)
				if err != nil || res.IsError {
					b.Fatalf("web_search: %+v err=%v", res, err)
				}
				if !strings.Contains(res.Content, "RhinAPI Hit") {
					b.Fatalf("content = %q, want RhinAPI fallback hit", res.Content)
				}
			}
			b.StopTimer()
			if calls != b.N {
				b.Fatalf("gateway calls = %d, want %d", calls, b.N)
			}
		})
	}
}
