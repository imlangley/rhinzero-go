package download

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// apiErrReader fails every read with err.
type apiErrReader struct {
	err   error
	reads int
}

func (r *apiErrReader) Read([]byte) (int, error) {
	r.reads++
	return 0, r.err
}

func apiStreamClient(t *testing.T, jsonBody []byte, media func(*http.Request) (*http.Response, error)) APIClient {
	t.Helper()
	service, err := rhinapi.New("https://relay.example", "fixture-key", &http.Client{Transport: apiRoundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: int64(len(jsonBody)),
			Body:          io.NopCloser(bytes.NewReader(jsonBody)),
			Request:       r,
		}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	return APIClient{
		RhinAPI:  service,
		LookupIP: publicAPILookup,
		HTTPClient: &http.Client{Transport: apiRoundTrip(func(r *http.Request) (*http.Response, error) {
			return media(r)
		})},
	}
}

func apiYouTubeEnvelope(t *testing.T) []byte {
	t.Helper()
	return apiJSON(t, map[string]any{"data": map[string]any{
		"platform": "youtube",
		"medias":   []any{map[string]any{"type": "video", "format": "mp4", "url": "https://cdn.example/x.mp4"}},
	}})
}

func apiMediaResponse(r *http.Request, body io.Reader, length int64) *http.Response {
	return &http.Response{
		StatusCode:    http.StatusOK,
		ContentLength: length,
		Body:          io.NopCloser(body),
		Request:       r,
	}
}

func TestAPIByteCapUsesSharedDownloadLimit(t *testing.T) {
	for _, mode := range []MediaMode{ModeImage, ModeAudio, ModeVideo} {
		if got := apiByteCap(mode); got != int64(media.MaxDownloadBytes) {
			t.Errorf("apiByteCap(%s) = %d, want %d", mode, got, media.MaxDownloadBytes)
		}
	}
}

// Production materialization fetches one media body into bounded RAM and writes
// exactly one finished staging file; no partial file is left behind.
func TestAPIMaterializeFetchesMediaToRAM(t *testing.T) {
	body := append(append([]byte{}, apiMP4()...), bytes.Repeat([]byte("x"), 256*1024)...)
	client := apiStreamClient(t, apiYouTubeEnvelope(t), func(r *http.Request) (*http.Response, error) {
		return apiMediaResponse(r, bytes.NewReader(body), int64(len(body))), nil
	})
	dir := t.TempDir()
	result, err := client.Resolve(context.Background(), "https://source.example/post", PlatformYouTube, ModeVideo, true, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 {
		t.Fatalf("items = %+v", result.Items)
	}
	got, err := os.ReadFile(result.Items[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("staged file = %d bytes, want %d", len(got), len(body))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("dir entries = %v, want only the finished media file", entries)
	}
}

func TestAPIFetchMediaBytesRejectsOversize(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 17)
	client := apiStreamClient(t, nil, func(r *http.Request) (*http.Response, error) {
		return apiMediaResponse(r, bytes.NewReader(body), -1), nil
	})
	data, err := client.fetchMediaBytes(context.Background(), "https://cdn.example/x", 16)
	if !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
	var size *media.SizeError
	if !errors.As(err, &size) || !size.Minimum || size.Size != 17 || size.Cap != 16 {
		t.Fatalf("err = %v, want the typed at-least 17-byte size kept inside the API cause", err)
	}
	if len(data) != 0 {
		t.Fatalf("oversize fetch returned %d bytes, want none", len(data))
	}
}

// TestAPIFetchMediaBytesKeepsTypedOversize proves the media fetch keeps the typed
// size error instead of flattening it to a bare cause.
func TestAPIFetchMediaBytesKeepsTypedOversize(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 17)
	client := apiStreamClient(t, nil, func(r *http.Request) (*http.Response, error) {
		return apiMediaResponse(r, bytes.NewReader(body), -1), nil
	})
	_, err := client.fetchMediaBytes(context.Background(), "https://relay.example/media/x", 16)
	if !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
	var size *media.SizeError
	if !errors.As(err, &size) || !size.Minimum || size.Size != 17 || size.Cap != 16 {
		t.Fatalf("err = %v, want the typed at-least 17-byte size kept", err)
	}
}

func TestAPIFetchMediaBytesPreRejectsContentLength(t *testing.T) {
	reader := &apiErrReader{err: errors.New("body must not be read")}
	client := apiStreamClient(t, nil, func(r *http.Request) (*http.Response, error) {
		return apiMediaResponse(r, reader, 1<<30), nil
	})
	_, err := client.fetchMediaBytes(context.Background(), "https://cdn.example/x", 16)
	if !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
	if reader.reads != 0 {
		t.Fatalf("body read %d times; declared oversize must pre-reject", reader.reads)
	}
}

func TestAPIFetchMediaBytesKeepsCancellation(t *testing.T) {
	client := apiStreamClient(t, nil, func(r *http.Request) (*http.Response, error) {
		return apiMediaResponse(r, &apiErrReader{err: context.Canceled}, -1), nil
	})
	_, err := client.fetchMediaBytes(context.Background(), "https://cdn.example/x", 1024)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled preserved", err)
	}
}

func TestAPIMaterializeRejections(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   []byte
		want   []error
	}{
		{"html payload", http.StatusOK, apiHTML(), []error{ErrAPIMediaRejected}},
		{"json payload", http.StatusOK, []byte(`{"ok":true}`), []error{ErrAPIMediaRejected}},
		{"transient 503", http.StatusServiceUnavailable, nil, []error{ErrAPIMediaRejected, ErrAPITransient}},
		{"rate limit 429", http.StatusTooManyRequests, nil, []error{ErrAPIMediaRejected, ErrRateLimited}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := apiStreamClient(t, apiYouTubeEnvelope(t), func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: tc.status,
					Body:       io.NopCloser(bytes.NewReader(tc.body)),
					Request:    r,
				}, nil
			})
			dir := t.TempDir()
			_, err := client.Resolve(context.Background(), "https://source.example/post", PlatformYouTube, ModeVideo, true, dir)
			for _, want := range tc.want {
				if !errors.Is(err, want) {
					t.Fatalf("err = %v, want %v", err, want)
				}
			}
			entries, _ := os.ReadDir(dir)
			if len(entries) != 0 {
				t.Fatalf("rejected media left files: %v", entries)
			}
		})
	}
}

// openAPIGet must keep the real transport cause inspectable with errors.Is.
func TestAPIOpenAPIGetKeepsTransportCause(t *testing.T) {
	sentinel := errors.New("sentinel transport failure")
	client := APIClient{
		LookupIP: publicAPILookup,
		HTTPClient: &http.Client{Transport: apiRoundTrip(func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("dial: %w", sentinel)
		})},
	}
	resp, err := client.openAPIGet(context.Background(), "https://cdn.example/x")
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, sentinel) || !errors.Is(err, ErrAPITransient) {
		t.Fatalf("err = %v, want sentinel + ErrAPITransient", err)
	}
}

// A body read failure must keep its cause.
func TestAPIFetchMediaBytesKeepsReadCause(t *testing.T) {
	sentinel := errors.New("sentinel read failure")
	client := apiStreamClient(t, nil, func(r *http.Request) (*http.Response, error) {
		return apiMediaResponse(r, &apiErrReader{err: sentinel}, -1), nil
	})
	_, err := client.fetchMediaBytes(context.Background(), "https://cdn.example/x", 1024)
	if !errors.Is(err, sentinel) || !errors.Is(err, ErrAPITransient) {
		t.Fatalf("err = %v, want sentinel + ErrAPITransient", err)
	}
}

// A declared Content-Length the body never reaches is a truncated download.
func TestAPIFetchMediaBytesRejectsTruncatedContentLength(t *testing.T) {
	client := apiStreamClient(t, nil, func(r *http.Request) (*http.Response, error) {
		return apiMediaResponse(r, bytes.NewReader([]byte("short")), 100), nil
	})
	_, err := client.fetchMediaBytes(context.Background(), "https://cdn.example/x", 1024)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
}

// A failed staging write must not destroy a pre-existing destination.
func TestAPIMaterializeWriteFailureKeepsDestination(t *testing.T) {
	client := apiStreamClient(t, apiYouTubeEnvelope(t), func(r *http.Request) (*http.Response, error) {
		return apiMediaResponse(r, bytes.NewReader(apiMP4()), -1), nil
	})
	dir := t.TempDir()
	dest := filepath.Join(dir, "api-youtube-01.mp4")
	if err := os.MkdirAll(filepath.Join(dest, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "keep", "marker"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Resolve(context.Background(), "https://source.example/post", PlatformYouTube, ModeVideo, true, dir); err == nil {
		t.Fatal("Resolve succeeded over a non-empty destination directory")
	}
	if _, err := os.Stat(filepath.Join(dest, "keep", "marker")); err != nil {
		t.Fatalf("failed staging write destroyed the destination: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("staging artifacts left after write failure: %v", entries)
	}
}
