package download

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// apiClient builds the media-only seam used by direct materialize tests.
// Resolve metadata comes from the injected RhinAPI client.
func apiClient(t *testing.T, rawByURL map[string][]byte, calls *[]apiFetchCall) APIClient {
	t.Helper()
	return APIClient{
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

type apiRoundTrip func(*http.Request) (*http.Response, error)

func (f apiRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAPIFetchMediaBytesClassifiesTransientAndPermanentStatuses(t *testing.T) {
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
		_, err := client.fetchMediaBytes(context.Background(), "https://relay.example/media/x", 1024)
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
		{PlatformX, true}, {PlatformThreads, true},
		{PlatformSoundCloud, false}, {PlatformMediaFire, false},
		{PlatformBandcamp, false}, {PlatformMixcloud, false}, {PlatformReddit, false}, {PlatformSpotify, false},
	} {
		if got := APIPlatformSupported(tc.platform); got != tc.want {
			t.Errorf("APIPlatformSupported(%s) = %v, want %v", tc.platform, got, tc.want)
		}
	}
}
