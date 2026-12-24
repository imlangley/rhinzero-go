package rhinapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRhinAPIClientNotConfiguredAndNil(t *testing.T) {
	if _, err := New("", "synthetic-key", nil); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("New empty base err = %v, want ErrNotConfigured", err)
	}
	if _, err := New("   ", "synthetic-key", nil); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("New blank base err = %v, want ErrNotConfigured", err)
	}
	var c *Client
	var out map[string]any
	if _, err := c.Get(context.Background(), "/v1/catalog", nil, 1024, &out); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("nil client Get err = %v, want ErrNotConfigured", err)
	}
}

func TestRhinAPIClientValidation(t *testing.T) {
	bad := []string{
		"ftp://127.0.0.1:8090",
		"http://user:secret@127.0.0.1:8090",
		"http://127.0.0.1:8090/?token=secret",
		"http://127.0.0.1:8090/#frag",
		"http://127.0.0.1:8090/?",
		"https://",
		"://bad",
	}
	for _, base := range bad {
		c, err := New(base, "synthetic-key", nil)
		if err == nil || c != nil {
			t.Errorf("New(%q) = %v, %v; want error and nil client", base, c, err)
		}
		if err != nil && (strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "synthetic-key")) {
			t.Errorf("New(%q) error leaks input: %v", base, err)
		}
	}
	if _, err := New("http://127.0.0.1:8090", "bad\nkey", nil); err == nil {
		t.Error("New accepted key with newline")
	}
	for _, base := range []string{"http://127.0.0.1:8090", "http://localhost:8090", "http://rhinapi.internal:8090", "https://api.example.test"} {
		if c, err := New(base, "", nil); err != nil || c == nil {
			t.Errorf("New(%q) = %v, %v; want valid", base, c, err)
		}
	}
}

func TestRhinAPIClientNoStartupRequestAndClone(t *testing.T) {
	var calls int32
	supplied := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		return nil, errors.New("unexpected request")
	})}
	c, err := New("http://127.0.0.1:8090", "synthetic-key", supplied)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatal("New performed a network request")
	}
	if supplied.Timeout != 0 || supplied.CheckRedirect != nil {
		t.Fatal("New mutated supplied client")
	}
	if c.http == supplied {
		t.Fatal("New did not clone supplied client")
	}
	if c.http.Timeout != 75*time.Second {
		t.Fatalf("clone timeout = %v, want 75s", c.http.Timeout)
	}
	if err := c.http.CheckRedirect(nil, nil); !errors.Is(err, errRedirect) {
		t.Fatalf("redirect guard err = %v, want errRedirect", err)
	}

	c2, err := New("http://127.0.0.1:8090", "", nil)
	if err != nil || c2.http.Timeout != 75*time.Second {
		t.Fatalf("nil http client timeout = %v, err = %v; want 75s", c2.http.Timeout, err)
	}
	suppliedWithTimeout := &http.Client{Timeout: 5 * time.Second}
	c3, err := New("http://127.0.0.1:8090", "", suppliedWithTimeout)
	if err != nil || c3.http.Timeout != 5*time.Second {
		t.Fatalf("supplied timeout = %v, err = %v; want preserved 5s", c3.http.Timeout, err)
	}
}

func TestRhinAPIClientWithKeyOverridesOnlyClone(t *testing.T) {
	var seen []string
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = append(seen, r.Header.Get("Authorization"))
		h := make(http.Header)
		h.Set("Content-Type", "application/json")
		return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(`{"data":{"id":"primary"}}`))}, nil
	})
	c, err := New("http://127.0.0.1:8090", "base-key", &http.Client{Transport: transport})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	typed, err := c.WithKey("typed-key")
	if err != nil {
		t.Fatalf("WithKey: %v", err)
	}
	var out map[string]any
	if _, err := typed.Get(context.Background(), "/v1/auth/key-status", nil, 1024, &out); err != nil {
		t.Fatalf("typed Get: %v", err)
	}
	if _, err := c.Get(context.Background(), "/v1/auth/key-status", nil, 1024, &out); err != nil {
		t.Fatalf("base Get: %v", err)
	}
	if len(seen) != 2 || seen[0] != "Bearer typed-key" || seen[1] != "Bearer base-key" {
		t.Fatalf("authorization headers = %v", seen)
	}
	if _, err := c.WithKey("bad\nkey"); err == nil {
		t.Fatal("WithKey accepted a control character")
	}
	var nilClient *Client
	if _, err := nilClient.WithKey("x"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("nil WithKey err = %v", err)
	}
}

func TestRhinAPIClientGetWire(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/v1/search/lyrics" {
			t.Errorf("path = %s, want /v1/search/lyrics", r.URL.Path)
		}
		if got := r.URL.Query().Get("q"); got != "Synthetic Song" {
			t.Errorf("q = %q", got)
		}
		if got := r.URL.Query().Get("artist"); got != "Synthetic Artist" {
			t.Errorf("artist = %q", got)
		}
		if strings.Contains(r.URL.RawQuery, "synthetic-key") {
			t.Error("API key leaked into query string")
		}
		if got := r.Header.Get("Authorization"); got != "Bearer synthetic-key" {
			t.Errorf("Authorization = %q, want bearer", got)
		}
		_, _ = io.WriteString(w, `{"data":{"title":"Synthetic Song","artist":"Synthetic Artist","text":"la la","source_url":"https://example.invalid/song"},"meta":{"request_id":"req-1","provider":"prov","attempts":2,"cached":true,"latency_ms":123}}`)
	}))
	defer srv.Close()

	supplied := srv.Client()
	c, err := New(srv.URL, "synthetic-key", supplied)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var out struct {
		Title     string `json:"title"`
		Artist    string `json:"artist"`
		Text      string `json:"text"`
		SourceURL string `json:"source_url"`
	}
	meta, err := c.Get(context.Background(), "/v1/search/lyrics", url.Values{
		"q":      {"Synthetic Song"},
		"artist": {"Synthetic Artist"},
	}, 4096, &out)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if out.Title != "Synthetic Song" || out.Artist != "Synthetic Artist" || out.Text != "la la" || out.SourceURL != "https://example.invalid/song" {
		t.Fatalf("out = %+v", out)
	}
	if meta.RequestID != "req-1" || meta.Provider != "prov" || meta.Attempts != 2 || !meta.Cached || meta.LatencyMS != 123 {
		t.Fatalf("meta = %+v", meta)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("server calls = %d, want 1", calls)
	}
	if supplied.CheckRedirect != nil {
		t.Error("Get mutated supplied client CheckRedirect")
	}
}

func TestRhinAPIClientGetWithoutKeyOmitsAuthorization(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Authorization"]; ok {
			t.Errorf("unexpected Authorization header %q", r.Header.Get("Authorization"))
		}
		_, _ = io.WriteString(w, `{"data":{"ok":true},"meta":{"request_id":"req-2"}}`)
	}))
	defer srv.Close()

	c, err := New(srv.URL, "", srv.Client())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var out map[string]bool
	meta, err := c.Get(context.Background(), "/v1/catalog", nil, 4096, &out)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !out["ok"] || meta.RequestID != "req-2" {
		t.Fatalf("out = %v, meta = %+v", out, meta)
	}
}

func TestRhinAPIClientCancelPreservesCause(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
	}))
	defer srv.Close()
	defer close(release)

	c, err := New(srv.URL, "synthetic-key", srv.Client())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	var out map[string]any
	_, err = c.Get(ctx, "/v1/search/lyrics", url.Values{"q": {"Synthetic Song"}}, 4096, &out)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Get err = %v, want context.Canceled", err)
	}
	if strings.Contains(err.Error(), "synthetic-key") || strings.Contains(err.Error(), "Synthetic Song") || strings.Contains(err.Error(), srv.URL) {
		t.Errorf("error leaks request details: %v", err)
	}
}

func TestRhinAPIClientTruncatedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"data":{"text":"ok"},"meta":{}}`)
	}))
	defer srv.Close()

	c, err := New(srv.URL, "synthetic-key", srv.Client())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var out map[string]any
	_, err = c.Get(context.Background(), "/v1/search/lyrics", nil, 4096, &out)
	if err == nil {
		t.Fatal("truncated response succeeded")
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("error type = %T, want *Error", err)
	}
	if apiErr.Code != "transport_error" {
		t.Errorf("code = %q, want transport_error", apiErr.Code)
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("error cause = %v, want io.ErrUnexpectedEOF preserved", err)
	}
}

func TestRhinAPIClientResponseValidation(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		maxBytes int64
		code     string
	}{
		{"oversized", `{"data":{"text":"` + strings.Repeat("a", 64) + `"},"meta":{}}`, 32, "response_too_large"},
		{"trailing", `{"data":{"text":"ok"},"meta":{}} {"extra":true}`, 256, "invalid_response"},
		{"malformed", `{"data":{"text":"SENSITIVE_BODY"`, 256, "invalid_response"},
		{"missing data", `{"meta":{"request_id":"req-3"}}`, 256, "invalid_response"},
		{"null data", `{"data":null,"meta":{"request_id":"req-3"}}`, 256, "invalid_response"},
		{"html success", `<html>SENSITIVE_BODY</html>`, 256, "invalid_response"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			c, err := New(srv.URL, "synthetic-key", srv.Client())
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			var out map[string]any
			meta, err := c.Get(context.Background(), "/v1/search/lyrics", nil, tc.maxBytes, &out)
			if err == nil {
				t.Fatalf("Get succeeded, meta = %+v", meta)
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("error type = %T, want *Error", err)
			}
			if apiErr.Status != http.StatusOK || apiErr.Code != tc.code {
				t.Errorf("error = %+v, want status=200 code=%q", apiErr, tc.code)
			}
			if strings.Contains(err.Error(), "SENSITIVE_BODY") || strings.Contains(err.Error(), "aaaa") {
				t.Errorf("error leaks body: %v", err)
			}
		})
	}
}

func TestRhinAPIClientHTTPErrorContract(t *testing.T) {
	cases := []struct {
		name           string
		status         int
		body           string
		code           string
		retryable      bool
		outcomeUnknown bool
	}{
		{"typed 429", 429, `{"error":{"code":"rate_limited","message":"UPSTREAM_SECRET_MESSAGE","retryable":true},"meta":{"request_id":"req-4"}}`, "rate_limited", true, false},
		{"typed 405", 405, `{"error":{"code":"method_not_allowed","retryable":false}}`, "method_not_allowed", false, false},
		{"typed 413", 413, `{"error":{"code":"payload_too_large","retryable":false}}`, "payload_too_large", false, false},
		{"typed 415", 415, `{"error":{"code":"unsupported_media_type","retryable":false}}`, "unsupported_media_type", false, false},
		{"typed ambiguous", 503, `{"error":{"code":"upstream_unavailable","message":"UPSTREAM_SECRET_MESSAGE","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-5"}}`, "upstream_unavailable", false, true},
		{"nonjson cloudflare", 502, `<html><body>CF_SECRET_BODY</body></html>`, "http_error", false, false},
		{"unsafe code", 400, `{"error":{"code":"UPSTREAM SECRET CODE","message":"UPSTREAM_SECRET_MESSAGE","retryable":false}}`, "http_error", false, false},
		{"unknown token code", 400, `{"error":{"code":"synthetic_secret_token_123","message":"UPSTREAM_SECRET_MESSAGE","retryable":false}}`, "http_error", false, false},
		{"malformed json", 500, `{"error":`, "http_error", false, false},
		{"empty body", 404, ``, "http_error", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&calls, 1)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			c, err := New(srv.URL, "synthetic-key", srv.Client())
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			var out map[string]any
			_, err = c.Get(context.Background(), "/v1/search/lyrics", nil, 1024, &out)
			if err == nil {
				t.Fatal("Get succeeded")
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("error type = %T, want *Error", err)
			}
			if apiErr.Status != tc.status || apiErr.Code != tc.code ||
				apiErr.Retryable != tc.retryable || apiErr.OutcomeUnknown != tc.outcomeUnknown {
				t.Errorf("error = %+v, want status=%d code=%q retryable=%t outcome_unknown=%t",
					apiErr, tc.status, tc.code, tc.retryable, tc.outcomeUnknown)
			}
			if strings.Contains(err.Error(), "UPSTREAM_SECRET_MESSAGE") ||
				strings.Contains(err.Error(), "CF_SECRET_BODY") ||
				strings.Contains(err.Error(), "UPSTREAM SECRET CODE") ||
				strings.Contains(err.Error(), "synthetic_secret_token_123") ||
				strings.Contains(err.Error(), "synthetic-key") {
				t.Errorf("error leaks upstream/body/key: %v", err)
			}
			if atomic.LoadInt32(&calls) != 1 {
				t.Errorf("server calls = %d, want 1 (no retry)", calls)
			}
		})
	}
}

func TestRhinAPIClientRedirectBlocked(t *testing.T) {
	var sinkCalls int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&sinkCalls, 1)
		_, _ = io.WriteString(w, `{"data":{"stolen":true},"meta":{}}`)
	}))
	defer sink.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL+"/steal", http.StatusFound)
	}))
	defer source.Close()

	supplied := source.Client()
	c, err := New(source.URL, "synthetic-key", supplied)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var out map[string]any
	_, err = c.Get(context.Background(), "/v1/search/lyrics", nil, 1024, &out)
	if err == nil {
		t.Fatal("Get followed redirect")
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("error type = %T, want *Error", err)
	}
	if apiErr.Code != "redirect_blocked" {
		t.Errorf("code = %q, want redirect_blocked", apiErr.Code)
	}
	if atomic.LoadInt32(&sinkCalls) != 0 {
		t.Fatalf("sink contacted %d times, want 0", sinkCalls)
	}
	if strings.Contains(err.Error(), "synthetic-key") ||
		strings.Contains(err.Error(), sink.URL) || strings.Contains(err.Error(), source.URL) {
		t.Errorf("error leaks url/key: %v", err)
	}
	if supplied.CheckRedirect != nil {
		t.Error("Get mutated supplied client CheckRedirect")
	}
}

func TestRhinAPIClientRouteAndInputValidation(t *testing.T) {
	var calls int32
	supplied := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		return nil, errors.New("must not be called")
	})}
	c, err := New("http://127.0.0.1:8090", "synthetic-key", supplied)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	badRoutes := []string{
		"", "v1/search/lyrics", "//evil.example/v1", "http://evil.example/v1", "https://evil.example/v1",
		"/v1/../secret", "/v1/%2e%2e/secret", "/v1/%2fsecret", "/v1/search/lyrics?x=1", "/v1/search/lyrics#frag",
		"/v1/search/lyrics\\x", "/v1/search lyr ics", "/v1/%zz",
	}
	for _, route := range badRoutes {
		var out map[string]any
		if _, err := c.Get(context.Background(), route, nil, 1024, &out); err == nil {
			t.Errorf("Get route %q succeeded, want error", route)
		}
	}
	var out map[string]any
	if _, err := c.Get(context.Background(), "/v1/search/lyrics", nil, 0, &out); err == nil {
		t.Error("Get maxBytes=0 succeeded")
	}
	if _, err := c.Get(nil, "/v1/search/lyrics", nil, 1024, &out); err == nil { //nolint:staticcheck // SA1012: deliberate nil-context boundary test
		t.Error("Get nil ctx succeeded")
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Errorf("transport called %d times, want 0", calls)
	}
}

func newTestResponse(r *http.Request, status int, contentType string, body []byte) *http.Response {
	h := make(http.Header)
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Request:    r,
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
}

type failingReader struct {
	data []byte
	err  error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

func TestRhinAPIClientGetBinary(t *testing.T) {
	body := []byte{0x89, 'P', 'N', 'G', 0x00, 0x01}
	var gotAuth, gotPath, gotQuery string
	c, err := New("http://127.0.0.1:8090", "synthetic-key", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		resp := newTestResponse(r, http.StatusOK, "image/png; charset=binary", body)
		resp.Header.Set("X-Request-ID", "req-bin")
		resp.Header.Set("X-Rhin-Provider", "synthetic-provider")
		resp.Header.Set("X-Rhin-Attempts", "3")
		return resp, nil
	})})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	media, meta, err := c.GetBinary(context.Background(), "/v1/ai/image", url.Values{"prompt": {"synthetic"}}, 1024)
	if err != nil {
		t.Fatalf("GetBinary: %v", err)
	}
	if !bytes.Equal(media.Data, body) || media.ContentType != "image/png" {
		t.Fatalf("media = (%x, %q), want body and normalized image/png", media.Data, media.ContentType)
	}
	if meta.RequestID != "req-bin" || meta.Provider != "synthetic-provider" || meta.Attempts != 3 || meta.Cached || meta.LatencyMS != 0 {
		t.Fatalf("meta = %+v", meta)
	}
	if gotAuth != "Bearer synthetic-key" || gotPath != "/v1/ai/image" || gotQuery != "prompt=synthetic" {
		t.Fatalf("request auth=%q path=%q query=%q", gotAuth, gotPath, gotQuery)
	}

	for _, ct := range []string{"audio/mpeg", "video/mp4", "application/octet-stream"} {
		c2, err := New("http://127.0.0.1:8090", "synthetic-key", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp := newTestResponse(r, http.StatusOK, ct, []byte("bytes"))
			resp.Header.Set("X-Rhin-Attempts", "not-a-number")
			return resp, nil
		})})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		m, meta, err := c2.GetBinary(context.Background(), "/v1/maker/image", nil, 1024)
		if err != nil || m.ContentType != ct || string(m.Data) != "bytes" {
			t.Fatalf("content type %q -> media=%+v err=%v", ct, m, err)
		}
		if meta.Attempts != 0 {
			t.Fatalf("invalid attempts header parsed as %d, want 0", meta.Attempts)
		}
	}
}

func TestRhinAPIClientGetBinaryRejects(t *testing.T) {
	cases := []struct {
		name          string
		status        int
		contentType   string
		body          string
		maxBytes      int64
		wantStatus    int
		wantCode      string
		wantRetryable bool
		wantOutcome   bool
	}{
		{
			name: "json typed error", status: http.StatusOK, contentType: "application/json; charset=utf-8",
			body:     `{"error":{"code":"rate_limited","message":"SECRET_BODY","retryable":true},"meta":{"request_id":"req-1"}}`,
			maxBytes: 1024, wantStatus: http.StatusOK, wantCode: "rate_limited", wantRetryable: true,
		},
		{
			name: "json malformed", status: http.StatusOK, contentType: "application/json",
			body: `{"data":`, maxBytes: 1024, wantStatus: http.StatusOK, wantCode: "invalid_response",
		},
		{
			name: "html cloudflare", status: http.StatusOK, contentType: "text/html",
			body: `<html>SECRET_BODY</html>`, maxBytes: 1024, wantStatus: http.StatusOK, wantCode: "invalid_response",
		},
		{
			name: "missing content type", status: http.StatusOK, contentType: "",
			body: "bytes", maxBytes: 1024, wantStatus: http.StatusOK, wantCode: "invalid_response",
		},
		{
			name: "empty binary", status: http.StatusOK, contentType: "image/png",
			body: "", maxBytes: 1024, wantStatus: http.StatusOK, wantCode: "invalid_response",
		},
		{
			name: "unsupported declared type", status: http.StatusOK, contentType: "application/pdf",
			body: "pdf", maxBytes: 1024, wantStatus: http.StatusOK, wantCode: "invalid_response",
		},
		{
			name: "oversized binary", status: http.StatusOK, contentType: "image/png",
			body: strings.Repeat("x", 64), maxBytes: 32, wantStatus: http.StatusOK, wantCode: "response_too_large",
		},
		{
			name: "non2xx html", status: http.StatusBadGateway, contentType: "text/html",
			body: `<html>SECRET_BODY</html>`, maxBytes: 1024, wantStatus: http.StatusBadGateway, wantCode: "http_error",
		},
		{
			name: "non2xx typed 429", status: http.StatusTooManyRequests, contentType: "application/json",
			body:     `{"error":{"code":"rate_limited","message":"SECRET_BODY","retryable":true},"meta":{"request_id":"req-2"}}`,
			maxBytes: 1024, wantStatus: http.StatusTooManyRequests, wantCode: "rate_limited", wantRetryable: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := New("http://127.0.0.1:8090", "synthetic-key", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return newTestResponse(r, tc.status, tc.contentType, []byte(tc.body)), nil
			})})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			media, meta, err := c.GetBinary(context.Background(), "/v1/ai/image", nil, tc.maxBytes)
			if err == nil {
				t.Fatalf("GetBinary succeeded: media=%+v meta=%+v", media, meta)
			}
			if len(media.Data) != 0 {
				t.Errorf("failed GetBinary returned media data")
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("error type = %T, want *Error", err)
			}
			if apiErr.Status != tc.wantStatus || apiErr.Code != tc.wantCode ||
				apiErr.Retryable != tc.wantRetryable || apiErr.OutcomeUnknown != tc.wantOutcome {
				t.Errorf("error = %+v, want status=%d code=%q retryable=%t outcome_unknown=%t",
					apiErr, tc.wantStatus, tc.wantCode, tc.wantRetryable, tc.wantOutcome)
			}
			if strings.Contains(err.Error(), "SECRET_BODY") || strings.Contains(err.Error(), "synthetic-key") {
				t.Errorf("error leaks body/key: %v", err)
			}
		})
	}
}

func TestRhinAPIClientPostJSON(t *testing.T) {
	input := []byte("synthetic upload bytes")
	var calls int32
	var gotMethod, gotPath, gotQuery, gotCT, gotAuth string
	var gotBody []byte
	c, err := New("http://127.0.0.1:8090", "synthetic-key", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotCT = r.Header.Get("Content-Type")
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = io.ReadAll(r.Body)
		return newTestResponse(r, http.StatusOK, "application/json",
			[]byte(`{"data":{"url":"https://example.invalid/f","size":21},"meta":{"request_id":"req-post","provider":"synthetic","attempts":1,"cached":false,"latency_ms":7}}`)), nil
	})})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var out struct {
		URL  string `json:"url"`
		Size int    `json:"size"`
	}
	meta, err := c.Post(context.Background(), "/v1/tools/tourl", url.Values{"x": {"1"}}, input, 1024, 4096, &out)
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	if out.URL != "https://example.invalid/f" || out.Size != 21 {
		t.Fatalf("out = %+v", out)
	}
	if meta.RequestID != "req-post" || meta.Provider != "synthetic" || meta.Attempts != 1 || meta.Cached || meta.LatencyMS != 7 {
		t.Fatalf("meta = %+v", meta)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/tools/tourl" || gotQuery != "x=1" {
		t.Fatalf("request method=%q path=%q query=%q", gotMethod, gotPath, gotQuery)
	}
	if gotCT != "application/octet-stream" || gotAuth != "Bearer synthetic-key" {
		t.Fatalf("headers content-type=%q auth=%q", gotCT, gotAuth)
	}
	if !bytes.Equal(gotBody, input) {
		t.Fatalf("posted body = %q, want %q", gotBody, input)
	}
	if strings.Contains(gotQuery, "synthetic-key") {
		t.Fatalf("key leaked into query: %q", gotQuery)
	}
}

func TestRhinAPIClientPostInputOverflowNoRequest(t *testing.T) {
	var calls int32
	c, err := New("http://127.0.0.1:8090", "synthetic-key", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		return newTestResponse(r, http.StatusOK, "application/json", []byte(`{"data":{},"meta":{}}`)), nil
	})})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var out map[string]any
	_, err = c.Post(context.Background(), "/v1/tools/tourl", nil, []byte("12345"), 4, 1024, &out)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "input_too_large" ||
		apiErr.Status != 0 || apiErr.Retryable || apiErr.OutcomeUnknown {
		t.Fatalf("Post overflow err = %v (%+v), want input_too_large predispatch non-ambiguous", err, apiErr)
	}
	media, meta, err := c.PostBinary(context.Background(), "/v1/ai/video-compress", nil, []byte("12345"), 4, 1024)
	apiErr = nil
	if !errors.As(err, &apiErr) || apiErr.Code != "input_too_large" ||
		apiErr.Status != 0 || apiErr.Retryable || apiErr.OutcomeUnknown || len(media.Data) != 0 {
		t.Fatalf("PostBinary overflow err = %v (%+v) media=%+v meta=%+v", err, apiErr, media, meta)
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatalf("transport called %d times, want 0", calls)
	}
}

func TestRhinAPIClientPostAmbiguousFailures(t *testing.T) {
	httpCases := []struct {
		name          string
		status        int
		contentType   string
		body          string
		maxOutput     int64
		wantStatus    int
		wantCode      string
		wantRetryable bool
		wantOutcome   bool
	}{
		{
			name: "oversized output", status: http.StatusOK, contentType: "application/json",
			body: strings.Repeat("x", 64), maxOutput: 32,
			wantStatus: http.StatusOK, wantCode: "response_too_large", wantOutcome: true,
		},
		{
			name: "malformed success", status: http.StatusOK, contentType: "application/json",
			body: `{"data":`, maxOutput: 1024,
			wantStatus: http.StatusOK, wantCode: "invalid_response", wantOutcome: true,
		},
		{
			name: "missing data", status: http.StatusOK, contentType: "application/json",
			body: `{"meta":{}}`, maxOutput: 1024,
			wantStatus: http.StatusOK, wantCode: "invalid_response", wantOutcome: true,
		},
		{
			name: "nonjson 502", status: http.StatusBadGateway, contentType: "text/html",
			body: `<html>SECRET_BODY</html>`, maxOutput: 1024,
			wantStatus: http.StatusBadGateway, wantCode: "http_error", wantOutcome: true,
		},
		{
			name: "typed 429 refusal", status: http.StatusTooManyRequests, contentType: "application/json",
			body:      `{"error":{"code":"rate_limited","message":"SECRET_BODY","retryable":true},"meta":{"request_id":"req-429"}}`,
			maxOutput: 1024, wantStatus: http.StatusTooManyRequests, wantCode: "rate_limited", wantRetryable: true, wantOutcome: false,
		},
		{
			name: "typed ambiguous 503", status: http.StatusServiceUnavailable, contentType: "application/json",
			body:      `{"error":{"code":"upstream_unavailable","message":"SECRET_BODY","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-503"}}`,
			maxOutput: 1024, wantStatus: http.StatusServiceUnavailable, wantCode: "upstream_unavailable", wantOutcome: true,
		},
		{
			name: "typed invalid request", status: http.StatusBadRequest, contentType: "application/json",
			body:      `{"error":{"code":"invalid_request","message":"SECRET_BODY","retryable":false},"meta":{"request_id":"req-400"}}`,
			maxOutput: 1024, wantStatus: http.StatusBadRequest, wantCode: "invalid_request", wantOutcome: false,
		},
	}
	for _, tc := range httpCases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int32
			c, err := New("http://127.0.0.1:8090", "synthetic-key", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				atomic.AddInt32(&calls, 1)
				return newTestResponse(r, tc.status, tc.contentType, []byte(tc.body)), nil
			})})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			var out map[string]any
			_, err = c.Post(context.Background(), "/v1/tools/tourl", nil, []byte("input"), 1024, tc.maxOutput, &out)
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("error = %T %v, want *Error", err, err)
			}
			if apiErr.Status != tc.wantStatus || apiErr.Code != tc.wantCode ||
				apiErr.Retryable != tc.wantRetryable || apiErr.OutcomeUnknown != tc.wantOutcome {
				t.Errorf("error = %+v, want status=%d code=%q retryable=%t outcome_unknown=%t",
					apiErr, tc.wantStatus, tc.wantCode, tc.wantRetryable, tc.wantOutcome)
			}
			if strings.Contains(err.Error(), "SECRET_BODY") || strings.Contains(err.Error(), "synthetic-key") {
				t.Errorf("error leaks body/key: %v", err)
			}
			if atomic.LoadInt32(&calls) != 1 {
				t.Errorf("calls = %d, want 1 (no retry)", calls)
			}
		})
	}

	t.Run("transport error", func(t *testing.T) {
		boom := errors.New("synthetic transport down")
		c, err := New("http://127.0.0.1:8090", "synthetic-key", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, boom
		})})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		var out map[string]any
		_, err = c.Post(context.Background(), "/v1/tools/tourl", nil, []byte("input"), 1024, 1024, &out)
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Code != "transport_error" ||
			apiErr.Retryable || !apiErr.OutcomeUnknown || !errors.Is(err, boom) {
			t.Fatalf("transport err = %v (%+v), want ambiguous transport_error preserving cause", err, apiErr)
		}
	})

	t.Run("read error", func(t *testing.T) {
		c, err := New("http://127.0.0.1:8090", "synthetic-key", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			h := make(http.Header)
			h.Set("Content-Type", "application/json")
			return &http.Response{
				StatusCode: http.StatusOK, Header: h, Request: r,
				Body: io.NopCloser(&failingReader{data: []byte(`{"data":`), err: io.ErrUnexpectedEOF}),
			}, nil
		})})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		var out map[string]any
		_, err = c.Post(context.Background(), "/v1/tools/tourl", nil, []byte("input"), 1024, 1024, &out)
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Code != "transport_error" ||
			apiErr.Retryable || !apiErr.OutcomeUnknown || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("read err = %v (%+v), want ambiguous transport_error preserving cause", err, apiErr)
		}
	})

	t.Run("cancel after post", func(t *testing.T) {
		c, err := New("http://127.0.0.1:8090", "synthetic-key", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, r.Context().Err()
		})})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var out map[string]any
		_, err = c.Post(ctx, "/v1/tools/tourl", nil, []byte("input"), 1024, 1024, &out)
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Code != "transport_error" ||
			apiErr.Retryable || !apiErr.OutcomeUnknown || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel err = %v (%+v), want ambiguous transport_error preserving context.Canceled", err, apiErr)
		}
	})
}

func TestRhinAPIClientPostBinary(t *testing.T) {
	input := []byte("synthetic video input")
	body := []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p'}
	var gotMethod, gotPath, gotCT, gotAuth string
	var gotBody []byte
	c, err := New("http://127.0.0.1:8090", "synthetic-key", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotCT = r.Header.Get("Content-Type")
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = io.ReadAll(r.Body)
		resp := newTestResponse(r, http.StatusOK, "video/mp4", body)
		resp.Header.Set("X-Request-ID", "req-video")
		resp.Header.Set("X-Rhin-Provider", "termai")
		resp.Header.Set("X-Rhin-Attempts", "2")
		return resp, nil
	})})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	media, meta, err := c.PostBinary(context.Background(), "/v1/ai/video-compress", url.Values{"quality": {"synthetic"}}, input, 1024, 1024)
	if err != nil {
		t.Fatalf("PostBinary: %v", err)
	}
	if !bytes.Equal(media.Data, body) || media.ContentType != "video/mp4" {
		t.Fatalf("media = (%x, %q)", media.Data, media.ContentType)
	}
	if meta.RequestID != "req-video" || meta.Provider != "termai" || meta.Attempts != 2 {
		t.Fatalf("meta = %+v", meta)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/ai/video-compress" ||
		gotCT != "application/octet-stream" || gotAuth != "Bearer synthetic-key" {
		t.Fatalf("request method=%q path=%q ct=%q auth=%q", gotMethod, gotPath, gotCT, gotAuth)
	}
	if !bytes.Equal(gotBody, input) {
		t.Fatalf("posted body = %q, want %q", gotBody, input)
	}

	rejects := []struct {
		name        string
		status      int
		contentType string
		body        string
		maxOutput   int64
		wantStatus  int
		wantCode    string
		wantOutcome bool
	}{
		{"html", http.StatusOK, "text/html", "<html>SECRET_BODY</html>", 1024, http.StatusOK, "invalid_response", true},
		{"json error envelope", http.StatusOK, "application/json", `{"error":{"code":"rate_limited","message":"SECRET_BODY","retryable":true}}`, 1024, http.StatusOK, "rate_limited", false},
		{"empty", http.StatusOK, "video/mp4", "", 1024, http.StatusOK, "invalid_response", true},
		{"oversized", http.StatusOK, "video/mp4", strings.Repeat("x", 64), 32, http.StatusOK, "response_too_large", true},
		{"typed 429", http.StatusTooManyRequests, "application/json", `{"error":{"code":"rate_limited","message":"SECRET_BODY","retryable":true}}`, 1024, http.StatusTooManyRequests, "rate_limited", false},
	}
	for _, tc := range rejects {
		t.Run(tc.name, func(t *testing.T) {
			c, err := New("http://127.0.0.1:8090", "synthetic-key", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return newTestResponse(r, tc.status, tc.contentType, []byte(tc.body)), nil
			})})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			media, meta, err := c.PostBinary(context.Background(), "/v1/ai/video-compress", nil, input, 1024, tc.maxOutput)
			if err == nil {
				t.Fatalf("PostBinary succeeded: media=%+v meta=%+v", media, meta)
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) || apiErr.Status != tc.wantStatus ||
				apiErr.Code != tc.wantCode || apiErr.OutcomeUnknown != tc.wantOutcome {
				t.Fatalf("error = %v (%+v), want status=%d code=%q outcome_unknown=%t",
					err, apiErr, tc.wantStatus, tc.wantCode, tc.wantOutcome)
			}
			if strings.Contains(err.Error(), "SECRET_BODY") || strings.Contains(err.Error(), "synthetic-key") {
				t.Errorf("error leaks body/key: %v", err)
			}
		})
	}
}

func TestRhinAPIClientPostRedirectBlocked(t *testing.T) {
	var sinkCalls int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&sinkCalls, 1)
		_, _ = io.WriteString(w, `{"data":{"ok":true},"meta":{}}`)
	}))
	defer sink.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL+"/steal", http.StatusFound)
	}))
	defer source.Close()

	c, err := New(source.URL, "synthetic-key", source.Client())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var out map[string]any
	_, err = c.Post(context.Background(), "/v1/tools/tourl", nil, []byte("input"), 1024, 1024, &out)
	if err == nil {
		t.Fatal("Post followed redirect")
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "redirect_blocked" ||
		apiErr.Retryable || !apiErr.OutcomeUnknown {
		t.Fatalf("redirect err = %v (%+v), want ambiguous redirect_blocked", err, apiErr)
	}
	if atomic.LoadInt32(&sinkCalls) != 0 {
		t.Fatalf("sink contacted %d times, want 0", sinkCalls)
	}
	if strings.Contains(err.Error(), "synthetic-key") ||
		strings.Contains(err.Error(), sink.URL) || strings.Contains(err.Error(), source.URL) {
		t.Errorf("error leaks url/key: %v", err)
	}
}
