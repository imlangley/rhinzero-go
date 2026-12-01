package commands

import (
	"bytes"
	"context"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// TestAIParityVoiceUsesConfiguredAIAndOpusPTT proves the AI voice branch uses
// cfg.ai_voice (not the default catalog voice) and sends a real Ogg/Opus PTT
// payload: the provider MP3 is transcoded before the shared send boundary.
func TestAIParityVoiceUsesConfiguredAIAndOpusPTT(t *testing.T) {
	mp3 := voiceMP3Fixture(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	fc := &config.FileConfig{}
	fc.Cfg.AIVoice = "jokowi"
	if err := config.SaveFileAtomic(cfgPath, fc); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	var wire string
	h := newVoiceHarness(t, VoiceOptions{
		Voices: syntheticVoices,
		Env:    &config.Env{XTermAPIURL: "https://relay.example", XTermAPIKey: "synthetic-key"},
		Fetch:  fetchStub(&wire, mp3, nil),
	})
	h.deps.Config = config.NewManager(cfgPath, loaded)

	route, ok := h.router.Lookup("voice")
	if !ok {
		t.Fatal("voice route missing")
	}
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{
			MessageID: "voice-source", ChatJID: userJID, SenderJID: userJID, Kind: ingest.KindMessage,
			Prefix: ".", Command: "voice", RawArgs: "halo, apa kabar",
		},
	}
	if err := route.Spec.Handler(AIVoiceContext(context.Background()), cc); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(wire)
	if err != nil || u.Query().Get("voice") != "jokowi" || u.Query().Get("text") != "halo, apa kabar" {
		t.Fatalf("relay wire = %q (err=%v), want the configured AI voice", wire, err)
	}
	if len(h.media.audios) != 1 || h.media.ptts != 1 {
		t.Fatalf("audios=%d ptt=%d, want one voice note", len(h.media.audios), h.media.ptts)
	}
	if !bytes.HasPrefix(h.media.audios[0], []byte("OggS")) || !bytes.Contains(h.media.audios[0], []byte("OpusHead")) {
		t.Fatal("AI voice did not send real Ogg/Opus bytes")
	}
}
