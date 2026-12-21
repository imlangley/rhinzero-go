package download

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

func apiPNG() []byte { return []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR") }
func apiGIF() []byte { return []byte("GIF89a\x01\x00\x01\x00") }
func apiWebP() []byte {
	return []byte("RIFF\x1a\x00\x00\x00WEBPVP8 \x00\x00\x00\x00")
}
func apiOgg() []byte { return []byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00") }
func apiM4A() []byte {
	return []byte("\x00\x00\x00\x18ftypM4A \x00\x00\x00\x00M4A mp42isom")
}
func apiAAC() []byte { return []byte{0xFF, 0xF1, 0x50, 0x80, 0x02, 0x1F, 0xFC} }

func rhinapiTestClient(t *testing.T, handler func(*http.Request) (*http.Response, error)) *rhinapi.Client {
	t.Helper()
	client, err := rhinapi.New("https://relay.example", "fixture-key", &http.Client{Transport: apiRoundTrip(handler)})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func rhinapiResponse(r *http.Request, status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode:    status,
		ContentLength: int64(len(body)),
		Header:        make(http.Header),
		Body:          io.NopCloser(bytes.NewReader(body)),
		Request:       r,
	}
}

func rhinapiDownloadJSON(t *testing.T, data any, provider string) []byte {
	t.Helper()
	env := map[string]any{"data": data}
	if provider != "" {
		env["meta"] = map[string]any{"provider": provider, "request_id": "req-test"}
	}
	return apiJSON(t, env)
}

func TestRhinAPIDownloadYouTubeAudioAndVideo(t *testing.T) {
	for _, tc := range []struct {
		name        string
		requested   MediaMode
		wantFormat  string
		mediaType   string
		mediaFormat string
		body        []byte
		wantMode    MediaMode
		wantExt     string
		wantMime    string
	}{
		{
			name: "video", requested: ModeVideo, wantFormat: "mp4",
			mediaType: "video", mediaFormat: "mp4", body: apiMP4(),
			wantMode: ModeVideo, wantExt: ".mp4", wantMime: "video/mp4",
		},
		{
			name: "audio", requested: ModeAudio, wantFormat: "mp3",
			mediaType: "audio", mediaFormat: "mp3", body: apiMP3(),
			wantMode: ModeAudio, wantExt: ".mp3", wantMime: "audio/mpeg",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int32
			var gotPath string
			var gotQuery url.Values
			var gotAuth string
			service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
				atomic.AddInt32(&calls, 1)
				gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.Query(), r.Header.Get("Authorization")
				body := rhinapiDownloadJSON(t, map[string]any{
					"platform": "youtube",
					"title":    "YT Title",
					"duration": "125",
					"medias": []any{map[string]any{
						"type": tc.mediaType, "format": tc.mediaFormat, "quality": "hd",
						"url": "https://cdn.example/y",
					}},
					"fields": map[string]any{
						"author":     "chan",
						"statistics": "play_count=10,digg_count=2",
						"source":     "irengcloud",
					},
				}, "irengcloud")
				return rhinapiResponse(r, http.StatusOK, body), nil
			})
			mediaCalls := 0
			client := APIClient{
				RhinAPI:  service,
				LookupIP: publicAPILookup,
				Fetch: func(context.Context, string, int64) ([]byte, error) {
					mediaCalls++
					return tc.body, nil
				},
			}
			result, err := client.Resolve(context.Background(), "https://www.youtube.com/watch?v=abc", PlatformYouTube, tc.requested, true, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if gotPath != "/v1/download/social" {
				t.Fatalf("path = %q", gotPath)
			}
			if gotQuery.Get("platform") != "youtube" || gotQuery.Get("url") != "https://www.youtube.com/watch?v=abc" ||
				gotQuery.Get("format") != tc.wantFormat {
				t.Fatalf("query = %v", gotQuery)
			}
			if gotQuery.Has("key") || gotAuth != "Bearer fixture-key" {
				t.Fatalf("credential wire: query=%v auth=%q", gotQuery, gotAuth)
			}
			if atomic.LoadInt32(&calls) != 1 || mediaCalls != 1 {
				t.Fatalf("service calls=%d media calls=%d", calls, mediaCalls)
			}
			if len(result.Items) != 1 {
				t.Fatalf("items = %+v", result.Items)
			}
			item := result.Items[0]
			if item.Mode != tc.wantMode || item.Format != tc.mediaFormat || item.Quality != "hd" ||
				!strings.HasSuffix(item.FileName, tc.wantExt) || item.MimeType != tc.wantMime {
				t.Fatalf("item = %+v", item)
			}
			if result.Source != "irengcloud" {
				t.Fatalf("source = %q", result.Source)
			}
			meta := result.Metadata
			if meta.Title != "YT Title" || meta.Uploader != "chan" || meta.Duration != 125 ||
				meta.ViewCount != 10 || meta.LikeCount != 2 || meta.Platform != PlatformYouTube ||
				meta.FileSize != int64(len(tc.body)) {
				t.Fatalf("metadata = %+v", meta)
			}
			if got, err := os.ReadFile(item.Path); err != nil || !bytes.Equal(got, tc.body) {
				t.Fatalf("staged bytes err=%v len=%d", err, len(got))
			}
			if _, err := ReadMediaMetadata(item.Path); err == nil {
				t.Fatalf("API item %s got an info-json sidecar unexpectedly", item.Path)
			}
		})
	}
}

func TestRhinAPIDownloadPlatformsAndMediaOrder(t *testing.T) {
	jpeg := apiJPEG(t)
	mp4, mp3 := apiMP4(), apiMP3()
	media := func(kind, format, quality, rawURL string) map[string]any {
		return map[string]any{"type": kind, "format": format, "quality": quality, "url": rawURL}
	}
	for _, tc := range []struct {
		name       string
		platform   Platform
		wantParam  string
		medias     []any
		bodies     map[string][]byte
		wantModes  []MediaMode
		wantFormat []string
		wantQual   []string
		wantExt    []string
		wantMime   []string
	}{
		{
			name: "tiktok carousel and audio", platform: PlatformTikTok, wantParam: "tiktok",
			medias: []any{
				media("image", "jpg", "cover", "https://cdn.example/tt-1"),
				media("video", "mp4", "hd", "https://cdn.example/tt-2"),
				media("audio", "mp3", "music", "https://cdn.example/tt-3"),
			},
			bodies: map[string][]byte{
				"https://cdn.example/tt-1": jpeg,
				"https://cdn.example/tt-2": mp4,
				"https://cdn.example/tt-3": mp3,
			},
			wantModes:  []MediaMode{ModeImage, ModeVideo, ModeAudio},
			wantFormat: []string{"jpg", "mp4", "mp3"},
			wantQual:   []string{"cover", "hd", "music"},
			wantExt:    []string{".jpg", ".mp4", ".mp3"},
			wantMime:   []string{"image/jpeg", "video/mp4", "audio/mpeg"},
		},
		{
			name: "instagram mixed", platform: PlatformInstagram, wantParam: "instagram",
			medias: []any{
				media("video", "mp4", "hd", "https://cdn.example/ig-1"),
				media("image", "jpg", "sd", "https://cdn.example/ig-2"),
			},
			bodies: map[string][]byte{
				"https://cdn.example/ig-1": mp4,
				"https://cdn.example/ig-2": jpeg,
			},
			wantModes:  []MediaMode{ModeVideo, ModeImage},
			wantFormat: []string{"mp4", "jpg"},
			wantQual:   []string{"hd", "sd"},
			wantExt:    []string{".mp4", ".jpg"},
			wantMime:   []string{"video/mp4", "image/jpeg"},
		},
		{
			name: "facebook", platform: PlatformFacebook, wantParam: "facebook",
			medias:     []any{media("video", "mp4", "hd", "https://cdn.example/fb")},
			bodies:     map[string][]byte{"https://cdn.example/fb": mp4},
			wantModes:  []MediaMode{ModeVideo},
			wantFormat: []string{"mp4"},
			wantQual:   []string{"hd"},
			wantExt:    []string{".mp4"},
			wantMime:   []string{"video/mp4"},
		},
		{
			name: "pinterest", platform: PlatformPinterest, wantParam: "pinterest",
			medias:     []any{media("video", "mp4", "", "https://cdn.example/pin")},
			bodies:     map[string][]byte{"https://cdn.example/pin": mp4},
			wantModes:  []MediaMode{ModeVideo},
			wantFormat: []string{"mp4"},
			wantQual:   []string{""},
			wantExt:    []string{".mp4"},
			wantMime:   []string{"video/mp4"},
		},
		{
			name: "x maps to twitter", platform: PlatformX, wantParam: "twitter",
			medias:     []any{media("image", "jpg", "", "https://cdn.example/x")},
			bodies:     map[string][]byte{"https://cdn.example/x": jpeg},
			wantModes:  []MediaMode{ModeImage},
			wantFormat: []string{"jpg"},
			wantQual:   []string{""},
			wantExt:    []string{".jpg"},
			wantMime:   []string{"image/jpeg"},
		},
		{
			name: "threads mixed carousel", platform: PlatformThreads, wantParam: "threads",
			medias: []any{
				media("image", "jpg", "sd", "https://cdn.example/th-1"),
				media("video", "mp4", "hd", "https://cdn.example/th-2"),
				media("audio", "mp3", "music", "https://cdn.example/th-3"),
			},
			bodies: map[string][]byte{
				"https://cdn.example/th-1": jpeg,
				"https://cdn.example/th-2": mp4,
				"https://cdn.example/th-3": mp3,
			},
			wantModes:  []MediaMode{ModeImage, ModeVideo, ModeAudio},
			wantFormat: []string{"jpg", "mp4", "mp3"},
			wantQual:   []string{"sd", "hd", "music"},
			wantExt:    []string{".jpg", ".mp4", ".mp3"},
			wantMime:   []string{"image/jpeg", "video/mp4", "audio/mpeg"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotQuery url.Values
			service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
				gotQuery = r.URL.Query()
				body := rhinapiDownloadJSON(t, map[string]any{
					"platform": tc.wantParam,
					"medias":   tc.medias,
				}, "prexzy")
				return rhinapiResponse(r, http.StatusOK, body), nil
			})
			client := APIClient{
				RhinAPI:  service,
				LookupIP: publicAPILookup,
				Fetch: func(_ context.Context, raw string, _ int64) ([]byte, error) {
					body, ok := tc.bodies[raw]
					if !ok {
						return nil, ErrAPINoMedia
					}
					return body, nil
				},
			}
			result, err := client.Resolve(context.Background(), "https://source.example/post", tc.platform, ModeVideo, false, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if gotQuery.Get("platform") != tc.wantParam || gotQuery.Get("url") != "https://source.example/post" {
				t.Fatalf("query = %v", gotQuery)
			}
			if gotQuery.Has("format") {
				t.Fatalf("non-YouTube platform sent format: %v", gotQuery)
			}
			if len(result.Items) != len(tc.wantModes) {
				t.Fatalf("items = %+v", result.Items)
			}
			for i, item := range result.Items {
				if item.Mode != tc.wantModes[i] || item.Format != tc.wantFormat[i] ||
					item.Quality != tc.wantQual[i] || !strings.HasSuffix(item.FileName, tc.wantExt[i]) ||
					item.MimeType != tc.wantMime[i] {
					t.Fatalf("item[%d] = %+v", i, item)
				}
			}
			if result.Source != "prexzy" {
				t.Fatalf("source = %q", result.Source)
			}
		})
	}
}

func TestRhinAPIDownloadMetadataPlaceholdersAndIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name      string
		data      map[string]any
		provider  string
		wantTitle string
		wantUser  string
		wantSize  int64
		wantSrc   string
	}{
		{
			name: "service credit is not an author or title",
			data: map[string]any{
				"platform": "tiktok",
				"title":    "by rhinzu",
				"medias":   []any{map[string]any{"type": "video", "format": "mp4", "url": "https://cdn.example/mf"}},
				"fields":   map[string]any{"title": "by rhinzu", "author": "by rhinzu", "source": "yasirpedia"},
			},
			wantSrc: "yasirpedia",
		},
		{
			name: "real upstream metadata wins",
			data: map[string]any{
				"platform": "tiktok",
				"title":    "Real Title",
				"duration": "42.5",
				"medias":   []any{map[string]any{"type": "video", "format": "mp4", "url": "https://cdn.example/tt"}},
				"fields": map[string]any{
					"title": "by rhinzu", "author": "Real Author",
					"statistics": "play_count=1200,digg_count=34",
					"filesize":   "12345",
				},
			},
			provider:  "irengcloud",
			wantTitle: "Real Title",
			wantUser:  "Real Author",
			wantSize:  12345,
			wantSrc:   "irengcloud",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
				return rhinapiResponse(r, http.StatusOK, rhinapiDownloadJSON(t, tc.data, tc.provider)), nil
			})
			body := apiMP4()
			client := APIClient{
				RhinAPI:  service,
				LookupIP: publicAPILookup,
				Fetch:    func(context.Context, string, int64) ([]byte, error) { return body, nil },
			}
			result, err := client.Resolve(context.Background(), "https://source.example/post", PlatformTikTok, ModeVideo, false, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			wantSize := tc.wantSize
			if wantSize == 0 {
				wantSize = int64(len(body))
			}
			if result.Metadata.Title != tc.wantTitle || result.Metadata.Uploader != tc.wantUser ||
				result.Metadata.FileSize != wantSize || result.Source != tc.wantSrc {
				t.Fatalf("metadata=%+v source=%q", result.Metadata, result.Source)
			}
			if tc.wantTitle == "" && (result.Metadata.Duration != 0 || result.Metadata.ViewCount != 0 || result.Metadata.LikeCount != 0) {
				t.Fatalf("incomplete metadata fabricated: %+v", result.Metadata)
			}
		})
	}
}

func TestRhinAPIDownloadUnconfiguredAndUnsupportedPlatform(t *testing.T) {
	_, err := (APIClient{LookupIP: publicAPILookup}).Resolve(
		context.Background(), "https://source.example/post", PlatformYouTube, ModeVideo, true, t.TempDir())
	if !errors.Is(err, ErrAPINoEndpoint) || !errors.Is(err, rhinapi.ErrNotConfigured) {
		t.Fatalf("unconfigured err = %v, want ErrAPINoEndpoint + ErrNotConfigured", err)
	}
	var calls int32
	service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		return nil, errors.New("must not be called")
	})
	for _, platform := range []Platform{PlatformSpotify, PlatformSoundCloud, PlatformUnknown} {
		_, err := (APIClient{RhinAPI: service, LookupIP: publicAPILookup}).Resolve(
			context.Background(), "https://source.example/post", platform, ModeVideo, true, t.TempDir())
		if !errors.Is(err, ErrAPINoEndpoint) {
			t.Fatalf("%s err = %v, want ErrAPINoEndpoint", platform, err)
		}
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatalf("unsupported platform reached service %d times", calls)
	}
}

func TestRhinAPIDownloadErrorContract(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body       []byte
		wantErr    error
		wantCode   string
		wantStatus int
	}{
		{
			name: "invalid json", status: http.StatusOK, body: []byte("{"),
			wantErr: ErrAPIBadResponse, wantCode: "invalid_response", wantStatus: http.StatusOK,
		},
		{
			name: "empty data", status: http.StatusOK, body: []byte(`{"data":null,"meta":{}}`),
			wantErr: ErrAPIBadResponse, wantCode: "invalid_response", wantStatus: http.StatusOK,
		},
		{
			name: "oversized json", status: http.StatusOK,
			body:    []byte(`{"data":{"title":"` + strings.Repeat("a", maxAPIJSONBytes) + `"}}`),
			wantErr: ErrAPIBadResponse, wantCode: "response_too_large", wantStatus: http.StatusOK,
		},
		{
			name: "rate limited", status: http.StatusTooManyRequests,
			body:    []byte(`{"error":{"code":"rate_limited","retryable":true}}`),
			wantErr: ErrRateLimited, wantCode: "rate_limited", wantStatus: http.StatusTooManyRequests,
		},
		{
			name: "upstream unavailable", status: http.StatusServiceUnavailable,
			body:    []byte(`{"error":{"code":"upstream_unavailable","retryable":true}}`),
			wantErr: ErrAPITransient, wantCode: "upstream_unavailable", wantStatus: http.StatusServiceUnavailable,
		},
		{
			name: "invalid request", status: http.StatusBadRequest,
			body:    []byte(`{"error":{"code":"invalid_request","retryable":false}}`),
			wantErr: ErrAPIBadResponse, wantCode: "invalid_request", wantStatus: http.StatusBadRequest,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int32
			service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
				atomic.AddInt32(&calls, 1)
				return rhinapiResponse(r, tc.status, tc.body), nil
			})
			mediaCalls := 0
			client := APIClient{
				RhinAPI:  service,
				LookupIP: publicAPILookup,
				Fetch: func(context.Context, string, int64) ([]byte, error) {
					mediaCalls++
					return nil, errors.New("must not be called")
				},
			}
			_, err := client.Resolve(context.Background(), "https://source.example/post", PlatformTikTok, ModeVideo, true, t.TempDir())
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			var apiErr *rhinapi.Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("err = %v, want *rhinapi.Error reachable", err)
			}
			if apiErr.Code != tc.wantCode || apiErr.Status != tc.wantStatus {
				t.Fatalf("rhinapi error = %+v, want code=%s status=%d", apiErr, tc.wantCode, tc.wantStatus)
			}
			if atomic.LoadInt32(&calls) != 1 || mediaCalls != 0 {
				t.Fatalf("service calls=%d media calls=%d (no API retry/media)", calls, mediaCalls)
			}
		})
	}

	t.Run("no media", func(t *testing.T) {
		service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
			return rhinapiResponse(r, http.StatusOK, rhinapiDownloadJSON(t, map[string]any{
				"platform": "tiktok", "medias": []any{},
			}, "irengcloud")), nil
		})
		_, err := (APIClient{RhinAPI: service, LookupIP: publicAPILookup}).Resolve(
			context.Background(), "https://source.example/post", PlatformTikTok, ModeVideo, true, t.TempDir())
		if !errors.Is(err, ErrAPINoMedia) {
			t.Fatalf("err = %v, want ErrAPINoMedia", err)
		}
	})
}

func TestRhinAPIDownloadCancelPreservesCause(t *testing.T) {
	started := make(chan struct{})
	service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	_, err := (APIClient{RhinAPI: service, LookupIP: publicAPILookup}).Resolve(
		ctx, "https://source.example/post", PlatformTikTok, ModeVideo, true, t.TempDir())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled preserved", err)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "transport_error" {
		t.Fatalf("err = %v, want *rhinapi.Error transport_error preserved", err)
	}
}

func TestRhinAPIDownloadMediaBytesAndFormat(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mediaType  string
		mediaFmt   string
		rawURL     string
		body       []byte
		wantMode   MediaMode
		wantExt    string
		wantMime   string
		wantFormat string
	}{
		{
			name: "ogg not guessed from mp3 url", mediaType: "audio", mediaFmt: "",
			rawURL: "https://cdn.example/track.mp3", body: apiOgg(),
			wantMode: ModeAudio, wantExt: ".ogg", wantMime: "audio/ogg", wantFormat: "",
		},
		{
			name: "m4a not relabeled mp3", mediaType: "audio", mediaFmt: "m4a",
			rawURL: "https://cdn.example/track.mp3", body: apiM4A(),
			wantMode: ModeAudio, wantExt: ".m4a", wantMime: "audio/mp4", wantFormat: "m4a",
		},
		{
			name: "ogg reported", mediaType: "audio", mediaFmt: "ogg",
			rawURL: "https://cdn.example/a", body: apiOgg(),
			wantMode: ModeAudio, wantExt: ".ogg", wantMime: "audio/ogg", wantFormat: "ogg",
		},
		{
			name: "mp3 reported", mediaType: "audio", mediaFmt: "mp3",
			rawURL: "https://cdn.example/a", body: apiMP3(),
			wantMode: ModeAudio, wantExt: ".mp3", wantMime: "audio/mpeg", wantFormat: "mp3",
		},
		{
			name: "png preserved", mediaType: "image", mediaFmt: "png",
			rawURL: "https://cdn.example/a.jpg", body: apiPNG(),
			wantMode: ModeImage, wantExt: ".png", wantMime: "image/png", wantFormat: "png",
		},
		{
			name: "gif preserved", mediaType: "image", mediaFmt: "gif",
			rawURL: "https://cdn.example/a.jpg", body: apiGIF(),
			wantMode: ModeImage, wantExt: ".gif", wantMime: "image/gif", wantFormat: "gif",
		},
		{
			name: "webp preserved", mediaType: "image", mediaFmt: "webp",
			rawURL: "https://cdn.example/a.jpg", body: apiWebP(),
			wantMode: ModeImage, wantExt: ".webp", wantMime: "image/webp", wantFormat: "webp",
		},
		{
			name: "unknown type checked from bytes", mediaType: "", mediaFmt: "",
			rawURL: "https://cdn.example/file", body: apiMP4(),
			wantMode: ModeVideo, wantExt: ".mp4", wantMime: "video/mp4", wantFormat: "",
		},
		{
			name: "unknown type M4A detected audio", mediaType: "", mediaFmt: "",
			rawURL: "https://cdn.example/audio", body: apiM4A(),
			wantMode: ModeAudio, wantExt: ".m4a", wantMime: "audio/mp4", wantFormat: "",
		},
		{
			name: "aac reported", mediaType: "audio", mediaFmt: "aac",
			rawURL: "https://cdn.example/audio", body: apiAAC(),
			wantMode: ModeAudio, wantExt: ".aac", wantMime: "audio/aac", wantFormat: "aac",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
				return rhinapiResponse(r, http.StatusOK, rhinapiDownloadJSON(t, map[string]any{
					"platform": "tiktok",
					"medias": []any{map[string]any{
						"type": tc.mediaType, "format": tc.mediaFmt, "url": tc.rawURL,
					}},
				}, "irengcloud")), nil
			})
			client := APIClient{
				RhinAPI:  service,
				LookupIP: publicAPILookup,
				Fetch:    func(context.Context, string, int64) ([]byte, error) { return tc.body, nil },
			}
			result, err := client.Resolve(context.Background(), "https://source.example/post", PlatformTikTok, ModeVideo, true, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Items) != 1 {
				t.Fatalf("items = %+v", result.Items)
			}
			item := result.Items[0]
			if item.Mode != tc.wantMode || !strings.HasSuffix(item.FileName, tc.wantExt) ||
				item.MimeType != tc.wantMime || item.Format != tc.wantFormat {
				t.Fatalf("item = %+v", item)
			}
		})
	}
}

func TestRhinAPIDownloadMP3RecognitionRejectsAAC(t *testing.T) {
	if apiIsMP3Frame(apiAAC()) {
		t.Fatal("AAC ADTS frame accepted as MP3")
	}
	if apiIsMP3Frame([]byte{0xFF, 0xF9, 0x50, 0x80}) {
		t.Fatal("AAC ADTS F9 sync accepted as MP3")
	}
	if !apiIsMP3Frame([]byte{0xFF, 0xFB, 0x90, 0x64}) {
		t.Fatal("valid MPEG Layer III frame rejected")
	}
}

func TestRhinAPIDownloadAACNotRelabeledMP3(t *testing.T) {
	service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinapiResponse(r, http.StatusOK, rhinapiDownloadJSON(t, map[string]any{
			"platform": "tiktok",
			"medias": []any{map[string]any{
				"type": "audio", "format": "aac", "url": "https://cdn.example/track.mp3",
			}},
		}, "irengcloud")), nil
	})
	client := APIClient{
		RhinAPI:  service,
		LookupIP: publicAPILookup,
		Fetch:    func(context.Context, string, int64) ([]byte, error) { return apiAAC(), nil },
	}
	result, err := client.Resolve(context.Background(), "https://source.example/post", PlatformTikTok, ModeVideo, true, t.TempDir())
	if err != nil {
		if !errors.Is(err, ErrAPIMediaRejected) {
			t.Fatalf("err = %v, want ErrAPIMediaRejected or safe AAC result", err)
		}
		return
	}
	item := result.Items[0]
	if item.MimeType == "audio/mpeg" || strings.HasSuffix(item.FileName, ".mp3") {
		t.Fatalf("AAC relabeled as MP3: %+v", item)
	}
}

func TestRhinAPIDownloadRejectsDeclaredFormatByteMismatch(t *testing.T) {
	service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinapiResponse(r, http.StatusOK, rhinapiDownloadJSON(t, map[string]any{
			"platform": "tiktok",
			"medias": []any{map[string]any{
				"type": "audio", "format": "mp3", "url": "https://cdn.example/track.mp3",
			}},
		}, "irengcloud")), nil
	})
	client := APIClient{
		RhinAPI:  service,
		LookupIP: publicAPILookup,
		Fetch:    func(context.Context, string, int64) ([]byte, error) { return apiOgg(), nil },
	}
	dir := t.TempDir()
	_, err := client.Resolve(context.Background(), "https://source.example/post", PlatformTikTok, ModeVideo, true, dir)
	if !errors.Is(err, ErrAPIMediaRejected) {
		t.Fatalf("err = %v, want ErrAPIMediaRejected for declared mp3 with Ogg bytes", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("mismatched bytes left staged files: %v", entries)
	}
}

func TestRhinAPIDownloadYouTubeRequestedFormatByteMismatch(t *testing.T) {
	service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinapiResponse(r, http.StatusOK, rhinapiDownloadJSON(t, map[string]any{
			"platform": "youtube",
			"medias": []any{map[string]any{
				"type": "audio", "format": "", "url": "https://cdn.example/track",
			}},
		}, "irengcloud")), nil
	})
	client := APIClient{
		RhinAPI:  service,
		LookupIP: publicAPILookup,
		Fetch:    func(context.Context, string, int64) ([]byte, error) { return apiOgg(), nil },
	}
	dir := t.TempDir()
	_, err := client.Resolve(context.Background(), "https://www.youtube.com/watch?v=abc", PlatformYouTube, ModeAudio, true, dir)
	if !errors.Is(err, ErrAPIMediaRejected) {
		t.Fatalf("err = %v, want ErrAPIMediaRejected for requested mp3 with Ogg bytes", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("mismatched bytes left staged files: %v", entries)
	}
}

func TestRhinAPIDownloadMediaRejections(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     []byte
		fetchErr error
		want     []error
	}{
		{name: "html payload", body: apiHTML(), want: []error{ErrAPIMediaRejected}},
		{name: "empty payload", body: nil, want: []error{ErrAPIMediaRejected}},
		{name: "media 429 keeps cause", fetchErr: fmt.Errorf("%w: HTTP 429", ErrRateLimited), want: []error{ErrAPIMediaRejected, ErrRateLimited}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
				return rhinapiResponse(r, http.StatusOK, rhinapiDownloadJSON(t, map[string]any{
					"platform": "tiktok",
					"medias":   []any{map[string]any{"type": "video", "format": "mp4", "url": "https://cdn.example/x"}},
				}, "irengcloud")), nil
			})
			client := APIClient{
				RhinAPI:  service,
				LookupIP: publicAPILookup,
				Fetch: func(context.Context, string, int64) ([]byte, error) {
					return tc.body, tc.fetchErr
				},
			}
			_, err := client.Resolve(context.Background(), "https://source.example/post", PlatformTikTok, ModeVideo, true, t.TempDir())
			for _, want := range tc.want {
				if !errors.Is(err, want) {
					t.Fatalf("err = %v, want %v", err, want)
				}
			}
		})
	}
}

func TestRhinAPIDownloadMediaPublicURLAndNoBearer(t *testing.T) {
	var metadataAuth string
	var metadataQuery url.Values
	service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
		metadataAuth, metadataQuery = r.Header.Get("Authorization"), r.URL.Query()
		return rhinapiResponse(r, http.StatusOK, rhinapiDownloadJSON(t, map[string]any{
			"platform": "tiktok",
			"medias":   []any{map[string]any{"type": "video", "format": "mp4", "url": "https://cdn.example/x.mp4"}},
		}, "irengcloud")), nil
	})
	var mediaAuth string
	var mediaQuery url.Values
	var mediaUA string
	mediaCalls := 0
	client := APIClient{
		RhinAPI:  service,
		LookupIP: publicAPILookup,
		HTTPClient: &http.Client{Transport: apiRoundTrip(func(r *http.Request) (*http.Response, error) {
			mediaCalls++
			mediaAuth = r.Header.Get("Authorization")
			mediaUA = r.Header.Get("User-Agent")
			mediaQuery = r.URL.Query()
			return rhinapiResponse(r, http.StatusOK, apiMP4()), nil
		})},
	}
	result, err := client.Resolve(context.Background(), "https://source.example/post", PlatformTikTok, ModeVideo, true, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || mediaCalls != 1 {
		t.Fatalf("items=%+v mediaCalls=%d", result.Items, mediaCalls)
	}
	if metadataAuth != "Bearer fixture-key" || metadataQuery.Has("key") {
		t.Fatalf("metadata credential: auth=%q query=%v", metadataAuth, metadataQuery)
	}
	if mediaAuth != "" || mediaQuery.Has("key") || mediaUA == "" {
		t.Fatalf("media leaked credential: auth=%q query=%v ua=%q", mediaAuth, mediaQuery, mediaUA)
	}
}

func TestRhinAPIDownloadRejectsPrivateMediaURLBeforeFetch(t *testing.T) {
	var metadataCalls int32
	service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&metadataCalls, 1)
		return rhinapiResponse(r, http.StatusOK, rhinapiDownloadJSON(t, map[string]any{
			"platform": "tiktok",
			"medias":   []any{map[string]any{"type": "video", "format": "mp4", "url": "http://127.0.0.1/private.mp4"}},
		}, "irengcloud")), nil
	})
	var mediaCalls int32
	client := APIClient{
		RhinAPI:  service,
		LookupIP: publicAPILookup,
		Fetch: func(context.Context, string, int64) ([]byte, error) {
			atomic.AddInt32(&mediaCalls, 1)
			return nil, errors.New("private URL was fetched")
		},
	}
	_, err := client.Resolve(context.Background(), "https://source.example/post", PlatformTikTok, ModeVideo, true, t.TempDir())
	if !errors.Is(err, ErrAPINoMedia) || atomic.LoadInt32(&metadataCalls) != 1 || atomic.LoadInt32(&mediaCalls) != 0 {
		t.Fatalf("err=%v metadataCalls=%d mediaCalls=%d", err, metadataCalls, mediaCalls)
	}
}

func TestRhinAPIDownloadCapsMediaItems(t *testing.T) {
	medias := make([]any, 0, maxAPIMediaItems+1)
	for i := 0; i < maxAPIMediaItems+1; i++ {
		medias = append(medias, map[string]any{
			"type": "video", "format": "mp4", "url": fmt.Sprintf("https://cdn.example/v%02d.mp4", i),
		})
	}
	service := rhinapiTestClient(t, func(r *http.Request) (*http.Response, error) {
		return rhinapiResponse(r, http.StatusOK, rhinapiDownloadJSON(t, map[string]any{
			"platform": "tiktok", "medias": medias,
		}, "irengcloud")), nil
	})
	var mediaCalls int32
	client := APIClient{
		RhinAPI:  service,
		LookupIP: publicAPILookup,
		Fetch: func(context.Context, string, int64) ([]byte, error) {
			atomic.AddInt32(&mediaCalls, 1)
			return apiMP4(), nil
		},
	}
	result, err := client.Resolve(context.Background(), "https://source.example/post", PlatformTikTok, ModeVideo, false, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != maxAPIMediaItems || atomic.LoadInt32(&mediaCalls) != maxAPIMediaItems {
		t.Fatalf("items=%d mediaCalls=%d, want cap %d", len(result.Items), mediaCalls, maxAPIMediaItems)
	}
}
