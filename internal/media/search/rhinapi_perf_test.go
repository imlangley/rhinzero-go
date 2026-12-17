package search

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

func mediaPerfSearchClient(b *testing.B, handler func(*http.Request) (*http.Response, error)) *Client {
	b.Helper()
	rc, err := rhinapi.New("http://rhinapi.perf.test", "perf-key", &http.Client{
		Transport: rhinAPITestTransport(handler),
	})
	if err != nil {
		b.Fatalf("rhinapi client: %v", err)
	}
	return NewClient(ClientOptions{
		RhinAPI: rc,
		Fetch: func(context.Context, Request) ([]byte, error) {
			return nil, ErrProviderUnavailable
		},
	})
}

func mediaPerfSearchJSON(r *http.Request, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     h,
		Request:    r,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func BenchmarkRhinAPIPerfSearch(b *testing.B) {
	type searchCase struct {
		name    string
		body    string
		call    func(c *Client) (int, error)
		wantOut int
	}
	cases := []searchCase{
		{
			name: "pinterest_image",
			body: `{"data":{"items":[
				{"title":"A","url":"https://example.test/a","fields":{"image_url":"https://cdn.perf.example/a.jpg","source_url":"https://example.test/a"}},
				{"title":"B","url":"https://cdn.perf.example/b.jpg"}
			]},"meta":{"provider":"pinterest"}}`,
			call: func(c *Client) (int, error) {
				out, err := c.Pinterest(context.Background(), "café senja")
				return len(out), err
			}, wantOut: 2,
		},
		{
			name: "google_image",
			body: `{"data":{"items":[
				{"title":"A","url":"https://cdn.perf.example/a.jpg","fields":{"image_url":"https://cdn.perf.example/a.jpg"}}
			]},"meta":{"provider":"google"}}`,
			call: func(c *Client) (int, error) {
				out, err := c.GoogleImages(context.Background(), "café senja")
				return len(out), err
			}, wantOut: 1,
		},
		{
			name: "pinterest_video",
			body: `{"data":{"items":[
				{"title":"Pin One","url":"https://pin.it/one"},
				{"title":"Pin Two","url":"https://pin.it/two"}
			]},"meta":{"provider":"pinterest"}}`,
			call: func(c *Client) (int, error) {
				out, err := c.PinterestVideos(context.Background(), "café senja")
				return len(out), err
			}, wantOut: 2,
		},
		{
			name: "pinterest_video_download",
			body: `{"data":{"platform":"pinterest","url":"https://pin.it/x","medias":[
				{"type":"audio","format":"mp3","url":"https://cdn.perf.example/a.mp3"},
				{"type":"video","format":"mp4","url":"https://cdn.perf.example/v.mp4"}
			]}}`,
			call: func(c *Client) (int, error) {
				u, err := c.PinterestVideoDownload(context.Background(), "https://pin.it/x")
				if u == "" {
					return 0, err
				}
				return 1, err
			}, wantOut: 1,
		},
		{
			name: "safebooru",
			body: `{"data":{"items":[
				{"title":"Post","url":"https://safebooru.org/index.php?page=post&s=view&id=1",
				 "fields":{"rating":"0","image_url":"https://cdn.perf.example/s.jpg","sample_url":"https://cdn.perf.example/sample.jpg","id":"1"}}
			]},"meta":{"provider":"safebooru"}}`,
			call: func(c *Client) (int, error) {
				out, err := c.Safebooru(context.Background(), Args{Text: "genshin", Amount: 1, Page: 1})
				return len(out), err
			}, wantOut: 1,
		},
		{
			name: "danbooru",
			body: `{"data":{"items":[
				{"id":"1","title":"Post","url":"https://danbooru.donmai.us/posts/1",
				 "fields":{"rating":"g","image_url":"https://cdn.perf.example/d.jpg"}}
			]},"meta":{"provider":"danbooru"}}`,
			call: func(c *Client) (int, error) {
				out, err := c.Danbooru(context.Background(), Args{Text: "genshin", Amount: 1, Page: 1}, false)
				return len(out), err
			}, wantOut: 1,
		},
		{
			name: "waifu_random",
			body: `{"data":{"source":"waifu","items":[
				{"image_url":"https://cdn.waifu.im/a.png","url":"https://example.test/a",
				 "fields":{"source":"waifu","artist":"Artist A","id":"1","nsfw":false}}
			],"returned":1},"meta":{"provider":"waifu-im"}}`,
			call: func(c *Client) (int, error) {
				out, err := c.WaifuIm(context.Background(), Args{Text: "waifu", Amount: 1}, false)
				return len(out), err
			}, wantOut: 1,
		},
		{
			name: "neko_random",
			body: `{"data":{"source":"neko","items":[
				{"image_url":"https://cdn.nekosapi.com/a.webp","url":"https://example.test/a",
				 "fields":{"source":"neko","rating":"safe","artist":"Artist N"}}
			],"returned":1},"meta":{"provider":"nekosapi"}}`,
			call: func(c *Client) (int, error) {
				out, err := c.Neko(context.Background(), Args{Amount: 1})
				return len(out), err
			}, wantOut: 1,
		},
		{
			name: "openverse",
			body: `{"data":{"items":[
				{"title":"Orange sunset","url":"https://example.test/page",
				 "fields":{"image_url":"https://cdn.perf.example/sunset.jpg","source_url":"https://example.test/page","provider":"flickr","license":"by-nc-sa","license_version":"2.0","mature":false}}
			]},"meta":{"provider":"openverse"}}`,
			call: func(c *Client) (int, error) {
				out, err := c.Openverse(context.Background(), Args{Text: "sunset", Amount: 1, Page: 1})
				return len(out), err
			}, wantOut: 1,
		},
		{
			name: "anime_identify",
			body: `{"data":{"items":[
				{"id":"21","title":"ep1.mkv","poster":"https://cdn.perf.example/poster.png","url":"https://cdn.perf.example/anim.mp4",
				 "fields":{"filename":"ep1.mkv","episode":1,"similarity":0.93,"anilist":21}}
			]},"meta":{"provider":"trace-moe"}}`,
			call: func(c *Client) (int, error) {
				out, err := c.TraceMoe(context.Background(), []byte("probe-bytes"))
				return len(out), err
			}, wantOut: 1,
		},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			calls := 0
			c := mediaPerfSearchClient(b, func(r *http.Request) (*http.Response, error) {
				calls++
				return mediaPerfSearchJSON(r, tc.body), nil
			})
			b.Cleanup(c.Close)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				n, err := tc.call(c)
				if err != nil {
					b.Fatalf("provider: %v", err)
				}
				if n != tc.wantOut {
					b.Fatalf("results = %d, want %d", n, tc.wantOut)
				}
			}
			b.StopTimer()
			if calls != b.N {
				b.Fatalf("service calls = %d, want %d", calls, b.N)
			}
		})
	}
}
