package commands

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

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
		{"oversized", make([]byte, rhinAPIAudioMaxInput+1), 1},
		{"long duration", payload, maxOfflineTranscribeSeconds + 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaVoiceNote, Seconds: tc.seconds}}
			_, err := TranscribeOfflineAudio(context.Background(), &Deps{}, env, tc.data)
			var usage *dispatch.UsageError
			want := offlineTranscribeFailure
			if tc.name == "oversized" {
				want = media.SizeHint(uint64(len(tc.data)), rhinAPIAudioMaxInput)
			}
			if !errors.As(err, &usage) || usage.Message != want {
				t.Fatalf("err = %v, want one v1-style usage hint", err)
			}
		})
	}
}

// TestTranscribeOfflineAudioServiceCapRefusedBeforePost is the concrete cap bug
// regression: a 16 MiB + 1 valid-looking Ogg payload is still far below the
// 100 MB global media cap, but the canonical /v1/ai/audio input cap is 16 MiB.
// It must be refused as usage BEFORE the remote attempt: zero POSTs, with the
// no-retry marker still untouched because MarkNoRetry sits after this guard.
func TestTranscribeOfflineAudioServiceCapRefusedBeforePost(t *testing.T) {
	posts := 0
	client := newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		posts++
		return rhinAPIJSONResponse(req, http.StatusOK,
			`{"data":{"mode":"transcribe","text":"should not happen"},"meta":{"request_id":"req-unexpected"}}`), nil
	}))
	m := newMediaToolsRegistry(&Deps{RhinAPI: client})
	// Ogg-prefixed so validateAudioInput would accept it; size guard fires first.
	payload := append([]byte("OggS"), make([]byte, rhinAPIAudioMaxInput+1-len("OggS"))...)
	if len(payload) != rhinAPIAudioMaxInput+1 {
		t.Fatalf("fixture payload = %d bytes, want %d", len(payload), rhinAPIAudioMaxInput+1)
	}
	if validateAudioInput(payload) != nil {
		t.Fatal("fixture payload must be valid-looking audio so only the size guard can refuse it")
	}
	env := ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaVoiceNote, Seconds: 1}}
	_, err := transcribeOfflineAudio(context.Background(), m, env, payload)
	var usage *dispatch.UsageError
	wantHint := media.SizeHint(uint64(len(payload)), rhinAPIAudioMaxInput)
	if !errors.As(err, &usage) || usage.Message != wantHint {
		t.Fatalf("err = %v, want usage with the real 16 MiB cap hint %q", err, wantHint)
	}
	if posts != 0 {
		t.Fatalf("provider POSTs = %d, want 0 (bad input must be refused before the attempt)", posts)
	}
}

func TestTranscribeOfflineAudioUnconfiguredRhinAPIUsage(t *testing.T) {
	env := ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaVoiceNote, Seconds: 1}}
	_, err := TranscribeOfflineAudio(context.Background(), &Deps{}, env, []byte("OggS-fake-audio"))
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || usage.Message != offlineTranscribeFailure {
		t.Fatalf("err = %v, want the existing offline failure usage hint", err)
	}
}

func TestTranscribeOfflineAudioProviderContract(t *testing.T) {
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
		{
			name: "canonical text",
			body: `{"data":{"mode":"transcribe","text":"hasil transkrip"},"meta":{"request_id":"req-offline","provider":"termai"}}`,
			want: "hasil transkrip",
		},
		{
			name:    "empty transcript",
			body:    `{"data":{"mode":"transcribe","text":"   "},"meta":{}}`,
			wantErr: true,
		},
		{
			name:    "legacy flat text",
			body:    `{"text":"hasil transkrip"}`,
			wantErr: true,
		},
		{
			name:    "legacy nested result",
			body:    `{"data":{"result":"dari data"}}`,
			wantErr: true,
		},
		{
			name:    "truncated json",
			body:    `{"data":`,
			wantErr: true,
		},
		{
			name:      "network cause",
			postErr:   boom,
			wantCause: boom,
			wantErr:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodPost || req.URL.Path != "/v1/ai/audio" || req.URL.Query().Get("mode") != "transcribe" {
					t.Errorf("provider request = %s %s?%s, want POST /v1/ai/audio?mode=transcribe",
						req.Method, req.URL.Path, req.URL.RawQuery)
				}
				if got := req.Header.Get("Authorization"); got != "Bearer synthetic-rhinapi-key" {
					t.Errorf("Authorization = %q, want RhinAPI bearer", got)
				}
				if got := req.Header.Get("Content-Type"); got != "application/octet-stream" {
					t.Errorf("Content-Type = %q, want raw octet-stream", got)
				}
				body, err := io.ReadAll(req.Body)
				if err != nil || !bytes.Equal(body, payload) {
					t.Errorf("provider body = %q (err %v), want raw audio bytes", body, err)
				}
				if tc.postErr != nil {
					return nil, tc.postErr
				}
				return rhinAPIJSONResponse(req, http.StatusOK, tc.body), nil
			}))
			m := newMediaToolsRegistry(&Deps{RhinAPI: client})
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

func TestTranscribeOfflineAudioKeeps30sTimeout(t *testing.T) {
	client := newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		deadline, ok := req.Context().Deadline()
		if !ok {
			t.Error("offline transcribe request has no deadline")
		} else if remaining := time.Until(deadline); remaining <= 25*time.Second || remaining > 30*time.Second {
			t.Errorf("offline transcribe deadline remaining = %v, want the preserved 30s budget", remaining)
		}
		return rhinAPIJSONResponse(req, http.StatusOK,
			`{"data":{"mode":"transcribe","text":"oke"},"meta":{"request_id":"req-offline"}}`), nil
	}))
	m := newMediaToolsRegistry(&Deps{RhinAPI: client})
	got, err := transcribeOfflineAudio(context.Background(), m,
		ingest.Envelope{Media: ingest.MediaInfo{Seconds: 1}}, []byte("OggS-fake"))
	if err != nil || got != "oke" {
		t.Fatalf("transcript = %q, err = %v, want oke", got, err)
	}
}

func TestTranscribeOfflineAudioCanceledContextKeepsCause(t *testing.T) {
	client := newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("must not be called")
	}))
	m := newMediaToolsRegistry(&Deps{RhinAPI: client})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := transcribeOfflineAudio(ctx, m, ingest.Envelope{Media: ingest.MediaInfo{Seconds: 1}}, []byte("OggS-fake"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
}
