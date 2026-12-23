package search

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

func TestRhinAPIPublicMissingItemsFails(t *testing.T) {
	cases := []struct {
		name string
		call func(*Client) error
	}{
		{"danbooru", func(c *Client) error {
			_, err := c.Danbooru(context.Background(), Args{Text: "miku", Amount: 5, Page: 1}, false)
			return err
		}},
		{"openverse", func(c *Client) error {
			_, err := c.Openverse(context.Background(), Args{Text: "sunset", Amount: 5, Page: 1})
			return err
		}},
		{"waifu", func(c *Client) error {
			_, err := c.WaifuIm(context.Background(), Args{Amount: 5}, false)
			return err
		}},
		{"neko", func(c *Client) error {
			_, err := c.Neko(context.Background(), Args{Amount: 3})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"ok":true}}`), nil
			})})
			if err := tc.call(c); !errors.Is(err, errMissingData) {
				t.Fatalf("err = %v, want errMissingData", err)
			}
			if calls == 0 {
				t.Fatal("service was not called")
			}
		})
	}
}

func TestRhinAPIPublicTypedErrorsNilCanceled(t *testing.T) {
	cases := []struct {
		name string
		call func(*Client) error
	}{
		{"danbooru", func(c *Client) error {
			_, err := c.Danbooru(context.Background(), Args{Text: "miku", Amount: 5, Page: 1}, false)
			return err
		}},
		{"openverse", func(c *Client) error {
			_, err := c.Openverse(context.Background(), Args{Text: "sunset", Amount: 5, Page: 1})
			return err
		}},
		{"waifu", func(c *Client) error {
			_, err := c.WaifuIm(context.Background(), Args{Amount: 5}, false)
			return err
		}},
		{"neko", func(c *Client) error {
			_, err := c.Neko(context.Background(), Args{Amount: 3})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run("typed_"+tc.name, func(t *testing.T) {
			var calls int
			c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				return rhinAPIJSONResponse(r, http.StatusServiceUnavailable,
					`{"error":{"code":"upstream_unavailable","retryable":true,"outcome_unknown":false}}`), nil
			})})
			err := tc.call(c)
			var apiErr *rhinapi.Error
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable || apiErr.Code != "upstream_unavailable" {
				t.Fatalf("err = %T %v, want typed upstream_unavailable", err, err)
			}
			if calls == 0 {
				t.Fatal("service was not called")
			}
		})
		t.Run("nil_"+tc.name, func(t *testing.T) {
			c := NewClient(ClientOptions{})
			if err := tc.call(c); !errors.Is(err, ErrProviderUnavailable) || !errors.Is(err, rhinapi.ErrNotConfigured) {
				t.Fatalf("err = %v, want ErrProviderUnavailable + rhinapi.ErrNotConfigured", err)
			}
		})
	}

	canceled := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[]}}`), nil
	})})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := canceled.Openverse(ctx, Args{Text: "sunset", Amount: 5, Page: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled openverse err = %v, want context.Canceled", err)
	}
	if _, err := canceled.WaifuIm(ctx, Args{Amount: 5}, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waifu err = %v, want context.Canceled", err)
	}
	if _, err := canceled.Neko(ctx, Args{Amount: 3}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled neko err = %v, want context.Canceled", err)
	}
	if _, err := canceled.Danbooru(ctx, Args{Text: "miku", Amount: 5, Page: 1}, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled danbooru err = %v, want context.Canceled", err)
	}
}

func TestRhinAPIWaifuExplicitTagCountAndSingleShape(t *testing.T) {
	var query url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		query = r.URL.Query()
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"source":"waifu","image_url":"https://cdn.waifu.im/one.png","url":"https://pixiv.net/a","fields":{"source":"waifu","artist":"Artist One","id":"42","nsfw":false}},"meta":{"provider":"waifu-im"}}`), nil
	})})
	got, err := c.WaifuIm(context.Background(), Args{Text: "maid", Amount: 1}, false)
	if err != nil {
		t.Fatalf("WaifuIm: %v", err)
	}
	if query.Get("source") != "waifu" || query.Get("count") != "1" || query.Get("nsfw") != "false" || query.Get("tags") != "maid" {
		t.Fatalf("request = %v", query)
	}
	if len(got) != 1 || got[0].URL != "https://cdn.waifu.im/one.png" || got[0].Source != "https://pixiv.net/a" ||
		got[0].Title != "Waifu #42" || !strings.Contains(got[0].Body, "*Konten*: Aman") ||
		!strings.Contains(got[0].Body, "*Pembuat*: Artist One") {
		t.Fatalf("result = %+v", got)
	}

	c2 := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		query = r.URL.Query()
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"source":"waifu","image_url":"https://cdn.waifu.im/two.png","fields":{"source":"waifu","artist":"by rhinzu","id":"7","nsfw":true}},"meta":{"provider":"waifu-im"}}`), nil
	})})
	got2, err := c2.WaifuIm(context.Background(), Args{Text: "waifu", Amount: 3}, true)
	if err != nil {
		t.Fatalf("WaifuIm nsfw: %v", err)
	}
	if query.Get("nsfw") != "true" || query.Get("tags") != "waifu" || query.Get("count") != "3" {
		t.Fatalf("nsfw request = %v", query)
	}
	if len(got2) != 1 || !strings.Contains(got2[0].Body, "*Konten*: Dewasa") ||
		strings.Contains(got2[0].Body, "Pembuat") || strings.Contains(got2[0].Body, "Unknown") ||
		strings.Contains(got2[0].Body, "by rhinzu") {
		t.Fatalf("nsfw result = %+v", got2)
	}

	c3 := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		query = r.URL.Query()
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"source":"waifu","image_url":"https://cdn.waifu.im/three.png","fields":{"source":"waifu"}},"meta":{"provider":"waifu-im"}}`), nil
	})})
	if _, err := c3.WaifuIm(context.Background(), Args{Amount: 2}, false); err != nil {
		t.Fatalf("WaifuIm default: %v", err)
	}
	if query.Has("tags") || query.Get("count") != "2" || query.Get("nsfw") != "false" {
		t.Fatalf("default waifu request = %v, want tags omitted", query)
	}
}

func TestRhinAPINekoSingleShapeAndParams(t *testing.T) {
	var query url.Values
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		query = r.URL.Query()
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"source":"neko","image_url":"https://cdn.nekosapi.com/a.webp","url":"https://pixiv.net/a","fields":{"source":"neko","artist":"Artist N","rating":"safe","id":"77"}},"meta":{"provider":"nekosapi"}}`), nil
	})})
	got, err := c.Neko(context.Background(), Args{Amount: 1})
	if err != nil {
		t.Fatalf("Neko: %v", err)
	}
	if query.Get("source") != "neko" || query.Get("count") != "1" || query.Has("tags") || query.Has("nsfw") {
		t.Fatalf("request = %v", query)
	}
	if len(got) != 1 || got[0].URL != "https://cdn.nekosapi.com/a.webp" || got[0].Source != "https://pixiv.net/a" ||
		got[0].Title != "Neko #77" || !strings.Contains(got[0].Body, "*Konten*: Aman") ||
		!strings.Contains(got[0].Body, "*Pembuat*: Artist N") {
		t.Fatalf("result = %+v", got)
	}
}

func TestRhinAPIOpenverseNeverReturnsSourcePage(t *testing.T) {
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[
			{"title":"No image","url":"https://src.example/page","fields":{"source_url":"https://src.example/page","provider":"flickr","license":"cc0"}},
			{"title":"Has image","url":"https://src.example/page2","fields":{"image_url":"https://cdn.example/real.jpg","source_url":"https://src.example/page2","provider":"flickr","license":"cc0","license_version":"1.0","mature":true}}
		]},"meta":{"provider":"openverse"}}`), nil
	})})
	got, err := c.Openverse(context.Background(), Args{Text: "sunset", Amount: 5, Page: 1})
	if err != nil {
		t.Fatalf("Openverse: %v", err)
	}
	if len(got) != 1 || got[0].URL != "https://cdn.example/real.jpg" || got[0].Source != "https://src.example/page2" {
		t.Fatalf("source page leaked as image: %+v", got)
	}
	if !strings.Contains(got[0].Body, "*Lisensi*: cc0 1.0") || !strings.Contains(got[0].Body, "*Konten dewasa*: Ya") {
		t.Fatalf("body = %q", got[0].Body)
	}
}

func TestRhinAPIWaifuExplicitTagUnsupportedPreserved(t *testing.T) {
	var query url.Values
	var calls int
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		query = r.URL.Query()
		return rhinAPIJSONResponse(r, http.StatusBadRequest,
			`{"error":{"code":"unsupported_capability","retryable":false,"outcome_unknown":false}}`), nil
	})})
	_, err := c.WaifuIm(context.Background(), Args{Text: "maid", Amount: 5}, false)
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "unsupported_capability" {
		t.Fatalf("err = %T %v, want typed unsupported_capability", err, err)
	}
	if calls != 1 || query.Get("tags") != "maid" {
		t.Fatalf("calls=%d query=%v, want explicit tag sent once without dropping", calls, query)
	}
}

func TestRhinAPINekoSafetyFailsClosed(t *testing.T) {
	cases := []struct {
		name     string
		provider string
		fields   string
		wantLen  int
	}{
		{"questionable", "nekosapi", `"rating":"questionable"`, 0},
		{"sensitive", "nekosapi", `"rating":"sensitive"`, 0},
		{"danbooru_s", "nekosapi", `"rating":"s"`, 0},
		{"nsfw_true", "waifu-im", `"rating":"safe","nsfw":true`, 0},
		{"unknown_rating", "nekosapi", `"rating":"weird"`, 0},
		{"missing_untrusted", "siputzx", ``, 0},
		{"safe_rating", "nekosapi", `"rating":"safe"`, 1},
		{"nsfw_false", "nekosapi", `"nsfw":false`, 1},
		{"known_policy_missing", "nekos-best", ``, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"data":{"source":"neko","image_url":"https://cdn.example/a.png","fields":{%s}},"meta":{"provider":%q}}`, tc.fields, tc.provider)
			c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
				return rhinAPIJSONResponse(r, http.StatusOK, body), nil
			})})
			got, err := c.Neko(context.Background(), Args{Amount: 1})
			if err != nil {
				t.Fatalf("Neko: %v", err)
			}
			if len(got) != tc.wantLen {
				t.Fatalf("len = %d, want %d (%+v)", len(got), tc.wantLen, got)
			}
			if tc.wantLen == 1 && strings.Contains(got[0].Body, "Tidak diketahui") {
				t.Fatalf("accepted result fabricated unknown rating: %+v", got[0])
			}
		})
	}
}

func TestRhinAPIWaifuSFWSafetyFailsClosed(t *testing.T) {
	cases := []struct {
		name      string
		provider  string
		fields    string
		allowNSFW bool
		wantLen   int
	}{
		{"questionable", "waifu-im", `"rating":"questionable"`, false, 0},
		{"sensitive", "waifu-im", `"rating":"sensitive"`, false, 0},
		{"nsfw_rating", "waifu-im", `"rating":"nsfw"`, false, 0},
		{"nsfw_true", "waifu-im", `"nsfw":true`, false, 0},
		{"nsfw_true_with_safe_rating", "waifu-im", `"rating":"safe","nsfw":true`, false, 0},
		{"nsfw_false", "waifu-im", `"nsfw":false`, false, 1},
		{"safe_rating", "waifu-im", `"rating":"safe"`, false, 1},
		{"missing_untrusted", "siputzx", ``, false, 0},
		{"known_policy_missing", "nekos-best", ``, false, 1},
		{"consent_explicit", "waifu-im", `"rating":"explicit","nsfw":true`, true, 1},
		{"consent_questionable", "waifu-im", `"rating":"questionable","nsfw":true`, true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"data":{"source":"waifu","image_url":"https://cdn.example/a.png","fields":{%s}},"meta":{"provider":%q}}`, tc.fields, tc.provider)
			c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
				return rhinAPIJSONResponse(r, http.StatusOK, body), nil
			})})
			got, err := c.WaifuIm(context.Background(), Args{Amount: 1}, tc.allowNSFW)
			if err != nil {
				t.Fatalf("WaifuIm: %v", err)
			}
			if len(got) != tc.wantLen {
				t.Fatalf("len = %d, want %d (%+v)", len(got), tc.wantLen, got)
			}
		})
	}
}

func TestRhinAPIDanbooruErrorsDoNotRetryVariants(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		code    string
		wantErr error
	}{
		{"quota", http.StatusTooManyRequests, `{"error":{"code":"rate_limited","retryable":true,"outcome_unknown":false}}`, "rate_limited", nil},
		{"transport_5xx", http.StatusServiceUnavailable, `{"error":{"code":"upstream_unavailable","retryable":true,"outcome_unknown":false}}`, "upstream_unavailable", nil},
		{"schema", http.StatusOK, `{"data":{"ok":true}}`, "", errMissingData},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				return rhinAPIJSONResponse(r, tc.status, tc.body), nil
			})})
			_, err := c.Danbooru(context.Background(), Args{Text: "hatsune miku", Amount: 5, Page: 1}, false)
			if calls != 1 {
				t.Fatalf("candidate calls = %d, want 1 (errors must not retry variants)", calls)
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			var apiErr *rhinapi.Error
			if !errors.As(err, &apiErr) || apiErr.Code != tc.code {
				t.Fatalf("err = %T %v, want typed %s", err, err, tc.code)
			}
		})
	}
}

func TestRhinAPIDanbooruSensitiveRatingRejectedByDefault(t *testing.T) {
	body := `{"data":{"items":[
		{"id":"s","title":"sensitive","url":"https://danbooru.donmai.us/posts/s","fields":{"image_url":"https://cdn.example/s.jpg","rating":"s","score":1}},
		{"id":"g","title":"general","url":"https://danbooru.donmai.us/posts/g","fields":{"image_url":"https://cdn.example/g.jpg","rating":"g","score":1}}
	]},"meta":{"provider":"danbooru"}}`
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, body), nil
	})})
	got, err := c.Danbooru(context.Background(), Args{Text: "miku", Amount: 5, Page: 1}, false)
	if err != nil {
		t.Fatalf("Danbooru: %v", err)
	}
	if len(got) != 1 || got[0].URL != "https://cdn.example/g.jpg" {
		t.Fatalf("modern Danbooru s=sensitive leaked in SAFE mode: %+v", got)
	}
	if got[0].Body != "- *Konten*: Aman\n- *Skor*: 1\n- *Tag*: general" {
		t.Fatalf("body = %q", got[0].Body)
	}
	if ratingLabel("s") != "sensitive" || ratingLabel("q") != "questionable" || ratingLabel("g") != "safe" {
		t.Fatalf("rating taxonomy regression: s=%q q=%q g=%q", ratingLabel("s"), ratingLabel("q"), ratingLabel("g"))
	}
}

func TestRhinAPIDanbooruEmptyVariantContinuesToValidVariant(t *testing.T) {
	var calls int
	var queries []string
	c := NewClient(ClientOptions{RhinAPI: newRhinAPITestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		queries = append(queries, r.URL.Query().Get("q"))
		if calls == 1 {
			return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[]},"meta":{"provider":"danbooru"}}`), nil
		}
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"items":[
			{"id":"1","title":"safe one","url":"https://danbooru.donmai.us/posts/1","fields":{"image_url":"https://cdn.example/a.jpg","rating":"g","score":1}}
		]},"meta":{"provider":"danbooru"}}`), nil
	})})
	got, err := c.Danbooru(context.Background(), Args{Text: "hatsune miku", Amount: 5, Page: 1}, false)
	if err != nil {
		t.Fatalf("Danbooru: %v", err)
	}
	if len(got) != 1 || got[0].URL != "https://cdn.example/a.jpg" {
		t.Fatalf("result = %+v", got)
	}
	if calls != 3 || len(queries) != 3 {
		t.Fatalf("calls = %d queries=%v, want all 3 multiword variants on valid empty/partial success", calls, queries)
	}
	if queries[0] != "rating:general hatsune_miku" || queries[1] != "rating:general miku_hatsune" {
		t.Fatalf("query variants = %v", queries)
	}
}
