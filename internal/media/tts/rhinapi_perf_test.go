package tts

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

func mediaPerfTTSClient(b *testing.B, handler func(*http.Request) (*http.Response, error)) *rhinapi.Client {
	b.Helper()
	c, err := rhinapi.New("http://rhinapi.perf.test", "perf-key", &http.Client{
		Transport: ttsRoundTripFunc(handler),
	})
	if err != nil {
		b.Fatalf("rhinapi client: %v", err)
	}
	return c
}

func mediaPerfTTSMP3Response(r *http.Request, body []byte) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "audio/mpeg")
	h.Set("X-Request-ID", "perf-tts")
	h.Set("X-Rhin-Provider", "perf")
	h.Set("X-Rhin-Attempts", "1")
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     h,
		Request:    r,
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
}

func BenchmarkRhinAPIPerfTTS(b *testing.B) {
	audio := []byte{0xFF, 0xFB, 0x90, 0x00, 0x00, 0x00, 0x00, 0x00}
	cases := []struct {
		name  string
		voice string
		text  string
		speed string
	}{
		{"default_speed", "Bella", "halo dunia", ""},
		{"explicit_speed", "Bella", "halo dunia dari benchmark", "1.2"},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			calls := 0
			c := NewClient(Options{RhinAPI: mediaPerfTTSClient(b, func(r *http.Request) (*http.Response, error) {
				calls++
				return mediaPerfTTSMP3Response(r, audio), nil
			})})
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				out, err := c.ElevenLabs(context.Background(), tc.voice, tc.text, tc.speed)
				if err != nil {
					b.Fatalf("ElevenLabs: %v", err)
				}
				if len(out) != len(audio) {
					b.Fatalf("audio len = %d, want %d", len(out), len(audio))
				}
			}
			b.StopTimer()
			if calls != b.N {
				b.Fatalf("service calls = %d, want %d", calls, b.N)
			}
		})
	}
}
