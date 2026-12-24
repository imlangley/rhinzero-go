package search

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// roundTripperFunc adapts a func to http.RoundTripper. A non-*http.Transport
// RoundTripper is the documented trusted-offline seam: the shared
// ai/tools.NewPublicHTTPClient factory returns it unchanged (no dial-pin), so
// an httptest server on loopback is reachable in tests without weakening the
// production pin.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// offlineClient wraps an httptest server's transport in the trusted seam so the
// pixiv client talks to the loopback test server.
func offlineClient(srv *httptest.Server) *http.Client {
	return &http.Client{Transport: roundTripperFunc(srv.Client().Transport.RoundTrip)}
}

func TestIsPixivImageURL(t *testing.T) {
	if !IsPixivImageURL("https://i.pximg.net/img/x.jpg") {
		t.Error("pximg not detected")
	}
	if IsPixivImageURL("https://evil.example/x.jpg") {
		t.Error("non-pximg accepted")
	}
}

func TestPixivHostAllowlistRejectsForeignHost(t *testing.T) {
	c := NewClient(ClientOptions{Fetch: SafeFetch})
	if _, _, err := c.pixivDo(context.Background(), http.MethodGet, "https://evil.example/auth", nil, nil, 1024); err == nil {
		t.Fatal("foreign host accepted by pixiv client")
	}
}

func TestTraceMoeParsesEnvelopeAndPostsBody(t *testing.T) {
	var method, path, ctype, auth string
	var body []byte
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		body, _ = io.ReadAll(r.Body)
		method, path = r.Method, r.URL.Path
		ctype, auth = r.Header.Get("Content-Type"), r.Header.Get("Authorization")
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[{"id":"21","title":"ep1.mkv","poster":"https://api.trace.moe/image/x","url":"https://api.trace.moe/video/x","fields":{"filename":"ep1.mkv","episode":1,"similarity":0.98,"anilist":21}}]},"meta":{"provider":"trace-moe"}}`), nil
	})})
	got, err := c.TraceMoe(context.Background(), []byte("probe-bytes"))
	if err != nil {
		t.Fatalf("TraceMoe: %v", err)
	}
	if method != http.MethodPost || path != "/v1/anime/identify" || ctype != "application/octet-stream" || auth != "Bearer synthetic-rhinapi-key" {
		t.Errorf("method=%q path=%q ctype=%q auth=%q", method, path, ctype, auth)
	}
	if string(body) != "probe-bytes" {
		t.Errorf("body = %q", body)
	}
	if len(got) != 1 || got[0].Anilist != 21 || got[0].Similarity != 0.98 || got[0].Filename != "ep1.mkv" ||
		got[0].Image != "https://api.trace.moe/image/x" || got[0].Video != "https://api.trace.moe/video/x" {
		t.Fatalf("matches = %+v", got)
	}
	if ep, ok := got[0].Episode.(int64); !ok || ep != 1 {
		t.Fatalf("episode = %#v, want int64(1)", got[0].Episode)
	}
	caption := AnimeCaption(got[0])
	if !strings.HasPrefix(caption, "*Hasil Pencarian Anime*\n- *Episode*: 1\n") || !strings.Contains(caption, "98%") || strings.Contains(caption, "http") || AnimeLink(got[0].Anilist) != "https://anilist.co/anime/21" {
		t.Errorf("caption = %q", caption)
	}
	if !strings.Contains(caption, "\n- *Berkas*: ep1.mkv") {
		t.Errorf("caption lost native fields: %q", caption)
	}
	if strings.Contains(caption, "╭─") || strings.Contains(caption, "│") || strings.Contains(caption, "╰─") {
		t.Errorf("caption still uses the legacy ASCII frame: %q", caption)
	}
}

func TestTraceMoeInBodyError(t *testing.T) {
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusBadGateway, `{"error":{"code":"upstream_invalid","retryable":false,"outcome_unknown":false}}`), nil
	})})
	if _, err := c.TraceMoe(context.Background(), []byte("x")); err == nil {
		t.Fatal("service error not surfaced")
	}
}

func TestTraceMoeEmptyInputCallsNoProvider(t *testing.T) {
	called := false
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		called = true
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[]}}`), nil
	})})
	if _, err := c.TraceMoe(context.Background(), nil); err != nil {
		t.Fatalf("err = %v", err)
	}
	if called {
		t.Fatal("provider called for empty input")
	}
}

// ── Request URL sanity for RhinAPI image search ────────────────────────────

func TestRhinAPISearchImageKeepsUTF8Query(t *testing.T) {
	var gotQuery, rawQuery string
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		gotQuery, rawQuery = r.URL.Query().Get("q"), r.URL.RawQuery
		if r.URL.Path != "/v1/search/image" {
			t.Errorf("path = %q", r.URL.Path)
		}
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[]}}`), nil
	})})
	if _, err := c.Pinterest(context.Background(), "café senja"); err != nil {
		t.Fatalf("Pinterest: %v", err)
	}
	if gotQuery != "café senja" {
		t.Errorf("query roundtrip = %q, raw %q", gotQuery, rawQuery)
	}
	if strings.Contains(rawQuery, "key=") {
		t.Errorf("key leaked into query: %q", rawQuery)
	}
}
