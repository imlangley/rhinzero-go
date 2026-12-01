package commands

// tts_ai_opus_test.go — the AI voice action must reach WhatsApp as a real
// OGG/Opus PTT voice note. v1 sends the ElevenLabs payload with ptt:true
// (helpers/interactive.js:1280-1288) while the shared send boundary only
// accepts a real Opus payload as PTT (internal/wa/send.go audioMime), so the
// handler transcodes through the same converter .tovn rides. Ordinary .voice
// audio stays the provider MP3 with ptt=false.

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// voiceMP3Fixture encodes a real short MP3 with ffmpeg. The AI path needs a
// decodable source, not just MP3 magic; a missing encoder/ffprobe skips honestly.
func voiceMP3Fixture(t *testing.T) []byte {
	t.Helper()
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s unavailable; real TTS transcode not proven", bin)
		}
	}
	path := filepath.Join(t.TempDir(), "voice.mp3")
	cmd := exec.Command("ffmpeg", "-hide_banner", "-nostdin", "-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=0.4",
		"-c:a", "libmp3lame", "-b:a", "64k", "-f", "mp3", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("mp3 fixture unavailable: %v (%s)", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read mp3 fixture: %v", err)
	}
	return data
}

func voiceAIContext(cmd, args string) *dispatch.CommandContext {
	return &dispatch.CommandContext{
		Envelope: ingest.Envelope{
			MessageID: "tts-ai-opus", ChatJID: userJID, SenderJID: userJID, Kind: ingest.KindMessage,
			Prefix: ".", Command: cmd, RawArgs: args,
		},
		Timer: observability.StartTiming(cmd, observability.ChatDM),
	}
}

func TestAIOutputVoiceAIConvertsProviderMP3ToOpusPTT(t *testing.T) {
	mp3 := voiceMP3Fixture(t)
	var wire string
	h := newVoiceHarness(t, VoiceOptions{
		Voices: syntheticVoices,
		Env:    &config.Env{XTermAPIURL: "https://relay.example", XTermAPIKey: "synthetic-key"},
		Fetch:  fetchStub(&wire, mp3, nil),
	})
	route, ok := h.router.Lookup("voice")
	if !ok {
		t.Fatal("voice route missing")
	}
	cc := voiceAIContext("voice", "halo dunia")
	if err := route.Spec.Handler(AIVoiceContext(context.Background()), cc); err != nil {
		t.Fatalf("AI voice: %v", err)
	}
	if len(h.media.audios) != 1 || h.media.ptts != 1 {
		t.Fatalf("audios=%d ptt=%d, want one voice note", len(h.media.audios), h.media.ptts)
	}
	sent := h.media.audios[0]
	if !bytes.HasPrefix(sent, []byte("OggS")) || !bytes.Contains(sent, []byte("OpusHead")) {
		t.Fatal("AI voice did not send real Ogg/Opus bytes")
	}
	if bytes.Equal(sent, mp3) {
		t.Fatal("provider MP3 was sent unconverted as a PTT")
	}
	u, err := url.Parse(wire)
	if err != nil || u.Query().Get("voice") != "Bella" || u.Query().Get("text") != "halo dunia" {
		t.Fatalf("relay wire = %q (err=%v), want configured AI voice", wire, err)
	}
}

func TestAIOutputVoiceOrdinaryStaysProviderMP3NoPTT(t *testing.T) {
	mp3 := voiceMP3Fixture(t)
	var wire string
	h := newVoiceHarness(t, VoiceOptions{
		Voices: syntheticVoices,
		Env:    &config.Env{XTermAPIURL: "https://relay.example", XTermAPIKey: "synthetic-key"},
		Fetch:  fetchStub(&wire, mp3, nil),
	})
	if err := h.run(t, "voice", "bella halo dunia"); err != nil {
		t.Fatalf("ordinary voice: %v", err)
	}
	if len(h.media.audios) != 1 || h.media.ptts != 0 {
		t.Fatalf("audios=%d ptt=%d, want ordinary MP3 audio", len(h.media.audios), h.media.ptts)
	}
	if !bytes.Equal(h.media.audios[0], mp3) {
		t.Fatal("ordinary voice must keep the provider MP3 untouched")
	}
}

func TestAIOutputVoiceAIConversionFailureNoSendMediaFailed(t *testing.T) {
	// Passes the relay's audio sniff (MPEG frame sync) but cannot be decoded:
	// a real local-encoder failure, not a fake SendAudio rejection.
	corrupt := []byte{0xFF, 0xFB, 0x90, 0x00, 0x00, 0x00, 0x00, 0x00}
	h := newVoiceHarness(t, VoiceOptions{
		Voices: syntheticVoices,
		Env:    &config.Env{XTermAPIURL: "https://relay.example", XTermAPIKey: "synthetic-key"},
		Fetch: func(context.Context, string, int) ([]byte, error) {
			return corrupt, nil
		},
	})
	route, ok := h.router.Lookup("voice")
	if !ok {
		t.Fatal("voice route missing")
	}
	cc := voiceAIContext("voice", "halo dunia")
	err := route.Spec.Handler(AIVoiceContext(context.Background()), cc)
	if err == nil || !strings.Contains(err.Error(), "voice opus") {
		t.Fatalf("conversion failure = %v, want a wrapped encoder cause", err)
	}
	var usage *dispatch.UsageError
	if errors.As(err, &usage) {
		t.Fatalf("conversion failure classified as usage: %v", err)
	}
	if !cc.MediaFailed() {
		t.Fatal("conversion failure did not mark the media failed")
	}
	if len(h.media.audios) != 0 {
		t.Fatal("conversion failure still sent audio")
	}
	if len(h.media.replies) != 0 {
		t.Fatalf("handler replied on failure: %v", h.media.replies)
	}
}
