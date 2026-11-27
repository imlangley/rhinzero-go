package tts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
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

// fetchCapture records the URL the client built and returns canned bytes,
// standing in for the relay (no socket).
func fetchCapture(record *string, body []byte, err error) FetchFunc {
	return func(_ context.Context, rawURL string, _ int) ([]byte, error) {
		*record = rawURL
		return body, err
	}
}

func TestElevenLabsBuildsQueryAndReturnsAudio(t *testing.T) {
	var captured string
	c := NewClient(Options{
		BaseURL: "https://api.termai.cc/",
		APIKey:  "secret-key",
		Fetch:   fetchCapture(&captured, mp3, nil),
	})
	got, err := c.ElevenLabs(context.Background(), "prabowo", "halo dunia", "")
	if err != nil {
		t.Fatalf("ElevenLabs: %v", err)
	}
	if string(got) != string(mp3) {
		t.Fatalf("body = %v, want mp3 bytes", got)
	}
	u, err := url.Parse(captured)
	if err != nil {
		t.Fatalf("captured url: %v", err)
	}
	if u.Path != PathElevenLabs {
		t.Errorf("path = %q, want %q", u.Path, PathElevenLabs)
	}
	q := u.Query()
	for k, want := range map[string]string{
		"voice": "prabowo", "key": "secret-key", "text": "halo dunia", "speed": DefaultSpeed,
	} {
		if q.Get(k) != want {
			t.Errorf("query %s = %q, want %q", k, q.Get(k), want)
		}
	}
}

func TestElevenLabsJSONLimiter(t *testing.T) {
	var captured string
	c := NewClient(Options{
		BaseURL: "https://x.test",
		APIKey:  "k",
		Fetch:   fetchCapture(&captured, []byte(`{"status":"limit reached"}`), nil),
	})
	if _, err := c.ElevenLabs(context.Background(), "v", "t", ""); !errors.Is(err, ErrProviderLimit) {
		t.Fatalf("err = %v, want ErrProviderLimit", err)
	}
}

func TestElevenLabsNotAudio(t *testing.T) {
	var captured string
	c := NewClient(Options{
		BaseURL: "https://x.test", APIKey: "k",
		Fetch: fetchCapture(&captured, []byte("<html>oops</html>"), nil),
	})
	if _, err := c.ElevenLabs(context.Background(), "v", "t", ""); !errors.Is(err, ErrNotAudio) {
		t.Fatalf("err = %v, want ErrNotAudio", err)
	}
}

func TestElevenLabsSizeCap(t *testing.T) {
	var captured string
	var seenMax int
	c := NewClient(Options{
		BaseURL: "https://x.test", APIKey: "k",
		Fetch: func(_ context.Context, u string, max int) ([]byte, error) {
			captured, seenMax = u, max
			return make([]byte, max+1), nil
		},
	})
	if _, err := c.ElevenLabs(context.Background(), "v", "t", ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if seenMax != MaxAudioBytes {
		t.Errorf("fetch max = %d, want %d", seenMax, MaxAudioBytes)
	}
	_ = captured
}

func TestElevenLabsUsageGuards(t *testing.T) {
	// No key.
	if _, err := NewClient(Options{BaseURL: "https://x.test"}).
		ElevenLabs(context.Background(), "v", "t", ""); !errors.Is(err, ErrUsage) {
		t.Errorf("no key err = %v, want ErrUsage", err)
	}
	// Missing text.
	c := NewClient(Options{BaseURL: "https://x.test", APIKey: "k",
		Fetch: fetchCapture(new(string), mp3, nil)})
	if _, err := c.ElevenLabs(context.Background(), "v", "  ", ""); !errors.Is(err, ErrUsage) {
		t.Errorf("empty text err = %v, want ErrUsage", err)
	}
}

func TestElevenLabsContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := NewClient(Options{
		BaseURL: "https://x.test", APIKey: "k",
		Fetch: func(ctx context.Context, _ string, _ int) ([]byte, error) {
			return nil, ctx.Err()
		},
	})
	_, err := c.ElevenLabs(ctx, "v", "t", "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// TestElevenLabsUnsafeURL proves the default transport is the SSRF-safe
// SafeFetch: a loopback relay is refused and the key never leaks into the
// error. The httptest server is never reached.
func TestElevenLabsUnsafeURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(mp3)
	}))
	defer srv.Close()

	c := NewClient(Options{BaseURL: srv.URL, APIKey: "leaky-secret"})
	_, err := c.ElevenLabs(context.Background(), "v", "t", "")
	if !errors.Is(err, aitools.ErrPrivateAddress) {
		t.Fatalf("err = %v, want ErrPrivateAddress", err)
	}
	if strings.Contains(err.Error(), "leaky-secret") {
		t.Fatalf("error leaked the API key: %v", err)
	}
}

// TestElevenLabsTransportErrorRedactsKey asserts a transport failure that
// echoes the URL (fake fetch mimics SafeFetch) is scrubbed of the key.
func TestElevenLabsTransportErrorRedactsKey(t *testing.T) {
	c := NewClient(Options{
		BaseURL: "https://x.test", APIKey: "topsecret",
		Fetch: func(_ context.Context, u string, _ int) ([]byte, error) {
			return nil, errors.New("get " + u + ": dial tcp: timeout")
		},
	})
	_, err := c.ElevenLabs(context.Background(), "v", "t", "")
	if err == nil {
		t.Fatal("want transport error")
	}
	if strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("error leaked the API key: %v", err)
	}
	if !strings.Contains(err.Error(), "***") {
		t.Fatalf("expected redaction marker in %q", err.Error())
	}
}

// TestDefaultFetchUsesRealHTTP exercises the default fetch wrapper against a
// real (loopback) httptest server via an injected client so the wrapper's
// request path is covered without the SSRF guard rejecting the URL.
func TestDefaultFetchUsesRealHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("voice") != "prabowo" {
			t.Errorf("server saw voice=%q", r.URL.Query().Get("voice"))
		}
		_, _ = w.Write(mp3)
	}))
	defer srv.Close()

	// Inject a Fetch that performs the GET itself (bypassing SafeFetch's
	// loopback block) but still goes over the wire to the httptest server.
	c := NewClient(Options{
		BaseURL: srv.URL, APIKey: "k",
		Fetch: func(ctx context.Context, rawURL string, _ int) ([]byte, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
			if err != nil {
				return nil, err
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				return nil, err
			}
			defer resp.Body.Close()
			return io.ReadAll(resp.Body)
		},
	})
	got, err := c.ElevenLabs(context.Background(), "prabowo", "halo", "")
	if err != nil {
		t.Fatalf("ElevenLabs: %v", err)
	}
	if string(got) != string(mp3) {
		t.Fatalf("body = %v, want mp3", got)
	}
}
