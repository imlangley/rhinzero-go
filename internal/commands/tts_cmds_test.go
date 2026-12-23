// tts_cmds_test.go — offline coverage for the voice/elevenlabs family:
// registration (aliases, collisions), the catalog cards, argument parsing,
// the shared RhinAPI GET /v1/ai/tts wire contract, strict MP3 output, size cap,
// cancellation, legacy Termai independence, and the audio-not-ptt send shape.
//
// Contract under test: the handler NEVER replies. No-work paths return
// *dispatch.UsageError (dispatcher refunds in FULL and sends the single message); real
// failures return a plain error (dispatcher owns the failure line). A handler
// reply on either path would double the user-visible message once the
// dispatcher correction lands, so these tests assert zero handler replies.
package commands

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/tts"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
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

// run executes one command word through the frozen router, returning the
// handler error verbatim.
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

// wantUsage asserts the handler returned a *dispatch.UsageError carrying want (a
// substring) and sent NO reply of its own.
func (h *voiceHarness) wantUsage(t *testing.T, cmd, rawArgs, want string) {
	t.Helper()
	err := h.run(t, cmd, rawArgs)
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("handler %q err = %v, want *dispatch.UsageError", cmd, err)
	}
	if !strings.Contains(ue.Message, want) {
		t.Fatalf("usage message = %q, want substring %q", ue.Message, want)
	}
	if len(h.media.replies) != 0 {
		t.Fatalf("handler %q must not reply on usage (double-message risk): %v", cmd, h.media.replies)
	}
}

// wantPlainError asserts the handler returned a non-UsageError and sent NO
// reply of its own (the dispatcher owns the failure line).
func (h *voiceHarness) wantPlainError(t *testing.T, cmd, rawArgs string) error {
	t.Helper()
	err := h.run(t, cmd, rawArgs)
	if err == nil {
		t.Fatalf("handler %q succeeded, want a failure error", cmd)
	}
	var ue *dispatch.UsageError
	if errors.As(err, &ue) {
		t.Fatalf("handler %q err = *dispatch.UsageError, want a plain failure error", cmd)
	}
	if len(h.media.replies) != 0 {
		t.Fatalf("handler %q must not reply on failure (double-message risk): %v", cmd, h.media.replies)
	}
	return err
}

// wantOK asserts the handler completed without error or reply.
func (h *voiceHarness) wantOK(t *testing.T, cmd, rawArgs string) {
	t.Helper()
	if err := h.run(t, cmd, rawArgs); err != nil {
		t.Fatalf("handler %q returned error: %v", cmd, err)
	}
}

type voiceRoundTripFunc func(*http.Request) (*http.Response, error)

func (f voiceRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newVoiceRhinAPIClient(t *testing.T, handler func(*http.Request) (*http.Response, error)) *rhinapi.Client {
	t.Helper()
	c, err := rhinapi.New("http://rhinapi.test:8090", "synthetic-rhinapi-key", &http.Client{Transport: voiceRoundTripFunc(handler)})
	if err != nil {
		t.Fatalf("rhinapi.New: %v", err)
	}
	return c
}

func voiceBinaryResponse(r *http.Request, status int, contentType string, body []byte) *http.Response {
	h := make(http.Header)
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	h.Set("X-Request-ID", "req-voice")
	h.Set("X-Rhin-Provider", "synthetic-provider")
	h.Set("X-Rhin-Attempts", "1")
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Request:    r,
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
}

func voiceMP3Response(r *http.Request, body []byte) *http.Response {
	return voiceBinaryResponse(r, http.StatusOK, "audio/mpeg", body)
}

func voiceJSONResponse(r *http.Request, status int, body string) *http.Response {
	return voiceBinaryResponse(r, status, "application/json", []byte(body))
}

func voiceMP3Client(t *testing.T, record **http.Request, body []byte) *rhinapi.Client {
	t.Helper()
	return newVoiceRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		if record != nil {
			*record = r
		}
		return voiceMP3Response(r, body), nil
	})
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
	if got := h.router.Len(); got != 2 {
		t.Fatalf("canonical routes = %d, want 2 (voice, elevenlabs)", got)
	}
	for _, want := range []string{"bella", "adam"} {
		if route, ok := h.router.Lookup(want); !ok || route.Name() != "voice" {
			t.Fatalf("alias %q missing or misrouted", want)
		}
	}
}

// TestVoiceStaticCostTable covers the static table only. Catalog aliases are
// billed by the dispatcher's source-verified voice branch, not this lookup.
func TestVoiceStaticCostTable(t *testing.T) {
	for _, tc := range []struct {
		trigger string
		cost    int
	}{
		{"voice", 8},
		{"elevenlabs", 8},
		{"tts", 8},     // approved voice alias price
		{"vn", 8},      // approved voice alias price
		{"prabowo", 1}, // static fallback; dispatch applies isVoiceAlias cost 8
	} {
		if spec := credits.CommandCost(tc.trigger); spec.Cost != tc.cost {
			t.Errorf("trigger %q cost = %d, want %d", tc.trigger, spec.Cost, tc.cost)
		}
	}
	if spec := credits.CommandCost("voice"); spec.Category != "media" {
		t.Errorf("voice category = %q, want media", spec.Category)
	}
}

// ── catalog cards / no-work outcomes ────────────────────────────────────────

func TestVoiceCatalogIsUsageNoReply(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	for _, args := range []string{"", "list", "LIST"} {
		h.media.replies = nil
		h.wantUsage(t, "voice", args, "3 pilihan")
	}
}

// TestVoiceDefaultCatalogListingLowercases proves the 18-entry v1 default list
// renders lowercased (v1 `v.toLowerCase()`) while the provider still receives
// the original casing.
func TestVoiceDefaultCatalogListingLowercases(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{})
	h.wantUsage(t, "voice", "list", "18 pilihan")
	// Re-run to capture the full card via a fresh UsageError.
	var ue *dispatch.UsageError
	if err := h.run(t, "voice", "list"); !errors.As(err, &ue) {
		t.Fatalf("want *dispatch.UsageError, got %v", err)
	}
	for _, want := range []string{"`maskhanid`", "`myka`", "`celzoid`"} {
		if !strings.Contains(ue.Message, want) {
			t.Fatalf("default catalog missing lowercased %s:\n%s", want, ue.Message)
		}
	}
	if strings.Contains(ue.Message, "MasKhanID") {
		t.Fatalf("catalog must lowercase entries:\n%s", ue.Message)
	}
}

func TestVoiceUnknownVoiceAndMissingTextAreUsage(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	h.wantUsage(t, "voice", "nobody halo", "voice-nya ga ada")
	h.wantUsage(t, "voice", "prabowo", "`.voice prabowo halo`")
	h.wantUsage(t, "prabowo", "", "tulis teks yang mau diomongin")
}

func TestElevenLabsMissingArgsIsUsage(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	h.wantUsage(t, "elevenlabs", "", "*Pilihan Suara*")
	h.wantUsage(t, "elevenlabs", "nobody|halo", "*Pilihan Suara*")
}

// TestVoiceLegacyDefaultKeyDoesNotUnlock proves legacy xterm env/config keys no
// longer unlock speech; only the shared injected RhinAPI client does.
func TestVoiceLegacyDefaultKeyDoesNotUnlock(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	cfg := &config.FileConfig{}
	cfg.API.Xterm.Key = "config-key"
	cfg.API.Xterm.URL = "https://cfg.example"
	h.deps.Config = config.NewManager("unused.json", cfg)
	h.deps.Env = &config.Env{XTermAPIKey: "env-key", XTermAPIURL: "https://env.example"}
	h.wantUsage(t, "prabowo", "halo dunia", "fitur suara belum aktif")
	if len(h.media.audios) != 0 {
		t.Fatal("legacy keys must not send audio")
	}
}

// ── happy path + query contract ─────────────────────────────────────────────

// TestVoiceAliasSendsOrdinaryAudio proves the send shape: real MP3 bytes go out
// as a normal audio message (ptt=false), never a voice note, and the shared
// RhinAPI request carries explicit voice/text/speed/pitch/format.
func TestVoiceAliasSendsOrdinaryAudio(t *testing.T) {
	var req *http.Request
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	h.deps.Env = &config.Env{XTermAPIKey: "xterm-must-not-be-used", XTermAPIURL: "https://xterm.invalid"}
	h.deps.RhinAPI = voiceMP3Client(t, &req, sampleMP3)
	h.wantOK(t, "bella", "halo wkwk  dunia")
	if len(h.media.audios) != 1 {
		t.Fatalf("audios = %d, want 1", len(h.media.audios))
	}
	if string(h.media.audios[0]) != string(sampleMP3) {
		t.Fatal("sent bytes are not the provider MP3")
	}
	if h.media.ptts != 0 {
		t.Fatalf("ptt count = %d, want 0 (ordinary audio, v1 parity)", h.media.ptts)
	}
	if req == nil {
		t.Fatal("RhinAPI service was not called")
	}
	if req.Method != http.MethodGet || req.URL.Path != "/v1/ai/tts" {
		t.Fatalf("request = %s %s, want GET /v1/ai/tts", req.Method, req.URL.Path)
	}
	q := req.URL.Query()
	if q.Get("voice") != "Bella" || q.Get("text") != "halo dunia" ||
		q.Get("speed") != tts.DefaultSpeed || q.Get("pitch") != "0" || q.Get("format") != "mp3" {
		t.Fatalf("query = %v", q)
	}
	if q.Has("key") || strings.Contains(req.URL.RawQuery, "synthetic-rhinapi-key") {
		t.Fatalf("key leaked into query: %q", req.URL.RawQuery)
	}
	if auth := req.Header.Get("Authorization"); auth != "Bearer synthetic-rhinapi-key" {
		t.Fatalf("Authorization = %q", auth)
	}
}

func TestElevenLabsPipeArgSendsAudio(t *testing.T) {
	var req *http.Request
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	h.deps.RhinAPI = voiceMP3Client(t, &req, sampleMP3)
	h.wantOK(t, "elevenlabs", "prabowo|halo | dunia")
	if len(h.media.audios) != 1 || h.media.ptts != 0 {
		t.Fatalf("audios=%d ptts=%d, want 1/0", len(h.media.audios), h.media.ptts)
	}
	if req == nil || req.URL.Query().Get("text") != "halo | dunia" || req.URL.Query().Get("voice") != "prabowo" {
		t.Fatalf("request = %v", req)
	}
}

// TestVoiceIgnoresLegacyXTermEnvAndConfig pins the new independence contract:
// old env/config xterm values are ignored; the injected RhinAPI client is the
// only speech path and receives the bearer key (never query).
func TestVoiceIgnoresLegacyXTermEnvAndConfig(t *testing.T) {
	var req *http.Request
	cfg := &config.FileConfig{}
	cfg.API.Xterm.Key = "config-key"
	cfg.API.Xterm.URL = "https://cfg.example"

	media := &fakeMedia{}
	deps := &Deps{Media: media, Config: config.NewManager("unused.json", cfg)}
	deps.Env = &config.Env{XTermAPIKey: "env-key", XTermAPIURL: "https://env.example"}
	deps.RhinAPI = voiceMP3Client(t, &req, sampleMP3)
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, deps, VoiceOptions{Voices: syntheticVoices}); err != nil {
		t.Fatalf("register: %v", err)
	}
	runVoice(t, reg.Freeze(), media, "prabowo", "halo")

	if req == nil {
		t.Fatal("RhinAPI service was not called")
	}
	if req.URL.Host != "rhinapi.test:8090" || req.URL.Path != "/v1/ai/tts" {
		t.Fatalf("request = %s, want injected RhinAPI host + /v1/ai/tts", req.URL.String())
	}
	if auth := req.Header.Get("Authorization"); auth != "Bearer synthetic-rhinapi-key" {
		t.Fatalf("Authorization = %q, want RhinAPI bearer", auth)
	}
	q := req.URL.Query()
	if q.Has("key") || q.Get("voice") != "prabowo" || q.Get("text") != "halo" {
		t.Fatalf("query = %v", q)
	}
}

// TestVoiceLegacyConfigOnlyDoesNotUnlock covers the old config-only path: it
// must now be an honest unconfigured usage outcome, never a request.
func TestVoiceLegacyConfigOnlyDoesNotUnlock(t *testing.T) {
	cfg := &config.FileConfig{}
	cfg.API.Xterm.Key = "config-key"
	cfg.API.Xterm.URL = "https://cfg.example"
	media := &fakeMedia{}
	deps := &Deps{Media: media, Config: config.NewManager("unused.json", cfg)}
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, deps, VoiceOptions{Voices: syntheticVoices}); err != nil {
		t.Fatalf("register: %v", err)
	}
	route, _ := reg.Freeze().Lookup("prabowo")
	env := ingest.Envelope{
		MessageID: "legacy-config", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Command: "prabowo", RawArgs: "halo",
	}
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("prabowo", observability.ChatDM), Reply: media}
	err := route.Spec.Handler(context.Background(), cc)
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) || !strings.Contains(ue.Message, "fitur suara belum aktif") {
		t.Fatalf("legacy config-only err = %v, want usage unavailable", err)
	}
	if len(media.audios) != 0 || len(media.replies) != 0 {
		t.Fatalf("legacy config-only sent audio/reply: audios=%d replies=%v", len(media.audios), media.replies)
	}
}

// ── failure classes (plain error, no own reply) ─────────────────────────────

func TestVoiceJSONLimiterIsPlainError(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	h.deps.RhinAPI = newVoiceRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		return voiceJSONResponse(r, http.StatusOK, `{"status":"limit"}`), nil
	})
	err := h.wantPlainError(t, "prabowo", "halo")
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "invalid_response" {
		t.Fatalf("err = %v, want preserved *rhinapi.Error invalid_response", err)
	}
	if len(h.media.audios) != 0 {
		t.Fatal("a JSON limiter body must never be sent as audio")
	}
}

func TestVoiceOversizeAndInvalidAudioArePlainErrors(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        []byte
		wantTooBig  bool
	}{
		{"oversize", "audio/mpeg", make([]byte, tts.MaxAudioBytes+1), true},
		{"aac adts", "audio/mpeg", []byte{0xFF, 0xF1, 0x50, 0x80, 0x02, 0x1F, 0xFC}, false},
		{"ogg declared mp3", "audio/mpeg", []byte("OggS\x00\x02"), false},
		{"wav", "audio/wav", []byte("RIFF\x00\x00\x00\x00WAVEfmt "), false},
		{"mp4", "video/mp4", []byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p', 'M', '4', 'A', ' '}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
			h.deps.RhinAPI = newVoiceRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
				return voiceBinaryResponse(r, http.StatusOK, tc.contentType, tc.body), nil
			})
			err := h.wantPlainError(t, "prabowo", "halo")
			var apiErr *rhinapi.Error
			if tc.wantTooBig {
				if !errors.Is(err, tts.ErrTooLarge) {
					t.Fatalf("err = %v, want ErrTooLarge", err)
				}
				if !errors.As(err, &apiErr) || apiErr.Code != "response_too_large" {
					t.Fatalf("err = %v (%+v), want response_too_large preserved", err, apiErr)
				}
			} else if !errors.Is(err, tts.ErrNotAudio) {
				t.Fatalf("err = %v, want ErrNotAudio", err)
			}
			if len(h.media.audios) != 0 {
				t.Fatal("invalid body must not be sent")
			}
		})
	}
}

func TestVoiceCancelledContextIsPlainError(t *testing.T) {
	media := &fakeMedia{}
	deps := &Deps{Media: media}
	deps.RhinAPI = newVoiceRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		return nil, r.Context().Err()
	})
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, deps, VoiceOptions{Voices: syntheticVoices}); err != nil {
		t.Fatalf("register: %v", err)
	}
	route, _ := reg.Freeze().Lookup("prabowo")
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
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "transport_error" {
		t.Fatalf("err = %v (%+v), want *rhinapi.Error transport_error preserved", err, apiErr)
	}
	var ue *dispatch.UsageError
	if errors.As(err, &ue) {
		t.Fatalf("canceled voice masked as usage: %v", err)
	}
	if len(media.replies) != 0 || len(media.audios) != 0 {
		t.Fatalf("handler must not reply/send on failure: replies=%v audios=%d", media.replies, len(media.audios))
	}
}

// TestVoiceLegacyXTermURLNeverContacted proves an old configured xterm URL/key
// is never dialed now that speech requires the injected RhinAPI client.
func TestVoiceLegacyXTermURLNeverContacted(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write(sampleMP3)
	}))
	defer srv.Close()

	media := &fakeMedia{}
	cfg := &config.FileConfig{}
	cfg.API.Xterm.URL = srv.URL
	deps := &Deps{Media: media, Config: config.NewManager("unused.json", cfg)}
	deps.Env = &config.Env{XTermAPIKey: "super-secret-key"}
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, deps, VoiceOptions{
		Voices: syntheticVoices,
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	route, _ := reg.Freeze().Lookup("prabowo")
	env := ingest.Envelope{
		MessageID: "legacy-url", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Command: "prabowo", RawArgs: "halo",
	}
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("prabowo", observability.ChatDM), Reply: media}
	err := route.Spec.Handler(context.Background(), cc)
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) || !strings.Contains(ue.Message, "fitur suara belum aktif") {
		t.Fatalf("err = %v, want unconfigured usage hint", err)
	}
	if strings.Contains(err.Error(), "super-secret-key") {
		t.Fatalf("handler error leaked the key: %v", err)
	}
	if atomic.LoadInt32(&hits) != 0 {
		t.Fatalf("legacy xterm URL contacted %d times, want 0", hits)
	}
	if len(media.audios) != 0 || len(media.replies) != 0 {
		t.Fatalf("legacy URL path sent audio/reply: audios=%d replies=%v", len(media.audios), media.replies)
	}
}

// TestRhinAPIVoiceWireOverHTTP drives the family against a real loopback
// httptest service through the shared RhinAPI client to assert the wire query.
func TestRhinAPIVoiceWireOverHTTP(t *testing.T) {
	var gotPath string
	var gotQuery string
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write(sampleMP3)
	}))
	defer srv.Close()

	api, err := rhinapi.New(srv.URL, "wire-key", srv.Client())
	if err != nil {
		t.Fatalf("rhinapi.New: %v", err)
	}
	media := &fakeMedia{}
	deps := &Deps{Media: media, RhinAPI: api}
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, deps, VoiceOptions{Voices: syntheticVoices}); err != nil {
		t.Fatalf("register: %v", err)
	}
	runVoice(t, reg.Freeze(), media, "bella", "halo  dunia wkwk")

	if gotPath != "/v1/ai/tts" {
		t.Fatalf("path = %q, want /v1/ai/tts", gotPath)
	}
	if strings.Contains(gotQuery, "key=") || strings.Contains(gotQuery, "wire-key") {
		t.Fatalf("key leaked into query: %q", gotQuery)
	}
	if gotAuth != "Bearer wire-key" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	q, err := url.ParseQuery(gotQuery)
	if err != nil {
		t.Fatalf("query parse: %v", err)
	}
	if q.Get("voice") != "Bella" || q.Get("text") != "halo dunia" ||
		q.Get("speed") != tts.DefaultSpeed || q.Get("pitch") != "0" || q.Get("format") != "mp3" {
		t.Fatalf("query = %v", q)
	}
	if len(media.audios) != 1 || media.ptts != 0 {
		t.Fatalf("audios=%d ptts=%d", len(media.audios), media.ptts)
	}
}

func TestRhinAPIVoiceTypedErrorPreserved(t *testing.T) {
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	h.deps.RhinAPI = newVoiceRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		return voiceJSONResponse(r, http.StatusTooManyRequests,
			`{"error":{"code":"rate_limited","message":"SECRET_BODY","retryable":true},"meta":{"request_id":"req-429"}}`), nil
	})
	err := h.wantPlainError(t, "prabowo", "halo")
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests ||
		apiErr.Code != "rate_limited" || !apiErr.Retryable || apiErr.OutcomeUnknown {
		t.Fatalf("err = %v (%+v), want typed 429 preserved", err, apiErr)
	}
	if strings.Contains(err.Error(), "SECRET_BODY") || strings.Contains(err.Error(), "synthetic-rhinapi-key") {
		t.Fatalf("error leaks body/key: %v", err)
	}
	if len(h.media.audios) != 0 {
		t.Fatal("typed failure sent audio")
	}
}

func TestRhinAPIVoiceTextTooLongUsageBeforeNetwork(t *testing.T) {
	var calls int32
	h := newVoiceHarness(t, VoiceOptions{Voices: syntheticVoices})
	h.deps.RhinAPI = newVoiceRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		return voiceMP3Response(r, sampleMP3), nil
	})
	okText := strings.Repeat("é", tts.MaxTextRunes)
	if err := h.run(t, "prabowo", okText); err != nil {
		t.Fatalf("350-rune multibyte text failed: %v", err)
	}
	if atomic.LoadInt32(&calls) != 1 || len(h.media.audios) != 1 {
		t.Fatalf("350-rune calls=%d audios=%d, want 1/1", calls, len(h.media.audios))
	}
	longText := strings.Repeat("é", tts.MaxTextRunes+1)
	h.wantUsage(t, "prabowo", longText, "350")
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("overlong text called service %d times, want 1 (no new request)", calls)
	}
	if len(h.media.audios) != 1 {
		t.Fatalf("overlong text sent audio: audios=%d", len(h.media.audios))
	}
}

// ── helpers ─────────────────────────────────────────────────────────────────

// runVoice dispatches cmd with args through router into media and fails the
// test on any handler error (used by the happy-path cases).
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

func TestVoiceCatalogUsesIndonesianPrefixText(t *testing.T) {
	v := &voiceCommands{voices: []string{"Prabowo", "Myka"}}
	card := v.catalog("!")
	for _, want := range []string{"*Pilihan Suara*", "2 pilihan", "`prabowo`", "!voice", "!prabowo"} {
		if !strings.Contains(card, want) {
			t.Errorf("catalog missing %q:\n%s", want, card)
		}
	}
	for _, banned := range []string{"Voice Models", "available"} {
		if strings.Contains(card, banned) {
			t.Errorf("catalog still carries %q:\n%s", banned, card)
		}
	}
}
