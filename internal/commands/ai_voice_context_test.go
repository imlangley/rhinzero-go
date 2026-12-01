package commands

import (
	"context"
	"net/url"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestAIParityVoiceUsesConfiguredVoiceAndPTT(t *testing.T) {
	var wire string
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices,
		Env:   &config.Env{XTermAPIURL: "https://public.example", XTermAPIKey: "synthetic-key"},
		Fetch: fetchStub(&wire, sampleMP3, nil)})
	route, _ := h.router.Lookup("voice")
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "synthetic@lid", SenderJID: "synthetic@lid", MessageID: "voice-source", Command: "voice", RawArgs: "halo, apa kabar"}, Reply: h.media}
	if err := route.Spec.Handler(AIVoiceContext(context.Background()), cc); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(wire)
	if err != nil || u.Query().Get("voice") != "Bella" || u.Query().Get("text") != "halo, apa kabar" || h.media.ptts != 1 || len(h.media.audios) != 1 {
		t.Fatalf("voice wire/ptt mismatch: err=%v ptt=%d audio=%d", err, h.media.ptts, len(h.media.audios))
	}
}
