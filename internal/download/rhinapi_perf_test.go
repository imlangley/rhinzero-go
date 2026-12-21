package download

import (
	"context"
	"net/http"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

func mediaPerfDownloadClient(b *testing.B, handler func(*http.Request) (*http.Response, error)) *rhinapi.Client {
	b.Helper()
	c, err := rhinapi.New("https://relay.perf.example", "perf-key", &http.Client{Transport: apiRoundTrip(handler)})
	if err != nil {
		b.Fatalf("rhinapi client: %v", err)
	}
	return c
}

func BenchmarkRhinAPIPerfDownloadResolve(b *testing.B) {
	type dlCase struct {
		name      string
		platform  Platform
		requested MediaMode
		raw       string
		svcBody   string
		media     map[string][]byte
		single    bool
		wantItems int
	}
	cases := []dlCase{
		{
			name: "youtube_video", platform: PlatformYouTube, requested: ModeVideo, single: true,
			raw:     "https://www.youtube.com/watch?v=perf",
			svcBody: `{"data":{"platform":"youtube","title":"YT","medias":[{"type":"video","format":"mp4","quality":"hd","url":"https://cdn.perf.example/y.mp4"}]},"meta":{"provider":"irengcloud"}}`,
			media:   map[string][]byte{"https://cdn.perf.example/y.mp4": apiMP4()}, wantItems: 1,
		},
		{
			name: "youtube_audio", platform: PlatformYouTube, requested: ModeAudio, single: true,
			raw:     "https://www.youtube.com/watch?v=perf",
			svcBody: `{"data":{"platform":"youtube","title":"YT","medias":[{"type":"audio","format":"mp3","quality":"hd","url":"https://cdn.perf.example/y.mp3"}]},"meta":{"provider":"irengcloud"}}`,
			media:   map[string][]byte{"https://cdn.perf.example/y.mp3": apiMP3()}, wantItems: 1,
		},
		{
			name: "tiktok_mixed", platform: PlatformTikTok, requested: ModeVideo,
			raw: "https://www.tiktok.com/@u/video/1",
			svcBody: `{"data":{"platform":"tiktok","medias":[
				{"type":"image","format":"png","quality":"cover","url":"https://cdn.perf.example/t.png"},
				{"type":"video","format":"mp4","quality":"hd","url":"https://cdn.perf.example/t.mp4"},
				{"type":"audio","format":"mp3","quality":"music","url":"https://cdn.perf.example/t.mp3"}
			]},"meta":{"provider":"prexzy"}}`,
			media: map[string][]byte{
				"https://cdn.perf.example/t.png": apiPNG(),
				"https://cdn.perf.example/t.mp4": apiMP4(),
				"https://cdn.perf.example/t.mp3": apiMP3(),
			}, wantItems: 3,
		},
		{
			name: "instagram", platform: PlatformInstagram, requested: ModeVideo, single: true,
			raw:     "https://www.instagram.com/p/perf/",
			svcBody: `{"data":{"platform":"instagram","medias":[{"type":"video","format":"mp4","quality":"hd","url":"https://cdn.perf.example/i.mp4"}]},"meta":{"provider":"prexzy"}}`,
			media:   map[string][]byte{"https://cdn.perf.example/i.mp4": apiMP4()}, wantItems: 1,
		},
		{
			name: "facebook", platform: PlatformFacebook, requested: ModeVideo, single: true,
			raw:     "https://www.facebook.com/watch/?v=1",
			svcBody: `{"data":{"platform":"facebook","medias":[{"type":"video","format":"mp4","quality":"hd","url":"https://cdn.perf.example/f.mp4"}]},"meta":{"provider":"prexzy"}}`,
			media:   map[string][]byte{"https://cdn.perf.example/f.mp4": apiMP4()}, wantItems: 1,
		},
		{
			name: "pinterest", platform: PlatformPinterest, requested: ModeVideo, single: true,
			raw:     "https://pin.it/perf",
			svcBody: `{"data":{"platform":"pinterest","medias":[{"type":"video","format":"mp4","url":"https://cdn.perf.example/p.mp4"}]},"meta":{"provider":"prexzy"}}`,
			media:   map[string][]byte{"https://cdn.perf.example/p.mp4": apiMP4()}, wantItems: 1,
		},
		{
			name: "x_twitter", platform: PlatformX, requested: ModeVideo, single: true,
			raw:     "https://x.com/user/status/1",
			svcBody: `{"data":{"platform":"twitter","medias":[{"type":"video","format":"mp4","url":"https://cdn.perf.example/x.mp4"}]},"meta":{"provider":"prexzy"}}`,
			media:   map[string][]byte{"https://cdn.perf.example/x.mp4": apiMP4()}, wantItems: 1,
		},
		{
			name: "threads_mixed", platform: PlatformThreads, requested: ModeVideo, single: false,
			raw: "https://www.threads.net/@u/post/1",
			svcBody: `{"data":{"platform":"threads","medias":[
				{"type":"image","format":"png","quality":"sd","url":"https://cdn.perf.example/th.png"},
				{"type":"video","format":"mp4","quality":"hd","url":"https://cdn.perf.example/th.mp4"}
			]},"meta":{"provider":"prexzy"}}`,
			media: map[string][]byte{
				"https://cdn.perf.example/th.png": apiPNG(),
				"https://cdn.perf.example/th.mp4": apiMP4(),
			}, wantItems: 2,
		},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			dir := b.TempDir()
			calls := 0
			rh := mediaPerfDownloadClient(b, func(r *http.Request) (*http.Response, error) {
				calls++
				return rhinapiResponse(r, http.StatusOK, []byte(tc.svcBody)), nil
			})
			client := APIClient{
				RhinAPI:  rh,
				LookupIP: publicAPILookup,
				Fetch: func(_ context.Context, raw string, _ int64) ([]byte, error) {
					body, ok := tc.media[raw]
					if !ok {
						return nil, ErrAPINoMedia
					}
					return body, nil
				},
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				res, err := client.Resolve(context.Background(), tc.raw, tc.platform, tc.requested, tc.single, dir)
				if err != nil {
					b.Fatalf("Resolve: %v", err)
				}
				if len(res.Items) != tc.wantItems {
					b.Fatalf("items = %d, want %d", len(res.Items), tc.wantItems)
				}
			}
			b.StopTimer()
			if calls != b.N {
				b.Fatalf("service calls = %d, want %d", calls, b.N)
			}
		})
	}
}

func BenchmarkRhinAPIPerfDownloadPlan(b *testing.B) {
	cases := []struct {
		name     string
		raw      string
		platform Platform
		status   ResolverStatus
	}{
		{"youtube", "https://www.youtube.com/watch?v=1", PlatformYouTube, StatusSupported},
		{"tiktok", "https://www.tiktok.com/@u/video/1", PlatformTikTok, StatusSupported},
		{"instagram", "https://www.instagram.com/p/1/", PlatformInstagram, StatusSupported},
		{"pinterest", "https://pin.it/1", PlatformPinterest, StatusSupported},
		{"threads", "https://www.threads.net/@u/post/1", PlatformThreads, StatusSupported},
		{"mediafire", "https://www.mediafire.com/file/abc/x.pdf/file", PlatformMediaFire, StatusCustomOnly},
		{"spotify", "https://open.spotify.com/track/1", PlatformSpotify, StatusCustomOnly},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			plan := PlanForURL(tc.raw)
			if plan.Platform != tc.platform || plan.Status != tc.status {
				b.Fatalf("plan = %+v, want platform=%s status=%s", plan, tc.platform, tc.status)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_ = PlanForURL(tc.raw)
			}
			b.StopTimer()
		})
	}
}
