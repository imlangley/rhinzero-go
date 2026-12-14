package commands

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestTranscribeOfflineAudioBadInputIsUsage(t *testing.T) {
	payload := []byte("OggS-fake-audio")
	cases := []struct {
		name    string
		data    []byte
		seconds uint32
	}{
		{"empty", nil, 1},
		{"not audio", []byte("plain text"), 1},
		{"oversized", make([]byte, media.MaxMediaToolBytes+1), 1},
		{"long duration", payload, maxOfflineTranscribeSeconds + 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaVoiceNote, Seconds: tc.seconds}}
			_, err := TranscribeOfflineAudio(context.Background(), &Deps{}, env, tc.data)
			var usage *dispatch.UsageError
			want := offlineTranscribeFailure
			if tc.name == "oversized" {
				want = media.SizeHint(uint64(len(tc.data)), media.MaxMediaToolBytes)
			}
			if !errors.As(err, &usage) || usage.Message != want {
				t.Fatalf("err = %v, want one v1-style usage hint", err)
			}
		})
	}
}

func TestTranscribeOfflineAudioProviderContract(t *testing.T) {
	// Literal public IP + injected postDo: no DNS, no provider socket.
	const base = "http://93.184.216.34"
	env := ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaVoiceNote, Seconds: 1}}
	payload := []byte("OggS-fake-audio")
	boom := errors.New("provider offline")

	cases := []struct {
		name      string
		body      string
		postErr   error
		want      string
		wantCause error
		wantErr   bool
	}{
		{name: "text", body: `{"text":"hasil transkrip"}`, want: "hasil transkrip"},
		{name: "nested", body: `{"data":{"result":"dari data"}}`, want: "dari data"},
		{name: "empty transcript", body: `{"text":"   "}`, wantErr: true},
		{name: "truncated json", body: `{"text":`, wantErr: true},
		{name: "network cause", postErr: boom, wantCause: boom, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newMediaToolsRegistry(&Deps{Env: &config.Env{XTermAPIKey: "fixture-key", XTermAPIURL: base}})
			m.postDo = func(req *http.Request) (*http.Response, error) {
				if req.URL.Path != "/api/audioProcessing/transcribe" {
					t.Errorf("provider path = %q", req.URL.Path)
				}
				if tc.postErr != nil {
					return nil, tc.postErr
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			}
			got, err := transcribeOfflineAudio(context.Background(), m, env, payload)
			if tc.wantErr {
				if err == nil || (tc.wantCause != nil && !errors.Is(err, tc.wantCause)) {
					t.Fatalf("err = %v, want error (%v)", err, tc.wantCause)
				}
				if got != "" {
					t.Fatalf("failed transcript = %q, want empty", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("transcript = %q, err = %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestTranscribeOfflineAudioCanceledContextKeepsCause(t *testing.T) {
	m := newMediaToolsRegistry(&Deps{Env: &config.Env{XTermAPIKey: "fixture-key", XTermAPIURL: "http://93.184.216.34"}})
	m.postDo = func(*http.Request) (*http.Response, error) { return nil, errors.New("must not be called") }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := transcribeOfflineAudio(ctx, m, ingest.Envelope{Media: ingest.MediaInfo{Seconds: 1}}, []byte("OggS-fake"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
}
