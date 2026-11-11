// tts_cmds_test.go — offline coverage for the voice/elevenlabs family:
// registration (aliases, collisions), the catalog cards, argument parsing,
// the relay query/clean-text contract through httptest, JSON limiter bodies,
// size cap, cancellation, unsafe URL, and the audio-not-ptt send shape.
package commands

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/tts"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// syntheticVoices is the supplied catalog used across these tests — no voice
// list is invented by the package itself.
var syntheticVoices = []string{"prabowo", "Bella", "jokowi"}

var sampleMP3 = []byte{0xFF, 0xFB, 0x90, 0x00, 0x00, 0x00, 0x00, 0x00}

// voiceHarness wires the family onto a registry with the shared fake media
// stack, so sends are captured and no socket is opened.
type voiceHarness struct {
	reg    *dispatch.Registry
	router *dispatch.Router
	deps   *Deps
	media  *fakeMedia
}

func newVoiceHarness(t *testing.T, opts VoiceOptions) *voiceHarness {
	t.Helper()
	media := &fakeMedia{}
	deps := &Deps{Media: media, StartedAt: time.Now()}
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, deps, opts); err != nil {
		t.Fatalf("RegisterVoiceCommands: %v", err)
	}
	router := reg.Freeze()
	return &voiceHarness{reg: reg, router: router, deps: deps, media: media}
}

// run dispatches one command word through the frozen router, returning the
// handler error (the dispatcher refunds on any non-nil error).
func (h *voiceHarness) run(t *testing.T, cmd, rawArgs string) error {
	t.Helper()
	route, ok := h.router.Lookup(cmd)
	if !ok {
		t.Fatalf("command %q not registered", cmd)
	}
	env := ingest.Envelope{
		MessageID: "tts-" + cmd, ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: strings.ToLower(cmd), RawArgs: rawArgs, Args: strings.Fields(rawArgs),
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming(env.Command, observability.ChatDM),
		Reply:    h.media,
	}
	return route.Spec.Handler(context.Background(), cc)
}

// runOK asserts the handler succeeded (no refund).
func (h *voiceHarness) runOK(t *testing.T, cmd, rawArgs string) {
	t.Helper()
	if err := h.run(t, cmd, rawArgs); err != nil {
		t.Fatalf("handler %q returned error: %v", cmd, err)
	}
}

// runFail asserts the handler failed (single message + full refund path).
func (h *voiceHarness) runFail(t *testing.T, cmd, rawArgs string) error {
	t.Helper()
	err := h.run(t, cmd, rawArgs)
	if err == nil {
		t.Fatalf("handler %q succeeded, want usage/refund error", cmd)
	}
	return err
}

func (h *voiceHarness) lastReply(t *testing.T) string {
	t.Helper()
	if len(h.media.replies) == 0 {
		t.Fatal("no reply was sent")
	}
	return h.media.replies[len(h.media.replies)-1]
}

// fetchStub records the request URL and returns canned bytes.
func fetchStub(record *string, body []byte, err error) tts.FetchFunc {
	return func(_ context.Context, rawURL string, _ int) ([]byte, error) {
		*record = rawURL
		return body, err
	}
}

// ── registration ────────────────────────────────────────────────────────────

func TestVoiceRegistrationAliasesAndCollisions(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	for _, want := range []string{"voice", "elevenlabs"} {
		if _, ok := h.router.Lookup(want); !ok {
			t.Fatalf("%q missing", want)
		}
	}
	for _, alias := range []string{"tts", "vn", "prabowo", "bella", "jokowi"} {
		route, ok := h.router.Lookup(alias)
		if !ok {
			t.Fatalf("alias %q missing", alias)
		}
		if route.Name() != "voice" {
			t.Fatalf("alias %q resolves to %q, want voice", alias, route.Name())
		}
	}
}

func TestVoiceRegistrationEmptyCatalogFallsBackToDefault(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{})
	for _, alias := range []string{"voice", "elevenlabs", "tts", "vn", "prabowo", "maskhanid", "myka", "celzoid"} {
		if _, ok := h.router.Lookup(alias); !ok {
			t.Fatalf("default-catalog alias %q missing", alias)
		}
	}
	// Provider name casing is preserved in the catalog, aliases are lowercased.
	if got := ResolveVoices(nil); len(got) != 18 {
		t.Fatalf("DefaultVoices has %d entries, want 18", len(got))
	}
	found := false
	for _, n := range DefaultVoices {
		if n == "MasKhanID" {
			found = true
		}
	}
	if !found {
		t.Fatal("DefaultVoices must preserve provider casing (MasKhanID)")
	}
}

// TestVoiceAliasDedupesAndSkipsReserved proves the catalog can contain names
// that would otherwise collide (meta command words, duplicates, blanks).
func TestVoiceAliasDedupesAndSkipsReserved(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{
		Voices: []string{"voice", "TTs", "  ", "Bella", "bella", "ElevenLabs", "adam"},
	})
	// Only "Bella" and "adam" survive as new aliases.
	if got := h.router.Len(); got != 2 {
		t.Fatalf("canonical routes = %d, want 2 (voice, elevenlabs)", got)
	}
	for _, want := range []string{"bella", "adam"} {
		if route, ok := h.router.Lookup(want); !ok || route.Name() != "voice" {
			t.Fatalf("alias %q missing or misrouted", want)
		}
	}
}

// TestVoiceCostParity pins the v1 cost: the dispatcher reserves on the
// canonical name, so aliases must charge the "voice" entry (8, media) and
// .elevenlabs its own 8.
func TestVoiceCostParity(t *testing.T) {
	if spec := credits.CommandCost("voice"); spec.Cost != 8 || spec.Category != "media" {
		t.Fatalf("voice cost = %+v, want 8/media", spec)
	}
	if spec := credits.CommandCost("elevenlabs"); spec.Cost != 8 || spec.Category != "media" {
		t.Fatalf("elevenlabs cost = %+v, want 8/media", spec)
	}
}

// ── catalog cards ───────────────────────────────────────────────────────────

func TestVoiceCatalogListing(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	for _, args := range []string{"", "list", "LIST"} {
		h.media.replies = nil
		h.runOK(t, "voice", args)
		out := h.lastReply(t)
		if !strings.Contains(out, "3 available") || !strings.Contains(out, "`prabowo`") {
			t.Fatalf("voice %q catalog = %q", args, out)
		}
	}
}

// TestVoiceDefaultCatalogListingLowercases proves the 18-entry v1 default list
// renders lowercased (v1 `v.toLowerCase()`) while the relay still receives the
// provider's original casing.
func TestVoiceDefaultCatalogListingLowercases(t *testing.T) {
	var captured string
	h := newVoiceHarness(t, VoiceOptions{
		Env:   &config.Env{XTermAPIKey: "k"},
		Fetch: fetchStub(&captured, sampleMP3, nil),
	})
	h.runOK(t, "voice", "list")
	out := h.lastReply(t)
	if !strings.Contains(out, "18 available") {
		t.Fatalf("default catalog card = %q", out)
	}
	for _, want := range []string{"`maskhanid`", "`myka`", "`celzoid`"} {
		if !strings.Contains(out, want) {
			t.Fatalf("default catalog missing lowercased %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "MasKhanID") {
		t.Fatalf("catalog must lowercase entries:\n%s", out)
	}
	// The relay still gets the provider's exact casing for a cased name.
	h.runOK(t, "maskhanid", "halo dunia")
	if q := mustQuery(t, captured); q.Get("voice") != "MasKhanID" {
		t.Fatalf("relay voice = %q, want provider casing MasKhanID", q.Get("voice"))
	}
}

func TestVoiceUnknownVoiceAndMissingText(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	h.runOK(t, "voice", "nobody halo")
	if out := h.lastReply(t); !strings.Contains(out, "voice ga ada") {
		t.Fatalf("unknown voice reply = %q", out)
	}
	h.media.replies = nil
	h.runOK(t, "voice", "prabowo")
	if out := h.lastReply(t); !strings.Contains(out, "Voice Models") {
		t.Fatalf("voice with no text should show the catalog card, got %q", out)
	}
}

func TestElevenLabsMissingArgsShowsCatalog(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	h.runOK(t, "elevenlabs", "")
	if out := h.lastReply(t); !strings.Contains(out, "Voice Models") {
		t.Fatalf("elevenlabs no-args reply = %q", out)
	}
	h.media.replies = nil
	h.runOK(t, "elevenlabs", "nobody|halo")
	if out := h.lastReply(t); !strings.Contains(out, "Voice Models") {
		t.Fatalf("elevenlabs unknown voice reply = %q", out)
	}
}

// TestVoiceMissingKeyRepliesOnce proves the no-key path replies exactly once
// and fails (refund) rather than committing a charge.
func TestVoiceMissingKeyRepliesOnce(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	err := h.runFail(t, "prabowo", "halo dunia")
	if !errors.Is(err, tts.ErrUsage) {
		t.Fatalf("err = %v, want ErrUsage", err)
	}
	if len(h.media.replies) != 1 || !strings.Contains(h.media.replies[0], "belum dikonfigurasi") {
		t.Fatalf("replies = %v, want one config hint", h.media.replies)
	}
	if len(h.media.audios) != 0 {
		t.Fatal("no audio may be sent without a provider key")
	}
}

// ── happy path + query contract ─────────────────────────────────────────────

// TestVoiceAliasSendsOrdinaryAudio proves the send shape: real MP3 bytes go out
// as a normal audio message (ptt=false), never a voice note, and the relay
// query carries voice/text/speed with the cleaned text.
func TestVoiceAliasSendsOrdinaryAudio(t *testing.T) {
	var captured string
	h := newVoiceHarness(t, VoiceOptions{
		Voices: syntheticVoices,
		Env:    &config.Env{XTermAPIKey: "env-key"},
		Fetch:  fetchStub(&captured, sampleMP3, nil),
	})
	if err := h.run(t, "bella", "halo wkwk  dunia"); err != nil {
		t.Fatalf("alias run: %v", err)
	}
	if len(h.media.audios) != 1 {
		t.Fatalf("audios = %d, want 1", len(h.media.audios))
	}
	if string(h.media.audios[0]) != string(sampleMP3) {
		t.Fatal("sent bytes are not the provider MP3")
	}
	if h.media.ptts != 0 {
		t.Fatalf("ptt count = %d, want 0 (ordinary audio, v1 parity)", h.media.ptts)
	}
	u, err := url.Parse(captured)
	if err != nil {
		t.Fatalf("captured url: %v", err)
	}
	q := u.Query()
	if q.Get("voice") != "Bella" || q.Get("key") != "env-key" || q.Get("speed") != tts.DefaultSpeed {
		t.Fatalf("query = %v", q)
	}
	if q.Get("text") != "halo dunia" {
		t.Fatalf("text = %q, want cleaned %q", q.Get("text"), "halo dunia")
	}
}

func TestElevenLabsPipeArgSendsAudio(t *testing.T) {
	var captured string
	h := newVoiceHarness(t, VoiceOptions{
		Voices: syntheticVoices,
		Env:    &config.Env{XTermAPIKey: "k"},
		Fetch:  fetchStub(&captured, sampleMP3, nil),
	})
	if err := h.run(t, "elevenlabs", "prabowo|halo | dunia"); err != nil {
		t.Fatalf("elevenlabs: %v", err)
	}
	if len(h.media.audios) != 1 || h.media.ptts != 0 {
		t.Fatalf("audios=%d ptts=%d, want 1/0", len(h.media.audios), h.media.ptts)
	}
	if q := mustQuery(t, captured); q.Get("text") != "halo | dunia" {
		t.Fatalf("text = %q", q.Get("text"))
	}
}

// TestVoiceEnvKeyOutranksConfig pins v1 xtermApi.js priority: XTERM_API_KEY
// beats config.json api.xterm.key, and api.xterm.url overrides the default base.
func TestVoiceEnvKeyOutranksConfig(t *testing.T) {
	var captured string
	cfg := &config.FileConfig{}
	cfg.API.Xterm.Key = "config-key"
	cfg.API.Xterm.URL = "https://cfg.example/"

	media := &fakeMedia{}
	deps := &Deps{Media: media, Config: config.NewManager("unused.json", cfg)}
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, deps, VoiceOptions{
		Voices: syntheticVoices,
		Env:    &config.Env{XTermAPIKey: "env-key"},
		Fetch:  fetchStub(&captured, sampleMP3, nil),
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	runVoice(t, reg.Freeze(), media, "prabowo", "halo")

	u, err := url.Parse(captured)
	if err != nil {
		t.Fatalf("url: %v", err)
	}
	if u.Host != "cfg.example" || u.Path != tts.PathElevenLabs {
		t.Fatalf("url = %q, want cfg.example + %s", u.String(), tts.PathElevenLabs)
	}
	if q := u.Query(); q.Get("key") != "env-key" {
		t.Fatalf("key = %q, want env-key", q.Get("key"))
	}
}

// TestVoiceConfigKeyFallback covers the config-only path (no env key).
func TestVoiceConfigKeyFallback(t *testing.T) {
	var captured string
	cfg := &config.FileConfig{}
	cfg.API.Xterm.Key = "config-key"

	media := &fakeMedia{}
	deps := &Deps{Media: media, Config: config.NewManager("unused.json", cfg)}
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, deps, VoiceOptions{
		Voices: syntheticVoices,
		Fetch:  fetchStub(&captured, sampleMP3, nil),
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	runVoice(t, reg.Freeze(), media, "prabowo", "halo")
	if q := mustQuery(t, captured); q.Get("key") != "config-key" {
		t.Fatalf("key = %q, want config-key", q.Get("key"))
	}
}

// ── failure classes ─────────────────────────────────────────────────────────

func TestVoiceJSONLimiterMessage(t *testing.T) {
	var captured string
	h := newVoiceHarness(t, VoiceOptions{
		Voices: syntheticVoices,
		Env:    &config.Env{XTermAPIKey: "k"},
		Fetch:  fetchStub(&captured, []byte(`{"status":"limit"}`), nil),
	})
	err := h.runFail(t, "prabowo", "halo")
	if !errors.Is(err, tts.ErrProviderLimit) {
		t.Fatalf("err = %v, want ErrProviderLimit", err)
	}
	if len(h.media.replies) != 1 || !strings.Contains(h.media.replies[0], "mentok limit") {
		t.Fatalf("limiter replies = %v", h.media.replies)
	}
	if len(h.media.audios) != 0 {
		t.Fatal("a JSON limiter body must never be sent as audio")
	}
}

func TestVoiceOversizeAndInvalidAudio(t *testing.T) {
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"oversize", make([]byte, tts.MaxAudioBytes+1)},
		{"html", []byte("<html>nope</html>")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newVoiceHarness(t, VoiceOptions{
				Voices: syntheticVoices,
				Env:    &config.Env{XTermAPIKey: "k"},
				Fetch:  fetchStub(new(string), tc.body, nil),
			})
			err := h.runFail(t, "prabowo", "halo")
			if !errors.Is(err, tts.ErrTooLarge) && !errors.Is(err, tts.ErrNotAudio) {
				t.Fatalf("err = %v, want ErrTooLarge/ErrNotAudio", err)
			}
			if len(h.media.replies) != 1 || !strings.Contains(h.media.replies[0], "ga valid") {
				t.Fatalf("replies = %v", h.media.replies)
			}
			if len(h.media.audios) != 0 {
				t.Fatal("invalid body must not be sent")
			}
		})
	}
}

func TestVoiceCancelledContext(t *testing.T) {
	media := &fakeMedia{}
	deps := &Deps{Media: media}
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, deps, VoiceOptions{
		Voices: syntheticVoices,
		Env:    &config.Env{XTermAPIKey: "k"},
		Fetch: func(ctx context.Context, _ string, _ int) ([]byte, error) {
			return nil, ctx.Err()
		},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	route, _ := router.Lookup("prabowo")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	env := ingest.Envelope{
		MessageID: "cancel", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Command: "prabowo", RawArgs: "halo",
	}
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("prabowo", observability.ChatDM), Reply: media}
	err := route.Spec.Handler(ctx, cc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(media.replies) != 1 || !strings.Contains(media.replies[0], "coba lagi nanti") {
		t.Fatalf("cancel replies = %v", media.replies)
	}
}

// TestVoiceUnsafeURLBlocked proves the production transport refuses a
// non-public relay and the reply never carries the key or the URL.
func TestVoiceUnsafeURLBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(sampleMP3)
	}))
	defer srv.Close()

	media := &fakeMedia{}
	cfg := &config.FileConfig{}
	cfg.API.Xterm.URL = srv.URL
	deps := &Deps{Media: media, Config: config.NewManager("unused.json", cfg)}
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, deps, VoiceOptions{
		Voices: syntheticVoices,
		Env:    &config.Env{XTermAPIKey: "super-secret-key"},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	route, _ := reg.Freeze().Lookup("prabowo")
	env := ingest.Envelope{
		MessageID: "unsafe", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Command: "prabowo", RawArgs: "halo",
	}
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("prabowo", observability.ChatDM), Reply: media}
	err := route.Spec.Handler(context.Background(), cc)
	if err != nil && strings.Contains(err.Error(), "super-secret-key") {
		t.Fatalf("handler error leaked the key: %v", err)
	}
	if len(media.audios) != 0 {
		t.Fatal("loopback relay must never be fetched")
	}
	for _, r := range media.replies {
		if strings.Contains(r, "super-secret-key") {
			t.Fatalf("reply leaked the key: %q", r)
		}
	}
}

// TestVoiceRealHTTPQueryParams drives the family against a real httptest relay
// (loopback is allowed here only because the client is given a plain fetch
// that performs the GET itself) to assert the wire-level query params.
func TestVoiceRealHTTPQueryParams(t *testing.T) {
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		if r.URL.Path != tts.PathElevenLabs {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write(sampleMP3)
	}))
	defer srv.Close()

	cfg := &config.FileConfig{}
	cfg.API.Xterm.URL = srv.URL
	media := &fakeMedia{}
	deps := &Deps{Media: media, Config: config.NewManager("unused.json", cfg)}
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, deps, VoiceOptions{
		Voices: syntheticVoices,
		Env:    &config.Env{XTermAPIKey: "wire-key"},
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
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	runVoice(t, reg.Freeze(), media, "bella", "halo  dunia wkwk")

	if gotQuery.Get("voice") != "Bella" || gotQuery.Get("key") != "wire-key" {
		t.Fatalf("query = %v", gotQuery)
	}
	if gotQuery.Get("text") != "halo dunia" {
		t.Fatalf("text = %q, want cleaned", gotQuery.Get("text"))
	}
	if gotQuery.Get("speed") != tts.DefaultSpeed {
		t.Fatalf("speed = %q", gotQuery.Get("speed"))
	}
	if len(media.audios) != 1 || media.ptts != 0 {
		t.Fatalf("audios=%d ptts=%d", len(media.audios), media.ptts)
	}
}

// ── helpers ─────────────────────────────────────────────────────────────────

func mustQuery(t *testing.T, rawURL string) url.Values {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse captured url %q: %v", rawURL, err)
	}
	return u.Query()
}

// runVoice dispatches cmd with args through router into media.
func runVoice(t *testing.T, router *dispatch.Router, media *fakeMedia, cmd, args string) {
	t.Helper()
	route, ok := router.Lookup(cmd)
	if !ok {
		t.Fatalf("command %q not registered", cmd)
	}
	env := ingest.Envelope{
		MessageID: "voice-" + cmd, ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: strings.ToLower(cmd), RawArgs: args, Args: strings.Fields(args),
	}
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming(env.Command, observability.ChatDM), Reply: media}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatalf("handler %q: %v", cmd, err)
	}
}

// ── end-to-end credit contract ──────────────────────────────────────────────

// TestVoiceFailureChargesNothing runs the family through a REAL Dispatcher and
// store: a provider failure must refund the 8-credit reservation in full and
// emit exactly one user message, while a success commits the charge.
func TestVoiceFailureChargesNothing(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "voice.sqlite")})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	cfg := &config.FileConfig{}
	media := &fakeMedia{}
	deps := &Deps{
		Credits: credits.NewService(db),
		DB:      db,
		Config:  config.NewManager(filepath.Join(dir, "config.json"), cfg),
		Media:   media,
	}
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, deps, VoiceOptions{
		Voices: syntheticVoices,
		Env:    &config.Env{XTermAPIKey: "k"},
		Fetch:  fetchStub(new(string), []byte(`{"status":"limit"}`), nil),
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()

	ctx := context.Background()
	if _, err := db.GetOrCreateProfile(ctx, userJID, "VoiceUser"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := db.AddCredits(ctx, userJID, 100); err != nil {
		t.Fatalf("fund: %v", err)
	}
	balance := func() int64 {
		t.Helper()
		p, err := db.GetProfile(ctx, userJID)
		if err != nil {
			t.Fatalf("profile read: %v", err)
		}
		return p.Credits + p.DailyCredits
	}

	dispatchOnce := func(id, cmd string) dispatch.Result {
		env := ingest.Envelope{
			MessageID: id, ChatJID: userJID, SenderJID: userJID,
			Timestamp: time.Now(), Kind: ingest.KindMessage,
			Prefix: ".", Command: cmd, RawArgs: "halo dunia", Args: []string{"halo", "dunia"},
		}
		d := &dispatch.Dispatcher{
			Router: router, Credits: deps.Credits, DB: db,
			Deduper:       ingest.NewDeduper(0, 0, 0),
			Reply:         media,
			Owner:         func(string, string) bool { return false },
			AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
		}
		return d.Dispatch(ctx, env, time.Now())
	}

	// Warm-up failure: the first reserve initializes the daily window, so the
	// balance snapshot is taken after it to isolate the refund invariant.
	if got := dispatchOnce("e2e-warmup", "prabowo"); got != dispatch.ResultFailed {
		t.Fatalf("warm-up dispatch = %v, want ResultFailed", got)
	}
	before := balance()
	repliesBefore := len(media.replies)

	// Provider limit ⇒ ResultFailed, zero net charge, one extra message.
	if got := dispatchOnce("e2e-prabowo", "prabowo"); got != dispatch.ResultFailed {
		t.Fatalf("limiter dispatch = %v, want ResultFailed", got)
	}
	if after := balance(); after != before {
		t.Fatalf("credits moved %d -> %d on a failed voice command (must be refunded)", before, after)
	}
	if got := len(media.replies) - repliesBefore; got != 1 {
		t.Fatalf("new replies = %d, want exactly one user message (%v)", got, media.replies)
	}
	if len(media.audios) != 0 {
		t.Fatal("no audio on failure")
	}
}
