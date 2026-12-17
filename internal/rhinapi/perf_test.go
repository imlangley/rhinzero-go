package rhinapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"
)

type rhinAPIBenchItem struct {
	ID     int    `json:"id"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Source string `json:"source"`
}

type rhinAPIBenchData struct {
	Title string             `json:"title"`
	Total int                `json:"total"`
	Items []rhinAPIBenchItem `json:"items"`
}

type rhinAPIBenchEnvelope struct {
	Data rhinAPIBenchData `json:"data"`
	Meta Meta             `json:"meta"`
}

func rhinAPIBenchJSONBody(tb testing.TB, items int, requestID string) []byte {
	tb.Helper()
	data := rhinAPIBenchData{
		Title: "Synthetic Results",
		Total: items,
		Items: make([]rhinAPIBenchItem, items),
	}
	for i := range data.Items {
		data.Items[i] = rhinAPIBenchItem{
			ID:     i + 1,
			Title:  fmt.Sprintf("Synthetic Item %02d", i+1),
			URL:    fmt.Sprintf("https://example.invalid/item/%d", i+1),
			Source: "synthetic",
		}
	}
	body, err := json.Marshal(rhinAPIBenchEnvelope{
		Data: data,
		Meta: Meta{
			RequestID: requestID,
			Provider:  "synthetic-provider",
			Attempts:  2,
			Cached:    false,
			LatencyMS: 17,
		},
	})
	if err != nil {
		tb.Fatalf("marshal synthetic JSON reply: %v", err)
	}
	return body
}

func rhinAPIBenchBinaryBody() []byte {
	return bytes.Repeat([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, (1<<20)/8)
}

type rhinAPIBenchClientCase struct {
	name             string
	method           string
	route            string
	params           url.Values
	binary           bool
	reply            []byte
	replyContentType string
	input            []byte
	deadline         bool
	wantItems        int
	wantRequestID    string
	wantProvider     string
	wantAttempts     int
}

func newRhinAPIBenchClient(tb testing.TB, tc rhinAPIBenchClientCase, calls *int) *Client {
	tb.Helper()
	header := make(http.Header)
	header.Set("Content-Type", tc.replyContentType)
	if tc.binary {
		header.Set("X-Request-ID", tc.wantRequestID)
		header.Set("X-Rhin-Provider", tc.wantProvider)
		header.Set("X-Rhin-Attempts", strconv.Itoa(tc.wantAttempts))
		header.Set("X-Rhin-Processing-Time", "1.23s")
	}
	supplied := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		(*calls)++
		if r.Method != tc.method || r.URL.Path != tc.route ||
			r.Header.Get("Authorization") != "Bearer synthetic-key" {
			return nil, fmt.Errorf("unexpected request method=%q path=%q", r.Method, r.URL.Path)
		}
		if tc.method == http.MethodPost &&
			(r.ContentLength != int64(len(tc.input)) || r.Header.Get("Content-Type") != "application/octet-stream") {
			return nil, fmt.Errorf("unexpected POST wire content-length=%d content-type=%q", r.ContentLength, r.Header.Get("Content-Type"))
		}
		return &http.Response{
			StatusCode:    http.StatusOK,
			Header:        header,
			Body:          io.NopCloser(bytes.NewReader(tc.reply)),
			ContentLength: int64(len(tc.reply)),
			Request:       r,
		}, nil
	})}
	client, err := New("https://rhinapi.test", "synthetic-key", supplied)
	if err != nil {
		tb.Fatalf("rhinapi.New: %v", err)
	}
	return client
}

// BenchmarkRhinAPIPerfClient measures the shared client request construction,
// auth/header path and bounded JSON/binary envelope decode through a synthetic
// RoundTripper (no network). Small canonical, 50-item and 1MiB replies are
// fixed fixtures shared by baseline and candidate runs.
func BenchmarkRhinAPIPerfClient(b *testing.B) {
	smallJSON := rhinAPIBenchJSONBody(b, 1, "req-small")
	fiftyJSON := rhinAPIBenchJSONBody(b, 50, "req-fifty")
	binaryBody := rhinAPIBenchBinaryBody()
	inputJSON := []byte("synthetic upload bytes")
	inputBinary := bytes.Repeat([]byte{0x42}, 64<<10)
	getParams := url.Values{"q": {"synthetic query"}}
	postParams := url.Values{"x": {"1"}}

	cases := []rhinAPIBenchClientCase{
		{name: "GET_JSON_small_no_deadline", method: http.MethodGet, route: "/v1/search/web", params: getParams, reply: smallJSON, replyContentType: "application/json", wantItems: 1, wantRequestID: "req-small", wantProvider: "synthetic-provider", wantAttempts: 2},
		{name: "GET_JSON_50items_no_deadline", method: http.MethodGet, route: "/v1/search/web", params: getParams, reply: fiftyJSON, replyContentType: "application/json", wantItems: 50, wantRequestID: "req-fifty", wantProvider: "synthetic-provider", wantAttempts: 2},
		{name: "GET_JSON_small_deadline", method: http.MethodGet, route: "/v1/search/web", params: getParams, reply: smallJSON, replyContentType: "application/json", deadline: true, wantItems: 1, wantRequestID: "req-small", wantProvider: "synthetic-provider", wantAttempts: 2},
		{name: "GET_BINARY_1MiB_no_deadline", method: http.MethodGet, route: "/v1/ai/image", params: getParams, binary: true, reply: binaryBody, replyContentType: "image/png", wantRequestID: "req-bin", wantProvider: "synthetic-provider", wantAttempts: 2},
		{name: "GET_BINARY_1MiB_deadline", method: http.MethodGet, route: "/v1/ai/image", params: getParams, binary: true, reply: binaryBody, replyContentType: "image/png", deadline: true, wantRequestID: "req-bin", wantProvider: "synthetic-provider", wantAttempts: 2},
		{name: "POST_JSON_small_no_deadline", method: http.MethodPost, route: "/v1/tools/tourl", params: postParams, reply: smallJSON, replyContentType: "application/json", input: inputJSON, wantItems: 1, wantRequestID: "req-small", wantProvider: "synthetic-provider", wantAttempts: 2},
		{name: "POST_JSON_50items_deadline", method: http.MethodPost, route: "/v1/tools/tourl", params: postParams, reply: fiftyJSON, replyContentType: "application/json", input: inputJSON, deadline: true, wantItems: 50, wantRequestID: "req-fifty", wantProvider: "synthetic-provider", wantAttempts: 2},
		{name: "POST_BINARY_1MiB_no_deadline", method: http.MethodPost, route: "/v1/tools/binary", params: postParams, binary: true, reply: binaryBody, replyContentType: "image/png", input: inputBinary, wantRequestID: "req-bin", wantProvider: "synthetic-provider", wantAttempts: 2},
		{name: "POST_BINARY_1MiB_deadline", method: http.MethodPost, route: "/v1/tools/binary", params: postParams, binary: true, reply: binaryBody, replyContentType: "image/png", input: inputBinary, deadline: true, wantRequestID: "req-bin", wantProvider: "synthetic-provider", wantAttempts: 2},
	}

	for _, tc := range cases {
		tc := tc
		b.Run(tc.name, func(b *testing.B) {
			calls := 0
			client := newRhinAPIBenchClient(b, tc, &calls)
			ctx := context.Background()
			var cancel context.CancelFunc = func() {}
			if tc.deadline {
				ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(12*time.Hour))
			}
			defer cancel()
			maxInput := int64(len(tc.input)) + 1
			maxOutput := int64(len(tc.reply)) + 1

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if tc.binary {
					var media Media
					var meta Meta
					var err error
					if tc.method == http.MethodGet {
						media, meta, err = client.GetBinary(ctx, tc.route, tc.params, maxOutput)
					} else {
						media, meta, err = client.PostBinary(ctx, tc.route, tc.params, tc.input, maxInput, maxOutput)
					}
					if err != nil {
						b.Fatalf("binary request failed: %v", err)
					}
					if len(media.Data) != len(tc.reply) || media.ContentType != "image/png" ||
						media.Data[0] != tc.reply[0] || media.Data[len(media.Data)-1] != tc.reply[len(tc.reply)-1] {
						b.Fatalf("binary response mismatch: len=%d content-type=%q", len(media.Data), media.ContentType)
					}
					if meta.RequestID != tc.wantRequestID || meta.Provider != tc.wantProvider ||
						meta.Attempts != tc.wantAttempts || meta.ProcessingTime != "1.23s" ||
						meta.Cached || meta.LatencyMS != 0 {
						b.Fatalf("binary meta mismatch: %+v", meta)
					}
				} else {
					var out rhinAPIBenchData
					var meta Meta
					var err error
					if tc.method == http.MethodGet {
						meta, err = client.Get(ctx, tc.route, tc.params, maxOutput, &out)
					} else {
						meta, err = client.Post(ctx, tc.route, tc.params, tc.input, maxInput, maxOutput, &out)
					}
					if err != nil {
						b.Fatalf("JSON request failed: %v", err)
					}
					if out.Total != tc.wantItems || len(out.Items) != tc.wantItems ||
						out.Title != "Synthetic Results" || out.Items[0].ID != 1 || out.Items[0].Title == "" {
						b.Fatalf("JSON response mismatch: total=%d len=%d title=%q", out.Total, len(out.Items), out.Title)
					}
					if meta.RequestID != tc.wantRequestID || meta.Provider != tc.wantProvider ||
						meta.Attempts != tc.wantAttempts || meta.Cached || meta.LatencyMS != 17 {
						b.Fatalf("JSON meta mismatch: %+v", meta)
					}
				}
				if calls != i+1 {
					b.Fatalf("transport calls=%d, want %d", calls, i+1)
				}
			}
			b.StopTimer()
			if calls != b.N {
				b.Fatalf("transport calls=%d, want %d", calls, b.N)
			}
		})
	}
}
