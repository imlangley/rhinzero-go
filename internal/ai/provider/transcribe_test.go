package provider

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/config"
)

var _ ai.TranscribeProvider = (*Client)(nil)

func TestTranscribeSendsOneForm(t *testing.T) {
	for _, tc := range []struct{ audio, name, mime string }{
		{"OggS-voice-note", "audio.ogg", "audio/ogg"},
		{"ID3-song", "audio.mp3", "audio/mpeg"},
		{"\xff\xfb\x90\x00", "audio.mp3", "audio/mpeg"},
		{"\xff\xf1\x50\x80", "audio.aac", "audio/aac"},
		{"RIFF\x00\x00\x00\x00WAVE", "audio.wav", "audio/wav"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/v1/audio/transcriptions" || r.Header.Get("Authorization") != "Bearer test-key" {
				t.Errorf("request = %s %s", r.Method, r.URL.Path)
			}
			if r.ContentLength <= int64(len(tc.audio)) {
				t.Errorf("content length = %d", r.ContentLength)
			}
			file, header, err := r.FormFile("file")
			if err != nil {
				t.Errorf("file: %v", err)
				return
			}
			got, _ := io.ReadAll(file)
			if !bytes.Equal(got, []byte(tc.audio)) || header.Filename != tc.name || header.Header.Get("Content-Type") != tc.mime {
				t.Errorf("file = %q %s %s, want %s %s", got, header.Filename, header.Header.Get("Content-Type"), tc.name, tc.mime)
			}
			want := map[string]string{"model": "stt-test", "response_format": "json", "temperature": "0",
				"setup_timeout_ms": "10000", "turn_timeout_ms": "60000"}
			for k, v := range want {
				if r.FormValue(k) != v {
					t.Errorf("%s = %q, want %q", k, r.FormValue(k), v)
				}
			}
			if len(r.MultipartForm.Value) != len(want) {
				t.Errorf("fields = %v, want no language or prompt", r.MultipartForm.Value)
			}
			_, _ = io.WriteString(w, `{"text":" halo dunia "}`)
		}))
		text, err := New(config.Env{APIBaseURL: srv.URL + "/v1/", APIKey: "test-key", STTModel: "stt-test"}).Transcribe(context.Background(), []byte(tc.audio))
		srv.Close()
		if err != nil || text != "halo dunia" {
			t.Fatalf("transcript = %q, %v", text, err)
		}
	}
}

func TestTranscribeFailsOnceWithoutRetry(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"rate limited": {http.StatusTooManyRequests, "SECRET", "429"},
		"outage":       {http.StatusBadGateway, "SECRET", "502"},
		"not json":     {http.StatusOK, "<html>", "response"},
		"no text":      {http.StatusOK, `{"error":"SECRET"}`, "no text field"},
		"too large":    {http.StatusOK, strings.Repeat("a", maxTranscribeResponse+1), "exceeds"},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			_, err := New(config.Env{APIBaseURL: srv.URL}).Transcribe(context.Background(), []byte("OggS"))
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "SECRET") {
				t.Fatalf("err = %v, want %q without the body", err, tc.want)
			}
			if calls != 1 {
				t.Fatalf("calls = %d, want 1", calls)
			}
		})
	}
	if _, err := New(config.Env{}).Transcribe(context.Background(), []byte("OggS")); !errors.Is(err, ErrAPINotConfigured) {
		t.Fatalf("unset base = %v", err)
	}
}
