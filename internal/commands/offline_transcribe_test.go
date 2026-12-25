package commands

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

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
// 100 MB global media cap, but the audio input cap is 16 MiB.
// It must be refused as usage BEFORE the remote attempt: zero POSTs, with the
// no-retry marker still untouched because MarkNoRetry sits after this guard.
func TestTranscribeOfflineAudioServiceCapRefusedBeforePost(t *testing.T) {
	posts := 0
	m := newMediaToolsRegistry(&Deps{STT: fakeSTT(func(context.Context, []byte) (string, error) {
		posts++
		return "should not happen", nil
	})})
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

func TestTranscribeOfflineAudioUnconfiguredUsage(t *testing.T) {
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
	for _, tc := range []struct {
		name, text string
		err        error
		want       string
	}{
		{"text", "hasil transkrip", nil, "hasil transkrip"},
		{"empty transcript", "", nil, ""},
		{"too long", strings.Repeat("a", maxMediaToolReplyText+1), nil, ""},
		{"provider cause", "", boom, ""},
		{"canceled", "", context.Canceled, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			m := newMediaToolsRegistry(&Deps{STT: fakeSTT(func(_ context.Context, audio []byte) (string, error) {
				calls++
				if !bytes.Equal(audio, payload) {
					t.Errorf("audio = %q, want the raw bytes", audio)
				}
				return tc.text, tc.err
			})})
			got, err := transcribeOfflineAudio(context.Background(), m, env, payload)
			if got != tc.want || (tc.want == "") != (err != nil) || (tc.err != nil && !errors.Is(err, tc.err)) || calls != 1 {
				t.Fatalf("transcript = %q, err = %v, calls = %d, want %q", got, err, calls, tc.want)
			}
		})
	}
}
