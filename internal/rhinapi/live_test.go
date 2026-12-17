package rhinapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// Explicit opt-in only: process env comes from the private secret runner, never
// from dotenv or production config. No retries, bot boot, or WhatsApp sends.
func TestRhinAPILiveReadOnlyContracts(t *testing.T) {
	if os.Getenv("RHINAPI_LIVE_TEST") != "1" {
		t.Skip("set RHINAPI_LIVE_TEST=1 for authorized live provider validation")
	}
	client, err := New(os.Getenv("RHINAPI_BASE_URL"), os.Getenv("RHINAPI_API_KEY"), nil)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, route, key string
		params           url.Values
	}{
		{"dictionary", "/v1/search/dictionary", "definitions", url.Values{"q": {"rumah"}}},
		{"web", "/v1/search/web", "items", url.Values{"q": {"Go programming language"}}},
		{"image", "/v1/search/image", "items", url.Values{"source": {"openverse"}, "q": {"kucing"}, "limit": {"1"}, "page": {"1"}, "safety": {"sfw"}}},
		{"video", "/v1/search/video", "items", url.Values{"platform": {"youtube"}, "q": {"Go programming language"}}},
		{"catalog", "/v1/search/catalog", "items", url.Values{"source": {"npm"}, "q": {"typescript"}}},
		{"anime", "/v1/anime/latest", "items", nil},
		{"comic", "/v1/comic/search", "items", url.Values{"q": {"one piece"}}},
		{"movie", "/v1/movie/search", "items", url.Values{"q": {"interstellar"}}},
		{"drama", "/v1/drama/trending", "items", url.Values{"platform": {"dramabox"}}},
		{"earthquake", "/v1/info/earthquake", "items", nil},
		{"game", "/v1/games/catalog", "items", url.Values{"source": {"pokemon"}, "q": {"pikachu"}}},
		{"quiz", "/v1/games/quiz", "answers", url.Values{"type": {"tebakkata"}}},
		{"radio", "/v1/radio/stations", "stations", url.Values{"q": {"Indonesia"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
			defer cancel()
			var data map[string]json.RawMessage
			meta, err := client.Get(ctx, tc.route, tc.params, 2<<20, &data)
			if err != nil {
				var upstream *Error
				if errors.As(err, &upstream) {
					t.Fatalf("live status=%d code=%s retryable=%t outcome_unknown=%t (not retried)",
						upstream.Status, upstream.Code, upstream.Retryable, upstream.OutcomeUnknown)
				}
				t.Fatal("live request failed (details withheld; not retried)")
			}
			var items []json.RawMessage
			if err := json.Unmarshal(data[tc.key], &items); err != nil || len(items) == 0 {
				// Never print quiz answers, upstream bodies, or arbitrary fields.
				t.Fatalf("live canonical %s is absent, malformed, or empty", tc.key)
			}
			if meta.Provider == "" || len(meta.Provider) > 64 || strings.ContainsAny(meta.Provider, "\r\n\t ") {
				t.Fatal("live provider provenance absent or malformed")
			}
			t.Logf("provider=%s attempts=%d cached=%t count=%d", meta.Provider, meta.Attempts, meta.Cached, len(items))
		})
	}
}
