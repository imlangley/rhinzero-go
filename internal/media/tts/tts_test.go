package tts

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// mp3 is a minimal MPEG frame-sync body (0xFF 0xEx) — enough for SniffAudio.
var mp3 = []byte{0xFF, 0xFB, 0x90, 0x00, 0x00, 0x00, 0x00, 0x00}

func TestCleanText(t *testing.T) {
	tests := []struct{ in, want string }{
		{"halo wkwk semua", "halo semua"},
		{"hehe wkwkwk", "hehe"},
		{"hehe wk wk wk", "hehe wk wk wk"}, // separate tokens are not wkwk
		{"a  b\t\tc", "a b c"},
		{"x ,, y", "x , y"},
		{"l1\n\n\n\nl2", "l1\n\nl2"},
		{"  halo 世界  ", "halo 世界"},
	}
	for _, tt := range tests {
		if got := CleanText(tt.in); got != tt.want {
			t.Errorf("CleanText(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestResolveVoiceAndParse(t *testing.T) {
	voices := []string{"prabowo", "Bella", "jokowi"}
	if got := ResolveVoice("BELLA", voices); got != "Bella" {
		t.Errorf("ResolveVoice case-insensitive = %q", got)
	}
	if got := ResolveVoice("nope", voices); got != "" {
		t.Errorf("ResolveVoice unknown = %q, want empty", got)
	}
	v, txt := ParseVoiceText("prabowo|halo | dunia", voices)
	if v != "prabowo" || txt != "halo | dunia" {
		t.Errorf("ParseVoiceText pipe = (%q,%q)", v, txt)
	}
	v, txt = ParseVoiceText("bella halo dunia", voices)
	if v != "Bella" || txt != "halo dunia" {
		t.Errorf("ParseVoiceText space = (%q,%q)", v, txt)
	}
	if v, txt = ParseVoiceText("", voices); v != "" || txt != "" {
		t.Errorf("ParseVoiceText empty = (%q,%q)", v, txt)
	}
}

func TestSniffAudio(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		ok   bool
	}{
		{"mpeg sync", mp3, true},
		{"id3", []byte("ID3\x04\x00\x00"), true},
		{"ogg", []byte("OggS\x00\x02"), true},
		{"ftyp", []byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p', 'M', '4', 'A', ' '}, true},
		{"json", []byte(`{"status":"limit"}`), false},
		{"html", []byte("<html>"), false},
		{"empty", nil, false},
	}
	for _, tc := range cases {
		if got := IsAudio(tc.in); got != tc.ok {
			t.Errorf("IsAudio(%s) = %v, want %v", tc.name, got, tc.ok)
		}
	}
}

func TestSniffAudioMP3Strict(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		ok   bool
	}{
		{"mpeg1 layer3", mp3, true},
		{"mpeg1 layer2", []byte{0xFF, 0xFD, 0x90, 0x00}, false},
		{"mpeg1 layer1", []byte{0xFF, 0xFF, 0x90, 0x00}, false},
		{"id3", []byte("ID3\x04\x00\x00\x00\x00\x00\x00"), true},
		{"aac adts f1", []byte{0xFF, 0xF1, 0x50, 0x80}, false},
		{"aac adts f9", []byte{0xFF, 0xF9, 0x50, 0x80}, false},
		{"mpeg version reserved", []byte{0xFF, 0xEB, 0x90, 0x00}, false},
		{"bad bitrate", []byte{0xFF, 0xFB, 0xF0, 0x00}, false},
		{"bad sample rate", []byte{0xFF, 0xFB, 0x9C, 0x00}, false},
		{"ogg", []byte("OggS\x00\x02"), false},
		{"wav", []byte("RIFF\x00\x00\x00\x00WAVEfmt "), false},
		{"mp4", []byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p', 'M', '4', 'A', ' '}, false},
		{"html", []byte("<html>nope</html>"), false},
		{"empty", nil, false},
	}
	for _, tc := range cases {
		if got := IsMP3(tc.in); got != tc.ok {
			t.Errorf("IsMP3(%s) = %v, want %v", tc.name, got, tc.ok)
		}
	}
}

func TestElevenLabsBuildsQueryAndReturnsAudio(t *testing.T) {
	var captured *http.Request
	c := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		captured = r
		return ttsMP3Response(r, mp3), nil
	})})
	got, err := c.ElevenLabs(context.Background(), "prabowo", "halo dunia", "")
	if err != nil {
		t.Fatalf("ElevenLabs: %v", err)
	}
	if string(got) != string(mp3) {
		t.Fatalf("body = %v, want mp3 bytes", got)
	}
	if captured == nil || captured.URL.Path != "/v1/ai/tts" {
		t.Fatalf("request path = %v, want /v1/ai/tts", captured)
	}
	q := captured.URL.Query()
	for k, want := range map[string]string{
		"voice": "prabowo", "text": "halo dunia", "speed": DefaultSpeed, "pitch": "0", "format": "mp3",
	} {
		if q.Get(k) != want {
			t.Errorf("query %s = %q, want %q", k, q.Get(k), want)
		}
	}
	if q.Has("key") || strings.Contains(captured.URL.RawQuery, "synthetic-rhinapi-key") {
		t.Errorf("key leaked into query: %q", captured.URL.RawQuery)
	}
	if auth := captured.Header.Get("Authorization"); auth != "Bearer synthetic-rhinapi-key" {
		t.Errorf("Authorization = %q", auth)
	}
}

func TestElevenLabsJSONLimiter(t *testing.T) {
	c := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		return ttsJSONResponse(r, http.StatusOK, `{"status":"limit reached"}`), nil
	})})
	_, err := c.ElevenLabs(context.Background(), "v", "t", "")
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "invalid_response" {
		t.Fatalf("err = %v, want *rhinapi.Error invalid_response", err)
	}
}

func TestElevenLabsNotAudio(t *testing.T) {
	c := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		return ttsMP3Response(r, []byte("<html>oops</html>")), nil
	})})
	if _, err := c.ElevenLabs(context.Background(), "v", "t", ""); !errors.Is(err, ErrNotAudio) {
		t.Fatalf("err = %v, want ErrNotAudio", err)
	}
}

func TestElevenLabsSizeCap(t *testing.T) {
	c := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		return ttsMP3Response(r, make([]byte, MaxAudioBytes+1)), nil
	})})
	_, err := c.ElevenLabs(context.Background(), "v", "t", "")
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "response_too_large" {
		t.Fatalf("err = %v (%+v), want response_too_large preserved", err, apiErr)
	}
}

func TestElevenLabsUsageGuards(t *testing.T) {
	if _, err := NewClient(Options{}).
		ElevenLabs(context.Background(), "v", "t", ""); !errors.Is(err, ErrUsage) {
		t.Errorf("no client err = %v, want ErrUsage", err)
	}
	c := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		return ttsMP3Response(r, mp3), nil
	})})
	if _, err := c.ElevenLabs(context.Background(), "v", "  ", ""); !errors.Is(err, ErrUsage) {
		t.Errorf("empty text err = %v, want ErrUsage", err)
	}
	if _, err := c.ElevenLabs(context.Background(), "  ", "t", ""); !errors.Is(err, ErrUsage) {
		t.Errorf("empty voice err = %v, want ErrUsage", err)
	}
}

func TestElevenLabsContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		return nil, r.Context().Err()
	})})
	_, err := c.ElevenLabs(ctx, "v", "t", "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// TestElevenLabsTransportErrorRedactsKey proves the shared client scrubs
// transport failures so the key/URL never appear in the error text.
func TestElevenLabsTransportErrorRedactsKey(t *testing.T) {
	c := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(*http.Request) (*http.Response, error) {
		return nil, errors.New("get http://rhinapi.test?key=synthetic-rhinapi-key: dial tcp: timeout")
	})})
	_, err := c.ElevenLabs(context.Background(), "v", "t", "")
	if err == nil {
		t.Fatal("want transport error")
	}
	if strings.Contains(err.Error(), "synthetic-rhinapi-key") || strings.Contains(err.Error(), "http://rhinapi.test") {
		t.Fatalf("error leaked key/url: %v", err)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "transport_error" {
		t.Fatalf("err = %v, want *rhinapi.Error transport_error", err)
	}
}

// TestElevenLabsRealHTTPWire exercises the shared RhinAPI client over a real
// loopback httptest server to assert the wire path/query/auth.
func TestElevenLabsRealHTTPWire(t *testing.T) {
	var gotPath string
	var gotQuery string
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write(mp3)
	}))
	defer srv.Close()

	api, err := rhinapi.New(srv.URL, "wire-key", srv.Client())
	if err != nil {
		t.Fatalf("rhinapi.New: %v", err)
	}
	c := NewClient(Options{RhinAPI: api})
	got, err := c.ElevenLabs(context.Background(), "prabowo", "halo", "")
	if err != nil {
		t.Fatalf("ElevenLabs: %v", err)
	}
	if string(got) != string(mp3) {
		t.Fatalf("body = %v, want mp3", got)
	}
	if gotPath != "/v1/ai/tts" || strings.Contains(gotQuery, "key=") || strings.Contains(gotQuery, "wire-key") {
		t.Fatalf("wire path=%q query=%q", gotPath, gotQuery)
	}
	if gotAuth != "Bearer wire-key" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	q, err := url.ParseQuery(gotQuery)
	if err != nil {
		t.Fatalf("query parse: %v", err)
	}
	if q.Get("voice") != "prabowo" || q.Get("text") != "halo" || q.Get("speed") != DefaultSpeed ||
		q.Get("pitch") != "0" || q.Get("format") != "mp3" {
		t.Fatalf("query = %v", q)
	}
}
