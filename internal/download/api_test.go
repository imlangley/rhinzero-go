package download

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net"
	"net/http"
	"strings"
	"testing"
)

type apiFetchCall struct {
	url      string
	maxBytes int64
}

func publicAPILookup(context.Context, string) ([]net.IP, error) {
	return []net.IP{net.ParseIP("93.184.216.34")}, nil
}

func apiJPEG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func apiMP4() []byte  { return []byte("\x00\x00\x00\x18ftypmp42isommp42") }
func apiMP3() []byte  { return []byte("ID3\x03\x00\x00\x00\x00\x00\x00frame") }
func apiHTML() []byte { return []byte("<html>not media</html>") }

func apiClient(t *testing.T, rawByURL map[string][]byte, calls *[]apiFetchCall) APIClient {
	t.Helper()
	return APIClient{
		BaseURL:  "https://relay.example",
		Key:      "fixture-key",
		LookupIP: publicAPILookup,
		Fetch: func(ctx context.Context, raw string, maxBytes int64) ([]byte, error) {
			if calls != nil {
				*calls = append(*calls, apiFetchCall{url: raw, maxBytes: maxBytes})
			}
			if body, ok := rawByURL[raw]; ok {
				return body, nil
			}
			for prefix, body := range rawByURL {
				if strings.HasPrefix(raw, prefix) {
					return body, nil
				}
			}
			return nil, ErrAPIBadResponse
		},
	}
}

func apiJSON(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestAPIClientPlatformShapes(t *testing.T) {
	jpeg := apiJPEG(t)
	for _, tc := range []struct {
		name      string
		platform  Platform
		requested MediaMode
		response  []byte
		media     []byte
		wantMode  MediaMode
		wantItems int
		wantTitle string
		wantUser  string
	}{
		{
			name: "youtube mp4", platform: PlatformYouTube, requested: ModeVideo,
			response: apiJSON(t, map[string]any{"data": map[string]any{"dlink": "https://cdn.example/y.mp4", "title": "YT"}}),
			media:    apiMP4(), wantMode: ModeVideo, wantItems: 1, wantTitle: "YT",
		},
		{
			name: "youtube mp3", platform: PlatformYouTube, requested: ModeAudio,
			response: apiJSON(t, map[string]any{"data": map[string]any{"downloadUrl": "https://cdn.example/y.mp3", "uploader": "chan"}}),
			media:    apiMP3(), wantMode: ModeAudio, wantItems: 1, wantUser: "chan",
		},
		{
			name: "tiktok image", platform: PlatformTikTok,
			response: apiJSON(t, map[string]any{"data": map[string]any{
				"type": "image", "media": []any{map[string]any{"url": "https://cdn.example/t1.jpg"}, map[string]any{"url": "https://cdn.example/t2.jpg"}},
				"author": map[string]any{"nickname": "@tik"}, "stats": map[string]any{"diggCount": 12, "playCount": 34},
			}}),
			media: jpeg, wantMode: ModeImage, wantItems: 2, wantUser: "@tik",
		},
		{
			name: "tiktok video + audio", platform: PlatformTikTok,
			response: apiJSON(t, map[string]any{"data": map[string]any{
				"title": "TT", "video": map[string]any{"url": "https://cdn.example/t.mp4"},
				"audio": map[string]any{"url": "https://cdn.example/t.mp3"},
			}}),
			media: apiMP4(), wantMode: ModeVideo, wantItems: 2, wantTitle: "TT",
		},
		{
			name: "facebook", platform: PlatformFacebook,
			response: apiJSON(t, map[string]any{"data": map[string]any{
				"urls": map[string]any{"hd": "https://cdn.example/f.mp4"}, "title": "FB",
			}}),
			media: apiMP4(), wantMode: ModeVideo, wantItems: 1, wantTitle: "FB",
		},
		{
			name: "instagram mixed", platform: PlatformInstagram,
			response: apiJSON(t, map[string]any{"data": map[string]any{
				"content": []any{
					map[string]any{"url": "https://cdn.example/i1.mp4", "type": "video"},
					map[string]any{"url": "https://cdn.example/i2.jpg"},
				},
				"accountName": "@ig", "likes": 9,
			}}),
			media: apiMP4(), wantMode: ModeVideo, wantItems: 2, wantUser: "@ig",
		},
		{
			name: "pinterest", platform: PlatformPinterest,
			response: apiJSON(t, map[string]any{"data": map[string]any{
				"videos": map[string]any{"x": map[string]any{"url": "https://cdn.example/p.mp4"}}, "title": "PIN",
			}}),
			media: apiMP4(), wantMode: ModeVideo, wantItems: 1, wantTitle: "PIN",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := []apiFetchCall{}
			bodyByURL := map[string][]byte{"https://relay.example/api/": tc.response}
			// endpoint detection uses prefix; map prefix covers every platform path.
			bodyByURL["https://relay.example"] = tc.response
			client := apiClient(t, bodyByURL, &calls)
			client.Fetch = func(ctx context.Context, raw string, maxBytes int64) ([]byte, error) {
				calls = append(calls, apiFetchCall{url: raw, maxBytes: maxBytes})
				if strings.Contains(raw, "/api/") && !strings.Contains(raw, "cdn.example") {
					return tc.response, nil
				}
				if strings.Contains(raw, ".jpg") {
					return jpeg, nil
				}
				if strings.Contains(raw, ".mp3") {
					return apiMP3(), nil
				}
				return tc.media, nil
			}
			result, err := client.Resolve(context.Background(), "https://source.example/post", tc.platform, tc.requested, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Items) != tc.wantItems || result.Items[0].Mode != tc.wantMode {
				t.Fatalf("items = %+v", result.Items)
			}
			if result.Metadata.Title != tc.wantTitle || result.Metadata.Uploader != tc.wantUser {
				t.Fatalf("metadata = %+v", result.Metadata)
			}
			for _, item := range result.Items {
				if _, err := ReadMediaMetadata(item.Path); err == nil {
					t.Fatalf("API item %s got an info-json sidecar unexpectedly", item.Path)
				}
			}
			if len(calls) < 2 {
				t.Fatalf("fetch calls = %d, want JSON + media", len(calls))
			}
		})
	}
}

func TestAPIClientRejectsBadEnvelopeAndMedia(t *testing.T) {
	for _, tc := range []struct {
		name string
		body []byte
		want error
	}{
		{"invalid json", []byte("{"), ErrAPIBadResponse},
		{"oversized json", []byte(strings.Repeat("x", maxAPIJSONBytes+1)), ErrAPIBadResponse},
		{"no data with msg", []byte(`{"msg":"post private"}`), ErrAPINoMedia},
		{"empty data", []byte(`{"data":null,"message":"private"}`), ErrAPINoMedia},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := apiClient(t, map[string][]byte{"https://relay.example": tc.body}, nil)
			_, err := client.Resolve(context.Background(), "https://source.example/post", PlatformTikTok, ModeVideo, t.TempDir())
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if tc.name == "no data with msg" && !strings.Contains(err.Error(), "post private") {
				t.Fatalf("provider message lost: %v", err)
			}
		})
	}

	client := apiClient(t, nil, nil)
	client.Fetch = func(ctx context.Context, raw string, maxBytes int64) ([]byte, error) {
		if strings.Contains(raw, "/api/") {
			return apiJSON(t, map[string]any{"data": map[string]any{"dlink": "https://cdn.example/x.mp4"}}), nil
		}
		return apiHTML(), nil
	}
	if _, err := client.Resolve(context.Background(), "https://source.example/post", PlatformYouTube, ModeVideo, t.TempDir()); !errors.Is(err, ErrAPIMediaRejected) {
		t.Fatalf("magic mismatch err = %v", err)
	}
}

// A media-fetch failure must keep its transport cause: a 429 during
// materialization is still a rate limit, not an opaque "media rejected".
func TestAPIClientMediaFetchKeepsCause(t *testing.T) {
	client := apiClient(t, nil, nil)
	client.Fetch = func(_ context.Context, raw string, _ int64) ([]byte, error) {
		if strings.Contains(raw, "/api/") {
			return apiJSON(t, map[string]any{"data": map[string]any{"dlink": "https://cdn.example/x.mp4"}}), nil
		}
		return nil, fmt.Errorf("%w: HTTP 429", ErrRateLimited)
	}
	_, err := client.Resolve(context.Background(), "https://source.example/post", PlatformYouTube, ModeVideo, t.TempDir())
	if !errors.Is(err, ErrAPIMediaRejected) || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrAPIMediaRejected + ErrRateLimited", err)
	}
}

func TestAPIClientRejectsPrivateMediaURLBeforeFetch(t *testing.T) {
	calls := []apiFetchCall{}
	client := apiClient(t, nil, &calls)
	client.Fetch = func(ctx context.Context, raw string, maxBytes int64) ([]byte, error) {
		calls = append(calls, apiFetchCall{url: raw, maxBytes: maxBytes})
		if strings.Contains(raw, "/api/") {
			return apiJSON(t, map[string]any{"data": map[string]any{"dlink": "http://127.0.0.1/private.mp4"}}), nil
		}
		t.Fatalf("private URL was fetched: %s", raw)
		return nil, nil
	}
	_, err := client.Resolve(context.Background(), "https://source.example/post", PlatformYouTube, ModeVideo, t.TempDir())
	if !errors.Is(err, ErrAPINoMedia) || len(calls) != 1 {
		t.Fatalf("err = %v, fetch calls = %+v", err, calls)
	}
}

type apiRoundTrip func(*http.Request) (*http.Response, error)

func (f apiRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAPIFetchBytesClassifiesTransientAndPermanentStatuses(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{
		{http.StatusServiceUnavailable, ErrAPITransient},
		{http.StatusInternalServerError, ErrAPITransient},
		{http.StatusTooManyRequests, ErrRateLimited},
		{http.StatusNotFound, ErrAPIBadResponse},
	} {
		client := APIClient{
			LookupIP: publicAPILookup,
			HTTPClient: &http.Client{Transport: apiRoundTrip(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: http.NoBody, Request: r}, nil
			})},
		}
		_, err := client.fetchBytes(context.Background(), "https://relay.example/api/x", 1024)
		if !errors.Is(err, tc.want) {
			t.Errorf("HTTP %d err = %v, want %v", tc.status, err, tc.want)
		}
	}
}

func TestAPIPlatformSupportMatrix(t *testing.T) {
	for _, tc := range []struct {
		platform Platform
		want     bool
	}{
		{PlatformYouTube, true}, {PlatformTikTok, true}, {PlatformFacebook, true},
		{PlatformInstagram, true}, {PlatformPinterest, true},
		{PlatformSoundCloud, false},
		{PlatformBandcamp, false}, {PlatformMixcloud, false}, {PlatformReddit, false}, {PlatformX, false}, {PlatformSpotify, false},
	} {
		if got := APIPlatformSupported(tc.platform); got != tc.want {
			t.Errorf("APIPlatformSupported(%s) = %v, want %v", tc.platform, got, tc.want)
		}
	}
}
