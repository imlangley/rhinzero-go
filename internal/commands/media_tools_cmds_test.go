// media_tools_cmds_test.go — offline proofs for the remaining v1 media/tool
// family (.remini/.enhance/.vhd/.removebg/.objectdetection/.img2prompt/
// .whatmusic/.transcribe/.iqc/.ngl/.bratv/.pinkgreen).
//
// Everything runs against fake seams: the shared RhinAPI transport, the
// bounded GET for provider result URLs (fetchGet) and the ffmpeg filter
// (applyFilter). No socket, no ffmpeg binary and no provider key is ever real,
// and every case asserts the exact v1 trigger table plus the
// UsageError/failure outcome split.
package commands

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// ── harness ────────────────────────────────────────────────────────────────

type mediaToolsHarness struct {
	m     *mediaToolsRegistry
	media *fakeMedia
	msgr  *captureMessenger
	// gets counts every bounded GET the family issued, so a no-work case can
	// prove zero network.
	gets int
	// downloads counts every DownloadMedia call, so validation-before-work is
	// proven by zero downloads rather than by reading the handler.
	downloads int
	// postBodies records every raw POST body (audio/video/upload bytes must
	// arrive intact).
	postBodies [][]byte
	// rhinRequests records every call made through the shared RhinAPI client.
	rhinRequests []rhinAPIRequestRecord
}

type rhinAPIRequestRecord struct {
	Method string
	Path   string
	Query  string
	Body   []byte
}

// harnessDownload returns kind-appropriate bytes so a vhd/audio route gets a
// valid container and does not trip its own magic validation.
func (h *mediaToolsHarness) harnessDownload(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
	h.downloads++
	kind := env.Media.Kind
	if env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone {
		kind = env.Quoted.Media.Kind
	}
	switch kind {
	case ingest.MediaAudio, ingest.MediaVoiceNote:
		return []byte("ID3audio-bytes"), "audio/mpeg", nil
	case ingest.MediaVideo, ingest.MediaGif:
		return toolVideo(), "video/mp4", nil
	default:
		return toolPNG(), "image/png", nil
	}
}

// toolVideo builds a minimal ISO-BMFF header the vhd validator accepts.
func toolVideo() []byte {
	b := []byte("\x00\x00\x00\x18ftypmp42")
	return append(b, make([]byte, 32)...)
}

// toolJPEG builds a real decodable JPEG fixture (pinkgreen output is fully
// decoded, not just magic-checked).
func toolJPEG() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		return nil
	}
	return buf.Bytes()
}

// newMediaToolsHarness wires the registry with a configured XTerm key + CDN key
// and fake GET/POST/filter seams.
func newMediaToolsHarness(t *testing.T) *mediaToolsHarness {
	t.Helper()
	media := &fakeMedia{}
	h := &mediaToolsHarness{m: nil, media: media, msgr: &captureMessenger{}}
	deps := &Deps{
		Media:         media,
		DownloadMedia: h.harnessDownload,
		Env: &config.Env{
			XTermAPIKey: "test-xterm-key",
			// A public literal IP: the POST seam's SSRF pre-check resolves no
			// DNS for a literal, so the offline fake never touches the network.
			XTermAPIURL: "http://93.184.216.34",
		},
		ProviderLookup: func(context.Context, string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		},
	}
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := rhinAPIRequestRecord{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery}
		if r.Body != nil {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			rec.Body = body
			if r.Method == http.MethodPost {
				h.postBodies = append(h.postBodies, body)
			}
		}
		h.rhinRequests = append(h.rhinRequests, rec)
		return h.routeRhinAPI(r), nil
	}))
	m := newMediaToolsRegistry(deps)
	h.m = m

	m.u.ud.fetchGet = func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		h.gets++
		return h.routeGet(rawURL)
	}
	return h
}

// routeRhinAPI is the default fake for the migrated RhinAPI routes.
func (h *mediaToolsHarness) routeRhinAPI(r *http.Request) *http.Response {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/tools/tourl":
		return rhinAPIJSONResponse(r, http.StatusOK,
			rhinAPIUploadJSON("https://cdn.termai.cc/f/upload.png", "catbox"))
	case r.Method == http.MethodGet && r.URL.Path == "/v1/ai/image-edit":
		resp := rhinAPIBinaryResponse(r, http.StatusOK, "image/png", toolPNG())
		if r.URL.Query().Get("style") == "remini" {
			resp.Header.Set("X-Rhin-Processing-Time", "1.2s")
		}
		return resp
	case r.Method == http.MethodGet && r.URL.Path == "/v1/ai/image-text":
		return rhinAPIJSONResponse(r, http.StatusOK,
			`{"data":{"text":"a small red square","mode":"prompt"},"meta":{"request_id":"req-imgtext","provider":"termai"}}`)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/ai/detect":
		return rhinAPIJSONResponse(r, http.StatusOK,
			`{"data":{"mode":"object","status":"ok","image_url":"https://cdn.termai.cc/obj.png","items":[{"label":"cat","score":0.91,"bounds":{"x":1,"y":2,"width":3,"height":4}}]},"meta":{"request_id":"req-detect","provider":"termai"}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/ai/audio":
		if r.URL.Query().Get("mode") == "transcribe" {
			return rhinAPIJSONResponse(r, http.StatusOK,
				`{"data":{"mode":"transcribe","text":"halo dunia"},"meta":{"request_id":"req-audio","provider":"termai"}}`)
		}
		return rhinAPIJSONResponse(r, http.StatusOK,
			`{"data":{"mode":"whatmusic","title":"Hati","artist":"Nadin"},"meta":{"request_id":"req-audio","provider":"termai"}}`)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/maker/chat":
		return rhinAPIBinaryResponse(r, http.StatusOK, "image/png", toolPNG())
	case r.Method == http.MethodGet && r.URL.Path == "/v1/maker/brat":
		return rhinAPIBinaryResponse(r, http.StatusOK, "image/png", toolPNG())
	case r.Method == http.MethodPost && r.URL.Path == "/v1/ai/video-enhance":
		return rhinAPIBinaryResponse(r, http.StatusOK, "video/mp4", toolVideo())
	}
	return rhinAPIJSONResponse(r, http.StatusNotFound, `{"error":{"code":"not_found","message":"unexpected route"}}`)
}

// routeGet is the default fake for provider-supplied result URLs downloaded
// through the guarded GET seam (e.g. the annotated objectdetection image).
func (h *mediaToolsHarness) routeGet(rawURL string) ([]byte, error) {
	if strings.HasSuffix(rawURL, ".mp4") {
		return toolVideo(), nil
	}
	return toolPNG(), nil
}

// toolPNG builds an 8x8 PNG fixture without needing a *testing.T (the provider
// fake has no t). DecodeBounded/ConvertToSticker accept it.
func toolPNG() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil
	}
	return buf.Bytes()
}

// captionMedia records the caption of every SendImage so the .objectdetection
// caption shape can be asserted.
type captionMedia struct {
	fakeMedia
	lastCaption string
}

func (c *captionMedia) SendImage(_ context.Context, _, _, caption string, img []byte) error {
	c.lastCaption = caption
	c.images = append(c.images, img)
	return c.sendErr
}

// errMessenger is a ReplyMessenger whose ReplyText fails, so the reply-failure
// contract can be asserted without touching the shared captureMessenger.
type errMessenger struct{ err error }

func (m *errMessenger) ReplyText(context.Context, string, string, string, string) error {
	return m.err
}
func (m *errMessenger) React(context.Context, string, string, string) error         { return nil }
func (m *errMessenger) RevokeMessage(context.Context, string, string, string) error { return nil }
func (m *errMessenger) Send(context.Context, string, *waE2E.Message) error          { return nil }

// cc builds one command context for cmd with the given media kind.
func (h *mediaToolsHarness) cc(cmd string, kind ingest.MediaKind, rawArgs string) *dispatch.CommandContext {
	return &dispatch.CommandContext{
		Envelope: ingest.Envelope{
			ChatJID: "c", MessageID: "m", SenderJID: "628@s.whatsapp.net",
			Command: cmd, RawArgs: rawArgs, Args: strings.Fields(rawArgs),
			Media: ingest.MediaInfo{Kind: kind, MimeType: "image/png"},
		},
		Reply: h.msgr,
	}
}

// ── registration / exact v1 alias table ────────────────────────────────────

func TestMediaToolsAliasesMatchV1(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterMediaToolsCommands(reg, &Deps{}); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	want := map[string]string{
		// tools.js:218 / :359 / :446 / :760 / :794 / :327 / :554 / :582
		"remini": "remini", "hd": "remini",
		"enhance": "enhance", "upscale": "enhance",
		"vhd": "vhd", "videoenhance": "vhd", "videohd": "vhd", "enhancevideo": "vhd",
		"vidhd": "vhd", "hdvid": "vhd", "hdvideo": "vhd", "videoenhancer": "vhd",
		"upscalevideo": "vhd", "videoupscale": "vhd", "jernihkanvideo": "vhd", "jernihinvideo": "vhd",
		"removebg": "removebg", "rbg": "removebg", "rmbg": "removebg",
		"objectdetection": "objectdetection",
		"img2prompt":      "img2prompt", "tomprompt": "img2prompt", "imgtoprompt": "img2prompt",
		"imagetoprompt": "img2prompt", "image2prompt": "img2prompt",
		"whatmusic": "whatmusic", "musixsearch": "whatmusic", "searchmusic": "whatmusic",
		"searchsong": "whatmusic", "musicrecognition": "whatmusic",
		"transcribe": "transcribe", "audio2text": "transcribe", "audio2txt": "transcribe",
		// maker.js:736 / :821 / :903
		"iqc": "iqc", "iqc-wa": "iqc",
		"ngl": "ngl", "fake-ngl": "ngl",
		"brat": "brat", "brathd": "brat", "bart": "brat", "bratgenerator": "brat",
		"bratv": "bratv", "bratvid": "bratv", "bratvidhd": "bratv", "bartvideo": "bratv",
		"bratvideogenerator": "bratv", "bratvideo": "bratv", "bartv": "bratv",
		"bartvideogenerator": "bratv",
		"pinkgreen":          "pinkgreen",
	}
	for alias, canonical := range want {
		route, ok := router.Lookup(alias)
		if !ok {
			t.Errorf("%q not registered", alias)
			continue
		}
		if route.Name() != canonical {
			t.Errorf("%q → %q, want %q", alias, route.Name(), canonical)
		}
	}
	if got, wantCount := len(router.Routes()), 13; got != wantCount {
		t.Errorf("registered %d canonical commands, want %d", got, wantCount)
	}
	// Names the family must never claim (owned elsewhere / absent in v1).
	for _, banned := range []string{"s", "sticker", "tts"} {
		if _, ok := router.Lookup(banned); ok {
			t.Errorf("%q must not be claimed by the media-tools family", banned)
		}
	}
}

// TestMediaToolsRegistrationNoCollision proves the parent's single extra
// RegisterMediaToolsCommands call cannot collide with any existing family.
func TestMediaToolsRegistrationNoCollision(t *testing.T) {
	reg := dispatch.NewRegistry()
	deps := &Deps{Media: &fakeMedia{}}
	for _, register := range []func(*dispatch.Registry, *Deps) error{
		Register, registerAICommands, registerMakerCommands,
		registerDownloaderCommands, registerUtilCommands, registerGroupCommands,
		registerGameCommands, RegisterPersonalCommands, registerConverterCommands,
		RegisterDocumentCommands, RegisterMediaToolsCommands,
	} {
		if err := register(reg, deps); err != nil {
			t.Fatalf("registration: %v", err)
		}
	}
	router := reg.Freeze()
	if _, ok := router.Lookup("bratvidhd"); !ok {
		t.Fatal("bratvidhd missing after full registration")
	}
	if route, ok := router.Lookup("hd"); !ok || route.Name() != "remini" {
		t.Fatal(".hd must resolve to remini")
	}
}

// ── no-work → UsageError, zero network, no media failure ───────────────────

func TestMediaToolsNoWorkIsUsageWithNoNetwork(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
		kind ingest.MediaKind
		args string
		run  func(h *mediaToolsHarness) dispatch.HandlerFunc
		want string
	}{
		{"remini-no-media", "remini", ingest.MediaNone, "", (*mediaToolsHarness).remini, "remini"},
		{"enhance-no-media", "enhance", ingest.MediaNone, "", (*mediaToolsHarness).enhance, "enhance"},
		{"vhd-no-media", "vhd", ingest.MediaNone, "", (*mediaToolsHarness).videoEnhance, "vhd"},
		{"removebg-no-media", "removebg", ingest.MediaNone, "", (*mediaToolsHarness).removeBg, "removebg"},
		{"objectdetection-no-media", "objectdetection", ingest.MediaNone, "", (*mediaToolsHarness).objectDetection, "objectdetection"},
		{"img2prompt-no-media", "img2prompt", ingest.MediaNone, "", (*mediaToolsHarness).img2Prompt, "img2prompt"},
		{"whatmusic-no-media", "whatmusic", ingest.MediaNone, "", (*mediaToolsHarness).whatMusic, "whatmusic"},
		{"transcribe-no-media", "transcribe", ingest.MediaNone, "", (*mediaToolsHarness).transcribe, "transcribe"},
		{"pinkgreen-no-media", "pinkgreen", ingest.MediaNone, "", (*mediaToolsHarness).pinkGreen, "pinkgreen"},
		{"iqc-no-text", "iqc", ingest.MediaNone, "", (*mediaToolsHarness).iqc, "iqc"},
		{"ngl-no-text", "ngl", ingest.MediaNone, "", (*mediaToolsHarness).ngl, "ngl"},
		{"brat-no-text", "brat", ingest.MediaNone, "", (*mediaToolsHarness).brat, "brat"},
		{"bratv-no-text", "bratv", ingest.MediaNone, "", (*mediaToolsHarness).bratv, "bratv"},
		// Wrong media kind: an audio sent to an image tool is a usage miss.
		{"remini-wrong-kind", "remini", ingest.MediaAudio, "", (*mediaToolsHarness).remini, "remini"},
		{"whatmusic-wrong-kind", "whatmusic", ingest.MediaImage, "", (*mediaToolsHarness).whatMusic, "whatmusic"},
		{"vhd-wrong-kind", "vhd", ingest.MediaImage, "", (*mediaToolsHarness).videoEnhance, "vhd"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			cc := h.cc(tc.cmd, tc.kind, tc.args)
			err := tc.run(h)(context.Background(), cc)
			hint := requireUsage(t, err)
			if !strings.Contains(strings.ToLower(hint.Message), strings.ToLower(tc.want)) {
				t.Errorf("hint %q does not mention %q", hint.Message, tc.want)
			}
			if len(h.msgr.replies) != 0 {
				t.Errorf("handler replied on a usage path: %v", h.msgr.replies)
			}
			if cc.MediaFailed() {
				t.Error("usage outcome must not mark the media failed")
			}
			if h.gets != 0 || len(h.postBodies) != 0 || len(h.rhinRequests) != 0 {
				t.Errorf("usage path touched the network: gets=%d posts=%d rhinapi=%d",
					h.gets, len(h.postBodies), len(h.rhinRequests))
			}
			if n := len(h.media.images) + len(h.media.videos) + len(h.media.audios) + len(h.media.stickers); n != 0 {
				t.Errorf("usage path sent %d media", n)
			}
		})
	}
}

// TestMediaToolsUnconfiguredKeyIsUsage proves a missing XTERM_API_KEY is a
// single usage hint with no provider call — never a ghost success.
// ── per-command provider contracts ─────────────────────────────────────────

func (h *mediaToolsHarness) remini() dispatch.HandlerFunc  { return h.m.reminiCmd() }
func (h *mediaToolsHarness) enhance() dispatch.HandlerFunc { return h.m.enhanceCmd() }
func (h *mediaToolsHarness) videoEnhance() dispatch.HandlerFunc {
	return h.m.videoEnhanceCmd()
}
func (h *mediaToolsHarness) removeBg() dispatch.HandlerFunc {
	return h.m.removeBgCmd()
}
func (h *mediaToolsHarness) objectDetection() dispatch.HandlerFunc {
	return h.m.objectDetectionCmd()
}
func (h *mediaToolsHarness) img2Prompt() dispatch.HandlerFunc { return h.m.img2PromptCmd() }
func (h *mediaToolsHarness) whatMusic() dispatch.HandlerFunc  { return h.m.whatMusicCmd() }
func (h *mediaToolsHarness) transcribe() dispatch.HandlerFunc { return h.m.transcribeCmd() }
func (h *mediaToolsHarness) iqc() dispatch.HandlerFunc        { return h.m.iqcCmd() }
func (h *mediaToolsHarness) ngl() dispatch.HandlerFunc        { return h.m.nglCmd() }
func (h *mediaToolsHarness) brat() dispatch.HandlerFunc       { return h.m.bratCmd() }
func (h *mediaToolsHarness) bratv() dispatch.HandlerFunc      { return h.m.bratvCmd() }
func (h *mediaToolsHarness) pinkGreen() dispatch.HandlerFunc  { return h.m.pinkGreenCmd() }

// TestReminiUsesRhinAPIImageEditAndProcessingTime: the staged image goes to
// RhinAPI image-edit style=remini, the binary result is sent, and the actual
// X-Rhin-Processing-Time metadata becomes the caption.
func TestReminiUsesRhinAPIImageEditAndProcessingTime(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("remini", ingest.MediaImage, "")
	if err := h.m.reminiCmd()(context.Background(), cc); err != nil {
		t.Fatalf("remini: %v", err)
	}
	if len(h.rhinRequests) != 2 ||
		h.rhinRequests[0].Method != http.MethodPost || h.rhinRequests[0].Path != "/v1/tools/tourl" ||
		h.rhinRequests[1].Method != http.MethodGet || h.rhinRequests[1].Path != "/v1/ai/image-edit" {
		t.Fatalf("RhinAPI requests = %+v, want upload then image-edit", h.rhinRequests)
	}
	q := h.rhinRequests[1].query()
	if q.Get("style") != "remini" || q.Get("image_url") != "https://cdn.termai.cc/f/upload.png" {
		t.Fatalf("image-edit query = %v, want style=remini and the staged url", q)
	}
	if len(h.media.images) != 1 {
		t.Fatalf("images sent = %d, want 1", len(h.media.images))
	}
	if len(h.media.imageCaptions) != 1 || h.media.imageCaptions[0] != "Response Time: 1.2s" {
		t.Fatalf("captions = %q, want the actual processing time", h.media.imageCaptions)
	}
	if len(h.msgr.replies) != 0 {
		t.Errorf("remini should caption the image, not reply text: %v", h.msgr.replies)
	}
	if h.gets != 0 {
		t.Fatalf("legacy provider GETs = %d, want 0", h.gets)
	}
}

// TestReminiWithoutProcessingTimeHasNoCaption: absent service metadata must not
// fabricate a response-time caption.
func TestReminiWithoutProcessingTimeHasNoCaption(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/image-edit" {
			return rhinAPIBinaryResponse(r, http.StatusOK, "image/png", toolPNG()), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("remini", ingest.MediaImage, "")
	if err := h.m.reminiCmd()(context.Background(), cc); err != nil {
		t.Fatalf("remini: %v", err)
	}
	if len(h.media.imageCaptions) != 1 || h.media.imageCaptions[0] != "" {
		t.Fatalf("captions = %q, want empty when metadata is absent", h.media.imageCaptions)
	}
}

// TestReminiMalformedBodyFails proves invalid/empty/error service responses are
// real failures (media failed, %w cause) and nothing is sent.
func TestReminiMalformedBodyFails(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		contentType string
		body        string
	}{
		{"not-json", http.StatusOK, "text/html", `<html>rate limited</html>`},
		{"json-envelope", http.StatusOK, "application/json", `{"data":{}}`},
		{"empty-binary", http.StatusOK, "image/png", ``},
		{"error-status", http.StatusBadGateway, "application/json", `{"error":{"code":"upstream_unavailable","message":"SECRET"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/v1/ai/image-edit" {
					return &http.Response{
						StatusCode: tc.status,
						Header:     http.Header{"Content-Type": []string{tc.contentType}},
						Body:       io.NopCloser(strings.NewReader(tc.body)),
						Request:    r,
					}, nil
				}
				return h.routeRhinAPI(r), nil
			}))
			cc := h.cc("remini", ingest.MediaImage, "")
			err := h.m.reminiCmd()(context.Background(), cc)
			requireNotUsage(t, err)
			if !cc.MediaFailed() {
				t.Error("a provider parse failure must mark the media failed")
			}
			if len(h.media.images) != 0 {
				t.Errorf("no image may be sent on a malformed body, got %d", len(h.media.images))
			}
		})
	}
}

// TestReminiProviderImageMustBeImage: a service binary that is actually JSON
// must never be sent as an image (magic-byte + decode validation).
func TestReminiProviderImageMustBeImage(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/image-edit" {
			return rhinAPIBinaryResponse(r, http.StatusOK, "image/png", []byte(`{"error":"not an image"}`)), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("remini", ingest.MediaImage, "")
	err := h.m.reminiCmd()(context.Background(), cc)
	requireNotUsage(t, err)
	if len(h.media.images) != 0 {
		t.Fatalf("JSON must not be sent as an image, got %d", len(h.media.images))
	}
}

// TestReminiSendFailurePreserved: a media-send failure is returned wrapped so
// the dispatcher sees the real cause (never swallowed as success).
func TestReminiSendFailurePreserved(t *testing.T) {
	h := newMediaToolsHarness(t)
	boom := errors.New("socket closed")
	h.media.sendErr = boom
	cc := h.cc("remini", ingest.MediaImage, "")
	err := h.m.reminiCmd()(context.Background(), cc)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is the send cause", err)
	}
}

// TestReminiFetchErrorHidesKey: a RhinAPI transport error keeps its cause
// reachable through errors.Is while the rendered error never echoes the URL,
// query or key.
func TestReminiFetchErrorHidesKey(t *testing.T) {
	h := newMediaToolsHarness(t)
	boom := errors.New("dial refused")
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/image-edit" {
			return nil, &url.Error{Op: "Get", URL: "http://rhinapi.test:8090/v1/ai/image-edit?key=test-xterm-key", Err: boom}
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("remini", ingest.MediaImage, "")
	err := h.m.reminiCmd()(context.Background(), cc)
	requireNotUsage(t, err)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is the transport cause", err)
	}
	for _, secret := range []string{"test-xterm-key", "key=", "image-edit?"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked %q: %v", secret, err)
		}
	}
}

// ── .enhance mode parser (exact v1 list) ───────────────────────────────────

func TestParseEnhanceModeExactV1List(t *testing.T) {
	valid := []string{"phox2", "phox4", "anix2", "anix4", "stdx2", "stdx4", "cf", "text"}
	for _, mode := range valid {
		got, err := parseEnhanceMode(mode)
		if err != nil || got != mode {
			t.Errorf("parseEnhanceMode(%q) = (%q,%v)", mode, got, err)
		}
	}
	// Case/space normalization, and the v1 default.
	if got, err := parseEnhanceMode("  PHOX4 "); err != nil || got != "phox4" {
		t.Errorf("normalized mode = (%q,%v)", got, err)
	}
	if got, err := parseEnhanceMode(""); err != nil || got != "stdx4" {
		t.Errorf("default mode = (%q,%v)", got, err)
	}
	if got, err := parseEnhanceMode("list"); err != nil || got != "list" {
		t.Errorf("list mode = (%q,%v)", got, err)
	}
	// Anything else is a usage error carrying the mode list.
	hint := requireUsage(t, second(parseEnhanceMode("phox8")))
	if !strings.Contains(hint.Message, "mode-nya ga ada") || !strings.Contains(hint.Message, "phox2") {
		t.Errorf("bad-mode hint = %q", hint.Message)
	}
}

// second returns the error from a (value, error) pair.
func second(_ string, err error) error { return err }

func TestEnhanceListReturnsUsageWithoutMediaOrProvider(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("enhance", ingest.MediaNone, "list")
	usage := requireUsage(t, h.m.enhanceCmd()(context.Background(), cc))
	if !strings.Contains(usage.Message, "standar: `stdx2`, `stdx4`") || len(h.msgr.replies) != 0 {
		t.Fatalf("enhance list usage = %q, handler replies=%v", usage.Message, h.msgr.replies)
	}
	if h.gets != 0 {
		t.Errorf("list must not call the provider, got %d gets", h.gets)
	}
}

// TestEnhanceUsesRhinAPIImageEditAndModePassthrough proves the staged image is
// sent to RhinAPI image-edit with the exact mode and the binary result is sent.
func TestEnhanceUsesRhinAPIImageEditAndModePassthrough(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("enhance", ingest.MediaImage, "anix2")
	if err := h.m.enhanceCmd()(context.Background(), cc); err != nil {
		t.Fatalf("enhance: %v", err)
	}
	if len(h.rhinRequests) != 2 ||
		h.rhinRequests[0].Method != http.MethodPost || h.rhinRequests[0].Path != "/v1/tools/tourl" ||
		h.rhinRequests[1].Method != http.MethodGet || h.rhinRequests[1].Path != "/v1/ai/image-edit" {
		t.Fatalf("RhinAPI requests = %+v, want upload then image-edit", h.rhinRequests)
	}
	q := h.rhinRequests[1].query()
	if q.Get("style") != "enhance" || q.Get("enhance_type") != "anix2" ||
		q.Get("image_url") != "https://cdn.termai.cc/f/upload.png" {
		t.Fatalf("image-edit query = %v, want style=enhance enhance_type=anix2 staged url", q)
	}
	if h.gets != 0 {
		t.Fatalf("legacy provider GETs = %d, want 0", h.gets)
	}
	if len(h.media.images) != 1 {
		t.Fatalf("images = %d, want 1", len(h.media.images))
	}
}

// TestEnhanceServiceFailureMarksMediaFailed proves a RhinAPI image-edit error
// is a real failure (media failed, no send), preserving the typed service error.
func TestEnhanceServiceFailureMarksMediaFailed(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/image-edit" {
			return rhinAPIJSONResponse(r, http.StatusBadGateway,
				`{"error":{"code":"upstream_unavailable","message":"SECRET","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-fail"}}`), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("enhance", ingest.MediaImage, "")
	err := h.m.enhanceCmd()(context.Background(), cc)
	requireNotUsage(t, err)
	if !cc.MediaFailed() || len(h.media.images) != 0 {
		t.Fatalf("failed=%v images=%d", cc.MediaFailed(), len(h.media.images))
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.OutcomeUnknown != true {
		t.Fatalf("err = %v, want *rhinapi.Error preserving outcome_unknown", err)
	}
	if len(h.rhinRequests) != 2 {
		t.Fatalf("RhinAPI calls = %d, want upload + one image-edit (no retry)", len(h.rhinRequests))
	}
}

// TestEnhanceCancelStopsImmediately: a canceled ctx ends the request and
// preserves context.Canceled (no retry).
func TestEnhanceCancelStopsImmediately(t *testing.T) {
	h := newMediaToolsHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/image-edit" {
			cancel()
			return nil, r.Context().Err()
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("enhance", ingest.MediaImage, "")
	err := h.m.enhanceCmd()(ctx, cc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(h.rhinRequests) != 2 || len(h.media.images) != 0 {
		t.Fatalf("RhinAPI calls=%d images=%d, want upload+one canceled call and no send",
			len(h.rhinRequests), len(h.media.images))
	}
}

// ── .vhd stream ────────────────────────────────────────────────────────────

func TestVideoEnhanceSuccess(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("vhd", ingest.MediaVideo, "")
	if err := h.m.videoEnhanceCmd()(context.Background(), cc); err != nil {
		t.Fatalf("vhd: %v", err)
	}
	if len(h.media.videos) != 1 {
		t.Fatalf("videos = %d, want 1", len(h.media.videos))
	}
	if len(h.postBodies) != 1 {
		t.Fatalf("posts = %d, want exactly one stream POST", len(h.postBodies))
	}
}

// TestVideoEnhanceResultFetchCap pins the numeric contract without allocating a
// 100 MB slice: a 100 MB WA input and inline result, and a 200 MB service
// response cap (the adapter then picks inline video vs document; the split
// itself is the adapter's planMediaSend, proven by its own tests).
func TestVideoEnhanceResultFetchCap(t *testing.T) {
	if MaxInboundVideoBytes != 100_000_000 {
		t.Fatalf("MaxInboundVideoBytes = %d, want 100000000", MaxInboundVideoBytes)
	}
	if media.MaxInlineVideoBytes != 100_000_000 || media.MaxDownloadBytes != 200_000_000 {
		t.Fatalf("shared caps = inline %d/download %d, want 100000000/200000000",
			media.MaxInlineVideoBytes, media.MaxDownloadBytes)
	}
	h := newMediaToolsHarness(t)
	cc := h.cc("vhd", ingest.MediaVideo, "")
	if err := h.m.videoEnhanceCmd()(context.Background(), cc); err != nil {
		t.Fatalf("vhd: %v", err)
	}
	if h.gets != 0 {
		t.Fatalf("legacy provider GETs = %d, want 0 (service returns binary)", h.gets)
	}
	if len(h.rhinRequests) != 1 || h.rhinRequests[0].Method != http.MethodPost ||
		h.rhinRequests[0].Path != "/v1/ai/video-enhance" {
		t.Fatalf("RhinAPI requests = %+v, want one POST /v1/ai/video-enhance", h.rhinRequests)
	}
	if len(h.media.videos) != 1 || len(h.postBodies) != 1 {
		t.Fatalf("videos=%d posts=%d, want one video send", len(h.media.videos), len(h.postBodies))
	}
}

// TestVideoEnhanceNormalizedGroupVideo drives the real guard lane, not a
// hand-built envelope: a group frame whose .vhd reply quotes a video (caption
// .vhd) and the attached form. Exactly the WA inbound cap of metadata must
// reach one provider POST and one video send; one byte over must be refused
// with the oversize hint before any download or provider work; no media keeps
// the no-video hint.
func TestVideoEnhanceNormalizedGroupVideo(t *testing.T) {
	group := types.NewJID("120363000000000000", types.GroupServer)
	sender := types.NewJID("628111111111", types.DefaultUserServer)
	info := types.MessageInfo{
		MessageSource: types.MessageSource{Chat: group, Sender: sender, IsGroup: true},
		ID:            "VHD1",
	}
	video := func(size uint64) *waE2E.Message {
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			Caption: proto.String(".vhd"), Mimetype: proto.String("video/mp4"), FileLength: proto.Uint64(size),
		}}
	}
	quoted := func(size uint64) *events.Message {
		return &events.Message{Info: info, Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(".vhd"),
			ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("ORIG"), QuotedMessage: video(size)},
		}}}
	}
	attached := func(size uint64) *events.Message {
		return &events.Message{Info: info, Message: video(size)}
	}
	normalize := func(t *testing.T, evt *events.Message) ingest.Envelope {
		t.Helper()
		env, decision, reason := ingest.Normalize(evt, ingest.NormalizeOptions{Prefixes: []string{"."}})
		if decision != ingest.DecisionNext || env.Command != "vhd" || !env.IsGroup {
			t.Fatalf("Normalize = %d (%s) command %q group %v, want next .vhd in a group", decision, reason, env.Command, env.IsGroup)
		}
		return env
	}
	run := func(t *testing.T, env ingest.Envelope) (*mediaToolsHarness, error) {
		t.Helper()
		h := newMediaToolsHarness(t)
		return h, h.m.videoEnhanceCmd()(context.Background(), &dispatch.CommandContext{Envelope: env, Reply: h.msgr})
	}

	t.Run("exactly the 100 MB cap of metadata reaches one POST and send", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			evt  *events.Message
		}{
			{"quoted", quoted(MaxInboundVideoBytes)},
			{"attached", attached(MaxInboundVideoBytes)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, err := run(t, normalize(t, tc.evt))
				if err != nil {
					t.Fatalf("vhd: %v", err)
				}
				if h.downloads != 1 || len(h.postBodies) != 1 || len(h.media.videos) != 1 {
					t.Fatalf("downloads=%d posts=%d videos=%d, want 1/1/1",
						h.downloads, len(h.postBodies), len(h.media.videos))
				}
				if !bytes.Equal(h.postBodies[0], toolVideo()) {
					t.Fatal("provider POST body must be the downloaded video bytes")
				}
			})
		}
	})

	t.Run("one byte over the cap is refused before work", func(t *testing.T) {
		oversize := uint64(MaxInboundVideoBytes) + 1
		for _, tc := range []struct {
			name string
			evt  *events.Message
		}{
			{"quoted", quoted(oversize)},
			{"attached", attached(oversize)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, err := run(t, normalize(t, tc.evt))
				hint := requireUsage(t, err)
				for _, want := range []string{"kebesaran", strconv.FormatUint(oversize, 10), "100 MB", "kompres", "potong", ".vhd"} {
					if !strings.Contains(hint.Message, want) {
						t.Fatalf("oversize hint = %q, want %q", hint.Message, want)
					}
				}
				if strings.Contains(hint.Message, "reply videonya") {
					t.Fatalf("oversize hint must not read as the no-video hint: %q", hint.Message)
				}
				if h.downloads != 0 || len(h.postBodies) != 0 || len(h.media.videos) != 0 {
					t.Fatalf("oversize frame did work: downloads=%d posts=%d videos=%d",
						h.downloads, len(h.postBodies), len(h.media.videos))
				}
			})
		}
	})

	t.Run("no video keeps the no-video hint", func(t *testing.T) {
		env := normalize(t, &events.Message{Info: info, Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(".vhd"),
		}}})
		h, err := run(t, env)
		hint := requireUsage(t, err)
		if !strings.Contains(hint.Message, "reply videonya pakai") || !strings.Contains(hint.Message, ".vhd") {
			t.Fatalf("no-video hint = %q", hint.Message)
		}
		if h.downloads != 0 || len(h.postBodies) != 0 {
			t.Fatalf("no-video frame did work: downloads=%d posts=%d", h.downloads, len(h.postBodies))
		}
	})
}

// TestVideoEnhanceInvalidServiceResponseFails: a non-binary/empty service reply
// is a real failure, never an empty/fabricated video send.
func TestVideoEnhanceInvalidServiceResponseFails(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/video-enhance" {
			return rhinAPIJSONResponse(r, http.StatusOK, `{"status":"processing","progress":30}`), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("vhd", ingest.MediaVideo, "")
	err := h.m.videoEnhanceCmd()(context.Background(), cc)
	requireNotUsage(t, err)
	if !cc.MediaFailed() || len(h.media.videos) != 0 {
		t.Fatalf("failed=%v videos=%d", cc.MediaFailed(), len(h.media.videos))
	}
	if len(h.rhinRequests) != 1 {
		t.Fatalf("RhinAPI calls = %d, want one POST (no retry)", len(h.rhinRequests))
	}
}

// TestVideoEnhanceRejectsNonVideoServiceBody: a binary response that is not a
// video container is rejected before send.
func TestVideoEnhanceRejectsNonVideoServiceBody(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/video-enhance" {
			return rhinAPIBinaryResponse(r, http.StatusOK, "application/octet-stream", []byte("<html>not video secret</html>")), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("vhd", ingest.MediaVideo, "")
	err := h.m.videoEnhanceCmd()(context.Background(), cc)
	note := vhdFailureNote(t, err)
	if !strings.Contains(note.Note, "bukan video") || !note.ExplainNoop {
		t.Fatalf("note = %+v, want non-video note", note)
	}
	if !cc.MediaFailed() || len(h.media.videos) != 0 {
		t.Fatalf("failed=%v videos=%d", cc.MediaFailed(), len(h.media.videos))
	}
}

// TestVideoEnhanceProviderSendFailure: a failed service POST preserves its
// transport cause through the typed RhinAPI error.
func TestVideoEnhanceProviderSendFailure(t *testing.T) {
	h := newMediaToolsHarness(t)
	boom := errors.New("connection reset")
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/video-enhance" {
			return nil, boom
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("vhd", ingest.MediaVideo, "")
	err := h.m.videoEnhanceCmd()(context.Background(), cc)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is the transport cause", err)
	}
}

// TestVideoEnhanceUsageUsesTypedAliasAndPrefix: a guessable alias must read
// back with the user's own prefix/spelling, promise no Ultra HD, and keep the
// no-video hint free of oversize wording (that miss gets its own hint).
func TestVideoEnhanceUsageUsesTypedAliasAndPrefix(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("vidhd", ingest.MediaImage, "") // wrong kind for a video tool
	cc.Envelope.Prefix = "!"
	hint := requireUsage(t, h.m.videoEnhanceCmd()(context.Background(), cc))
	for _, want := range []string{"!vidhd", "reply videonya pakai", "tulis di caption"} {
		if !strings.Contains(hint.Message, want) {
			t.Fatalf("hint %q missing %q", hint.Message, want)
		}
	}
	for _, banned := range []string{"Ultra HD", "32 MiB", "!vhd", "hasil olahan", "kebesaran", "potong dulu", "16 MiB", "100 MB"} {
		if strings.Contains(hint.Message, banned) {
			t.Fatalf("hint must not promise/list %q: %q", banned, hint.Message)
		}
	}
	if h.downloads != 0 || h.gets != 0 || len(h.postBodies) != 0 {
		t.Fatalf("wrong-kind alias touched work: downloads=%d gets=%d posts=%d", h.downloads, h.gets, len(h.postBodies))
	}

	h2 := newMediaToolsHarness(t)
	cc2 := h2.cc("jernihinvideo", ingest.MediaVideo, "")
	cc2.Envelope.Media.Size = uint64(MaxInboundVideoBytes + 1) // over the cap, no download
	cc2.Envelope.Prefix = "/"
	hint2 := requireUsage(t, h2.m.videoEnhanceCmd()(context.Background(), cc2))
	wantSize := strconv.Itoa(MaxInboundVideoBytes + 1)
	for _, want := range []string{"/jernihinvideo", "kebesaran", wantSize, "100 MB", "kompres", "potong dulu"} {
		if !strings.Contains(hint2.Message, want) {
			t.Fatalf("oversize alias hint %q missing %q", hint2.Message, want)
		}
	}
	if strings.Contains(hint2.Message, "reply videonya") {
		t.Fatalf("oversize hint must not read as the no-video hint: %q", hint2.Message)
	}
	if h2.gets != 0 || len(h2.postBodies) != 0 {
		t.Fatal("oversize alias must fail before any provider call")
	}
}

// TestVideoEnhanceRejectsOversizeWAInputMetadata proves the pre-download
// FileLength gate: an attached or quoted WA video over the inbound cap gets the
// oversize hint (real byte count + the cap + trim advice), with zero download
// and provider work.
func TestVideoEnhanceRejectsOversizeWAInputMetadata(t *testing.T) {
	oversize := uint64(MaxInboundVideoBytes + 1)
	for _, tc := range []struct {
		name   string
		quoted bool
	}{
		{"attached", false},
		{"quoted", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			cc := h.cc("vidhd", ingest.MediaVideo, "")
			if tc.quoted {
				cc.Envelope.Quoted = &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaVideo, Size: oversize}}
			} else {
				cc.Envelope.Media.Size = oversize
			}
			hint := requireUsage(t, h.m.videoEnhanceCmd()(context.Background(), cc))
			for _, want := range []string{"100 MB", "kebesaran", "vidhd", strconv.FormatUint(oversize, 10)} {
				if !strings.Contains(hint.Message, want) {
					t.Fatalf("metadata hint = %q, want %q", hint.Message, want)
				}
			}
			if strings.Contains(hint.Message, "reply videonya") {
				t.Fatalf("oversize hint must not read as the no-video hint: %q", hint.Message)
			}
			if h.downloads != 0 || h.gets != 0 || len(h.postBodies) != 0 {
				t.Fatalf("oversize WA metadata did work: downloads=%d gets=%d posts=%d", h.downloads, h.gets, len(h.postBodies))
			}
			if cc.MediaFailed() {
				t.Error("oversize WA metadata is a usage miss, not a media failure")
			}
		})
	}
}

// Historical test name: the chained cap is now 100 MB. Only WA metadata is exempt.
func TestVideoEnhanceChainedArtifactKeeps32MibCap(t *testing.T) {
	h := newMediaToolsHarness(t)
	metaSize := uint64(MaxInboundVideoBytes + 1)
	actual := toolVideo() // small bytes; only the WA metadata gate is exempted
	h.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		h.downloads++
		return actual, "video/mp4", nil
	}
	ctx := dispatch.WithTrustedInput(context.Background(), dispatch.TrustedInput{
		Media: &ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4", Size: metaSize},
	})
	cc := h.cc("vhd", ingest.MediaVideo, "")
	cc.Envelope.Media.Size = metaSize
	if err := h.m.videoEnhanceCmd()(ctx, cc); err != nil {
		t.Fatalf("chained artifact above the WA cap must stay eligible: %v", err)
	}
	if h.downloads != 1 || len(h.media.videos) != 1 {
		t.Fatalf("downloads=%d videos=%d, want the chained video enhanced once", h.downloads, len(h.media.videos))
	}
	if len(h.postBodies) != 1 {
		t.Fatalf("chained POST count = %d, want 1", len(h.postBodies))
	}
	if len(h.postBodies[0]) != len(actual) {
		t.Fatalf("posted %d bytes, want the full %d-byte chained video", len(h.postBodies[0]), len(actual))
	}
	// One over the provider input bound: the chained hint with its real size and
	// cap, no second POST. The single 100 MB slice is this case's real boundary
	// fixture.
	h.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return make([]byte, MaxInboundVideoBytes+1), "video/mp4", nil
	}
	hint := requireUsage(t, h.m.videoEnhanceCmd()(ctx, cc))
	for _, want := range []string{"kebesaran", strconv.Itoa(MaxInboundVideoBytes + 1), "100 MB", "100000000 byte", "video yang lebih pendek"} {
		if !strings.Contains(hint.Message, want) {
			t.Fatalf("oversize chained input = %q, want %q", hint.Message, want)
		}
	}
	if len(h.postBodies) != 1 {
		t.Fatalf("oversize chained input reached the provider: posts=%d", len(h.postBodies))
	}
}

// TestVideoEnhanceFetchedBytesOverWACapIsUsage: WA FileLength missing or lying
// but the seam hands back more than the inbound cap. That is bad input: the
// oversize hint with the real fetched size, zero provider work.
func TestVideoEnhanceFetchedBytesOverWACapIsUsage(t *testing.T) {
	h := newMediaToolsHarness(t)
	size := MaxInboundVideoBytes + 1 // the one real 100 MB+1 fixture; zeros fail no gate before the size check
	h.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		h.downloads++
		return make([]byte, size), "video/mp4", nil
	}
	cc := h.cc("vhd", ingest.MediaVideo, "") // no FileLength: only bytes can gate
	hint := requireUsage(t, h.m.videoEnhanceCmd()(context.Background(), cc))
	for _, want := range []string{"kebesaran", strconv.Itoa(size), "100 MB", "kompres", "potong", "`vhd`"} {
		if !strings.Contains(hint.Message, want) {
			t.Fatalf("fetched-bytes hint = %q, want %q", hint.Message, want)
		}
	}
	if strings.Contains(hint.Message, "reply videonya") {
		t.Fatalf("oversize hint must not read as the no-video hint: %q", hint.Message)
	}
	if h.gets != 0 || len(h.postBodies) != 0 || len(h.media.videos) != 0 {
		t.Fatalf("oversize fetched bytes did work: gets=%d posts=%d videos=%d",
			h.gets, len(h.postBodies), len(h.media.videos))
	}
}

// TestVideoEnhanceAdapterOversizeNamesSizeAndKeepsFailure: the adapter's typed
// MediaTooLargeError (WA FileLength unknown or inaccurate) becomes the specific
// size hint, but stays a REAL failure: MarkMediaFailed, no usage conversion and
// no provider work.
func TestVideoEnhanceAdapterOversizeNamesSizeAndKeepsFailure(t *testing.T) {
	h := newMediaToolsHarness(t)
	size := uint64(MaxInboundVideoBytes + 1)
	h.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return nil, "", &MediaTooLargeError{Size: size, Cap: MaxInboundVideoBytes}
	}
	cc := h.cc("vidhd", ingest.MediaVideo, "")
	err := h.m.videoEnhanceCmd()(context.Background(), cc)
	requireNotUsage(t, err)
	var note *dispatch.FailureNote
	if !errors.As(err, &note) {
		t.Fatalf("err = %v, want a dispatch.FailureNote", err)
	}
	for _, want := range []string{"kebesaran", strconv.FormatUint(size, 10), "100 MB", "kompres", "potong", "`vidhd`"} {
		if !strings.Contains(note.Note, want) {
			t.Fatalf("failure note = %q, want %q", note.Note, want)
		}
	}
	if strings.Contains(note.Note, "reply videonya") {
		t.Fatalf("oversize note must not read as the no-video hint: %q", note.Note)
	}
	var tooLarge *MediaTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Size != size || tooLarge.Cap != MaxInboundVideoBytes {
		t.Fatalf("typed cause = %+v, want size %d over the 100 MB cap", tooLarge, size)
	}
	if !cc.MediaFailed() {
		t.Error("adapter oversize must stay a media failure (MarkMediaFailed)")
	}
	if h.gets != 0 || len(h.postBodies) != 0 || len(h.media.videos) != 0 {
		t.Fatalf("adapter oversize did provider work: gets=%d posts=%d videos=%d",
			h.gets, len(h.postBodies), len(h.media.videos))
	}
}

// TestVideoEnhanceAdapterOversizeMinimumKeepsFloor: a bounded read that only
// stops at cap+1 knows a floor, not the total. The note must say "setidaknya" in
// that case and must not pretend to know an exact size; an exact rejection keeps
// the exact number. Both stay real failures with the same refund path.
func TestVideoEnhanceAdapterOversizeMinimumKeepsFloor(t *testing.T) {
	size := uint64(MaxInboundVideoBytes + 1)
	for _, tc := range []struct {
		name    string
		minimum bool
		want    []string
		ban     string
	}{
		{"floor", true, []string{"setidaknya", strconv.FormatUint(size, 10), "100 MB"}, ""},
		{"exact", false, []string{strconv.FormatUint(size, 10), "100 MB"}, "setidaknya"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			h.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
				return nil, "", &MediaTooLargeError{Size: size, Cap: MaxInboundVideoBytes, Minimum: tc.minimum}
			}
			cc := h.cc("vhd", ingest.MediaVideo, "")
			err := h.m.videoEnhanceCmd()(context.Background(), cc)
			requireNotUsage(t, err)
			var note *dispatch.FailureNote
			if !errors.As(err, &note) {
				t.Fatalf("err = %v, want a dispatch.FailureNote", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(note.Note, want) {
					t.Fatalf("note = %q, want %q", note.Note, want)
				}
			}
			if tc.ban != "" && strings.Contains(note.Note, tc.ban) {
				t.Fatalf("note = %q, must not contain %q", note.Note, tc.ban)
			}
			var tooLarge *MediaTooLargeError
			if !errors.As(err, &tooLarge) || tooLarge.Minimum != tc.minimum {
				t.Fatalf("typed cause = %+v, want Minimum=%v preserved", tooLarge, tc.minimum)
			}
			if !cc.MediaFailed() {
				t.Error("a known oversize stays a media failure")
			}
		})
	}
}

// TestVideoEnhanceAdapterOversizeKeepsFailureRefund: through the REAL dispatcher
// the typed adapter oversize stays a failed outcome with the HEAD refund (vhd's
// ratio 0 refunds in full) and a refunded ledger row; only the reply prefix
// becomes the specific size hint.
func TestVideoEnhanceAdapterOversizeKeepsFailureRefund(t *testing.T) {
	h := newHarness(t)
	mh := newMediaToolsHarness(t)
	size := uint64(MaxInboundVideoBytes + 1)
	mh.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		mh.downloads++
		return nil, "", &MediaTooLargeError{Size: size, Cap: MaxInboundVideoBytes}
	}
	reg := dispatch.NewRegistry()
	if err := registerMediaToolsSpecs(reg, mh.m); err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{Router: reg.Freeze(), DB: h.deps.DB, Credits: h.deps.Credits,
		Reply: h.msgr, Deduper: ingest.NewDeduper(0, 0, 0)}
	if _, err := h.deps.DB.GetOrCreateProfile(context.Background(), userJID, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := h.deps.DB.AddCredits(context.Background(), userJID, 100); err != nil {
		t.Fatal(err)
	}
	before, err := h.deps.DB.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatal(err)
	}
	env := converterEnvelope("vidhd", ingest.MediaVideo, nil, "")
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("dispatch = %v, want failed (adapter oversize stays a real failure)", got)
	}
	after, err := h.deps.DB.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatal(err)
	}
	if after.Credits != before.Credits {
		t.Fatalf("credits %d -> %d, want the HEAD full refund", before.Credits, after.Credits)
	}
	if after.CommandCount != before.CommandCount {
		t.Fatalf("command counter %d -> %d, want unchanged on a failed media command", before.CommandCount, after.CommandCount)
	}
	var lCost, lRefunded int64
	var lStatus, lTrigger string
	if err := h.deps.DB.QueryRow(`SELECT command, cost, refunded, status FROM credit_transactions`).Scan(&lTrigger, &lCost, &lRefunded, &lStatus); err != nil {
		t.Fatalf("ledger: %v", err)
	}
	if lTrigger != "vidhd" || lCost != 20 || lRefunded != 20 || lStatus != "refunded" {
		t.Fatalf("ledger = %s/%d/refunded=%d/%s, want vidhd/20/20/refunded", lTrigger, lCost, lRefunded, lStatus)
	}
	if len(h.msgr.replies) != 1 {
		t.Fatalf("replies = %v, want one outcome message", h.msgr.replies)
	}
	reply := h.msgr.replies[0]
	for _, want := range []string{strconv.FormatUint(size, 10), "100 MB", "kredit balik penuh"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply = %q, want %q", reply, want)
		}
	}
	if strings.Contains(reply, "command *vidhd* gagal diproses") {
		t.Fatalf("reply kept the generic prefix: %q", reply)
	}
	if mh.downloads != 1 || mh.gets != 0 || len(mh.postBodies) != 0 || len(mh.media.videos) != 0 {
		t.Fatalf("adapter oversize did work: downloads=%d gets=%d posts=%d videos=%d",
			mh.downloads, mh.gets, len(mh.postBodies), len(mh.media.videos))
	}
}

// TestVideoEnhanceAliasNoWorkFullRefundThroughDispatcher: one typed alias goes
// through the REAL dispatcher with fake provider/media seams; a no-media miss
// is one hint, zero provider work, balance back in full, no command count.
func TestVideoEnhanceAliasNoWorkFullRefundThroughDispatcher(t *testing.T) {
	h := newHarness(t)
	mh := newMediaToolsHarness(t)
	reg := dispatch.NewRegistry()
	if err := registerMediaToolsSpecs(reg, mh.m); err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{Router: reg.Freeze(), DB: h.deps.DB, Credits: h.deps.Credits,
		Reply: h.msgr, Deduper: ingest.NewDeduper(0, 0, 0)}
	if _, err := h.deps.DB.GetOrCreateProfile(context.Background(), userJID, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := h.deps.DB.AddCredits(context.Background(), userJID, 100); err != nil {
		t.Fatal(err)
	}
	before, err := h.deps.DB.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatal(err)
	}
	env := converterEnvelope("vidhd", ingest.MediaNone, nil, "")
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK (usage is a served outcome)", got)
	}
	after, err := h.deps.DB.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatal(err)
	}
	if after.Credits != before.Credits {
		t.Fatalf("credits %d -> %d, want unchanged (refund of the real 20 lease)", before.Credits, after.Credits)
	}
	if after.CommandCount != before.CommandCount {
		t.Fatalf("command counter %d -> %d, want unchanged on a usage miss", before.CommandCount, after.CommandCount)
	}
	var lCost, lRefunded int64
	var lStatus, lTrigger string
	if err := h.deps.DB.QueryRow(`SELECT command, cost, refunded, status FROM credit_transactions`).Scan(&lTrigger, &lCost, &lRefunded, &lStatus); err != nil {
		t.Fatalf("ledger: %v", err)
	}
	if lTrigger != "vidhd" || lCost != 20 || lRefunded != 20 || lStatus != "refunded" {
		t.Fatalf("ledger = %s/%d/refunded=%d/%s, want vidhd/20/20/refunded", lTrigger, lCost, lRefunded, lStatus)
	}
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], ".vidhd") {
		t.Fatalf("replies = %v, want one typed-alias hint", h.msgr.replies)
	}
	if mh.downloads != 0 || mh.gets != 0 || len(mh.postBodies) != 0 || len(mh.media.videos) != 0 {
		t.Fatalf("no-work alias did work: downloads=%d gets=%d posts=%d videos=%d",
			mh.downloads, mh.gets, len(mh.postBodies), len(mh.media.videos))
	}
}

// TestVideoEnhanceRejectsTinyAndHugeInput mirrors v1's two guards, now as two
// distinct hints: corrupt/truncated bytes say the video is unreadable, while an
// over-cap WA video names its size and the trim action before any provider call.
func TestVideoEnhanceRejectsTinyAndHugeInput(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return []byte("tiny"), "video/mp4", nil
	}
	cc := h.cc("vhd", ingest.MediaVideo, "")
	hint := requireUsage(t, h.m.videoEnhanceCmd()(context.Background(), cc))
	for _, want := range []string{"vhd", "ga kebaca"} {
		if !strings.Contains(strings.ToLower(hint.Message), want) {
			t.Fatalf("tiny hint = %q, want %q", hint.Message, want)
		}
	}
	if strings.Contains(hint.Message, "kebesaran") {
		t.Fatalf("unreadable bytes must not claim oversize: %q", hint.Message)
	}
	if h.gets != 0 || len(h.postBodies) != 0 {
		t.Error("a non-video input must fail before any provider call")
	}

	h2 := newMediaToolsHarness(t)
	cc2 := h2.cc("vhd", ingest.MediaVideo, "")
	cc2.Envelope.Media.Size = uint64(MaxInboundVideoBytes + 1) // the size guard runs pre-download
	hint2 := requireUsage(t, h2.m.videoEnhanceCmd()(context.Background(), cc2))
	wantSize := strconv.Itoa(MaxInboundVideoBytes + 1)
	for _, want := range []string{"vhd", "kebesaran", wantSize, "100 MB", "potong"} {
		if !strings.Contains(hint2.Message, want) {
			t.Fatalf("huge hint = %q, want %q", hint2.Message, want)
		}
	}
	if strings.Contains(hint2.Message, "reply videonya") {
		t.Fatalf("oversize hint must not read as the no-video hint: %q", hint2.Message)
	}
	if h2.gets != 0 || len(h2.postBodies) != 0 {
		t.Error("size guards must run before any provider call")
	}
}

// ── .removebg / .objectdetection / .img2prompt ─────────────────────────────

func TestRemoveBgSendsImage(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("removebg", ingest.MediaImage, "")
	if err := h.m.removeBgCmd()(context.Background(), cc); err != nil {
		t.Fatalf("removebg: %v", err)
	}
	if len(h.media.images) != 1 {
		t.Fatalf("images = %d", len(h.media.images))
	}
}

func TestObjectDetectionCaptionMatchesV1(t *testing.T) {
	h := newMediaToolsHarness(t)
	captioner := &captionMedia{}
	h.m.deps.Media = captioner
	cc := h.cc("objectdetection", ingest.MediaImage, "")
	if err := h.m.objectDetectionCmd()(context.Background(), cc); err != nil {
		t.Fatalf("objectdetection: %v", err)
	}
	if len(captioner.images) != 1 {
		t.Fatalf("images = %d", len(captioner.images))
	}
	// The caption uses the shared WhatsApp-native result card and omits the URL.
	got := captioner.lastCaption
	for _, want := range []string{"*hasil deteksi*", "- *Hasil*: ok", "*objek 1*", "- *Nama*: cat", "- *Cocok*: 91.00%", "- *Posisi*: x 1, y 2, lebar 3, tinggi 4"} {
		if !strings.Contains(got, want) {
			t.Errorf("caption missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "cdn.termai.cc") {
		t.Errorf("caption must not echo the provider URL:\n%s", got)
	}
}

func TestObjectDetectionMissingURLFails(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/detect" {
			return rhinAPIJSONResponse(r, http.StatusOK,
				`{"data":{"mode":"object","status":"ok","items":[]},"meta":{"request_id":"req-no-url","provider":"termai"}}`), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("objectdetection", ingest.MediaImage, "")
	err := h.m.objectDetectionCmd()(context.Background(), cc)
	requireNotUsage(t, err)
	if !cc.MediaFailed() {
		t.Error("a URL-less detection body must fail")
	}
}

func TestImg2PromptRepliesText(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("img2prompt", ingest.MediaImage, "")
	if err := h.m.img2PromptCmd()(context.Background(), cc); err != nil {
		t.Fatalf("img2prompt: %v", err)
	}
	if len(h.msgr.replies) != 1 || h.msgr.replies[0] != "a small red square" {
		t.Fatalf("reply = %v", h.msgr.replies)
	}
	if len(h.media.images) != 0 {
		t.Error("img2prompt must reply text, not send an image")
	}
}

func TestImg2PromptEmptyPromptFails(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/image-text" {
			return rhinAPIJSONResponse(r, http.StatusOK,
				`{"data":{"text":"  ","mode":"prompt"},"meta":{"request_id":"req-empty","provider":"termai"}}`), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("img2prompt", ingest.MediaImage, "")
	err := h.m.img2PromptCmd()(context.Background(), cc)
	requireNotUsage(t, err)
	if !cc.MediaFailed() || len(h.msgr.replies) != 0 {
		t.Fatalf("failed=%v replies=%v", cc.MediaFailed(), h.msgr.replies)
	}
}

// ── .whatmusic / .transcribe ───────────────────────────────────────────────

func TestWhatMusicPostsRawAudioAndReplies(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return []byte("ID3audio-bytes"), "audio/mpeg", nil
	}
	cc := h.cc("whatmusic", ingest.MediaAudio, "")
	if err := h.m.whatMusicCmd()(context.Background(), cc); err != nil {
		t.Fatalf("whatmusic: %v", err)
	}
	if len(h.postBodies) != 1 || string(h.postBodies[0]) != "ID3audio-bytes" {
		t.Fatalf("posted body = %q, want the raw audio", h.postBodies)
	}
	if len(h.msgr.replies) != 1 || h.msgr.replies[0] != "Nadin, Hati" {
		t.Fatalf("reply = %v", h.msgr.replies)
	}
}

func TestWhatMusicDataWithoutFieldsIsGatau(t *testing.T) {
	if got, err := parseWhatMusic([]byte(`{"data":{}}`)); err != nil || got != "Gatau deh" {
		t.Fatalf("empty data = (%q,%v)", got, err)
	}
	if got, err := parseWhatMusic([]byte(`{"data":{"artists":"A","title":"B"}}`)); err != nil || got != "A, B" {
		t.Fatalf("both fields = (%q,%v)", got, err)
	}
	if _, err := parseWhatMusic([]byte(`<html>`)); err == nil {
		t.Fatal("non-JSON body must be an error")
	}
}

func TestTranscribeAcceptsEveryV1Shape(t *testing.T) {
	cases := map[string]string{
		`"halo dunia"`:               "halo dunia",
		`{"text":"halo"}`:            "halo",
		`{"result":"hasil"}`:         "hasil",
		`{"transcript":"catatan"}`:   "catatan",
		`{"data":{"text":"nested"}}`: "nested",
		`{"data":"bare-string"}`:     "bare-string",
	}
	for body, want := range cases {
		got, err := parseTranscribe([]byte(body))
		if err != nil || got != want {
			t.Errorf("parseTranscribe(%s) = (%q,%v), want %q", body, got, err, want)
		}
	}
	for _, body := range []string{`{}`, `{"data":{}}`, `""`, `null`} {
		if _, err := parseTranscribe([]byte(body)); err == nil {
			t.Errorf("parseTranscribe(%s) must fail (no transcript)", body)
		}
	}
}

func TestTranscribeNonJSONFails(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/audio" {
			return rhinAPIJSONResponse(r, http.StatusOK, `<html>rate limited</html>`), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("transcribe", ingest.MediaAudio, "")
	err := h.m.transcribeCmd()(context.Background(), cc)
	requireNotUsage(t, err)
	if !cc.MediaFailed() || len(h.msgr.replies) != 0 {
		t.Fatalf("failed=%v replies=%v", cc.MediaFailed(), h.msgr.replies)
	}
}

// TestTranscribeDeepNestingFailsClosed: a hostile body nested past the bound is
// a safe failure, never unbounded recursion or a truncated "success".
func TestTranscribeDeepNestingFailsClosed(t *testing.T) {
	body := strings.Repeat(`{"data":`, 64) + `{"text":"deep"}` + strings.Repeat(`}`, 64)
	if _, err := parseTranscribe([]byte(body)); err == nil {
		t.Fatal("over-nested body must fail, not resolve")
	}
	// One data unwrap still works (v1 shape).
	if got, err := parseTranscribe([]byte(`{"data":{"result":"ok"}}`)); err != nil || got != "ok" {
		t.Fatalf("single unwrap = (%q,%v)", got, err)
	}
}

// ── boundary ordering: validation before ANY work ──────────────────────────

// boundary cases prove the key/Media/Reply/ctx checks happen before the media
// download and before any HTTP, so an unconfigured or un-wired host never
// downloads or charges for work it cannot do.
func TestMediaToolsValidatesBeforeDownload(t *testing.T) {
	type bcase struct {
		name    string
		cmd     string
		kind    ingest.MediaKind
		args    string
		run     func(h *mediaToolsHarness) dispatch.HandlerFunc
		breakFn func(h *mediaToolsHarness)
		ctx     func() context.Context
	}
	cases := []bcase{
		{"no-media-adapter", "remini", ingest.MediaImage, "", (*mediaToolsHarness).remini, func(h *mediaToolsHarness) {
			h.m.deps.Media = nil
		}, context.Background},
		{"canceled", "remini", ingest.MediaImage, "", (*mediaToolsHarness).remini, nil, func() context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			if tc.breakFn != nil {
				tc.breakFn(h)
			}
			cc := h.cc(tc.cmd, tc.kind, tc.args)
			err := tc.run(h)(tc.ctx(), cc)
			// A pre-canceled context is a real (non-usage) failure; an unwired
			// host is a single shared usage miss. Either way: no work, no send.
			if err == nil {
				t.Fatal("a validation failure must not report success")
			}
			if !errors.Is(err, context.Canceled) {
				_ = requireUsage(t, err)
			}
			if h.downloads != 0 {
				t.Fatalf("downloads = %d, want 0 (validation must precede DownloadMedia)", h.downloads)
			}
			if h.gets != 0 || len(h.postBodies) != 0 {
				t.Fatalf("network touched: gets=%d posts=%d", h.gets, len(h.postBodies))
			}
			if cc.MediaFailed() {
				t.Error("validation failure must not mark the media failed")
			}
			if n := len(h.media.images) + len(h.media.videos) + len(h.media.stickers) + len(h.media.audios); n != 0 {
				t.Errorf("sent %d media on a validation failure", n)
			}
		})
	}
}

// TestMediaToolsCanceledAfterDownloadIsHonored: a ctx canceled while the fake
// download was in flight must stop before any provider call.
func TestMediaToolsCanceledAfterDownloadIsHonored(t *testing.T) {
	h := newMediaToolsHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	h.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		h.downloads++
		cancel() // cancel mid-download
		return toolPNG(), "image/png", nil
	}
	cc := h.cc("remini", ingest.MediaImage, "")
	err := h.m.reminiCmd()(ctx, cc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if h.gets != 0 || len(h.postBodies) != 0 {
		t.Fatalf("provider called after cancel: gets=%d posts=%d", h.gets, len(h.postBodies))
	}
}

// TestMediaToolsUsesQuotedKind: the selected kind must be the SAME quoted-first
// source the live adapter's downloadMedia uses. An attached audio with a quoted
// image must route as an IMAGE (quoted wins), never download-as-audio/then-
// treat-as-image.
func TestMediaToolsUsesQuotedKind(t *testing.T) {
	h := newMediaToolsHarness(t)
	var seenKind ingest.MediaKind
	h.m.deps.DownloadMedia = func(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
		h.downloads++
		seenKind = env.Media.Kind
		if env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone {
			seenKind = env.Quoted.Media.Kind
		}
		return toolPNG(), "image/png", nil
	}
	cc := h.cc("remini", ingest.MediaAudio, "")
	cc.Envelope.Quoted = &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaImage}}
	if err := h.m.reminiCmd()(context.Background(), cc); err != nil {
		t.Fatalf("remini: %v", err)
	}
	if seenKind != ingest.MediaImage {
		t.Fatalf("resolved kind = %v, want the quoted image", seenKind)
	}
	if len(h.media.images) != 1 {
		t.Fatalf("images = %d, want 1", len(h.media.images))
	}
}

// TestMediaToolsWrongKindRefusedBeforeDownload: an audio sent to an image tool
// is a usage miss with zero downloads.
func TestMediaToolsWrongKindRefusedBeforeDownload(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("remini", ingest.MediaAudio, "")
	_ = requireUsage(t, h.m.reminiCmd()(context.Background(), cc))
	if h.downloads != 0 {
		t.Fatalf("downloads = %d, want 0", h.downloads)
	}
}

// TestMediaToolsCorruptInputRefusedBeforeProvider: bytes that fail the kind
// validation (wrong magic / truncated) never reach a provider or a send.
func TestMediaToolsCorruptInputRefusedBeforeProvider(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		h.downloads++
		return []byte("not-an-image"), "image/png", nil
	}
	cc := h.cc("remini", ingest.MediaImage, "")
	_ = requireUsage(t, h.m.reminiCmd()(context.Background(), cc))
	if h.gets != 0 || len(h.postBodies) != 0 {
		t.Fatalf("provider called on corrupt input: gets=%d", h.gets)
	}
	if cc.MediaFailed() {
		t.Error("corrupt input is a usage miss, not a media failure")
	}
}

// TestMediaToolsOversizedInputRefused: an over-cap image still names its real
// size and the shared local cap, points at no provider, and stays a usage miss.
func TestMediaToolsOversizedInputRefused(t *testing.T) {
	h := newMediaToolsHarness(t)
	size := media.MaxMediaToolBytes + 1
	h.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		h.downloads++
		return make([]byte, size), "image/png", nil
	}
	cc := h.cc("remini", ingest.MediaImage, "")
	hint := requireUsage(t, h.m.reminiCmd()(context.Background(), cc))
	for _, want := range []string{"kebesaran", strconv.Itoa(size), "16 MiB", "`remini`"} {
		if !strings.Contains(hint.Message, want) {
			t.Fatalf("hint = %q, want %q", hint.Message, want)
		}
	}
	if h.gets != 0 {
		t.Fatal("oversized input must not reach the provider")
	}
}

// ── send-failure contract after provider work ──────────────────────────────

// TestMediaToolsSendFailureMarksMediaFailed: a real outbound failure after
// provider work must BOTH preserve the cause and set the media-failure flag the
// dispatcher reads for its refund ratio.
func TestMediaToolsSendFailureMarksMediaFailed(t *testing.T) {
	boom := errors.New("socket closed")
	for _, tc := range []struct {
		name string
		cmd  string
		kind ingest.MediaKind
		args string
		run  func(h *mediaToolsHarness) dispatch.HandlerFunc
	}{
		{"remini", "remini", ingest.MediaImage, "", (*mediaToolsHarness).remini},
		{"enhance", "enhance", ingest.MediaImage, "", (*mediaToolsHarness).enhance},
		{"vhd", "vhd", ingest.MediaVideo, "", (*mediaToolsHarness).videoEnhance},
		{"removebg", "removebg", ingest.MediaImage, "", (*mediaToolsHarness).removeBg},
		{"objectdetection", "objectdetection", ingest.MediaImage, "", (*mediaToolsHarness).objectDetection},
		{"iqc", "iqc", ingest.MediaNone, "halo", (*mediaToolsHarness).iqc},
		{"ngl", "ngl", ingest.MediaNone, "halo", (*mediaToolsHarness).ngl},
		{"bratv", "bratv", ingest.MediaNone, "halo", (*mediaToolsHarness).bratv},
		{"pinkgreen", "pinkgreen", ingest.MediaImage, "", (*mediaToolsHarness).pinkGreen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			h.media.sendErr = boom
			h.m.applyFilter = func(context.Context, []byte, string) ([]byte, error) { return toolJPEG(), nil }
			cc := h.cc(tc.cmd, tc.kind, tc.args)
			err := tc.run(h)(context.Background(), cc)
			if err == nil {
				t.Fatal("a send failure must not be swallowed as success")
			}
			if !errors.Is(err, boom) {
				t.Fatalf("err = %v, want errors.Is(boom)", err)
			}
			if !cc.MediaFailed() {
				t.Error("a post-provider send failure must mark the media failed")
			}
		})
	}
}

// TestMediaToolsReplyFailureMarksMediaFailed: the text-reply sibling of the
// above (img2prompt/whatmusic/transcribe).
func TestMediaToolsReplyFailureMarksMediaFailed(t *testing.T) {
	boom := errors.New("reply channel down")
	for _, tc := range []struct {
		name string
		cmd  string
		kind ingest.MediaKind
		run  func(h *mediaToolsHarness) dispatch.HandlerFunc
	}{
		{"img2prompt", "img2prompt", ingest.MediaImage, (*mediaToolsHarness).img2Prompt},
		{"whatmusic", "whatmusic", ingest.MediaAudio, (*mediaToolsHarness).whatMusic},
		{"transcribe", "transcribe", ingest.MediaAudio, (*mediaToolsHarness).transcribe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			cc := h.cc(tc.cmd, tc.kind, "")
			cc.Reply = &errMessenger{err: boom}
			err := tc.run(h)(context.Background(), cc)
			if !errors.Is(err, boom) {
				t.Fatalf("err = %v, want errors.Is(boom)", err)
			}
			if !cc.MediaFailed() {
				t.Error("a post-provider reply failure must mark the media failed")
			}
		})
	}
}

// ── secret hygiene ─────────────────────────────────────────────────────────

// TestMediaToolsRedactsKeyInRenderedText: a provider reply that echoes the
// configured key (raw or url-escaped) must be redacted before it reaches the
// user.
func TestMediaToolsRedactsKeyInRenderedText(t *testing.T) {
	h := newMediaToolsHarness(t)
	key := "test-xterm-key"
	leaky := "desc mentions " + key + " and " + url.QueryEscape(key)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/image-text" {
			return rhinAPIJSONResponse(r, http.StatusOK,
				`{"data":{"text":"`+leaky+`","mode":"prompt"},"meta":{"request_id":"req-leak","provider":"termai"}}`), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("img2prompt", ingest.MediaImage, "")
	if err := h.m.img2PromptCmd()(context.Background(), cc); err != nil {
		t.Fatalf("img2prompt: %v", err)
	}
	got := strings.Join(h.msgr.replies, "\n")
	if strings.Contains(got, key) || strings.Contains(got, url.QueryEscape(key)) {
		t.Fatalf("rendered reply leaked the key: %q", got)
	}
}

// TestMediaToolsRedactsKeyInObjectDetectionCaption: same for the detection
// caption, including a key hidden inside a provider label.
func TestMediaToolsRedactsKeyInObjectDetectionCaption(t *testing.T) {
	h := newMediaToolsHarness(t)
	captioner := &captionMedia{}
	h.m.deps.Media = captioner
	key := "test-xterm-key"
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/detect" {
			return rhinAPIJSONResponse(r, http.StatusOK,
				`{"data":{"mode":"object","status":"ok","image_url":"https://cdn.termai.cc/obj.png",`+
					`"items":[{"label":"cat `+key+`","score":0.9,"bounds":{}}]},"meta":{"request_id":"req-leak","provider":"termai"}}`), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("objectdetection", ingest.MediaImage, "")
	if err := h.m.objectDetectionCmd()(context.Background(), cc); err != nil {
		t.Fatalf("objectdetection: %v", err)
	}
	if strings.Contains(captioner.lastCaption, key) {
		t.Fatalf("caption leaked the key: %q", captioner.lastCaption)
	}
}

// TestParseObjectDetectionBoundsCountAndLabels: an over-long object list is
// capped (and says so) instead of inflating the message.
func TestParseObjectDetectionBoundsCountAndLabels(t *testing.T) {
	objs := make([]string, maxDetectionObjects+5)
	for i := range objs {
		objs[i] = `{"Label":"cat","Score":0.5,"Bounds":{}}`
	}
	body := `{"status":"ok","url":"https://x/y.png","DetectedObjects":[` + strings.Join(objs, ",") + `]}`
	det, err := parseObjectDetection([]byte(body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(det.Objects) != maxDetectionObjects || !det.Truncated {
		t.Fatalf("objects = %d truncated = %v", len(det.Objects), det.Truncated)
	}
	long := strings.Repeat("x", maxDetectionLabel+50)
	det2, err := parseObjectDetection([]byte(`{"status":"ok","url":"https://x/y.png","DetectedObjects":[{"Label":"` + long + `","Score":0.5,"Bounds":{}}]}`))
	if err != nil {
		t.Fatalf("parse long label: %v", err)
	}
	if len(det2.Objects[0].Label) > maxDetectionLabel {
		t.Fatalf("label not bounded: %d chars", len(det2.Objects[0].Label))
	}
}

// ── maker text/flag caps ───────────────────────────────────────────────────

// TestMediaToolsMakerTextCap: over-long text is REFUSED (usage) before any
// provider call, never silently truncated.
func TestMediaToolsMakerTextCap(t *testing.T) {
	long := strings.Repeat("a", maxMediaToolText+1)
	cases := []struct {
		name string
		cmd  string
		run  func(h *mediaToolsHarness) dispatch.HandlerFunc
	}{
		{"iqc", "iqc", (*mediaToolsHarness).iqc},
		{"ngl", "ngl", (*mediaToolsHarness).ngl},
		{"bratv", "bratv", (*mediaToolsHarness).bratv},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			cc := h.cc(tc.cmd, ingest.MediaNone, long)
			_ = requireUsage(t, tc.run(h)(context.Background(), cc))
			if h.gets != 0 {
				t.Fatalf("%s touched the network with over-long text", tc.cmd)
			}
		})
	}
}

// TestParseIQCRejectsBadTimestamp: an explicit non-HH:MM timestamp is a usage
// miss.
func TestParseIQCRejectsBadTimestamp(t *testing.T) {
	if _, _, err := parseIQCArgs("halo --timestamp=25-99", "iqc"); err == nil {
		t.Fatal("bad timestamp must be a usage error")
	} else {
		_ = requireUsage(t, err)
	}
}

// TestParseBratvFlagCap: an over-long emoji flag is a usage miss.
func TestParseBratvFlagCap(t *testing.T) {
	raw := "halo --emoji=" + strings.Repeat("e", 65)
	if _, _, _, err := parseBratvArgs(raw, "bratv"); err == nil {
		t.Fatal("over-long emoji must be a usage error")
	} else {
		_ = requireUsage(t, err)
	}
}

// ── .iqc / .ngl / .bratv argument contracts ────────────────────────────────

func TestParseIQCArgs(t *testing.T) {
	text, ts, err := parseIQCArgs("halo dunia --timestamp=19:00", "iqc")
	if err != nil || text != "halo dunia" || ts != "19:00" {
		t.Fatalf("iqc args = (%q,%q,%v)", text, ts, err)
	}
	// No timestamp: the WIB clock in HH:MM.
	text, ts, err = parseIQCArgs("halo", "iqc")
	if err != nil || text != "halo" {
		t.Fatalf("default iqc = (%q,%q,%v)", text, ts, err)
	}
	if !regexp.MustCompile(`^\d{2}:\d{2}$`).MatchString(ts) {
		t.Fatalf("default timestamp = %q, want HH:MM", ts)
	}
	// Empty text is a usage miss.
	if _, _, err := parseIQCArgs("--timestamp=10:00", "iqc"); err == nil {
		t.Fatal("empty iqc text must be a usage error")
	} else {
		_ = requireUsage(t, err)
	}
}

// TestIQCLocalSticker: .iqc and .iqc-wa both render the same square local
// sticker now — no provider call, no key, no image send. The old Xterm
// emojiType split is gone with the remote renderer.
func TestIQCLocalSticker(t *testing.T) {
	for _, cmd := range []string{"iqc", "iqc-wa"} {
		t.Run(cmd, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			cc := h.cc(cmd, ingest.MediaNone, "halo")
			if err := h.m.iqcCmd()(context.Background(), cc); err != nil {
				t.Fatalf("%s: %v", cmd, err)
			}
			if h.gets != 0 || len(h.postBodies) != 0 {
				t.Fatalf("%s touched the network: gets=%d posts=%d", cmd, h.gets, len(h.postBodies))
			}
			if len(h.media.images) != 0 {
				t.Fatalf("%s sent %d images, want none", cmd, len(h.media.images))
			}
			if len(h.media.stickers) != 1 {
				t.Fatalf("%s stickers = %d, want 1", cmd, len(h.media.stickers))
			}
			if !bytes.HasPrefix(h.media.stickers[0], []byte("RIFF")) {
				t.Fatal("local sticker output is not WebP")
			}
		})
	}
}

func TestParseNGLArgs(t *testing.T) {
	text, emoji, bg, err := parseNGLArgs("halo --emoji=whatsapp --backgroundColor=dark")
	if err != nil || text != "halo" || emoji != "whatsapp" || bg != "dark" {
		t.Fatalf("ngl args = (%q,%q,%q,%v)", text, emoji, bg, err)
	}
	_, emoji, bg, err = parseNGLArgs("halo")
	if err != nil || emoji != "ios" || bg != "light" {
		t.Fatalf("ngl defaults = (%q,%q,%v)", emoji, bg, err)
	}
	if _, _, _, err := parseNGLArgs("--emoji=ios"); err == nil {
		t.Fatal("empty ngl text must be a usage error")
	}
}

func TestParseBratvArgsHDFromTypedCommand(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		want bool
	}{
		{"bratv", false}, {"bratvid", false}, {"bratvidhd", true},
		{"bartvideo", false}, {"bratvideo", false}, {"bartv", false},
	} {
		text, emoji, hd, err := parseBratvArgs("halo --emoji=whatsapp", tc.cmd)
		if err != nil || text != "halo" || emoji != "whatsapp" {
			t.Fatalf("%s args = (%q,%q,%v)", tc.cmd, text, emoji, err)
		}
		if hd != tc.want {
			t.Errorf("%s hd = %v, want %v", tc.cmd, hd, tc.want)
		}
	}
	if _, _, _, err := parseBratvArgs("--emoji=ios", "bratv"); err == nil {
		t.Fatal("empty bratv text must be a usage error")
	}
}

func TestBratSendsStickerAndRequiresConfiguredKey(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("brat", ingest.MediaNone, "halo dunia")
	if err := h.m.bratCmd()(context.Background(), cc); err != nil {
		t.Fatalf("brat: %v", err)
	}
	if len(h.media.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(h.media.stickers))
	}
	if len(h.media.images) != 0 {
		t.Fatal("brat must send a sticker, not an image")
	}

	empty := newMediaToolsHarness(t)
	empty.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/maker/brat" {
			return rhinAPIBinaryResponse(r, http.StatusOK, "image/png", nil), nil
		}
		return empty.routeRhinAPI(r), nil
	}))
	cc = empty.cc("brat", ingest.MediaNone, "halo")
	if err := empty.m.bratCmd()(context.Background(), cc); err == nil {
		t.Fatal("empty provider body must fail, not send a blank image")
	}
	if len(empty.media.stickers)+len(empty.media.images) != 0 {
		t.Fatal("empty provider body sent media")
	}
}

func TestBratvSendsStickerWithDefaultMetadata(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("bratvidhd", ingest.MediaNone, "halo dunia")
	if err := h.m.bratvCmd()(context.Background(), cc); err != nil {
		t.Fatalf("bratv: %v", err)
	}
	if len(h.media.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(h.media.stickers))
	}
	if len(h.media.images) != 0 || len(h.media.videos) != 0 {
		t.Error("bratv must send a sticker, not an image/video")
	}
}

// ── .pinkgreen ─────────────────────────────────────────────────────────────

func TestPinkGreenUsesExactVFAndSendsJPEG(t *testing.T) {
	h := newMediaToolsHarness(t)
	var seenVF string
	h.m.applyFilter = func(_ context.Context, src []byte, vf string) ([]byte, error) {
		seenVF = vf
		return toolJPEG(), nil
	}
	cc := h.cc("pinkgreen", ingest.MediaImage, "")
	if err := h.m.pinkGreenCmd()(context.Background(), cc); err != nil {
		t.Fatalf("pinkgreen: %v", err)
	}
	want := "format=gray,lutrgb=r='255*pow(val/255,0.6)':g='100+(5*pow(val/255,0.6))':b='180*pow(val/255,0.6)'"
	if seenVF != want {
		t.Fatalf("vf = %q, want the v1 chain", seenVF)
	}
	if len(h.media.images) != 1 {
		t.Fatalf("images = %d, want 1", len(h.media.images))
	}
	// .pinkgreen needs no API key at all.
	if h.gets != 0 || len(h.postBodies) != 0 {
		t.Errorf("pinkgreen must not touch the network: gets=%d", h.gets)
	}
}

func TestPinkGreenRejectsNonJPEGOutput(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.m.applyFilter = func(context.Context, []byte, string) ([]byte, error) {
		return []byte("not-a-jpeg"), nil
	}
	cc := h.cc("pinkgreen", ingest.MediaImage, "")
	err := h.m.pinkGreenCmd()(context.Background(), cc)
	requireNotUsage(t, err)
	if !cc.MediaFailed() || len(h.media.images) != 0 {
		t.Fatalf("failed=%v images=%d", cc.MediaFailed(), len(h.media.images))
	}
}

func TestPinkGreenFilterFailureIsWrapped(t *testing.T) {
	h := newMediaToolsHarness(t)
	boom := errors.New("ffmpeg exited 1")
	h.m.applyFilter = func(context.Context, []byte, string) ([]byte, error) { return nil, boom }
	cc := h.cc("pinkgreen", ingest.MediaImage, "")
	err := h.m.pinkGreenCmd()(context.Background(), cc)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is the ffmpeg cause", err)
	}
}

// ── typed-trigger cost parity (v1 featureCosts.js:191-197) ─────────────────

// Source trigger prices remain, except the approved HD/remini alias correction.
func TestMediaToolsTypedTriggerCosts(t *testing.T) {
	// (typed trigger, v1 effective cost). Table membership is the source truth;
	// anything not listed is the documented fallback of 1.
	cases := map[string]int64{
		"remini": 8, "hd": 8,
		"enhance": 8, "upscale": 8,
		"vhd": 20, "videoenhance": 20, "videohd": 20, "enhancevideo": 20,
		"vidhd": 20, "hdvid": 20, "hdvideo": 20, "videoenhancer": 20,
		"upscalevideo": 20, "videoupscale": 20, "jernihkanvideo": 20, "jernihinvideo": 20,
		"removebg": 8, "rbg": 1, "rmbg": 1,
		"objectdetection": 5,
		"img2prompt":      1, "tomprompt": 1, "imgtoprompt": 1, "imagetoprompt": 1, "image2prompt": 1,
		"whatmusic": 5, "musixsearch": 1, "searchmusic": 1, "searchsong": 1, "musicrecognition": 1,
		"transcribe": 5, "audio2text": 5, "audio2txt": 5,
		"iqc": 1, "iqc-wa": 1, "ngl": 1, "fake-ngl": 1,
		"brat": 1, "brathd": 2, "bart": 1, "bratgenerator": 1,
		"bratv": 1, "bratvid": 1, "bratvidhd": 1, "bartvideo": 1,
		"bratvideogenerator": 1, "bratvideo": 1, "bartv": 1, "bartvideogenerator": 1,
		"pinkgreen": 1,
	}
	for trigger, want := range cases {
		if got := credits.CommandCost(trigger).Cost; int64(got) != want {
			t.Errorf("CommandCost(%q) = %d, want %d (v1 typed-trigger rule)", trigger, got, want)
		}
	}
}

// HD and remini must record the same approved price on a successful image send.
func TestMediaToolsHDAliasUsesReminiPrice(t *testing.T) {
	run := func(t *testing.T, trigger string) int64 {
		t.Helper()
		dir := t.TempDir()
		db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "cost.sqlite")})
		if err != nil {
			t.Fatalf("store: %v", err)
		}
		t.Cleanup(func() { _ = db.Close() })
		cfgPath := filepath.Join(dir, "config.json")
		if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{BotName: "Cost"}); err != nil {
			t.Fatalf("config: %v", err)
		}
		loaded, _, err := config.LoadFileWithRecovery(cfgPath)
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		media := &fakeMedia{}
		deps := &Deps{
			Credits: credits.NewService(db), DB: db,
			Config: config.NewManager(cfgPath, loaded),
			Media:  media,
			// A successful provider round-trip so the lease COMMITS (a usage
			// refund would leave the reserved cost unobservable).
			DownloadMedia: fakeDownloader,
			Env: &config.Env{
				XTermAPIKey: "k", XTermAPIURL: "http://93.184.216.34",
			},
			ProviderLookup: func(context.Context, string) ([]net.IP, error) {
				return []net.IP{net.ParseIP("93.184.216.34")}, nil
			},
			RhinAPI: newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/tools/tourl":
					return rhinAPIJSONResponse(r, http.StatusOK,
						`{"data":{"url":"https://cdn.termai.cc/f/u.png","filename":"u.png","size":4},"meta":{"request_id":"req-upload","provider":"catbox"}}`), nil
				case r.Method == http.MethodGet && r.URL.Path == "/v1/ai/image-edit":
					resp := rhinAPIBinaryResponse(r, http.StatusOK, "image/png", toolPNG())
					resp.Header.Set("X-Rhin-Processing-Time", "1s")
					return resp, nil
				}
				return rhinAPIJSONResponse(r, http.StatusNotFound, `{"error":{"code":"not_found","message":"unexpected"}}`), nil
			})),
		}
		m := newMediaToolsRegistry(deps)
		reg := dispatch.NewRegistry()
		if err := registerMediaToolsSpecs(reg, m); err != nil {
			t.Fatalf("register: %v", err)
		}
		router := reg.Freeze()
		if _, err := db.GetOrCreateProfile(context.Background(), userJID, "Cost"); err != nil {
			t.Fatal(err)
		}
		if err := db.AddCredits(context.Background(), userJID, 100); err != nil {
			t.Fatal(err)
		}
		d := &dispatch.Dispatcher{
			Router: router, Credits: deps.Credits, DB: db,
			Deduper:       ingest.NewDeduper(0, 0, 0),
			Reply:         &countingMessenger{},
			Owner:         func(string, string) bool { return false },
			AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
		}
		env := ingest.Envelope{
			MessageID: "cost-" + trigger, ChatJID: userJID, SenderJID: userJID,
			Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".",
			Command: trigger, Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"},
		}
		if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
			t.Fatalf(".%s dispatch = %v, want OK", trigger, got)
		}
		var cost int64
		if err := db.QueryRow(`SELECT cost FROM credit_transactions`).Scan(&cost); err != nil {
			t.Fatalf(".%s ledger cost: %v", trigger, err)
		}
		return cost
	}

	if got := run(t, "remini"); got != 8 {
		t.Errorf(".remini ledger cost = %d, want 8", got)
	}
	if got := run(t, "hd"); got != 8 {
		t.Errorf(".hd ledger cost = %d, want 8 (same enhancement as remini)", got)
	}
}

// ── provider-body parsers ──────────────────────────────────────────────────

func TestParseReminiEnvelope(t *testing.T) {
	u, rt, err := parseRemini([]byte(`{"data":{"url":"https://x/y.png","run_Time":"2.5s"}}`))
	if err != nil || u != "https://x/y.png" || rt != "2.5s" {
		t.Fatalf("parseRemini = (%q,%q,%v)", u, rt, err)
	}
}

// ── outcome consistency through the REAL dispatcher ────────────────────────

// TestMediaToolsNoWorkFullRefundThroughDispatcher proves the UsageError contract
// on the ledger: one hint, full refund, zero provider work.
func TestMediaToolsNoWorkFullRefundThroughDispatcher(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "mt.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfgPath := filepath.Join(dir, "config.json")
	if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{BotName: "MT"}); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	deps := &Deps{
		Credits:       credits.NewService(db),
		DB:            db,
		Config:        config.NewManager(cfgPath, loaded),
		Media:         &fakeMedia{},
		DownloadMedia: fakeDownloader,
	}
	reg := dispatch.NewRegistry()
	if err := RegisterMediaToolsCommands(reg, deps); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	deps.Router = router
	msgr := &countingMessenger{}
	d := &dispatch.Dispatcher{
		Router: router, Credits: deps.Credits, DB: db,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         msgr,
		Owner:         func(string, string) bool { return false },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	if _, err := db.GetOrCreateProfile(context.Background(), userJID, "U"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(context.Background(), userJID, 100); err != nil {
		t.Fatal(err)
	}
	before, err := db.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatal(err)
	}

	env := ingest.Envelope{
		MessageID: "mt-nowork", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: "remini", Media: ingest.MediaInfo{Kind: ingest.MediaNone},
	}
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK (usage is a served outcome)", got)
	}
	after, err := db.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatal(err)
	}
	if after.Credits != before.Credits {
		t.Fatalf("credits %d -> %d, want a full refund", before.Credits, after.Credits)
	}
	if msgr.replies.Load() != 1 {
		t.Fatalf("replies = %d, want exactly 1 usage hint", msgr.replies.Load())
	}
	if after.CommandCount != 0 {
		t.Fatalf("command counter = %d, want 0 (usage must not count)", after.CommandCount)
	}
}

func TestSplitIQCArgsTooLongKeepsSpace(t *testing.T) {
	_, _, err := splitIQCArgs(strings.Repeat("a", maxMediaToolText+1), "iqc")
	ue := requireUsage(t, err)
	if !strings.Contains(ue.Message, "maks 512 karakter") || strings.Contains(ue.Message, "maks512") {
		t.Fatalf("too-long copy = %q, want spaced limit", ue.Message)
	}
}

// TestMediaToolsRedactKeyDelegates proves the method keeps the existing raw and
// URL-escaped redaction after moving the body into the shared free function.
func TestMediaToolsRedactKeyDelegates(t *testing.T) {
	m := &mediaToolsRegistry{u: &utilRegistry{deps: &Deps{Env: &config.Env{XTermAPIKey: "k&y"}}}}
	got := m.redactKey("raw k&y esc k%26y")
	if strings.Contains(got, "k&y") || strings.Contains(got, "k%26y") {
		t.Fatalf("redactKey leaked the key: %q", got)
	}
	if strings.Count(got, "[redacted]") != 2 {
		t.Fatalf("redactKey = %q, want raw and escaped both redacted", got)
	}
}
