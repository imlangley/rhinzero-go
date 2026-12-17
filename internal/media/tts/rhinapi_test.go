package tts

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

type ttsRoundTripFunc func(*http.Request) (*http.Response, error)

func (f ttsRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newTTSRhinAPIClient(t *testing.T, handler func(*http.Request) (*http.Response, error)) *rhinapi.Client {
	t.Helper()
	c, err := rhinapi.New("http://rhinapi.test:8090", "synthetic-rhinapi-key", &http.Client{Transport: ttsRoundTripFunc(handler)})
	if err != nil {
		t.Fatalf("rhinapi.New: %v", err)
	}
	return c
}

func ttsBinaryResponse(r *http.Request, status int, contentType string, body []byte) *http.Response {
	h := make(http.Header)
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	h.Set("X-Request-ID", "req-tts")
	h.Set("X-Rhin-Provider", "synthetic-provider")
	h.Set("X-Rhin-Attempts", "1")
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Request:    r,
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
}

func ttsMP3Response(r *http.Request, body []byte) *http.Response {
	return ttsBinaryResponse(r, http.StatusOK, "audio/mpeg", body)
}

func ttsJSONResponse(r *http.Request, status int, body string) *http.Response {
	return ttsBinaryResponse(r, status, "application/json", []byte(body))
}

func TestRhinAPIVoiceWireAndMP3(t *testing.T) {
	var calls int32
	var got *http.Request
	client := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		got = r
		return ttsMP3Response(r, mp3), nil
	})})
	audio, err := client.ElevenLabs(context.Background(), " Bella ", " halo dunia ", "")
	if err != nil {
		t.Fatalf("ElevenLabs: %v", err)
	}
	if !bytes.Equal(audio, mp3) {
		t.Fatalf("audio = %v, want mp3", audio)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if got == nil || got.Method != http.MethodGet || got.URL.Path != "/v1/ai/tts" {
		t.Fatalf("request = %v, want GET /v1/ai/tts", got)
	}
	q := got.URL.Query()
	for k, want := range map[string]string{
		"text": "halo dunia", "voice": "Bella", "speed": DefaultSpeed, "pitch": "0", "format": "mp3",
	} {
		if q.Get(k) != want {
			t.Errorf("query %s = %q, want %q", k, q.Get(k), want)
		}
	}
	if q.Has("key") || strings.Contains(got.URL.RawQuery, "synthetic-rhinapi-key") {
		t.Errorf("key leaked into query: %q", got.URL.RawQuery)
	}
	if auth := got.Header.Get("Authorization"); auth != "Bearer synthetic-rhinapi-key" {
		t.Errorf("Authorization = %q, want bearer", auth)
	}

	// ID3-tagged MP3 is valid strict MP3 too.
	id3 := []byte("ID3\x04\x00\x00\x00\x00\x00\x00")
	c2 := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		return ttsMP3Response(r, id3), nil
	})})
	if gotID3, err := c2.ElevenLabs(context.Background(), "prabowo", "halo", "1"); err != nil || !bytes.Equal(gotID3, id3) {
		t.Fatalf("ID3 mp3 = (%v, %v), want accepted", gotID3, err)
	}
}

func TestRhinAPIVoiceTypedErrorPreserved(t *testing.T) {
	cases := []struct {
		name          string
		status        int
		body          string
		wantCode      string
		wantRetryable bool
		wantOutcome   bool
	}{
		{
			name: "typed 429", status: http.StatusTooManyRequests,
			body:     `{"error":{"code":"rate_limited","message":"SECRET_BODY","retryable":true},"meta":{"request_id":"req-429"}}`,
			wantCode: "rate_limited", wantRetryable: true,
		},
		{
			name: "typed ambiguous 503", status: http.StatusServiceUnavailable,
			body:     `{"error":{"code":"upstream_unavailable","message":"SECRET_BODY","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-503"}}`,
			wantCode: "upstream_unavailable", wantOutcome: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int32
			client := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
				atomic.AddInt32(&calls, 1)
				return ttsJSONResponse(r, tc.status, tc.body), nil
			})})
			audio, err := client.ElevenLabs(context.Background(), "bella", "halo", DefaultSpeed)
			if err == nil || len(audio) != 0 {
				t.Fatalf("ElevenLabs = (%v, %v), want error/no audio", audio, err)
			}
			var apiErr *rhinapi.Error
			if !errors.As(err, &apiErr) || apiErr.Status != tc.status ||
				apiErr.Code != tc.wantCode || apiErr.Retryable != tc.wantRetryable ||
				apiErr.OutcomeUnknown != tc.wantOutcome {
				t.Fatalf("err = %v (%+v), want typed preserved", err, apiErr)
			}
			if strings.Contains(err.Error(), "SECRET_BODY") || strings.Contains(err.Error(), "synthetic-rhinapi-key") {
				t.Errorf("error leaks body/key: %v", err)
			}
			if atomic.LoadInt32(&calls) != 1 {
				t.Errorf("calls = %d, want 1 (no retry)", calls)
			}
		})
	}
}

func TestRhinAPIVoiceCancelCause(t *testing.T) {
	client := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		return nil, r.Context().Err()
	})})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	audio, err := client.ElevenLabs(ctx, "bella", "halo", DefaultSpeed)
	if err == nil || len(audio) != 0 {
		t.Fatalf("ElevenLabs = (%v, %v), want cancel error", audio, err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled preserved", err)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "transport_error" {
		t.Fatalf("err = %v (%+v), want *rhinapi.Error transport_error preserved", err, apiErr)
	}
	if strings.Contains(err.Error(), "synthetic-rhinapi-key") {
		t.Errorf("error leaks key: %v", err)
	}
}

func TestRhinAPIVoiceRejectsNonMP3(t *testing.T) {
	adts := []byte{0xFF, 0xF1, 0x50, 0x80, 0x02, 0x1F, 0xFC}
	mp4 := []byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p', 'M', '4', 'A', ' '}
	wav := []byte("RIFF\x00\x00\x00\x00WAVEfmt ")
	ogg := []byte("OggS\x00\x02")
	cases := []struct {
		name        string
		contentType string
		body        []byte
		wantCode    string
	}{
		{"aac adts", "audio/mpeg", adts, ""},
		{"ogg declared mp3", "audio/mpeg", ogg, ""},
		{"wav declared wav", "audio/wav", wav, ""},
		{"mp4 declared video", "video/mp4", mp4, ""},
		{"mp4 declared mp3", "audio/mpeg", mp4, ""},
		{"html declared mp3", "audio/mpeg", []byte("<html>nope</html>"), ""},
		{"empty body", "audio/mpeg", nil, "invalid_response"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
				return ttsBinaryResponse(r, http.StatusOK, tc.contentType, tc.body), nil
			})})
			audio, err := client.ElevenLabs(context.Background(), "bella", "halo", DefaultSpeed)
			if err == nil || len(audio) != 0 {
				t.Fatalf("ElevenLabs = (%v, %v), want rejected", audio, err)
			}
			if tc.wantCode != "" {
				var apiErr *rhinapi.Error
				if !errors.As(err, &apiErr) || apiErr.Code != tc.wantCode {
					t.Fatalf("err = %v, want *rhinapi.Error code %q", err, tc.wantCode)
				}
				return
			}
			if !errors.Is(err, ErrNotAudio) {
				t.Fatalf("err = %v, want ErrNotAudio", err)
			}
		})
	}
}

func TestRhinAPIVoiceTextTooLongRunesBeforeNetwork(t *testing.T) {
	var calls int32
	var gotText string
	client := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		gotText = r.URL.Query().Get("text")
		return ttsMP3Response(r, mp3), nil
	})})
	okText := strings.Repeat("é", MaxTextRunes)
	if _, err := client.ElevenLabs(context.Background(), "bella", okText, DefaultSpeed); err != nil {
		t.Fatalf("350-rune multibyte text rejected: %v", err)
	}
	if gotText != okText || atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("350-rune request calls=%d textLen=%d, want 1 and unchanged text", calls, len(gotText))
	}

	longText := strings.Repeat("é", MaxTextRunes+1)
	audio, err := client.ElevenLabs(context.Background(), "bella", longText, DefaultSpeed)
	if err == nil || len(audio) != 0 {
		t.Fatalf("351-rune text = (%v, %v), want rejected", audio, err)
	}
	if !errors.Is(err, ErrTextTooLong) || !errors.Is(err, ErrUsage) {
		t.Fatalf("err = %v, want ErrTextTooLong/ErrUsage", err)
	}
	if !strings.Contains(err.Error(), "350") {
		t.Fatalf("err = %v, want helpful 350 limit", err)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("calls = %d after overlong text, want unchanged 1 (no network)", calls)
	}
}

func TestRhinAPIVoiceUnconfiguredNoNetwork(t *testing.T) {
	if NewClient(Options{}).Configured() {
		t.Fatal("nil RhinAPI must report unconfigured")
	}
	audio, err := NewClient(Options{}).ElevenLabs(context.Background(), "bella", "halo", DefaultSpeed)
	if err == nil || len(audio) != 0 || !errors.Is(err, ErrUsage) {
		t.Fatalf("unconfigured = (%v, %v), want ErrUsage/no audio", audio, err)
	}
	var nilClient *Client
	if nilClient.Configured() {
		t.Fatal("nil *Client must report unconfigured")
	}
	if _, err := nilClient.ElevenLabs(context.Background(), "bella", "halo", DefaultSpeed); !errors.Is(err, ErrUsage) {
		t.Fatalf("nil client err = %v, want ErrUsage", err)
	}
}

func TestRhinAPIVoiceOversizeWrapsErrTooLarge(t *testing.T) {
	var calls int32
	client := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		return ttsMP3Response(r, make([]byte, MaxAudioBytes+1)), nil
	})})
	audio, err := client.ElevenLabs(context.Background(), "bella", "halo", DefaultSpeed)
	if err == nil || len(audio) != 0 {
		t.Fatalf("oversize = (%v, %v), want ErrTooLarge", audio, err)
	}
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "response_too_large" {
		t.Fatalf("err = %v (%+v), want *rhinapi.Error response_too_large preserved", err, apiErr)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

func TestRhinAPIVoiceTransportErrorSafe(t *testing.T) {
	boom := errors.New("get http://rhinapi.test?key=synthetic-rhinapi-key: dial failed")
	client := NewClient(Options{RhinAPI: newTTSRhinAPIClient(t, func(*http.Request) (*http.Response, error) {
		return nil, boom
	})})
	_, err := client.ElevenLabs(context.Background(), "bella", "halo", DefaultSpeed)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want cause preserved", err)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "transport_error" {
		t.Fatalf("err = %v (%+v), want transport_error", err, apiErr)
	}
	if strings.Contains(err.Error(), "synthetic-rhinapi-key") || strings.Contains(err.Error(), "http://rhinapi.test") {
		t.Fatalf("error leaks key/url: %v", err)
	}
}
