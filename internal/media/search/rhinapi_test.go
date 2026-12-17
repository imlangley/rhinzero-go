package search

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

type rhinAPITestTransport func(*http.Request) (*http.Response, error)

func (f rhinAPITestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newRhinAPITestClient(t *testing.T, rt func(*http.Request) (*http.Response, error)) *rhinapi.Client {
	t.Helper()
	c, err := rhinapi.New("http://rhinapi.test:8090", "synthetic-rhinapi-key", &http.Client{Transport: rhinAPITestTransport(rt)})
	if err != nil {
		t.Fatalf("rhinapi test client: %v", err)
	}
	return c
}

func rhinAPIJSONResponse(r *http.Request, status int, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Request:    r,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestRhinAPIImageSearchOptionsAndMapping(t *testing.T) {
	cases := []struct {
		name, source string
		call         func(*Client, context.Context, string) ([]string, error)
	}{
		{"pinterest", "pinterest", (*Client).Pinterest},
		{"google", "google", (*Client).GoogleImages},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			var method, path, rawQuery, auth string
			var query, source, page, limit string
			var hasSafety, hasKey bool
			c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				method, path = r.Method, r.URL.Path
				rawQuery = r.URL.RawQuery
				auth = r.Header.Get("Authorization")
				query = r.URL.Query().Get("q")
				source, page, limit = r.URL.Query().Get("source"), r.URL.Query().Get("page"), r.URL.Query().Get("limit")
				hasSafety = r.URL.Query().Has("safety")
				hasKey = r.URL.Query().Has("key")
				return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"page":1,"limit":50,"returned":5,"items":[
					{"title":"Page","url":"https://example.test/page1","fields":{"image_url":"https://img.test/a.jpg","source_url":"https://example.test/page1"}},
					{"title":"Direct","url":"https://img.test/b.jpg","fields":{"source_url":"https://example.test/page2"}},
					{"title":"SourceOnly","url":"https://example.test/page3","fields":{"source_url":"https://example.test/page3"}},
					{"title":"Flat","image_url":"https://img.test/c.png"},
					{"title":"Dup","url":"https://img.test/a.jpg","fields":{"image_url":"https://img.test/a.jpg"}},
					{"title":"Bad","url":"javascript:alert(1)"}
				]}}`), nil
			})})
			got, err := tc.call(c, context.Background(), "café senja")
			if err != nil {
				t.Fatalf("search: %v", err)
			}
			want := []string{"https://img.test/a.jpg", "https://img.test/b.jpg", "https://img.test/c.png"}
			if len(got) != len(want) {
				t.Fatalf("got %v, want %v", got, want)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("got[%d] = %q, want %q (all %v)", i, got[i], want[i], got)
				}
			}
			if calls != 1 {
				t.Fatalf("service calls = %d, want 1", calls)
			}
			if method != http.MethodGet || path != "/v1/search/image" ||
				query != "café senja" || source != tc.source || page != "1" || limit != "50" ||
				hasSafety || hasKey {
				t.Fatalf("request = %s %s q=%q source=%q page=%q limit=%q safety=%t key=%t raw=%q",
					method, path, query, source, page, limit, hasSafety, hasKey, rawQuery)
			}
			if strings.Contains(rawQuery, "synthetic-rhinapi-key") || auth != "Bearer synthetic-rhinapi-key" {
				t.Fatalf("key leaked/missing: auth=%q raw=%q", auth, rawQuery)
			}
		})
	}
}

func TestRhinAPISearchVideoPinterestOptions(t *testing.T) {
	var calls int
	var method, path, query, platform, rawQuery, auth string
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		method, path = r.Method, r.URL.Path
		query, platform = r.URL.Query().Get("q"), r.URL.Query().Get("platform")
		rawQuery, auth = r.URL.RawQuery, r.Header.Get("Authorization")
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[
			{"title":"Pin One","url":"https://pin.it/one"},
			{"title":"Dup","url":"https://pin.it/one"},
			{"title":"Bad","url":"ftp://pin.it/x"},
			{"title":"Pin Two","url":"https://pin.it/two"}
		]}}`), nil
	})})
	pins, err := c.PinterestVideos(context.Background(), "café senja")
	if err != nil {
		t.Fatalf("PinterestVideos: %v", err)
	}
	if len(pins) != 2 || pins[0] != (Pin{Link: "https://pin.it/one", Title: "Pin One"}) ||
		pins[1] != (Pin{Link: "https://pin.it/two", Title: "Pin Two"}) {
		t.Fatalf("pins = %+v", pins)
	}
	if calls != 1 || method != http.MethodGet || path != "/v1/search/video" ||
		query != "café senja" || platform != "pinterest" {
		t.Fatalf("request = calls %d %s %s q=%q platform=%q", calls, method, path, query, platform)
	}
	if strings.Contains(rawQuery, "synthetic-rhinapi-key") || strings.Contains(rawQuery, "key=") ||
		auth != "Bearer synthetic-rhinapi-key" {
		t.Fatalf("key leaked/missing: auth=%q raw=%q", auth, rawQuery)
	}
}

func TestRhinAPIDownloadSocialPinterestResolve(t *testing.T) {
	var calls int
	var method, path, platform, pinURL, rawQuery, auth string
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		method, path = r.Method, r.URL.Path
		platform, pinURL = r.URL.Query().Get("platform"), r.URL.Query().Get("url")
		rawQuery, auth = r.URL.RawQuery, r.Header.Get("Authorization")
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"platform":"pinterest","url":"https://pin.it/x","thumbnail":"https://cdn.example/poster.jpg","medias":[
			{"type":"audio","format":"mp3","url":"https://cdn.example/a.mp3"},
			{"type":"video","format":"mp4","url":"javascript:bad"},
			{"type":"video","format":"mp4","url":"https://cdn.example/one.mp4"},
			{"type":"video","format":"mp4","url":"https://cdn.example/two.mp4"}
		]}}`), nil
	})})
	got, err := c.PinterestVideoDownload(context.Background(), "https://pin.it/x")
	if err != nil {
		t.Fatalf("PinterestVideoDownload: %v", err)
	}
	if got != "https://cdn.example/one.mp4" {
		t.Fatalf("video url = %q, want first canonical video in array order", got)
	}
	if calls != 1 || method != http.MethodGet || path != "/v1/download/social" ||
		platform != "pinterest" || pinURL != "https://pin.it/x" {
		t.Fatalf("request = calls %d %s %s platform=%q url=%q", calls, method, path, platform, pinURL)
	}
	if strings.Contains(rawQuery, "synthetic-rhinapi-key") || strings.Contains(rawQuery, "key=") ||
		auth != "Bearer synthetic-rhinapi-key" {
		t.Fatalf("key leaked/missing: auth=%q raw=%q", auth, rawQuery)
	}
}

func TestRhinAPISearchMissingItemsAndNotFound(t *testing.T) {
	searchCalls := []struct {
		name string
		call func(*Client) (int, error)
	}{
		{"pinterest", func(c *Client) (int, error) {
			out, err := c.Pinterest(context.Background(), "anime")
			return len(out), err
		}},
		{"google", func(c *Client) (int, error) {
			out, err := c.GoogleImages(context.Background(), "anime")
			return len(out), err
		}},
		{"video", func(c *Client) (int, error) {
			out, err := c.PinterestVideos(context.Background(), "anime")
			return len(out), err
		}},
	}
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr error
	}{
		{"missing_items", http.StatusOK, `{"data":{"ok":true}}`, errMissingData},
		{"null_items", http.StatusOK, `{"data":{"items":null}}`, errMissingData},
		{"object_items", http.StatusOK, `{"data":{"items":{}}}`, errMissingData},
		{"empty_items", http.StatusOK, `{"data":{"items":[]}}`, nil},
		{"not_found", http.StatusNotFound, `{"error":{"code":"not_found"}}`, nil},
	}
	for _, tc := range cases {
		for _, sc := range searchCalls {
			t.Run(tc.name+"/"+sc.name, func(t *testing.T) {
				var calls int
				c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
					calls++
					return rhinAPIJSONResponse(r, tc.status, tc.body), nil
				})})
				n, err := sc.call(c)
				if tc.wantErr != nil {
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("err = %v, want %v", err, tc.wantErr)
					}
				} else {
					if err != nil {
						t.Fatalf("err = %v, want nil", err)
					}
					if n != 0 {
						t.Fatalf("result len = %d, want 0", n)
					}
				}
				if calls != 1 {
					t.Fatalf("service calls = %d, want 1", calls)
				}
			})
		}
	}
}

func TestRhinAPIDownloadSocialEmptyAndSchema(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantURL string
		wantErr error
	}{
		{"missing_medias", http.StatusOK, `{"data":{"platform":"pinterest"}}`, "", errMissingData},
		{"null_medias", http.StatusOK, `{"data":{"medias":null}}`, "", errMissingData},
		{"object_medias", http.StatusOK, `{"data":{"medias":{}}}`, "", errMissingData},
		{"empty_medias", http.StatusOK, `{"data":{"medias":[]}}`, "", nil},
		{"audio_only", http.StatusOK, `{"data":{"medias":[{"type":"audio","url":"https://cdn.example/a.mp3"}]}}`, "", nil},
		{"not_found", http.StatusNotFound, `{"error":{"code":"not_found"}}`, "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				return rhinAPIJSONResponse(r, tc.status, tc.body), nil
			})})
			got, err := c.PinterestVideoDownload(context.Background(), "https://pin.it/x")
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if got != tc.wantURL {
				t.Fatalf("url = %q, want %q", got, tc.wantURL)
			}
			if calls != 1 {
				t.Fatalf("service calls = %d, want 1", calls)
			}
		})
	}

	var calls int
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"medias":[]}}`), nil
	})})
	if got, err := c.PinterestVideoDownload(context.Background(), "not a url"); err != nil || got != "" || calls != 0 {
		t.Fatalf("invalid pin = (%q,%v) calls=%d, want empty nil and no call", got, err, calls)
	}
}

func TestRhinAPISearchTypedErrorsPreserved(t *testing.T) {
	cases := []struct {
		name string
		call func(*Client) error
	}{
		{"image", func(c *Client) error { _, err := c.Pinterest(context.Background(), "anime"); return err }},
		{"google", func(c *Client) error { _, err := c.GoogleImages(context.Background(), "anime"); return err }},
		{"video", func(c *Client) error { _, err := c.PinterestVideos(context.Background(), "anime"); return err }},
		{"download", func(c *Client) error {
			_, err := c.PinterestVideoDownload(context.Background(), "https://pin.it/x")
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				return rhinAPIJSONResponse(r, http.StatusServiceUnavailable,
					`{"error":{"code":"upstream_unavailable","retryable":true,"outcome_unknown":false}}`), nil
			})})
			err := tc.call(c)
			var apiErr *rhinapi.Error
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable || apiErr.Code != "upstream_unavailable" {
				t.Fatalf("err = %T %v, want typed rhinapi upstream_unavailable", err, err)
			}
			if calls != 1 {
				t.Fatalf("service calls = %d, want 1 (no retry)", calls)
			}
		})
	}
}

func TestRhinAPISearchNilClientAndCanceled(t *testing.T) {
	c := NewClient(ClientOptions{})
	calls := []struct {
		name string
		call func() error
	}{
		{"image", func() error { _, err := c.Pinterest(context.Background(), "anime"); return err }},
		{"google", func() error { _, err := c.GoogleImages(context.Background(), "anime"); return err }},
		{"video", func() error { _, err := c.PinterestVideos(context.Background(), "anime"); return err }},
		{"download", func() error {
			_, err := c.PinterestVideoDownload(context.Background(), "https://pin.it/x")
			return err
		}},
	}
	for _, tc := range calls {
		t.Run("nil_"+tc.name, func(t *testing.T) {
			err := tc.call()
			if !errors.Is(err, ErrProviderUnavailable) || !errors.Is(err, rhinapi.ErrNotConfigured) {
				t.Fatalf("err = %v, want ErrProviderUnavailable + rhinapi.ErrNotConfigured", err)
			}
		})
	}

	var serviceCalls int
	canceled := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		serviceCalls++
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[]}}`), nil
	})})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := canceled.Pinterest(ctx, "anime"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
	if serviceCalls > 1 {
		t.Fatalf("canceled service calls = %d, want at most one attempt", serviceCalls)
	}
}
