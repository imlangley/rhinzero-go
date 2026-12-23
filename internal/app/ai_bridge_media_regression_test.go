// ai_bridge_media_regression_test.go — app-level inbound proof for the
// AI-invokable media/utility actions that previously had only descriptor
// (catalog) or command-handler coverage: removebg, objectdetection, img2prompt,
// remini, videoenhance, animesearch, tourl, ssweb (+ the two audio actions,
// whose inbound gate is pinned below).
//
// Every case drives a model-emitted tool call through the real engine → actions
// catalog → internal/app/ai_command_bridge.go → real dispatch → real command
// handler; the credit ledger is real.
//
// The provider side is faked at the LOWEST seams: Deps.ProviderHTTPClient is an
// http.Client whose transport opens no socket, and Deps.ProviderLookup answers
// the fixed provider hosts (c.termai.cc, image.thum.io) with a public address.
// The real seams still run: URL publicness (through the injected lookup), the
// redirect policy, body caps, MIME sniffing, key redaction, and the private-IP
// block list, which sees every address the lookup returns.
package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// bridgeMediaToolApp wires the media-tool family offline. The XTerm key is
// present (v1 ships a public default key, so the legacy provider gate always
// passes), and the base URL is a private literal so a keyed POST is refused by
// the SSRF pre-check before any dial. The RhinAPI gateway stays unconfigured
// (RHINAPI_BASE_URL empty): migrated tools refuse with the feature hint before
// download; the legacy uploader refuses with its own upload hint, still before
// any HTTP.
func bridgeMediaToolApp(t *testing.T) (*App, *captureReply, *bridgeMedia) {
	t.Helper()
	a, replies, media := bridgeApp(t)
	a.Env.XTermAPIKey = "test-xterm-key"
	a.Env.XTermAPIURL = "http://127.0.0.1:9"
	a.Env.RhinAPIBaseURL = ""
	a.Env.RhinAPIAPIKey = ""
	if a.pending.cmdDeps != nil {
		a.pending.cmdDeps.RhinAPI = nil
	}
	return a, replies, media
}

// bridgeMediaDownload records every envelope the DownloadMedia seam was asked
// for, so a test can prove the child handler took the trusted attached/quoted
// media instead of anything the model wrote in its arguments.
type bridgeMediaDownload struct {
	envelopes []ingest.Envelope
}

func (d *bridgeMediaDownload) fn(data []byte, mime string) func(context.Context, ingest.Envelope) ([]byte, string, error) {
	return func(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
		d.envelopes = append(d.envelopes, env)
		return data, mime, nil
	}
}

// assertQuotedMedia fails unless every download came from the quoted leaf of
// the admitted frame (never from a model-supplied path or URL).
func (d *bridgeMediaDownload) assertQuotedMedia(t *testing.T, kind ingest.MediaKind) {
	t.Helper()
	if len(d.envelopes) == 0 {
		t.Fatal("child handler never asked for the attached/quoted media")
	}
	for _, env := range d.envelopes {
		if env.Quoted == nil || env.Quoted.Media.Kind != kind {
			t.Fatalf("download envelope quoted media = %+v, want kind %v", env.Quoted, kind)
		}
		if env.ChatJID != passiveChat {
			t.Fatalf("download chat = %q, want %q", env.ChatJID, passiveChat)
		}
	}
}

// bridgeTinyMP4 is a minimal ISO-BMFF header the .vhd input validator accepts.
func bridgeTinyMP4() []byte {
	b := []byte("\x00\x00\x00\x18ftypmp42")
	return append(b, make([]byte, 64)...)
}

func bridgeTextEvent(id, text string) *waE2E.Message {
	return &waE2E.Message{Conversation: proto.String(text)}
}

// TestAIBridgeMediaToolsInboundNoWork proves the media tools are reachable from
// a model action, that the child lease carries the exact child command + price,
// and that an unconfigured backend is one honest hint with a full refund on BOTH
// leases (never a silent charge, never a failure bubble). Migrated routes
// (removebg/objectdetection/img2prompt/remini) refuse before download; the
// uploader refuses with its own hint. Every download the frame made came from
// the quoted leaf, never from the model's arguments.
func TestAIBridgeMediaToolsInboundNoWork(t *testing.T) {
	for _, tc := range []struct {
		action        string
		child         string
		cost          int64
		aiCost        int64
		message       string
		wantHint      string
		wantDownloads int
	}{
		{"action_removebg", "removebg", 8, 5, "hapus background gambar ini", "fitur ini belum aktif", 1},
		{"action_objectdetection", "objectdetection", 5, 5, "deteksi objek di gambar ini", "fitur ini belum aktif", 1},
		{"action_img2prompt", "img2prompt", 1, 5, "bikin prompt dari gambar ini", "fitur ini belum aktif", 1},
		{"action_remini", "remini", 8, 5, "naikin kualitas gambar ini", "fitur ini belum aktif", 1},
		// .tourl refuses at the unconfigured RhinAPI gateway before its own download.
		{"action_tourl", "tourl", 2, 5, "jadiin link gambar ini", "fitur upload ini belum aktif", 1},
	} {
		t.Run(tc.child, func(t *testing.T) {
			a, replies, media := bridgeMediaToolApp(t)
			dl := &bridgeMediaDownload{}
			a.pending.cmdDeps.DownloadMedia = dl.fn(bridgePNG(t), "image/png")
			p := bridgeWireAction(t, a, bridgeActionCall(t, tc.action, `{}`))
			bridgeDispatch(t, a, passiveEvent("media-"+tc.child, passiveChat, passiveUser,
				passiveQuoted(tc.message, passiveImage(""))))

			if len(p.reqs) != 1 || !offeredTool(p.reqs[0], tc.action) {
				t.Fatalf("%s not offered to the model", tc.action)
			}
			rows := bridgeLedger(t, a)
			if len(rows) != 2 {
				t.Fatalf("ledger = %+v, want the AI lease and the child lease", rows)
			}
			if rows[0].Command != "rhin" || rows[0].Cost != tc.aiCost || rows[0].Status != "refunded" || rows[0].Refunded != tc.aiCost {
				t.Fatalf("AI lease = %+v, want refunded %d", rows[0], tc.aiCost)
			}
			if rows[1].Command != tc.child || rows[1].Cost != tc.cost || rows[1].Status != "refunded" || rows[1].Refunded != tc.cost {
				t.Fatalf("child lease = %+v, want %s refunded %d", rows[1], tc.child, tc.cost)
			}
			if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], tc.wantHint) {
				t.Fatalf("replies = %q, want one %q hint", replies.texts, tc.wantHint)
			}
			if passiveCommandCount(t, a, passiveUser) != 0 {
				t.Fatal("no-work media action counted a command")
			}
			if media.count(func(m *bridgeMedia) int { return m.images + m.videos + m.stickers }) != 0 {
				t.Fatal("no-work media action sent media")
			}
			// Offline AI vision prepares the actual quoted image before PEL
			// chooses/actions; that one download is existing user input, not
			// child-work duplication or a model-supplied path.
			if len(dl.envelopes) != tc.wantDownloads {
				t.Fatalf("downloads = %d, want %d", len(dl.envelopes), tc.wantDownloads)
			}
			if tc.wantDownloads > 0 {
				dl.assertQuotedMedia(t, ingest.MediaImage)
			}
		})
	}
}

// TestAIBridgeMediaToolsIgnoreModelSuppliedPath proves the action's free-text
// `args` cannot steer a media tool: the manifest declares fixedArgs(""), so a
// model-supplied URL/path changes nothing about the handler's media source or
// its outcome.
func TestAIBridgeMediaToolsIgnoreModelSuppliedPath(t *testing.T) {
	run := func(t *testing.T, args string) (string, passiveLedgerRow, int) {
		t.Helper()
		a, replies, _ := bridgeMediaToolApp(t)
		dl := &bridgeMediaDownload{}
		a.pending.cmdDeps.DownloadMedia = dl.fn(bridgePNG(t), "image/png")
		bridgeWireAction(t, a, bridgeActionCall(t, "action_removebg", args))
		bridgeDispatch(t, a, passiveEvent("media-args", passiveChat, passiveUser,
			passiveQuoted("hapus background", passiveImage(""))))
		if len(dl.envelopes) != 1 {
			t.Fatalf("pre-AI quoted image download = %d, want exactly 1 trusted input", len(dl.envelopes))
		}
		dl.assertQuotedMedia(t, ingest.MediaImage)
		rows := bridgeLedger(t, a)
		if len(rows) != 2 {
			t.Fatalf("ledger = %+v", rows)
		}
		if len(replies.texts) != 1 {
			t.Fatalf("replies = %q", replies.texts)
		}
		return replies.texts[0], rows[1], len(dl.envelopes)
	}

	plainHint, plainRow, plainCalls := run(t, `{}`)
	smuggledHint, smuggledRow, smuggledCalls := run(t, `{"args":"https://evil.example/payload.png"}`)

	if smuggledHint != plainHint || smuggledRow != plainRow || smuggledCalls != plainCalls {
		t.Fatalf("model args changed the outcome: hint %q vs %q, ledger %+v vs %+v, downloads %d vs %d",
			plainHint, smuggledHint, plainRow, smuggledRow, plainCalls, smuggledCalls)
	}
	if strings.Contains(smuggledHint, "evil.example") {
		t.Fatalf("model-supplied URL leaked into the reply: %q", smuggledHint)
	}
}

// TestAIBridgeVideoEnhanceUsesQuotedVideo proves action_videoenhance reaches the
// .vhd handler with the quoted video (not a model path), takes the 20-credit
// child lease, and refunds it fully when the RhinAPI provider fails.
func TestAIBridgeVideoEnhanceUsesQuotedVideo(t *testing.T) {
	a, replies, sent, fake := bridgeProviderApp(t)
	dl := &bridgeMediaDownload{}
	a.pending.cmdDeps.DownloadMedia = dl.fn(bridgeTinyMP4(), "video/mp4")
	fake.serve = func(req *http.Request, _ []byte) *http.Response {
		return bridgeHTTPResponse(req, http.StatusServiceUnavailable, "application/json",
			[]byte(`{"error":{"code":"upstream_unavailable","message":"SECRET","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-vhd-fail"}}`))
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_videoenhance", `{}`))
	// The child fails on the provider error, so the frame is a failure.
	if got := a.HandleInboundMessage(context.Background(), passiveEvent("media-vhd", passiveChat, passiveUser,
		passiveQuoted("enhance video ini", passiveVideo("")))); got == dispatch.ResultOK {
		t.Fatalf("failed video provider reported OK")
	}

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_videoenhance") {
		t.Fatal("action_videoenhance not offered")
	}
	dl.assertQuotedMedia(t, ingest.MediaVideo)
	rows := bridgeLedger(t, a)
	if len(rows) != 2 || rows[1].Command != "vhd" || rows[1].Cost != 20 ||
		rows[1].Status != "refunded" || rows[1].Refunded != 20 {
		t.Fatalf("ledger = %+v, want a fully refunded vhd lease of 20", rows)
	}
	if rows[0].Status != "refunded" || rows[0].Refunded != rows[0].Cost {
		t.Fatalf("AI lease = %+v, want a full refund", rows[0])
	}
	if len(sent.videoBytes()) != 0 {
		t.Fatal("failed provider still produced a video")
	}
	if len(replies.texts) != 1 {
		t.Fatalf("replies = %q, want one truthful failure line (child bubble suppressed)", replies.texts)
	}
	for _, text := range replies.texts {
		if text == "" || strings.Contains(text, "kredit") {
			t.Fatalf("reply %q does not state the real refund", text)
		}
		if strings.Contains(text, "test-xterm-key") || strings.Contains(text, "SECRET") {
			t.Fatalf("provider secret leaked into a reply: %q", text)
		}
	}
	if passiveCommandCount(t, a, passiveUser) != 0 {
		t.Fatal("failed media action counted a command")
	}
}

// TestAIBridgeAnimeSearchInbound is the full green path: the quoted image bytes
// (and nothing the model wrote) reach the canonical RhinAPI anime.identify
// endpoint, the framed caption is the deliverable, and both leases commit.
func TestAIBridgeAnimeSearchInbound(t *testing.T) {
	a, replies, _ := bridgeMediaToolApp(t)
	quoted := bridgePNG(t)
	dl := &bridgeMediaDownload{}
	a.pending.cmdDeps.DownloadMedia = dl.fn(quoted, "image/png")
	var identifyBody []byte
	identifyPosts := 0
	var fetchURLs []string
	a.pending.search.RhinAPI = newAppRhinAPITestClient(t, func(w http.ResponseWriter, r *http.Request) {
		identifyPosts++
		if r.Method != http.MethodPost || r.URL.Path != "/v1/anime/identify" {
			t.Errorf("identify request = %s %s, want POST /v1/anime/identify", r.Method, r.URL.Path)
		}
		if r.URL.Query().Has("key") || strings.Contains(r.URL.RawQuery, "synthetic-rhinapi-key") ||
			r.Header.Get("Authorization") != "Bearer synthetic-rhinapi-key" {
			t.Errorf("identify auth wrong: auth=%q query=%q", r.Header.Get("Authorization"), r.URL.RawQuery)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("identify body read: %v", err)
		}
		identifyBody = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"items":[{"id":"21","title":"x.mkv","poster":"http://93.184.216.34/prov/preview.png","url":"https://trace.moe/v","fields":{"filename":"x.mkv","episode":3,"similarity":0.94,"anilist":21}}]},"meta":{"request_id":"req-anime","provider":"termai"}}`))
	})
	// Fetch is preview-only now: the identify probe is the RhinAPI POST above.
	// A failing preview keeps the handler on its caption-text fallback.
	a.pending.search.Fetch = func(_ context.Context, req search.Request) ([]byte, error) {
		fetchURLs = append(fetchURLs, req.URL)
		return nil, errors.New("preview unavailable")
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_animesearch", `{}`))
	event := passiveEvent("media-anime", passiveChat, passiveUser,
		passiveQuoted("anime apa ini", passiveImage("")))
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_animesearch") {
		t.Fatal("action_animesearch not offered")
	}
	if !bytes.Equal(identifyBody, quoted) {
		t.Fatalf("anime identify probe = %d bytes, want the %d quoted image bytes", len(identifyBody), len(quoted))
	}
	for _, u := range fetchURLs {
		if !strings.Contains(u, "prov/preview.png") {
			t.Fatalf("search.Fetch used for non-preview URL %q", u)
		}
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "Hasil Pencarian Anime") ||
		!strings.Contains(replies.texts[0], "*Episode*: 3") {
		t.Fatalf("replies = %q, want the framed anime caption", replies.texts)
	}
	rows := bridgeLedger(t, a)
	if len(rows) != 2 || rows[0].Status != "committed" || rows[1].Command != "animesearch" ||
		rows[1].Cost != 2 || rows[1].Status != "committed" {
		t.Fatalf("ledger = %+v, want both leases committed", rows)
	}
	if passiveCommandCount(t, a, passiveUser) != 2 {
		t.Fatalf("command count = %d, want the AI turn and the child command", passiveCommandCount(t, a, passiveUser))
	}
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if identifyPosts != 1 {
		t.Fatalf("redelivery replayed anime identify: %d POSTs", identifyPosts)
	}
}

// TestAIBridgeAnimeSearchIgnoresModelURL proves the same action with a
// model-supplied path still probes anime.identify with the quoted image.
func TestAIBridgeAnimeSearchIgnoresModelURL(t *testing.T) {
	a, _, _ := bridgeMediaToolApp(t)
	quoted := bridgePNG(t)
	a.pending.cmdDeps.DownloadMedia = (&bridgeMediaDownload{}).fn(quoted, "image/png")
	var identifyBody []byte
	identifyPosts := 0
	var fetchURLs []string
	a.pending.search.RhinAPI = newAppRhinAPITestClient(t, func(w http.ResponseWriter, r *http.Request) {
		identifyPosts++
		if r.Method != http.MethodPost || r.URL.Path != "/v1/anime/identify" {
			t.Errorf("identify request = %s %s, want POST /v1/anime/identify", r.Method, r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("identify body read: %v", err)
		}
		identifyBody = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"items":[{"id":"21","title":"x.mkv","poster":"http://93.184.216.34/prov/preview.png","url":"https://trace.moe/v","fields":{"filename":"x.mkv","episode":3,"similarity":0.9,"anilist":21}}]},"meta":{"request_id":"req-anime","provider":"termai"}}`))
	})
	// Fetch is preview-only now: the identify probe is the RhinAPI POST above.
	a.pending.search.Fetch = func(_ context.Context, req search.Request) ([]byte, error) {
		fetchURLs = append(fetchURLs, req.URL)
		return nil, errors.New("preview unavailable")
	}
	bridgeWireAction(t, a, bridgeActionCall(t, "action_animesearch", `{"args":"https://evil.example/x.png"}`))
	bridgeDispatch(t, a, passiveEvent("media-anime-url", passiveChat, passiveUser,
		passiveQuoted("anime apa ini", passiveImage(""))))
	if !bytes.Equal(identifyBody, quoted) {
		t.Fatalf("anime identify probe = %d bytes, want the quoted image", len(identifyBody))
	}
	if identifyPosts != 1 {
		t.Fatalf("anime identify POSTs = %d, want one", identifyPosts)
	}
	for _, u := range fetchURLs {
		if !strings.Contains(u, "prov/preview.png") {
			t.Fatalf("search.Fetch used for non-preview URL %q", u)
		}
	}
}

// TestAIBridgeSSWebURLMustComeFromMessage proves the .ssweb action only accepts
// the URL the user actually sent: a model-invented URL is refused before the
// child command runs, and the trusted one reaches the real handler.
func TestAIBridgeSSWebURLMustComeFromMessage(t *testing.T) {
	t.Run("trusted url reaches the handler", func(t *testing.T) {
		a, replies, _ := bridgeApp(t)
		// No media adapter: the handler refuses before it fetches thum.io, so
		// this stays offline while still proving the trusted URL was accepted.
		a.pending.cmdDeps.Media = nil
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_ssweb", `{"args":"https://example.com"}`))
		bridgeDispatch(t, a, passiveEvent("media-ssweb", passiveChat, passiveUser,
			bridgeTextEvent("media-ssweb", "screenshot https://example.com dong")))

		if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_ssweb") {
			t.Fatal("action_ssweb not offered")
		}
		if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "koneksi WhatsApp") {
			t.Fatalf("replies = %q, want the ssweb media-connection hint", replies.texts)
		}
		rows := bridgeLedger(t, a)
		if len(rows) != 2 || rows[1].Command != "ssweb" || rows[1].Cost != 5 ||
			rows[1].Status != "refunded" || rows[0].Status != "refunded" {
			t.Fatalf("ledger = %+v, want both leases refunded", rows)
		}
		if passiveCommandCount(t, a, passiveUser) != 0 {
			t.Fatal("no-work screenshot counted a command")
		}
	})

	t.Run("model url is refused", func(t *testing.T) {
		a, replies, _ := bridgeApp(t)
		a.pending.cmdDeps.Media = nil
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_ssweb", `{"args":"https://evil.example/x"}`))
		bridgeDispatch(t, a, passiveEvent("media-ssweb-bad", passiveChat, passiveUser,
			bridgeTextEvent("media-ssweb-bad", "screenshot https://example.com dong")))

		if len(p.reqs) != 1 {
			t.Fatalf("provider turns = %d", len(p.reqs))
		}
		if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "pesan atau kutipan") {
			t.Fatalf("replies = %q, want the trusted-source refusal", replies.texts)
		}
		rows := bridgeLedger(t, a)
		if len(rows) != 1 || rows[0].Status != "refunded" || rows[0].Refunded != rows[0].Cost {
			t.Fatalf("ledger = %+v, want only the refunded AI lease (no child command ran)", rows)
		}
	})
}

// TestAIBridgeAudioActionsNeedLiveTranscription pins the no-provider boundary
// in front of action_transcribe/action_whatmusic: a quoted voice note is
// transcribed by the runtime BEFORE the AI turn, so with no reachable provider
// the frame is one honest failure line with a full refund and no AI turn. The
// happy path (injected provider transport) is proven below.
func TestAIBridgeAudioActionsNeedLiveTranscription(t *testing.T) {
	for _, action := range []string{"action_transcribe", "action_whatmusic"} {
		t.Run(action, func(t *testing.T) {
			a, replies, _, fake := bridgeProviderApp(t)
			a.pending.cmdDeps.DownloadMedia = (&bridgeMediaDownload{}).fn([]byte("ID3voice-note"), "audio/mpeg")
			fake.serve = func(req *http.Request, _ []byte) *http.Response {
				return bridgeHTTPResponse(req, http.StatusServiceUnavailable, "application/json",
					[]byte(`{"error":{"code":"upstream_unavailable","message":"SECRET","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-audio-fail"}}`))
			}
			p := bridgeWireAction(t, a, bridgeActionCall(t, action, `{}`))
			// The quoted voice note must be transcribed before the AI turn; with
			// a failing provider that is a real failure, not a silent skip.
			if got := a.HandleInboundMessage(context.Background(), passiveEvent("media-"+action, passiveChat, passiveUser,
				passiveQuoted("apa lagu ini", passiveAudio()))); got == dispatch.ResultOK {
				t.Fatalf("untranscribable audio reported OK")
			}
			if len(fake.posts("/v1/ai/audio")) != 1 {
				t.Fatalf("pre-AI transcription POSTs = %d, want one RhinAPI audio call", len(fake.posts("/v1/ai/audio")))
			}
			if len(p.reqs) != 0 {
				t.Fatalf("AI turn ran without a transcript: %d provider calls", len(p.reqs))
			}
			if len(replies.texts) != 1 || replies.texts[0] == "" || strings.Contains(replies.texts[0], "kredit") {
				t.Fatalf("replies = %q, want one honest transcription-failure line", replies.texts)
			}
			rows := bridgeLedger(t, a)
			if len(rows) != 1 || rows[0].Status != "refunded" || rows[0].Refunded != rows[0].Cost {
				t.Fatalf("ledger = %+v, want only the refunded AI lease", rows)
			}
			if passiveCommandCount(t, a, passiveUser) != 0 {
				t.Fatal("untranscribable audio counted a command")
			}
		})
	}
}

// ── happy paths through an injected provider transport ─────────────────────

// bridgeProviderHTTP is the lowest HTTP seam for the media-tool family: it
// answers the provider requests the real handlers make and records every one.
// The real seams still validate URL publicness, apply the redirect policy, cap
// the body, sniff the MIME and redact the key; only the socket is replaced.
type bridgeProviderHTTP struct {
	mu     sync.Mutex
	reqs   []string
	bodies [][]byte
	serve  func(*http.Request, []byte) *http.Response
}

func (f *bridgeProviderHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, req.Method+" "+req.URL.Path)
	f.bodies = append(f.bodies, body)
	serve := f.serve
	f.mu.Unlock()
	if serve == nil {
		return bridgeHTTPResponse(req, http.StatusNotFound, "text/plain", nil), nil
	}
	return serve(req, body), nil
}

func (f *bridgeProviderHTTP) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func (f *bridgeProviderHTTP) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

// posts returns the bodies of every POST whose path ends with suffix.
func (f *bridgeProviderHTTP) posts(suffix string) [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][]byte
	for i, r := range f.reqs {
		if strings.HasPrefix(r, http.MethodPost+" ") && strings.HasSuffix(r, suffix) {
			out = append(out, f.bodies[i])
		}
	}
	return out
}

func bridgeHTTPResponse(req *http.Request, status int, contentType string, body []byte) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Status:        http.StatusText(status),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": []string{contentType}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

// bridgeSentMedia records the exact bytes and captions a handler sends.
type bridgeSentMedia struct {
	mu       sync.Mutex
	images   [][]byte
	videos   [][]byte
	audios   [][]byte
	stickers [][]byte
	captions []string
	reqIDs   []string
}

func (m *bridgeSentMedia) record(ctx context.Context, dst *[][]byte, quotedID, caption string, data []byte) {
	dispatch.RecordEffect(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	*dst = append(*dst, append([]byte(nil), data...))
	m.reqIDs = append(m.reqIDs, quotedID)
	if caption != "" {
		m.captions = append(m.captions, caption)
	}
}

func (m *bridgeSentMedia) SendSticker(ctx context.Context, _, quotedID string, webp []byte) error {
	m.record(ctx, &m.stickers, quotedID, "", webp)
	return nil
}

func (m *bridgeSentMedia) SendImage(ctx context.Context, _, quotedID, caption string, img []byte) error {
	m.record(ctx, &m.images, quotedID, caption, img)
	return nil
}

func (m *bridgeSentMedia) SendVideo(ctx context.Context, _, quotedID, caption string, video []byte) error {
	m.record(ctx, &m.videos, quotedID, caption, video)
	return nil
}

func (m *bridgeSentMedia) SendAudio(ctx context.Context, _, quotedID string, audio []byte, _ bool) error {
	m.record(ctx, &m.audios, quotedID, "", audio)
	return nil
}

func (m *bridgeSentMedia) videoBytes() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]byte(nil), m.videos...)
}

func (m *bridgeSentMedia) imageBytes() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]byte(nil), m.images...)
}

func (m *bridgeSentMedia) captionsCopy() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.captions...)
}

func (m *bridgeSentMedia) requestIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.reqIDs...)
}

// bridgePublicLookup answers the fixed provider hosts with a public address and
// fails closed for every other host. It only changes resolution: the guards
// still run every returned address through BlockedIP.
func bridgePublicLookup() tools.LookupFunc {
	return func(_ context.Context, host string) ([]net.IP, error) {
		switch strings.ToLower(host) {
		case "c.termai.cc", "image.thum.io":
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}
		return nil, errors.New("bridge fixture: unexpected provider host " + host)
	}
}

// mediaProviderRoutes wires the fake transport to serve the RhinAPI routes the
// migrated media tools use. Image staging is RhinAPI tools.tourl; remini returns
// binary with the X-Rhin-Processing-Time header, and objectdetection returns
// canonical ai.detect data plus an annotated image URL downloaded through the
// guarded GET.
func (f *bridgeProviderHTTP) mediaProviderRoutes(png []byte) {
	f.serve = func(req *http.Request, _ []byte) *http.Response {
		path := req.URL.Path
		switch {
		case req.Method == http.MethodPost && path == "/v1/tools/tourl":
			return bridgeHTTPResponse(req, http.StatusOK, "application/json",
				[]byte(`{"data":{"url":"https://93.184.216.34/up/file.png","filename":"file.png","size":4},"meta":{"request_id":"req-tourl","provider":"catbox","attempts":1,"cached":false,"latency_ms":1}}`))
		case req.Method == http.MethodGet && path == "/v1/ai/image-edit":
			resp := bridgeHTTPResponse(req, http.StatusOK, "image/png", png)
			if req.URL.Query().Get("style") == "remini" {
				resp.Header.Set("X-Rhin-Processing-Time", "1.2s")
			}
			return resp
		case req.Method == http.MethodGet && path == "/v1/ai/image-text":
			return bridgeHTTPResponse(req, http.StatusOK, "application/json",
				[]byte(`{"data":{"text":"a small red square","mode":"prompt"},"meta":{"request_id":"req-imgtext","provider":"termai","attempts":1,"cached":false,"latency_ms":1}}`))
		case req.Method == http.MethodGet && path == "/v1/ai/detect":
			return bridgeHTTPResponse(req, http.StatusOK, "application/json",
				[]byte(`{"data":{"mode":"object","status":"ok","image_url":"http://93.184.216.34/prov/obj.png",`+
					`"items":[{"label":"cat","score":0.91,"bounds":{"x":1,"y":2,"width":3,"height":4}}]},`+
					`"meta":{"request_id":"req-detect","provider":"termai","attempts":1,"cached":false,"latency_ms":1}}`))
		case strings.Contains(path, "/get/"):
			return bridgeHTTPResponse(req, http.StatusOK, "image/png", png)
		case strings.HasPrefix(path, "/prov/"), strings.HasPrefix(path, "/up/"):
			return bridgeHTTPResponse(req, http.StatusOK, "image/png", png)
		}
		return bridgeHTTPResponse(req, http.StatusNotFound, "text/plain", nil)
	}
}

// bridgeProviderApp builds a headless App whose provider calls run through the
// injected transport. Every provider URL is a public LITERAL IP so the real
// guards resolve no DNS; the fake transport is the only provider "socket".
// The shared RhinAPI client is built from the test env pair and the same
// ProviderHTTPClient transport, so migrated media tools go through the real
// client.
func bridgeProviderApp(t *testing.T) (*App, *captureReply, *bridgeSentMedia, *bridgeProviderHTTP) {
	t.Helper()
	a, replies := e2eApp(t)
	sent := &bridgeSentMedia{}
	a.pending.cmdDeps.Media = sent
	a.Env.XTermAPIKey = "test-xterm-key"
	a.Env.XTermAPIURL = "http://93.184.216.34"
	fake := &bridgeProviderHTTP{}
	a.pending.cmdDeps.ProviderHTTPClient = &http.Client{Transport: fake}
	a.pending.cmdDeps.ProviderLookup = bridgePublicLookup()
	a.Env.RhinAPIBaseURL = "http://rhinapi.test:8090"
	a.Env.RhinAPIAPIKey = "synthetic-rhinapi-key"
	rhinClient, err := rhinapi.New(a.Env.RhinAPIBaseURL, a.Env.RhinAPIAPIKey, a.pending.cmdDeps.ProviderHTTPClient)
	if err != nil {
		t.Fatalf("rhinapi test client: %v", err)
	}
	a.pending.cmdDeps.RhinAPI = rhinClient
	return a, replies, sent, fake
}

// TestAIBridgeVideoEnhanceSendsProviderResult is the .vhd happy path: the model
// action reaches the real handler, the quoted video bytes are POSTed to RhinAPI
// /v1/ai/video-enhance, the binary video comes back directly and is sent once,
// and both leases commit exactly once.
func TestAIBridgeVideoEnhanceSendsProviderResult(t *testing.T) {
	a, replies, sent, fake := bridgeProviderApp(t)
	quoted := bridgeTinyMP4()
	a.pending.cmdDeps.DownloadMedia = (&bridgeMediaDownload{}).fn(quoted, "video/mp4")
	enhanced := append(bridgeTinyMP4(), []byte("enhanced")...)
	fake.serve = func(req *http.Request, _ []byte) *http.Response {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/ai/video-enhance" {
			return bridgeHTTPResponse(req, http.StatusOK, "video/mp4", enhanced)
		}
		return bridgeHTTPResponse(req, http.StatusNotFound, "text/plain", nil)
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_videoenhance", `{}`))
	event := passiveEvent("vhd-ok", passiveChat, passiveUser, passiveQuoted("enhance video ini", passiveVideo("")))
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_videoenhance") {
		t.Fatal("action_videoenhance not offered")
	}
	if got := fake.recorded(); len(got) != 1 || got[0] != "POST /v1/ai/video-enhance" {
		t.Fatalf("provider requests = %q", got)
	}
	posts := fake.posts("/v1/ai/video-enhance")
	if len(posts) != 1 || !bytes.Equal(posts[0], quoted) {
		t.Fatalf("video-enhance upload = %d bytes, want the %d quoted bytes", len(posts), len(quoted))
	}
	videos := sent.videoBytes()
	if len(videos) != 1 || !bytes.Equal(videos[0], enhanced) {
		t.Fatalf("sent videos = %d, want the provider result once", len(videos))
	}
	if caps := sent.captionsCopy(); len(caps) != 1 || caps[0] != "nih, coba bandingin sama yang tadi 👀" {
		t.Fatalf("captions = %q", caps)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("success sent extra text: %q", replies.texts)
	}
	rows := bridgeLedger(t, a)
	if len(rows) != 2 || rows[0].Status != "committed" || rows[1].Command != "vhd" ||
		rows[1].Cost != 20 || rows[1].Status != "committed" || rows[1].Refunded != 0 {
		t.Fatalf("ledger = %+v, want both leases committed once", rows)
	}
	if passiveCommandCount(t, a, passiveUser) != 2 {
		t.Fatalf("command count = %d, want the AI turn and the child", passiveCommandCount(t, a, passiveUser))
	}

	// Redelivery must not replay the provider or charge again.
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if fake.count() != 1 || len(sent.videoBytes()) != 1 || len(bridgeLedger(t, a)) != 2 {
		t.Fatal("redelivery replayed provider work, resent media or charged again")
	}
}

// TestAIBridgeTranscribeReturnsRealTranscript is the .transcribe happy path: the
// quoted voice note is transcribed BEFORE the AI turn by the existing offline
// path, the model action then runs the real RhinAPI .transcribe handler, and the
// transcript is the reply. Both steps use the same canonical RhinAPI audio POST;
// the model's own `args` URL is never fetched.
func TestAIBridgeTranscribeReturnsRealTranscript(t *testing.T) {
	a, replies, _, fake := bridgeProviderApp(t)
	audio := []byte("ID3voice-note-bytes")
	a.pending.cmdDeps.DownloadMedia = (&bridgeMediaDownload{}).fn(audio, "audio/mpeg")
	fake.serve = func(req *http.Request, _ []byte) *http.Response {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/ai/audio" {
			return bridgeHTTPResponse(req, http.StatusOK, "application/json",
				[]byte(`{"data":{"mode":"transcribe","text":"halo dunia"},"meta":{"request_id":"req-audio","provider":"termai","attempts":1,"cached":false,"latency_ms":1}}`))
		}
		return bridgeHTTPResponse(req, http.StatusNotFound, "text/plain", nil)
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_transcribe", `{"args":"http://93.184.216.34/evil"}`))
	event := passiveEvent("tr-ok", passiveChat, passiveUser, passiveQuoted("transkrip audio ini", passiveAudio()))
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_transcribe") {
		t.Fatal("action_transcribe not offered")
	}
	if legacy := fake.posts("/api/audioProcessing/transcribe"); len(legacy) != 0 {
		t.Fatalf("legacy transcribe POSTs = %d, want 0", len(legacy))
	}
	service := fake.posts("/v1/ai/audio")
	if len(service) != 2 {
		t.Fatalf("RhinAPI transcribe POSTs = %d, want 2 (pre-AI + action)", len(service))
	}
	for i, body := range service {
		if !bytes.Equal(body, audio) {
			t.Fatalf("transcribe POST %d body = %d bytes, want the quoted %d", i, len(body), len(audio))
		}
	}
	for _, r := range fake.recorded() {
		if strings.Contains(r, "/evil") {
			t.Fatalf("model-supplied URL was fetched: %q", r)
		}
	}
	if len(replies.texts) != 1 || replies.texts[0] != "halo dunia" {
		t.Fatalf("replies = %q, want the transcript", replies.texts)
	}
	rows := bridgeLedger(t, a)
	if len(rows) != 2 || rows[0].Status != "committed" || rows[1].Command != "transcribe" ||
		rows[1].Cost != 5 || rows[1].Status != "committed" || rows[1].Refunded != 0 {
		t.Fatalf("ledger = %+v, want both leases committed once", rows)
	}
	if passiveCommandCount(t, a, passiveUser) != 2 {
		t.Fatalf("command count = %d", passiveCommandCount(t, a, passiveUser))
	}

	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if len(fake.posts("/v1/ai/audio")) != 2 ||
		len(replies.texts) != 1 || len(bridgeLedger(t, a)) != 2 {
		t.Fatal("redelivery replayed transcription, replied again or charged again")
	}
}

// TestAIBridgeWhatMusicReturnsRealMatch is the .whatmusic happy path: the same
// pre-AI transcript gate, then the real RhinAPI audio POST and a text reply.
func TestAIBridgeWhatMusicReturnsRealMatch(t *testing.T) {
	a, replies, _, fake := bridgeProviderApp(t)
	audio := []byte("ID3voice-note-bytes")
	a.pending.cmdDeps.DownloadMedia = (&bridgeMediaDownload{}).fn(audio, "audio/mpeg")
	fake.serve = func(req *http.Request, _ []byte) *http.Response {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/ai/audio" {
			if req.URL.Query().Get("mode") == "transcribe" {
				return bridgeHTTPResponse(req, http.StatusOK, "application/json",
					[]byte(`{"data":{"mode":"transcribe","text":"lirik lagu ini"},"meta":{"request_id":"req-audio-pre","provider":"termai","attempts":1,"cached":false,"latency_ms":1}}`))
			}
			return bridgeHTTPResponse(req, http.StatusOK, "application/json",
				[]byte(`{"data":{"mode":"whatmusic","title":"Hati","artist":"Nadin"},"meta":{"request_id":"req-audio","provider":"termai","attempts":1,"cached":false,"latency_ms":1}}`))
		}
		return bridgeHTTPResponse(req, http.StatusNotFound, "text/plain", nil)
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_whatmusic", `{}`))
	event := passiveEvent("wm-ok", passiveChat, passiveUser, passiveQuoted("lagu apa ini", passiveAudio()))
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_whatmusic") {
		t.Fatal("action_whatmusic not offered")
	}
	posts := fake.posts("/v1/ai/audio")
	if len(posts) != 2 {
		t.Fatalf("audio POSTs = %d, want pre-AI transcribe + whatmusic", len(posts))
	}
	for i, body := range posts {
		if !bytes.Equal(body, audio) {
			t.Fatalf("audio POST %d body = %d bytes, want the quoted audio", i, len(body))
		}
	}
	if len(fake.posts("/api/audioProcessing/whatmusic")) != 0 {
		t.Fatal("legacy whatmusic endpoint was called")
	}
	if len(replies.texts) != 1 || replies.texts[0] != "Nadin, Hati" {
		t.Fatalf("replies = %q, want the matched song", replies.texts)
	}
	rows := bridgeLedger(t, a)
	if len(rows) != 2 || rows[0].Status != "committed" || rows[1].Command != "whatmusic" ||
		rows[1].Cost != 5 || rows[1].Status != "committed" || rows[1].Refunded != 0 {
		t.Fatalf("ledger = %+v, want both leases committed once", rows)
	}
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if len(fake.posts("/v1/ai/audio")) != 2 || len(replies.texts) != 1 {
		t.Fatal("redelivery replayed the recognition or replied again")
	}
}

// TestAIBridgeVideoEnhanceFailureSendsOneLine pins the nested failure contract:
// one admitted frame, one failure line. Nested actions run the full child
// pipeline, which today emits the child's own bubble AND the parent's refund
// line. Root is internal/dispatch/nested.go:85 (ExecuteNested passes
// dispatchOptions without suppressFailureFeedback) — outside this lane's write
// scope, so this test states the dependency instead of editing it.
func TestAIBridgeVideoEnhanceFailureSendsOneLine(t *testing.T) {
	a, replies, _, fake := bridgeProviderApp(t)
	a.pending.cmdDeps.DownloadMedia = (&bridgeMediaDownload{}).fn(bridgeTinyMP4(), "video/mp4")
	fake.serve = func(req *http.Request, _ []byte) *http.Response {
		return bridgeHTTPResponse(req, http.StatusServiceUnavailable, "text/plain", nil)
	}
	bridgeWireAction(t, a, bridgeActionCall(t, "action_videoenhance", `{}`))
	_ = a.HandleInboundMessage(context.Background(), passiveEvent("vhd-one-line", passiveChat, passiveUser,
		passiveQuoted("enhance video ini", passiveVideo(""))))
	if len(replies.texts) != 1 {
		t.Fatalf("failure replies = %q, want exactly one line for one frame", replies.texts)
	}
	if replies.texts[0] == "" || strings.Contains(replies.texts[0], "kredit") {
		t.Fatalf("failure reply = %q, must state the real refund", replies.texts[0])
	}
	if rows := bridgeLedger(t, a); len(rows) != 2 || rows[0].Status != "refunded" ||
		rows[1].Command != "vhd" || rows[1].Refunded != 20 {
		t.Fatalf("ledger = %+v, want both leases refunded once", rows)
	}
}

// TestAIBridgeRemoveBgSendsGuardedResult is the .removebg happy path: the model
// action uploads the quoted image through RhinAPI tools.tourl, calls RhinAPI
// image-edit style=removebg and sends that binary image once.
func TestAIBridgeRemoveBgSendsGuardedResult(t *testing.T) {
	a, replies, sent, fake := bridgeProviderApp(t)
	png := bridgePNG(t)
	dl := &bridgeMediaDownload{}
	a.pending.cmdDeps.DownloadMedia = dl.fn(png, "image/png")
	fake.mediaProviderRoutes(png)
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_removebg", `{}`))
	event := passiveEvent("rmbg-ok", passiveChat, passiveUser, passiveQuoted("hapus background", passiveImage("")))
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_removebg") {
		t.Fatal("action_removebg not offered")
	}
	dl.assertQuotedMedia(t, ingest.MediaImage)
	reqs := fake.recorded()
	if len(reqs) != 2 || reqs[0] != "POST /v1/tools/tourl" ||
		reqs[1] != "GET /v1/ai/image-edit" {
		t.Fatalf("provider requests = %q", reqs)
	}
	posts := fake.posts("/v1/tools/tourl")
	if len(posts) != 1 || !bytes.Equal(posts[0], png) {
		t.Fatalf("upload POSTs = %d, want one raw quoted image body", len(posts))
	}
	images := sent.imageBytes()
	if len(images) != 1 || !bytes.Equal(images[0], png) {
		t.Fatalf("sent images = %d, want the provider result once", len(images))
	}
	if len(replies.texts) != 0 {
		t.Fatalf("success sent extra text: %q", replies.texts)
	}
	if rows := bridgeLedger(t, a); len(rows) != 2 || rows[1].Command != "removebg" ||
		rows[1].Cost != 8 || rows[1].Status != "committed" || rows[1].Refunded != 0 {
		t.Fatalf("ledger = %+v", rows)
	}
	// The media is the quoted WhatsApp leaf, not a fabricated id.
	if ids := sent.requestIDs(); len(ids) != 1 || ids[0] != "rmbg-ok" {
		t.Fatalf("sent quote ids = %q, want the admitted message id", ids)
	}
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if fake.count() != 2 || len(sent.imageBytes()) != 1 || len(bridgeLedger(t, a)) != 2 {
		t.Fatal("redelivery replayed provider work, resent media or charged again")
	}
}

// TestAIBridgeReminiSendsGuardedResult is the .remini happy path, including the
// actual processing-time caption from X-Rhin-Processing-Time metadata.
func TestAIBridgeReminiSendsGuardedResult(t *testing.T) {
	a, _, sent, fake := bridgeProviderApp(t)
	png := bridgePNG(t)
	a.pending.cmdDeps.DownloadMedia = (&bridgeMediaDownload{}).fn(png, "image/png")
	fake.mediaProviderRoutes(png)
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_remini", `{}`))
	event := passiveEvent("remini-ok", passiveChat, passiveUser, passiveQuoted("naikin kualitas", passiveImage("")))
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_remini") {
		t.Fatal("action_remini not offered")
	}
	reqs := fake.recorded()
	if len(reqs) != 2 || reqs[0] != "POST /v1/tools/tourl" ||
		reqs[1] != "GET /v1/ai/image-edit" {
		t.Fatalf("provider requests = %q", reqs)
	}
	if images := sent.imageBytes(); len(images) != 1 || !bytes.Equal(images[0], png) {
		t.Fatalf("sent images = %d, want the provider result once", len(images))
	}
	if caps := sent.captionsCopy(); len(caps) != 1 || caps[0] != "Response Time: 1.2s" {
		t.Fatalf("captions = %q", caps)
	}
	if rows := bridgeLedger(t, a); len(rows) != 2 || rows[1].Command != "remini" ||
		rows[1].Cost != 8 || rows[1].Status != "committed" {
		t.Fatalf("ledger = %+v", rows)
	}
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if fake.count() != 2 || len(sent.imageBytes()) != 1 {
		t.Fatal("redelivery replayed the provider")
	}
}

// TestAIBridgeObjectDetectionSendsCaption is the .objectdetection happy path:
// the detected-object caption and provider image are both delivered once.
func TestAIBridgeObjectDetectionSendsCaption(t *testing.T) {
	a, replies, sent, fake := bridgeProviderApp(t)
	png := bridgePNG(t)
	a.pending.cmdDeps.DownloadMedia = (&bridgeMediaDownload{}).fn(png, "image/png")
	fake.mediaProviderRoutes(png)
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_objectdetection", `{}`))
	event := passiveEvent("obj-ok", passiveChat, passiveUser, passiveQuoted("deteksi objek", passiveImage("")))
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_objectdetection") {
		t.Fatal("action_objectdetection not offered")
	}
	reqs := fake.recorded()
	if len(reqs) != 3 || reqs[0] != "POST /v1/tools/tourl" ||
		reqs[1] != "GET /v1/ai/detect" || reqs[2] != "GET /prov/obj.png" {
		t.Fatalf("provider requests = %q", reqs)
	}
	if images := sent.imageBytes(); len(images) != 1 || !bytes.Equal(images[0], png) {
		t.Fatalf("sent images = %d", len(images))
	}
	caps := sent.captionsCopy()
	if len(caps) != 1 || !strings.Contains(caps[0], "- *Jumlah objek*:") || !strings.Contains(caps[0], "- *Nama*: cat") ||
		!strings.Contains(caps[0], "- *Tingkat kecocokan*: 91%") || !strings.Contains(caps[0], "- *Posisi*: x 1, y 2, lebar 3, tinggi 4") {
		t.Fatalf("captions = %q", caps)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("success sent extra text: %q", replies.texts)
	}
	if rows := bridgeLedger(t, a); len(rows) != 2 || rows[1].Command != "objectdetection" ||
		rows[1].Cost != 5 || rows[1].Status != "committed" {
		t.Fatalf("ledger = %+v", rows)
	}
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if fake.count() != 3 || len(sent.imageBytes()) != 1 {
		t.Fatal("redelivery replayed the provider")
	}
}

// TestAIBridgeImg2PromptReturnsRealPrompt is the .img2prompt happy path: the
// provider's description is the delivered text and no media is sent.
func TestAIBridgeImg2PromptReturnsRealPrompt(t *testing.T) {
	a, replies, sent, fake := bridgeProviderApp(t)
	png := bridgePNG(t)
	a.pending.cmdDeps.DownloadMedia = (&bridgeMediaDownload{}).fn(png, "image/png")
	fake.mediaProviderRoutes(png)
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_img2prompt", `{}`))
	event := passiveEvent("i2p-ok", passiveChat, passiveUser, passiveQuoted("bikin prompt", passiveImage("")))
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_img2prompt") {
		t.Fatal("action_img2prompt not offered")
	}
	reqs := fake.recorded()
	if len(reqs) != 2 || reqs[0] != "POST /v1/tools/tourl" ||
		reqs[1] != "GET /v1/ai/image-text" {
		t.Fatalf("provider requests = %q", reqs)
	}
	if len(replies.texts) != 1 || replies.texts[0] != "a small red square" {
		t.Fatalf("replies = %q, want the provider prompt", replies.texts)
	}
	if images := sent.imageBytes(); len(images) != 0 {
		t.Fatal("text outcome sent media")
	}
	if rows := bridgeLedger(t, a); len(rows) != 2 || rows[1].Command != "img2prompt" ||
		rows[1].Cost != 1 || rows[1].Status != "committed" {
		t.Fatalf("ledger = %+v", rows)
	}
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if fake.count() != 2 || len(replies.texts) != 1 {
		t.Fatal("redelivery replayed the provider or replied again")
	}
}

// TestAIBridgeToURLReturnsUploadedLink is the .tourl happy path: the quoted media
// is uploaded through RhinAPI tools.tourl and the reply carries the actual URL
// without provider attribution.
func TestAIBridgeToURLReturnsUploadedLink(t *testing.T) {
	a, replies, _, fake := bridgeProviderApp(t)
	png := bridgePNG(t)
	a.pending.cmdDeps.DownloadMedia = (&bridgeMediaDownload{}).fn(png, "image/png")
	fake.mediaProviderRoutes(png)
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_tourl", `{}`))
	event := passiveEvent("tourl-ok", passiveChat, passiveUser, passiveQuoted("jadiin link", passiveImage("")))
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_tourl") {
		t.Fatal("action_tourl not offered")
	}
	reqs := fake.recorded()
	if len(reqs) != 1 || reqs[0] != "POST /v1/tools/tourl" {
		t.Fatalf("provider requests = %q, want one POST /v1/tools/tourl", reqs)
	}
	posts := fake.posts("/v1/tools/tourl")
	if len(posts) != 1 {
		t.Fatalf("upload POSTs = %d, want one raw body", len(posts))
	}
	if !bytes.Equal(posts[0], png) {
		t.Fatalf("upload body = %d bytes, want the exact %d quoted media bytes", len(posts[0]), len(png))
	}
	wantReply := "https://93.184.216.34/up/file.png"
	if len(replies.texts) != 0 || len(replies.sent) != 1 || !strings.Contains(replies.sent[0].String(), wantReply) || !strings.Contains(replies.sent[0].String(), "cta_url") {
		t.Fatal("expected upload CTA with the actual link and no separate reply")
	}
	if rows := bridgeLedger(t, a); len(rows) != 2 || rows[1].Command != "tourl" ||
		rows[1].Cost != 2 || rows[1].Status != "committed" {
		t.Fatalf("ledger = %+v", rows)
	}
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if len(fake.posts("/v1/tools/tourl")) != 1 || len(replies.sent) != 1 || len(replies.texts) != 0 {
		t.Fatal("redelivery replayed the upload or replied again")
	}
}

// TestAIBridgeSSWebSendsScreenshot is the .ssweb happy path: the URL that was in
// the message is screenshotted through the guarded GET and sent once.
func TestAIBridgeSSWebSendsScreenshot(t *testing.T) {
	a, replies, sent, fake := bridgeProviderApp(t)
	png := bridgePNG(t)
	fake.mediaProviderRoutes(png)
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_ssweb", `{"args":"https://example.com"}`))
	event := passiveEvent("ssweb-ok", passiveChat, passiveUser,
		bridgeTextEvent("ssweb-ok", "screenshot https://example.com dong"))
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_ssweb") {
		t.Fatal("action_ssweb not offered")
	}
	reqs := fake.recorded()
	if len(reqs) != 1 || !strings.HasPrefix(reqs[0], "GET /get/") ||
		!strings.Contains(reqs[0], "fullpage/https://example.com") {
		t.Fatalf("provider requests = %q", reqs)
	}
	if images := sent.imageBytes(); len(images) != 1 || !bytes.Equal(images[0], png) {
		t.Fatalf("sent images = %d", len(images))
	}
	if caps := sent.captionsCopy(); len(caps) != 1 || caps[0] != "nih, screenshot dari tautan lu ya" {
		t.Fatalf("captions = %q", caps)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("success sent extra text: %q", replies.texts)
	}
	if rows := bridgeLedger(t, a); len(rows) != 2 || rows[1].Command != "ssweb" ||
		rows[1].Cost != 5 || rows[1].Status != "committed" {
		t.Fatalf("ledger = %+v", rows)
	}
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if fake.count() != 1 || len(sent.imageBytes()) != 1 {
		t.Fatal("redelivery replayed the screenshot")
	}
}

// TestAIBridgeSSWebBlocksPrivateProviderAnswer proves the injected lookup cannot
// weaken the guard: when the fixed host resolves to a private address the
// request is refused before the transport runs and the child lease is refunded.
func TestAIBridgeSSWebBlocksPrivateProviderAnswer(t *testing.T) {
	a, _, _, fake := bridgeProviderApp(t)
	png := bridgePNG(t)
	fake.serve = func(req *http.Request, _ []byte) *http.Response {
		return bridgeHTTPResponse(req, http.StatusOK, "image/png", png)
	}
	a.pending.cmdDeps.ProviderLookup = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("10.0.0.9")}, nil
	}
	bridgeWireAction(t, a, bridgeActionCall(t, "action_ssweb", `{"args":"https://example.com"}`))
	event := passiveEvent("ssweb-private", passiveChat, passiveUser,
		bridgeTextEvent("ssweb-private", "screenshot https://example.com dong"))
	if got := a.HandleInboundMessage(context.Background(), event); got == dispatch.ResultOK {
		t.Fatal("private provider answer reported OK")
	}
	if fake.count() != 0 {
		t.Fatalf("provider requests = %d, want none after a private answer", fake.count())
	}
	if rows := bridgeLedger(t, a); len(rows) != 2 || rows[1].Command != "ssweb" ||
		rows[1].Status != "refunded" || rows[1].Refunded != rows[1].Cost {
		t.Fatalf("ledger = %+v, want the ssweb lease fully refunded", rows)
	}
	if passiveCommandCount(t, a, passiveUser) != 0 {
		t.Fatal("blocked screenshot counted a command")
	}
}
