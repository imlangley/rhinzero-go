package download

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func selectTestMedia(kind, format, quality string, size int64, rawURL string) map[string]any {
	return map[string]any{"type": kind, "format": format, "quality": quality, "size": size, "url": rawURL}
}

// TestAPISingleSelectsBestYouTubeVariantOnly prefers the highest 720p-or-lower
// item (mirrors local yt-dlp's cap), and downloads/sends only that variant. If
// no item at or below 720p exists, the selector falls back to the provider's
// highest available quality, still returning one item.
func TestAPISingleSelectsBestYouTubeVariantOnly(t *testing.T) {
	body := apiJSON(t, map[string]any{"data": map[string]any{
		"platform": "youtube", "title": "YT",
		"medias": []any{
			selectTestMedia("video", "mp4", "720p", 2295333, "https://cdn.example/v0"),
			selectTestMedia("video", "mp4", "144p", 351090, "https://cdn.example/v1"),
			selectTestMedia("video", "mp4", "480p", 1440824, "https://cdn.example/v8"),
			selectTestMedia("video", "mp4", "720p", 3043036, "https://cdn.example/v10"),
			selectTestMedia("video", "mp4", "1080p", 6256853, "https://cdn.example/v11"),
		},
	}})
	service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinapiResponse(r, http.StatusOK, body), nil
	})
	var fetched []string
	client := APIClient{
		RhinAPI:  service,
		LookupIP: publicAPILookup,
		Fetch: func(_ context.Context, raw string, _ int64) ([]byte, error) {
			fetched = append(fetched, raw)
			return apiMP4(), nil
		},
	}
	result, err := client.Resolve(context.Background(),
		"https://www.youtube.com/watch?v=dBOd_eVvvIs", PlatformYouTube, ModeVideo, true, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || len(fetched) != 1 || fetched[0] != "https://cdn.example/v10" {
		t.Fatalf("items=%d fetched=%v, want one 720p best variant", len(result.Items), fetched)
	}
	if result.Items[0].Mode != ModeVideo || result.Items[0].Quality != "720p" || result.Items[0].Format != "mp4" {
		t.Fatalf("item = %+v, want 720p mp4 video", result.Items[0])
	}
}

func TestAPISingleSelectsBestAudioVariant(t *testing.T) {
	body := apiJSON(t, map[string]any{"data": map[string]any{
		"platform": "youtube",
		"medias": []any{
			selectTestMedia("audio", "mp3", "128kbps", 1000, "https://cdn.example/a128"),
			selectTestMedia("audio", "mp3", "320kbps", 3000, "https://cdn.example/a320"),
			selectTestMedia("audio", "mp3", "64kbps", 500, "https://cdn.example/a64"),
		},
	}})
	service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinapiResponse(r, http.StatusOK, body), nil
	})
	var fetched []string
	client := APIClient{
		RhinAPI:  service,
		LookupIP: publicAPILookup,
		Fetch: func(_ context.Context, raw string, _ int64) ([]byte, error) {
			fetched = append(fetched, raw)
			return apiMP3(), nil
		},
	}
	result, err := client.Resolve(context.Background(),
		"https://www.youtube.com/watch?v=abc", PlatformYouTube, ModeAudio, true, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || len(fetched) != 1 || fetched[0] != "https://cdn.example/a320" {
		t.Fatalf("items=%d fetched=%v, want the 320kbps audio", len(result.Items), fetched)
	}
	if result.Items[0].Mode != ModeAudio || result.Items[0].Quality != "320kbps" {
		t.Fatalf("item = %+v", result.Items[0])
	}
}

func TestAPISingleVideoDropsBundleCoverAndAudio(t *testing.T) {
	body := apiJSON(t, map[string]any{"data": map[string]any{
		"platform": "tiktok",
		"medias": []any{
			selectTestMedia("image", "png", "cover", 100, "https://cdn.example/cover.png"),
			selectTestMedia("video", "mp4", "hd", 2000, "https://cdn.example/clip.mp4"),
			selectTestMedia("audio", "mp3", "music", 500, "https://cdn.example/music.mp3"),
		},
	}})
	service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinapiResponse(r, http.StatusOK, body), nil
	})
	var fetched []string
	client := APIClient{
		RhinAPI:  service,
		LookupIP: publicAPILookup,
		Fetch: func(_ context.Context, raw string, _ int64) ([]byte, error) {
			fetched = append(fetched, raw)
			return apiMP4(), nil
		},
	}
	result, err := client.Resolve(context.Background(),
		"https://www.tiktok.com/@a/video/1", PlatformTikTok, ModeVideo, true, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || len(fetched) != 1 || fetched[0] != "https://cdn.example/clip.mp4" {
		t.Fatalf("items=%d fetched=%v, want only the video item", len(result.Items), fetched)
	}
	if result.Items[0].Mode != ModeVideo {
		t.Fatalf("item = %+v, want video", result.Items[0])
	}
}

func TestAPIGallerySelectionKeepsEveryItemInOrder(t *testing.T) {
	body := apiJSON(t, map[string]any{"data": map[string]any{
		"platform": "threads",
		"medias": []any{
			selectTestMedia("image", "jpg", "sd", 100, "https://cdn.example/1.jpg"),
			selectTestMedia("image", "jpg", "hd", 200, "https://cdn.example/2.jpg"),
			selectTestMedia("video", "mp4", "hd", 300, "https://cdn.example/3.mp4"),
		},
	}})
	service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinapiResponse(r, http.StatusOK, body), nil
	})
	var fetched []string
	client := APIClient{
		RhinAPI:  service,
		LookupIP: publicAPILookup,
		Fetch: func(_ context.Context, raw string, _ int64) ([]byte, error) {
			fetched = append(fetched, raw)
			if strings.HasSuffix(raw, ".mp4") {
				return apiMP4(), nil
			}
			return apiJPEG(t), nil
		},
	}
	result, err := client.Resolve(context.Background(),
		"https://threads.com/@a/post/1", PlatformThreads, ModeVideo, false, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 3 || len(fetched) != 3 {
		t.Fatalf("items=%d fetched=%v, want all three in provider order", len(result.Items), fetched)
	}
	for i, want := range []string{"https://cdn.example/1.jpg", "https://cdn.example/2.jpg", "https://cdn.example/3.mp4"} {
		if fetched[i] != want {
			t.Fatalf("fetch[%d] = %q, want %q", i, fetched[i], want)
		}
	}
}

func TestSelectAPIRawItemsEdgeCases(t *testing.T) {
	// No item matches the requested mode: the canonical first provider item is
	// kept (single output, never the whole list).
	items := []apiRawItem{
		{mode: ModeImage, url: "https://cdn.example/cover", format: "png", quality: "cover", size: 100},
		{mode: ModeAudio, url: "https://cdn.example/music", format: "mp3", quality: "music", size: 500},
	}
	if got := selectAPIRawItems(items, ModeVideo, "", true); len(got) != 1 || got[0].url != items[0].url {
		t.Fatalf("no-mode-match = %+v, want first item only", got)
	}
	// Only >720p variants exist: choose the highest available (yt-dlp /best
	// fallback), not every variant.
	over := []apiRawItem{
		{mode: ModeVideo, url: "https://cdn.example/1080", format: "mp4", quality: "1080p", size: 1000},
		{mode: ModeVideo, url: "https://cdn.example/1440", format: "mp4", quality: "1440p", size: 2000},
	}
	if got := selectAPIRawItems(over, ModeVideo, "mp4", true); len(got) != 1 || got[0].quality != "1440p" {
		t.Fatalf("over-cap = %+v, want highest fallback", got)
	}
	mixedCap := append([]apiRawItem{}, over...)
	mixedCap = append(mixedCap, apiRawItem{mode: ModeVideo, url: "https://cdn.example/720", format: "mp4", quality: "720p", size: 500})
	if got := selectAPIRawItems(mixedCap, ModeVideo, "mp4", true); len(got) != 1 || got[0].quality != "720p" {
		t.Fatalf("mixed cap = %+v, want best quality within 720p cap", got)
	}
	// Required format is preferred when the provider mixes report labels.
	mixed := []apiRawItem{
		{mode: ModeAudio, url: "https://cdn.example/m4a", format: "m4a", quality: "hd", size: 900},
		{mode: ModeAudio, url: "https://cdn.example/mp3", format: "mp3", quality: "sd", size: 800},
	}
	if got := selectAPIRawItems(mixed, ModeAudio, "mp3", true); len(got) != 1 || got[0].format != "mp3" {
		t.Fatalf("format preference = %+v, want mp3", got)
	}
	if got := selectAPIRawItems(items, ModeImage, "", false); len(got) != 2 {
		t.Fatalf("gallery len = %d, want all items", len(got))
	}
	if apiQualityBitrate("1.5mbps") != 1500 {
		t.Fatalf("bitrate parse = %d, want 1500", apiQualityBitrate("1.5mbps"))
	}
}
