package commands

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

func withDownloadAPI(t *testing.T, deps *Deps, body []byte, mediaByURL map[string][]byte) (apiCalls, mediaCalls *int32) {
	t.Helper()
	var apiN, mediaN int32
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&apiN, 1)
		return rhinAPIJSONResponse(r, http.StatusOK, string(body)), nil
	}))
	prev := newDownloadAPI
	newDownloadAPI = func(client *rhinapi.Client) downloadAPIResolver {
		return &download.APIClient{
			RhinAPI: client,
			Fetch: func(_ context.Context, raw string, _ int64) ([]byte, error) {
				atomic.AddInt32(&mediaN, 1)
				data, ok := mediaByURL[raw]
				if !ok {
					return nil, download.ErrAPINoMedia
				}
				return data, nil
			},
			LookupIP: func(context.Context, string) ([]net.IP, error) {
				return []net.IP{net.ParseIP("93.184.216.34")}, nil
			},
		}
	}
	t.Cleanup(func() { newDownloadAPI = prev })
	return &apiN, &mediaN
}

// TestYouTubeAPIFallbackSendsSingleBestVariant proves a multi-variant API
// fallback result (the live 2026-12-21 shape) materializes and sends only the
// single best 720p video, not an album of every format variant.
func TestYouTubeAPIFallbackSendsSingleBestVariant(t *testing.T) {
	const bestURL = "https://cdn.example/v10"
	body := canonicalDownloadJSON(t, map[string]any{
		"platform": "youtube", "title": "One Video",
		"medias": []any{
			map[string]any{"type": "video", "format": "mp4", "quality": "144p", "size": 351090, "url": "https://cdn.example/v1"},
			map[string]any{"type": "video", "format": "mp4", "quality": "1080p", "size": 6256853, "url": "https://cdn.example/v11"},
			map[string]any{"type": "video", "format": "mp4", "quality": "720p", "size": 3043036, "url": bestURL},
		},
	})
	exec := &engineExec{run: func(int, download.ExecOptions) error { return download.ErrNoMedia }}
	media := &fakeMedia{}
	d := engineDeps(t, exec, nil, media, nil)
	apiN, mediaN := withDownloadAPI(t, d, body, map[string][]byte{bestURL: threadsTestMP4})

	if err := d.downloadAndSend(context.Background(), "chat", "m1",
		"https://www.youtube.com/watch?v=dBOd_eVvvIs", planForCommand("ytmp4")); err != nil {
		t.Fatalf("downloadAndSend: %v", err)
	}
	if atomic.LoadInt32(apiN) != 1 || atomic.LoadInt32(mediaN) != 1 {
		t.Fatalf("API calls=%d media fetches=%d, want 1/1 (single best variant only)",
			atomic.LoadInt32(apiN), atomic.LoadInt32(mediaN))
	}
	if len(media.videos) != 1 || len(media.images) != 0 || len(media.audios) != 0 {
		t.Fatalf("sends images=%d videos=%d audios=%d, want one video and no album",
			len(media.images), len(media.videos), len(media.audios))
	}
	if got := len(exec.snapshot()); got != 1 {
		t.Fatalf("local CLI calls=%d, want one before API fallback", got)
	}
}

func TestYouTubeMP3APIFallbackSendsSingleBestAudioDocument(t *testing.T) {
	const bestURL = "https://cdn.example/a320"
	body := canonicalDownloadJSON(t, map[string]any{
		"platform": "youtube", "title": "One MP3",
		"medias": []any{
			map[string]any{"type": "audio", "format": "mp3", "quality": "128kbps", "size": 1000, "url": "https://cdn.example/a128"},
			map[string]any{"type": "audio", "format": "mp3", "quality": "320kbps", "size": 3000, "url": bestURL},
			map[string]any{"type": "video", "format": "mp4", "quality": "720p", "size": 5000, "url": "https://cdn.example/v720"},
		},
	})
	exec := &engineExec{run: func(int, download.ExecOptions) error { return download.ErrNoMedia }}
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	d := engineDeps(t, exec, nil, media, nil)
	payload := []byte("ID3one-mp3")
	apiN, mediaN := withDownloadAPI(t, d, body, map[string][]byte{bestURL: payload})
	if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=synthetic", planForCommand("ytmp3")); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(apiN) != 1 || atomic.LoadInt32(mediaN) != 1 {
		t.Fatalf("API calls=%d media fetches=%d, want exactly one best audio", atomic.LoadInt32(apiN), atomic.LoadInt32(mediaN))
	}
	if len(media.docs) != 1 || len(media.audios)+len(media.videos)+len(media.images) != 0 {
		t.Fatalf("sends docs=%d audio=%d video=%d image=%d, want one MP3 document", len(media.docs), len(media.audios), len(media.videos), len(media.images))
	}
	if doc := media.docs[0]; doc.mime != "audio/mpeg" || !strings.HasSuffix(doc.name, ".mp3") || string(doc.data) != string(payload) {
		t.Fatalf("MP3 document name=%q mime=%q bytes=%d", doc.name, doc.mime, len(doc.data))
	}
	if calls := len(exec.snapshot()); calls != 1 {
		t.Fatalf("local CLI calls=%d, want one before fallback", calls)
	}
}
