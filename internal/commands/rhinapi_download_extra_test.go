package commands

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func canonicalDownloadJSON(t *testing.T, data map[string]any) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"data": data,
		"meta": map[string]any{"provider": "synthetic", "request_id": "req-extra"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func setExtraRhinAPIJSON(t *testing.T, deps *Deps, status int, body []byte) *int32 {
	t.Helper()
	var calls int32
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/download/social" {
			t.Errorf("RhinAPI request = %s %s, want GET /v1/download/social", r.Method, r.URL.Path)
		}
		return rhinAPIJSONResponse(r, status, string(body)), nil
	}))
	return &calls
}

func setExtraRhinAPITrap(t *testing.T, deps *Deps) *int32 {
	t.Helper()
	var calls int32
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(*http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		return nil, errors.New("RhinAPI must not be called")
	}))
	return &calls
}

func requireRhinAPIError(t *testing.T, err error, code string) {
	t.Helper()
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want *rhinapi.Error reachable", err)
	}
	if code != "" && apiErr.Code != code {
		t.Fatalf("rhinapi error code = %q, want %q", apiErr.Code, code)
	}
}

func TestSpotifyQueryIsClarifiedNotCalledInvalidLink(t *testing.T) {
	media := &fakeMedia{}
	deps := extraDeps(t, media)
	apiCalls := 0
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		apiCalls++
		return rhinAPIJSONResponse(r, http.StatusInternalServerError, `{"error":{"code":"internal_error"}}`), nil
	}))
	cc, msgr := extraCommandContext("spotify", "", "a sorrowful reunion")
	err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "butuh link lagu Spotify") {
		t.Fatalf("spotify query err = %v, want link-only usage hint", err)
	}
	if apiCalls != 0 || len(msgr.replies) != 0 || len(media.audios) != 0 {
		t.Fatalf("query must fail before work: api=%d replies=%d audio=%d", apiCalls, len(msgr.replies), len(media.audios))
	}
}

func TestRhinAPIDownloadExtraSpotifyCanonicalWireAndCard(t *testing.T) {
	media := &fakeMedia{}
	deps := extraDeps(t, media)
	sender := &pickerTestSender{}
	deps.InteractiveSender = sender
	var apiCalls int32
	var gotPath string
	var gotQuery url.Values
	var gotAuth string
	body := canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify",
		"url":      "https://open.spotify.com/track/x",
		"title":    "Lagu",
		"duration": "999",
		"medias": []any{map[string]any{
			"type": "audio", "format": "mp3", "url": "https://cdn.example/audio.mp3",
		}},
		"fields": map[string]any{
			"title":              "Lagu",
			"author":             "A, B",
			"album_name":         "Album",
			"album_release_date": "2024-01-01",
			"track_popularity":   "77",
			"track_url":          "https://open.spotify.com/track/x",
			"track_duration":     "125",
		},
	})
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&apiCalls, 1)
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.Query(), r.Header.Get("Authorization")
		return rhinAPIJSONResponse(r, http.StatusOK, string(body)), nil
	}))
	mediaCalls := 0
	withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		mediaCalls++
		if rawURL != "https://cdn.example/audio.mp3" {
			t.Errorf("media fetch URL = %q", rawURL)
		}
		return []byte("ID3audio-body"), nil
	})

	raw := "https://open.spotify.com/track/x"
	cc, msgr := extraCommandContext("spotify", "", raw)
	if err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc); err != nil {
		t.Fatalf("spotify: %v", err)
	}
	if atomic.LoadInt32(&apiCalls) != 1 || mediaCalls != 1 {
		t.Fatalf("API calls=%d media calls=%d, want one each", apiCalls, mediaCalls)
	}
	if gotPath != "/v1/download/social" || gotQuery.Get("platform") != "spotify" ||
		gotQuery.Get("url") != raw || gotQuery.Has("format") || gotQuery.Has("key") {
		t.Fatalf("RhinAPI request path=%q query=%v", gotPath, gotQuery)
	}
	if gotAuth != "Bearer synthetic-rhinapi-key" {
		t.Fatalf("Authorization = %q, want RhinAPI bearer", gotAuth)
	}
	if len(media.audios) != 1 || string(media.audios[0]) != "ID3audio-body" {
		t.Fatalf("audio not sent: %v", media.audios)
	}
	if len(sender.sent) != 1 || len(msgr.replies) != 0 {
		t.Fatal("expected a single native Spotify card alongside audio")
	}
	msg := sender.sent[0].msg
	if catalogInteractive(t, msg).GetHeader().GetTitle() != "Spotify" {
		t.Fatal("wrong Spotify title")
	}
	var record pickerTestMessenger
	record.native = append(record.native, msg)
	info := record.result(t, []string{"*Lagu*: Lagu", "*Penyanyi*: A, B", "*Album*: Album", "*Rilis*: 1 Januari 2024", "*Durasi*: 2:05", "*Popularitas*: 77", raw})
	for _, leak := range []string{"by rhinzu", "synthetic-rhinapi-key", "key="} {
		if strings.Contains(info, leak) {
			t.Fatalf("info card leaked %q:\n%s", leak, info)
		}
	}
}

func TestRhinAPIDownloadExtraSpotifyDurationFallbackAndMissingFields(t *testing.T) {
	t.Run("canonical duration fallback seconds", func(t *testing.T) {
		media := &fakeMedia{}
		deps := extraDeps(t, media)
		data := canonicalDownloadJSON(t, map[string]any{
			"platform": "spotify",
			"title":    "Lagu",
			"duration": "125",
			"medias": []any{map[string]any{
				"type": "audio", "format": "mp3", "url": "https://cdn.example/a.mp3",
			}},
			"fields": map[string]any{"title": "Lagu", "author": "A"},
		})
		setExtraRhinAPIJSON(t, deps, http.StatusOK, data)
		withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
			return []byte("ID3audio-body"), nil
		})
		cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
		if err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc); err != nil {
			t.Fatal(err)
		}
		info := msgr.replies[len(msgr.replies)-1]
		if !strings.Contains(info, "*Durasi*: 2:05") {
			t.Fatalf("canonical duration fallback missing:\n%s", info)
		}
	})

	t.Run("missing fields are omitted instead of dashes", func(t *testing.T) {
		media := &fakeMedia{}
		deps := extraDeps(t, media)
		data := canonicalDownloadJSON(t, map[string]any{
			"platform": "spotify",
			"title":    "by rhinzu",
			"duration": "",
			"medias": []any{map[string]any{
				"type": "audio", "format": "mp3", "url": "https://cdn.example/a.mp3",
			}},
			"fields": map[string]any{
				"title": "by rhinzu", "author": "by rhinzu",
			},
		})
		setExtraRhinAPIJSON(t, deps, http.StatusOK, data)
		withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
			return []byte("ID3audio-body"), nil
		})
		cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
		if err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc); err != nil {
			t.Fatal(err)
		}
		info := msgr.replies[len(msgr.replies)-1]
		if !strings.Contains(info, "*Spotify*") {
			t.Fatalf("missing SPOTIFY header:\n%s", info)
		}
		for _, want := range []string{"*Lagu*: -", "*Penyanyi*: -", "*Album*: -", "*Rilis*: -", "*Durasi*: -", "*Popularitas*: -", "*Link*: -"} {
			if strings.Contains(info, want) {
				t.Fatalf("missing metadata rendered placeholder %q:\n%s", want, info)
			}
		}
		for _, bad := range []string{"by rhinzu", "0:00", "*Durasi*: 0"} {
			if strings.Contains(info, bad) {
				t.Fatalf("missing metadata rendered false value %q:\n%s", bad, info)
			}
		}
	})
}

func TestRhinAPIDownloadExtraSpotifyCandidateSelectionAndFormat(t *testing.T) {
	t.Run("first audio candidate wins and flac stays flac", func(t *testing.T) {
		media := &captionDocMedia{docReactMedia: &docReactMedia{fakeMedia: &fakeMedia{}}}
		deps := extraDeps(t, media)
		flacURL := "https://cdn.example/stream"
		data := canonicalDownloadJSON(t, map[string]any{
			"platform": "spotify",
			"title":    "Track",
			"duration": "125",
			"medias": []any{
				map[string]any{"type": "video", "format": "mp4", "url": "https://cdn.example/video.mp4"},
				map[string]any{"type": "audio", "format": "flac", "url": flacURL},
				map[string]any{"type": "audio", "format": "mp3", "url": "https://cdn.example/later.mp3"},
			},
			"fields": map[string]any{"title": "Track", "author": "A", "track_duration": "125"},
		})
		apiCalls := setExtraRhinAPIJSON(t, deps, http.StatusOK, data)
		withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
			if rawURL != flacURL {
				t.Fatalf("media fetch URL = %q, want first audio %q", rawURL, flacURL)
			}
			return []byte("fLaC\x00\x00fixture"), nil
		})
		cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
		if err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc); err != nil {
			t.Fatal(err)
		}
		file, ok := media.lastCaption()
		if !ok || file.fileName != "Track.flac" || file.mime != "audio/flac" {
			t.Fatalf("document = %+v ok=%v, want Track.flac audio/flac", file, ok)
		}
		if atomic.LoadInt32(apiCalls) != 1 || msgr.lastReact() != download.ReactSuccess {
			t.Fatalf("API calls=%d reaction=%q", *apiCalls, msgr.lastReact())
		}
	})

	t.Run("unknown media type is fetched and byte validated", func(t *testing.T) {
		media := &fakeMedia{}
		deps := extraDeps(t, media)
		unknownURL := "https://cdn.example/stream"
		data := canonicalDownloadJSON(t, map[string]any{
			"platform": "spotify",
			"title":    "Track",
			"duration": "125",
			"medias": []any{
				map[string]any{"type": "video", "format": "mp4", "url": "https://cdn.example/video.mp4"},
				map[string]any{"type": "", "format": "", "url": unknownURL},
			},
			"fields": map[string]any{"title": "Track", "author": "A"},
		})
		setExtraRhinAPIJSON(t, deps, http.StatusOK, data)
		withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
			if rawURL != unknownURL {
				t.Fatalf("media fetch URL = %q, want unknown candidate %q", rawURL, unknownURL)
			}
			return []byte("ID3audio-body"), nil
		})
		cc, _ := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
		if err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc); err != nil {
			t.Fatal(err)
		}
		if len(media.audios) != 1 {
			t.Fatalf("unknown-type audio candidate not sent: %v", media.audios)
		}
	})
}

func TestRhinAPIDownloadExtraSpotifyNilClientUsageBeforeFetch(t *testing.T) {
	deps := extraDeps(t, &fakeMedia{})
	deps.RhinAPI = nil
	fetchCalls := 0
	withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
		fetchCalls++
		return nil, errors.New("fetch must not be called")
	})
	cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc)
	wantUsageError(t, err, "spotify")
	if fetchCalls != 0 || len(msgr.reacts) != 0 {
		t.Fatalf("fetchCalls=%d reacts=%v, want none before fetch", fetchCalls, msgr.reacts)
	}
}

func TestRhinAPIDownloadExtraSpotifyErrorsAndPrivateURL(t *testing.T) {
	t.Run("provider error keeps rhinapi cause and no replay", func(t *testing.T) {
		deps := extraDeps(t, &fakeMedia{})
		apiCalls := setExtraRhinAPIJSON(t, deps, http.StatusTooManyRequests,
			[]byte(`{"error":{"code":"rate_limited","retryable":true}}`))
		fetchCalls := 0
		withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			return nil, errors.New("fetch must not be called")
		})
		cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
		err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc)
		requireRhinAPIError(t, err, "rate_limited")
		if atomic.LoadInt32(apiCalls) != 1 || fetchCalls != 0 || msgr.lastReact() != download.ReactError || !cc.MediaFailed() {
			t.Fatalf("API calls=%d fetchCalls=%d reaction=%q failed=%t", *apiCalls, fetchCalls, msgr.lastReact(), cc.MediaFailed())
		}
	})

	for _, tc := range []struct {
		name string
		url  string
	}{
		{name: "private literal", url: "http://127.0.0.1/audio.mp3"},
		{name: "credentialed url", url: "https://user:pass@cdn.example/audio.mp3"},
	} {
		t.Run("private media url fails closed "+tc.name, func(t *testing.T) {
			deps := extraDeps(t, &fakeMedia{})
			data := canonicalDownloadJSON(t, map[string]any{
				"platform": "spotify",
				"title":    "Track",
				"medias": []any{map[string]any{
					"type": "audio", "format": "mp3", "url": tc.url,
				}},
			})
			setExtraRhinAPIJSON(t, deps, http.StatusOK, data)
			fetchCalls := 0
			withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
				fetchCalls++
				return nil, errors.New("private media URL must not be fetched")
			})
			cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
			err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc)
			if !errors.Is(err, download.ErrURLRejected) {
				t.Fatalf("err = %v, want ErrURLRejected", err)
			}
			if fetchCalls != 0 || len(msgr.replies) != 0 || msgr.lastReact() != download.ReactError {
				t.Fatalf("fetchCalls=%d replies=%d reaction=%q", fetchCalls, len(msgr.replies), msgr.lastReact())
			}
		})
	}
}

func TestRhinAPIDownloadExtraMediaFirePrimarySuccessSkipsGateway(t *testing.T) {
	media := &docReactMedia{fakeMedia: &fakeMedia{}}
	deps := extraDeps(t, media)
	apiCalls := setExtraRhinAPITrap(t, deps)
	link := "https://download2392.mediafire.com/abc/file.zip"
	page := mediaFireFixture(link, "paket.zip")
	fetchCalls := 0
	withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		fetchCalls++
		if rawURL == "https://www.mediafire.com/file/abc/x" {
			return page, nil
		}
		return []byte("PK\x03\x04fixture"), nil
	})
	cc, msgr := extraCommandContext("mediafire", "", "https://www.mediafire.com/file/abc/x")
	if err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(apiCalls) != 0 || fetchCalls != 2 {
		t.Fatalf("gateway calls=%d fetchCalls=%d, want 0/2", *apiCalls, fetchCalls)
	}
	doc, ok := media.lastDoc()
	if !ok || doc.fileName != "paket.zip" || doc.mime != "application/zip" {
		t.Fatalf("doc=%+v ok=%v", doc, ok)
	}
	if msgr.lastReact() != download.ReactSuccess {
		t.Fatalf("reaction=%q", msgr.lastReact())
	}
}

func TestRhinAPIDownloadExtraMediaFireFallbackEligibleDocument(t *testing.T) {
	t.Run("page read failure falls back to pdf document", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		raw := "https://www.mediafire.com/file/abc/x"
		pdfURL := "https://download.mediafire.com/abc/laporan.bin"
		body := canonicalDownloadJSON(t, map[string]any{
			"platform": "mediafire",
			"title":    "by rhinzu",
			"medias": []any{map[string]any{
				"type": "video", "format": "mp4", "url": pdfURL,
			}},
			"fields": map[string]any{"title": "Laporan", "filesize": "12345"},
		})
		var apiCalls int32
		var gotQuery url.Values
		var gotAuth string
		deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			atomic.AddInt32(&apiCalls, 1)
			gotQuery, gotAuth = r.URL.Query(), r.Header.Get("Authorization")
			return rhinAPIJSONResponse(r, http.StatusOK, string(body)), nil
		}))
		var fetches []string
		withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
			fetches = append(fetches, rawURL)
			switch rawURL {
			case raw:
				return nil, errors.New("page read failed")
			case pdfURL:
				return []byte("%PDF-1.4\nbody"), nil
			}
			return nil, errors.New("unexpected fetch")
		})
		cc, msgr := extraCommandContext("mediafire", "", raw)
		if err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc); err != nil {
			t.Fatal(err)
		}
		if atomic.LoadInt32(&apiCalls) != 1 || len(fetches) != 2 {
			t.Fatalf("API calls=%d fetches=%v, want one API and page+media", apiCalls, fetches)
		}
		if gotQuery.Get("platform") != "mediafire" || gotQuery.Get("url") != raw ||
			gotQuery.Has("format") || gotQuery.Has("key") || gotAuth != "Bearer synthetic-rhinapi-key" {
			t.Fatalf("RhinAPI query=%v auth=%q", gotQuery, gotAuth)
		}
		doc, ok := media.lastDoc()
		if !ok || doc.fileName != "Laporan.pdf" || doc.mime != "application/pdf" ||
			string(doc.data) != "%PDF-1.4\nbody" {
			t.Fatalf("doc=%+v ok=%v", doc, ok)
		}
		if msgr.lastReact() != download.ReactSuccess {
			t.Fatalf("reaction=%q", msgr.lastReact())
		}
	})

	t.Run("parse failure falls back to zip and derives name", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		raw := "https://www.mediafire.com/file/abc/x"
		zipURL := "https://download.mediafire.com/abc/archive.zip"
		body := canonicalDownloadJSON(t, map[string]any{
			"platform": "mediafire",
			"title":    "by rhinzu",
			"medias": []any{map[string]any{
				"type": "", "format": "", "url": zipURL,
			}},
			"fields": map[string]any{"title": "by rhinzu"},
		})
		apiCalls := setExtraRhinAPIJSON(t, deps, http.StatusOK, body)
		zipBytes := validZip(t)
		fetchCalls := 0
		withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			if rawURL == raw {
				return []byte("<html>no download button</html>"), nil
			}
			if rawURL == zipURL {
				return zipBytes, nil
			}
			return nil, errors.New("unexpected fetch")
		})
		cc, msgr := extraCommandContext("mediafire", "", raw)
		if err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc); err != nil {
			t.Fatal(err)
		}
		if atomic.LoadInt32(apiCalls) != 1 || fetchCalls != 2 {
			t.Fatalf("API calls=%d fetchCalls=%d", *apiCalls, fetchCalls)
		}
		doc, ok := media.lastDoc()
		if !ok || doc.fileName != "archive.zip" || doc.mime != "application/zip" {
			t.Fatalf("doc=%+v ok=%v", doc, ok)
		}
		if msgr.lastReact() != download.ReactSuccess {
			t.Fatalf("reaction=%q", msgr.lastReact())
		}
	})

	t.Run("reported oversize rejects before media fetch", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		raw := "https://www.mediafire.com/file/abc/x"
		body := canonicalDownloadJSON(t, map[string]any{
			"platform": "mediafire",
			"medias": []any{map[string]any{
				"type": "", "format": "", "url": "https://download.mediafire.com/abc/big.pdf",
			}},
			"fields": map[string]any{"filesize": "900 MB"},
		})
		setExtraRhinAPIJSON(t, deps, http.StatusOK, body)
		fetchCalls := 0
		withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			if rawURL != raw {
				t.Fatalf("media fetched despite reported oversize: %s", rawURL)
			}
			return nil, errors.New("page read failed")
		})
		cc, msgr := extraCommandContext("mediafire", "", raw)
		err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
		if !errors.Is(err, download.ErrFileTooLarge) {
			t.Fatalf("err = %v, want ErrFileTooLarge", err)
		}
		if fetchCalls != 1 || len(media.docs) != 0 || msgr.lastReact() != download.ReactError {
			t.Fatalf("fetchCalls=%d docs=%d reaction=%q", fetchCalls, len(media.docs), msgr.lastReact())
		}
	})

	t.Run("unknown bytes are octet not fake video", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		raw := "https://www.mediafire.com/file/abc/x"
		docURL := "https://download.mediafire.com/abc/blob.bin"
		body := canonicalDownloadJSON(t, map[string]any{
			"platform": "mediafire",
			"medias": []any{map[string]any{
				"type": "video", "format": "mp4", "url": docURL,
			}},
			"fields": map[string]any{"title": "Blob.bin"},
		})
		setExtraRhinAPIJSON(t, deps, http.StatusOK, body)
		withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
			if rawURL == raw {
				return nil, errors.New("page read failed")
			}
			return []byte("plain-document-bytes"), nil
		})
		cc, _ := extraCommandContext("mediafire", "", raw)
		if err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc); err != nil {
			t.Fatal(err)
		}
		doc, ok := media.lastDoc()
		if !ok || doc.fileName != "Blob.bin" || doc.mime != "application/octet-stream" {
			t.Fatalf("doc=%+v ok=%v, want octet document", doc, ok)
		}
	})

	t.Run("private media url fails closed without fetch", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		raw := "https://www.mediafire.com/file/abc/x"
		body := canonicalDownloadJSON(t, map[string]any{
			"platform": "mediafire",
			"medias": []any{map[string]any{
				"type": "", "format": "", "url": "http://127.0.0.1/private.pdf",
			}},
		})
		apiCalls := setExtraRhinAPIJSON(t, deps, http.StatusOK, body)
		fetchCalls := 0
		withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			if rawURL != raw {
				t.Fatalf("private fallback URL fetched: %s", rawURL)
			}
			return nil, errors.New("page read failed")
		})
		cc, msgr := extraCommandContext("mediafire", "", raw)
		err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
		if !errors.Is(err, download.ErrURLRejected) {
			t.Fatalf("err = %v, want ErrURLRejected", err)
		}
		if atomic.LoadInt32(apiCalls) != 1 || fetchCalls != 1 || len(media.docs) != 0 ||
			msgr.lastReact() != download.ReactError {
			t.Fatalf("API calls=%d fetchCalls=%d docs=%d reaction=%q", *apiCalls, fetchCalls, len(media.docs), msgr.lastReact())
		}
	})
}

func TestRhinAPIDownloadExtraMediaFireFallbackNilClientKeepsOriginalError(t *testing.T) {
	t.Run("page read error", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		deps.RhinAPI = nil
		pageErr := errors.New("page read down")
		fetchCalls := 0
		withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			return nil, pageErr
		})
		cc, msgr := extraCommandContext("mediafire", "", "https://www.mediafire.com/file/abc/x")
		err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
		if !errors.Is(err, pageErr) {
			t.Fatalf("err = %v, want original page error", err)
		}
		var usage *dispatch.UsageError
		if errors.As(err, &usage) {
			t.Fatalf("nil fallback must keep original error, got UsageError: %v", usage)
		}
		if fetchCalls != 1 || len(media.docs) != 0 || msgr.lastReact() != download.ReactError {
			t.Fatalf("fetchCalls=%d docs=%d reaction=%q", fetchCalls, len(media.docs), msgr.lastReact())
		}
	})

	t.Run("parse error", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		deps.RhinAPI = nil
		fetchCalls := 0
		withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			return []byte("<html>no button</html>"), nil
		})
		cc, _ := extraCommandContext("mediafire", "", "https://www.mediafire.com/file/abc/x")
		err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
		if !errors.Is(err, download.ErrMediaFireNoDownload) {
			t.Fatalf("err = %v, want ErrMediaFireNoDownload", err)
		}
		var usage *dispatch.UsageError
		if errors.As(err, &usage) {
			t.Fatalf("nil fallback must keep original error, got UsageError: %v", usage)
		}
		if fetchCalls != 1 {
			t.Fatalf("fetchCalls=%d, want one primary page read", fetchCalls)
		}
	})
}

func TestRhinAPIDownloadExtraMediaFireNoFallbackOnIneligibleFailures(t *testing.T) {
	raw := "https://www.mediafire.com/file/abc/x"
	link := "https://download.mediafire.com/abc/file.zip"
	page := mediaFireFixture(link, "file.zip")

	t.Run("oversize page read", func(t *testing.T) {
		out := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, out)
		apiCalls := setExtraRhinAPITrap(t, deps)
		fetchCalls := 0
		withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			return nil, sizeReject(media.TooLarge(uint64(download.MediaFireMaxHTMLBytes)+1, download.MediaFireMaxHTMLBytes))
		})
		cc, _ := extraCommandContext("mediafire", "", raw)
		err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
		if !errors.Is(err, download.ErrFileTooLarge) {
			t.Fatalf("err = %v, want ErrFileTooLarge", err)
		}
		if atomic.LoadInt32(apiCalls) != 0 || fetchCalls != 1 {
			t.Fatalf("API calls=%d fetchCalls=%d, want 0/1", *apiCalls, fetchCalls)
		}
	})

	t.Run("url guard failure", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		apiCalls := setExtraRhinAPITrap(t, deps)
		fetchCalls := 0
		badPage := mediaFireFixture("http://169.254.169.254/private", "x.zip")
		withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			return badPage, nil
		})
		cc, _ := extraCommandContext("mediafire", "", raw)
		err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
		if !errors.Is(err, download.ErrURLRejected) {
			t.Fatalf("err = %v, want ErrURLRejected", err)
		}
		if atomic.LoadInt32(apiCalls) != 0 || fetchCalls != 1 {
			t.Fatalf("API calls=%d fetchCalls=%d, want 0/1", *apiCalls, fetchCalls)
		}
	})

	t.Run("cancellation", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		apiCalls := setExtraRhinAPITrap(t, deps)
		fetchCalls := 0
		withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			return nil, context.Canceled
		})
		cc, _ := extraCommandContext("mediafire", "", raw)
		err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if atomic.LoadInt32(apiCalls) != 0 || fetchCalls != 1 {
			t.Fatalf("API calls=%d fetchCalls=%d, want 0/1", *apiCalls, fetchCalls)
		}
	})

	t.Run("partial page read", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		apiCalls := setExtraRhinAPITrap(t, deps)
		fetchCalls := 0
		withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			return nil, io.ErrUnexpectedEOF
		})
		cc, _ := extraCommandContext("mediafire", "", raw)
		err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
		}
		if atomic.LoadInt32(apiCalls) != 0 || fetchCalls != 1 {
			t.Fatalf("API calls=%d fetchCalls=%d, want 0/1", *apiCalls, fetchCalls)
		}
	})

	t.Run("primary download failure no fallback", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		apiCalls := setExtraRhinAPITrap(t, deps)
		fetchCalls := 0
		withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			if rawURL == raw {
				return page, nil
			}
			return nil, errors.New("direct link failed")
		})
		cc, msgr := extraCommandContext("mediafire", "", raw)
		err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
		if err == nil {
			t.Fatal("direct download failure must fail")
		}
		if atomic.LoadInt32(apiCalls) != 0 || fetchCalls != 2 || len(media.docs) != 0 ||
			msgr.lastReact() != download.ReactError {
			t.Fatalf("API calls=%d fetchCalls=%d docs=%d reaction=%q", *apiCalls, fetchCalls, len(media.docs), msgr.lastReact())
		}
	})

	t.Run("primary send failure no fallback", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}, docErr: errors.New("send down")}
		deps := extraDeps(t, media)
		apiCalls := setExtraRhinAPITrap(t, deps)
		fetchCalls := 0
		withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			if rawURL == raw {
				return page, nil
			}
			return []byte("PK\x03\x04fixture"), nil
		})
		cc, msgr := extraCommandContext("mediafire", "", raw)
		err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
		if err == nil {
			t.Fatal("send failure must fail")
		}
		if atomic.LoadInt32(apiCalls) != 0 || fetchCalls != 2 ||
			msgr.lastReact() != download.ReactError || !cc.MediaFailed() {
			t.Fatalf("API calls=%d fetchCalls=%d reaction=%q failed=%t", *apiCalls, fetchCalls, msgr.lastReact(), cc.MediaFailed())
		}
	})

	t.Run("fallback API error keeps cause and no replay", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		apiCalls := setExtraRhinAPIJSON(t, deps, http.StatusTooManyRequests,
			[]byte(`{"error":{"code":"rate_limited","retryable":true}}`))
		fetchCalls := 0
		withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			return nil, errors.New("page read failed")
		})
		cc, msgr := extraCommandContext("mediafire", "", raw)
		err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
		requireRhinAPIError(t, err, "rate_limited")
		if atomic.LoadInt32(apiCalls) != 1 || fetchCalls != 1 || len(media.docs) != 0 ||
			msgr.lastReact() != download.ReactError || !cc.MediaFailed() {
			t.Fatalf("API calls=%d fetchCalls=%d docs=%d reaction=%q", *apiCalls, fetchCalls, len(media.docs), msgr.lastReact())
		}
	})

	t.Run("fallback media failure no gateway retry", func(t *testing.T) {
		media := &docReactMedia{fakeMedia: &fakeMedia{}}
		deps := extraDeps(t, media)
		docURL := "https://download.mediafire.com/abc/file.zip"
		body := canonicalDownloadJSON(t, map[string]any{
			"platform": "mediafire",
			"medias": []any{map[string]any{
				"type": "", "format": "", "url": docURL,
			}},
		})
		apiCalls := setExtraRhinAPIJSON(t, deps, http.StatusOK, body)
		fetchCalls := 0
		withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
			fetchCalls++
			if rawURL == raw {
				return nil, errors.New("page read failed")
			}
			return nil, errors.New("fallback media failed")
		})
		cc, msgr := extraCommandContext("mediafire", "", raw)
		err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
		if err == nil {
			t.Fatal("fallback media failure must fail")
		}
		if atomic.LoadInt32(apiCalls) != 1 || fetchCalls != 2 || len(media.docs) != 0 ||
			msgr.lastReact() != download.ReactError {
			t.Fatalf("API calls=%d fetchCalls=%d docs=%d reaction=%q", *apiCalls, fetchCalls, len(media.docs), msgr.lastReact())
		}
	})
}

// countingDocMedia is the REAL-Dispatcher document sink for the redelivery
// regressions: it counts every content send verb and returns a configurable
// error so an ambiguous first send can be observed across redeliveries.
type countingDocMedia struct {
	mu        sync.Mutex
	docs      int
	captions  int
	audios    int
	docErr    error
	docCapErr error
	audioErr  error
	docName   string
	docMime   string
}

func (m *countingDocMedia) ReplyText(context.Context, string, string, string, string) error {
	return nil
}
func (m *countingDocMedia) React(context.Context, string, string, string) error { return nil }
func (m *countingDocMedia) RevokeMessage(context.Context, string, string, string) error {
	return nil
}
func (m *countingDocMedia) Send(context.Context, string, *waE2E.Message) error { return nil }
func (m *countingDocMedia) SendSticker(context.Context, string, string, []byte) error {
	return nil
}
func (m *countingDocMedia) SendImage(context.Context, string, string, string, []byte) error {
	return nil
}
func (m *countingDocMedia) SendVideo(context.Context, string, string, string, []byte) error {
	return nil
}
func (m *countingDocMedia) SendAudio(_ context.Context, _, _ string, _ []byte, _ bool) error {
	m.mu.Lock()
	m.audios++
	m.mu.Unlock()
	return m.audioErr
}
func (m *countingDocMedia) SendDocument(_ context.Context, _, _, fileName, mime string, _ []byte) error {
	m.mu.Lock()
	m.docs++
	m.docName, m.docMime = fileName, mime
	m.mu.Unlock()
	return m.docErr
}
func (m *countingDocMedia) SendDocumentCaption(_ context.Context, _, _, fileName, mime, _ string, _ []byte) error {
	m.mu.Lock()
	m.captions++
	m.docName, m.docMime = fileName, mime
	m.mu.Unlock()
	return m.docCapErr
}

func (m *countingDocMedia) counts() (docs, captions, audios int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.docs, m.captions, m.audios
}

func extraRedeliveryEnvelope(msgID, cmd, raw string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: msgID, ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".",
		Command: cmd, Args: strings.Fields(raw),
	}
}

// TestRhinAPIDownloadExtraMediaFireAmbiguousSendRedeliveryNoRetry proves the
// MediaFire content send is terminal before the first outbound attempt: an
// ambiguous document-send failure journals FailedNoRetry, so the same
// MessageID redelivery is ResultDuplicate with no second fetch, send, or
// lease reservation.
func TestRhinAPIDownloadExtraMediaFireAmbiguousSendRedeliveryNoRetry(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	out := &countingDocMedia{docErr: errors.New("ambiguous send")}
	h.deps.Media = out
	setExtraRhinAPITrap(t, h.deps)
	link := "https://download2392.mediafire.com/abc/file.zip"
	page := mediaFireFixture(link, "paket.zip")
	fetchCalls := 0
	withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		fetchCalls++
		if rawURL == "https://www.mediafire.com/file/abc/x" {
			return page, nil
		}
		return []byte("PK\x03\x04fixture"), nil
	})
	env := extraRedeliveryEnvelope("mf-redeliver-1", "mediafire", "https://www.mediafire.com/file/abc/x")
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch = %v, want ResultFailed", got)
	}
	docs, _, _ := out.counts()
	if fetchCalls != 2 || docs != 1 {
		t.Fatalf("after first: fetchCalls=%d docs=%d, want 2/1", fetchCalls, docs)
	}
	rowsAfterFirst := h.ledgerRows(t)
	if rowsAfterFirst != 1 {
		t.Fatalf("ledger rows after first = %d, want 1", rowsAfterFirst)
	}
	repliesAfterFirst := h.msgr.replies.Load()
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	docs, _, _ = out.counts()
	if fetchCalls != 2 || docs != 1 {
		t.Fatalf("redelivery replayed work: fetchCalls=%d docs=%d, want 2/1", fetchCalls, docs)
	}
	if rows := h.ledgerRows(t); rows != rowsAfterFirst {
		t.Fatalf("ledger rows after redelivery = %d, want %d (no second reservation)", rows, rowsAfterFirst)
	}
	if n := h.msgr.replies.Load(); n != repliesAfterFirst {
		t.Fatalf("redelivery sent feedback: replies = %d, want %d", n, repliesAfterFirst)
	}
}

// TestRhinAPIDownloadExtraSpotifyAudioAmbiguousSendRedeliveryNoRetry proves
// the Spotify info-card + audio path marks no-retry before the first content
// stanza: an ambiguous audio-send failure after the info card journal is
// terminal, so redelivery is a duplicate with no second fetch/send/lease.
func TestRhinAPIDownloadExtraSpotifyAudioAmbiguousSendRedeliveryNoRetry(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	out := &countingDocMedia{audioErr: errors.New("ambiguous audio send")}
	h.deps.Media = out
	body := canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify",
		"title":    "Lagu",
		"duration": "125",
		"medias": []any{map[string]any{
			"type": "audio", "format": "mp3", "url": "https://cdn.example/audio.mp3",
		}},
		"fields": map[string]any{"title": "Lagu", "author": "A", "track_duration": "125"},
	})
	setExtraRhinAPIJSON(t, h.deps, http.StatusOK, body)
	fetchCalls := 0
	withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		fetchCalls++
		if rawURL != "https://cdn.example/audio.mp3" {
			t.Fatalf("media fetch URL = %q", rawURL)
		}
		return []byte("ID3audio-body"), nil
	})
	env := extraRedeliveryEnvelope("sp-audio-redeliver-1", "spotify", "https://open.spotify.com/track/x")
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch = %v, want ResultFailed", got)
	}
	_, _, audios := out.counts()
	if fetchCalls != 1 || audios != 1 {
		t.Fatalf("after first: fetchCalls=%d audios=%d, want 1/1", fetchCalls, audios)
	}
	rowsAfterFirst := h.ledgerRows(t)
	if rowsAfterFirst != 1 {
		t.Fatalf("ledger rows after first = %d, want 1", rowsAfterFirst)
	}
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	_, _, audios = out.counts()
	if fetchCalls != 1 || audios != 1 {
		t.Fatalf("redelivery replayed work: fetchCalls=%d audios=%d, want 1/1", fetchCalls, audios)
	}
	if rows := h.ledgerRows(t); rows != rowsAfterFirst {
		t.Fatalf("ledger rows after redelivery = %d, want %d (no second reservation)", rows, rowsAfterFirst)
	}
}

// TestRhinAPIDownloadExtraSpotifyDocAmbiguousSendRedeliveryNoRetry proves the
// Spotify document fallback (over-cap) also marks no-retry before its first
// content send, including the AAC/ADTS-over-canonical-mp3 regression.
func TestRhinAPIDownloadExtraSpotifyDocAmbiguousSendRedeliveryNoRetry(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	out := &countingDocMedia{docCapErr: errors.New("ambiguous doc send")}
	h.deps.Media = out
	body := canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify",
		"title":    "Lagu AAC",
		"duration": "125",
		"medias": []any{map[string]any{
			"type": "audio", "format": "mp3", "url": "https://cdn.example/stream.mp3",
		}},
		"fields": map[string]any{"title": "Lagu AAC", "author": "A", "track_duration": "125"},
	})
	setExtraRhinAPIJSON(t, h.deps, http.StatusOK, body)
	big := make([]byte, media.MaxInlineImageAudioBytes+1)
	copy(big, []byte{0xFF, 0xF1, 0x50, 0x80})
	fetchCalls := 0
	withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		fetchCalls++
		if rawURL != "https://cdn.example/stream.mp3" {
			t.Fatalf("media fetch URL = %q", rawURL)
		}
		return big, nil
	})
	env := extraRedeliveryEnvelope("sp-doc-redeliver-1", "spotify", "https://open.spotify.com/track/x")
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch = %v, want ResultFailed", got)
	}
	_, captions, _ := out.counts()
	if fetchCalls != 1 || captions != 1 {
		t.Fatalf("after first: fetchCalls=%d captions=%d, want 1/1", fetchCalls, captions)
	}
	if out.docMime != "audio/aac" || !strings.HasSuffix(out.docName, ".aac") {
		t.Fatalf("document = %q %q, want real AAC label, never fake .mp3", out.docName, out.docMime)
	}
	rowsAfterFirst := h.ledgerRows(t)
	if rowsAfterFirst != 1 {
		t.Fatalf("ledger rows after first = %d, want 1", rowsAfterFirst)
	}
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	_, captions, _ = out.counts()
	if fetchCalls != 1 || captions != 1 {
		t.Fatalf("redelivery replayed work: fetchCalls=%d captions=%d, want 1/1", fetchCalls, captions)
	}
	if rows := h.ledgerRows(t); rows != rowsAfterFirst {
		t.Fatalf("ledger rows after redelivery = %d, want %d (no second reservation)", rows, rowsAfterFirst)
	}
}
