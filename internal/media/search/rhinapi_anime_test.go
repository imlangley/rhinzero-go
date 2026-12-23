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

func TestRhinAPITraceMoeMappingOrderAndMetadata(t *testing.T) {
	var calls int
	var method, path, ctype, auth string
	var body []byte
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		method, path = r.Method, r.URL.Path
		ctype, auth = r.Header.Get("Content-Type"), r.Header.Get("Authorization")
		body, _ = io.ReadAll(r.Body)
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[
			{"id":"21","title":"ep1.mkv","poster":"https://api.trace.moe/image/one","url":"https://api.trace.moe/video/one","fields":{"filename":"ep1.mkv","episode":"OVA","similarity":0.5,"anilist":21}},
			{"id":"99","title":"ep12.mkv","poster":"https://api.trace.moe/image/two","url":"https://api.trace.moe/video/two","fields":{"filename":"ep12.mkv","episode":12,"similarity":0.93,"anilist":99}}
		]},"meta":{"provider":"trace-moe"}}`), nil
	})})
	got, err := c.TraceMoe(context.Background(), []byte("probe-bytes"))
	if err != nil {
		t.Fatalf("TraceMoe: %v", err)
	}
	if calls != 1 || method != http.MethodPost || path != "/v1/anime/identify" ||
		ctype != "application/octet-stream" || auth != "Bearer synthetic-rhinapi-key" || string(body) != "probe-bytes" {
		t.Fatalf("request = calls %d %s %s ctype=%q auth=%q body=%q", calls, method, path, ctype, auth, body)
	}
	if len(got) != 2 {
		t.Fatalf("matches = %+v", got)
	}
	if got[0].Anilist != 21 || got[0].Filename != "ep1.mkv" || got[0].Similarity != 0.5 ||
		got[0].Image != "https://api.trace.moe/image/one" || got[0].Video != "https://api.trace.moe/video/one" {
		t.Fatalf("first match = %+v", got[0])
	}
	if got[0].Episode != "OVA" {
		t.Fatalf("string episode = %#v, want OVA", got[0].Episode)
	}
	if got[1].Anilist != 99 || got[1].Similarity != 0.93 {
		t.Fatalf("second match = %+v", got[1])
	}
	if ep, ok := got[1].Episode.(int64); !ok || ep != 12 {
		t.Fatalf("numeric episode = %#v, want int64(12)", got[1].Episode)
	}
	if caption := AnimeCaption(got[0]); !strings.Contains(caption, "*Episode*: OVA") || !strings.Contains(caption, "50%") || strings.Contains(caption, "http") {
		t.Fatalf("caption = %q", caption)
	}
}

func TestRhinAPITraceMoeMissingItemsAndSchema(t *testing.T) {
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				return rhinAPIJSONResponse(r, tc.status, tc.body), nil
			})})
			got, err := c.TraceMoe(context.Background(), []byte("x"))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if got != nil {
					t.Fatalf("got %+v on error", got)
				}
			} else if err != nil || len(got) != 0 {
				t.Fatalf("got (%+v, %v), want empty nil", got, err)
			}
			if calls != 1 {
				t.Fatalf("service calls = %d, want 1", calls)
			}
		})
	}
}

func TestRhinAPITraceMoeRejectsBlankAndInvalidItems(t *testing.T) {
	cases := []struct {
		name    string
		items   string
		wantLen int
		wantErr error
	}{
		{"blank_item", `[{}]`, 0, errMissingData},
		{"missing_similarity", `[{"poster":"https://i/x.jpg","fields":{"filename":"ep.mkv"}}]`, 0, errMissingData},
		{"similarity_out_of_range", `[{"poster":"https://i/x.jpg","fields":{"filename":"ep.mkv","similarity":1.5}}]`, 0, errMissingData},
		{"similarity_negative", `[{"poster":"https://i/x.jpg","fields":{"filename":"ep.mkv","similarity":-0.1}}]`, 0, errMissingData},
		{"mixed_blank_and_valid", `[{},{"poster":"https://i/x.jpg","url":"https://v/x.mp4","fields":{"filename":"ep.mkv","episode":2,"similarity":0.8,"anilist":21}}]`, 1, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"data":{"items":` + tc.items + `},"meta":{"provider":"trace-moe"}}`
			c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
				return rhinAPIJSONResponse(r, http.StatusOK, body), nil
			})})
			got, err := c.TraceMoe(context.Background(), []byte("x"))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if got != nil {
					t.Fatalf("got %+v on invalid items", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("TraceMoe: %v", err)
			}
			if len(got) != tc.wantLen {
				t.Fatalf("len = %d, want %d (%+v)", len(got), tc.wantLen, got)
			}
			if tc.wantLen == 1 && (got[0].Filename != "ep.mkv" || got[0].Anilist != 21) {
				t.Fatalf("valid item lost: %+v", got[0])
			}
		})
	}
}

func TestRhinAPITraceMoeTypedErrorNilCanceledAndCap(t *testing.T) {
	var calls int
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return rhinAPIJSONResponse(r, http.StatusServiceUnavailable,
			`{"error":{"code":"upstream_unavailable","retryable":true,"outcome_unknown":false}}`), nil
	})})
	_, err := c.TraceMoe(context.Background(), []byte("x"))
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable || apiErr.Code != "upstream_unavailable" {
		t.Fatalf("err = %T %v, want typed upstream_unavailable", err, err)
	}
	if calls != 1 {
		t.Fatalf("service calls = %d, want 1 (no retry)", calls)
	}

	nilClient := NewClient(ClientOptions{})
	if _, err := nilClient.TraceMoe(context.Background(), []byte("x")); !errors.Is(err, ErrProviderUnavailable) || !errors.Is(err, rhinapi.ErrNotConfigured) {
		t.Fatalf("nil client err = %v, want ErrProviderUnavailable + rhinapi.ErrNotConfigured", err)
	}

	var cancelCalls int
	canceled := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		cancelCalls++
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[]}}`), nil
	})})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := canceled.TraceMoe(ctx, []byte("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
	if cancelCalls > 1 {
		t.Fatalf("canceled service calls = %d, want at most one attempt", cancelCalls)
	}

	var sizeCalls int
	sized := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		sizeCalls++
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[]}}`), nil
	})})
	if _, err := sized.TraceMoe(context.Background(), make([]byte, rhinAPIAnimeIdentifyMaxInput+1)); err == nil {
		t.Fatal("oversized probe accepted")
	}
	if sizeCalls != 0 {
		t.Fatalf("oversized probe called service %d times", sizeCalls)
	}
}
