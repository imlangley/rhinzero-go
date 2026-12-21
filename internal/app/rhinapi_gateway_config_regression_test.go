// rhinapi_gateway_config_regression_test.go pins the 2026-12-18 device report:
// .removebg answered "fitur ini belum aktif..." because the runtime had no
// RhinAPI client (RHINAPI_BASE_URL/RHINAPI_API_KEY missing from the deployed
// env), the same cause behind .stalk/.kbbi "Layanan belum tersedia.". These
// tests boot through the real env -> client wiring and exercise the same three
// command families; they also pin the unconfigured copy and prove no provider
// work starts before the missing-client gate.
package app

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestRhinAPIGatewayEnvWiringRemoveBGStalkKBBI(t *testing.T) {
	png := bridgePNG(t)
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer rhinapi-env-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tools/tourl":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Request-ID", "req-tourl")
			w.Header().Set("X-Rhin-Provider", "catbox")
			_, _ = io.WriteString(w, `{"data":{"url":"https://93.184.216.34/up/file.png","filename":"file.png","size":4},"meta":{"request_id":"req-tourl","provider":"catbox","attempts":1}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/ai/image-edit":
			if r.URL.Query().Get("style") != "removebg" || r.URL.Query().Get("image_url") != "https://93.184.216.34/up/file.png" {
				http.Error(w, "unexpected image-edit query", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("X-Request-ID", "req-removebg")
			w.Header().Set("X-Rhin-Provider", "termai")
			w.Header().Set("X-Rhin-Attempts", "1")
			_, _ = w.Write(png)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/profile/public":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"platform":"mlbb","username":"34032190","name":"Player Satu","server":"2048","region":"ID"},"meta":{"request_id":"req-profile","provider":"prexzy","attempts":1}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/search/dictionary":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"title":"hebat","definitions":["sangat baik"],"source":"kbbi"},"meta":{"request_id":"req-kbbi","provider":"siasat","attempts":1}}`)
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	env := testEnv(t)
	env.RhinAPIBaseURL = srv.URL
	env.RhinAPIAPIKey = "rhinapi-env-key"
	// Other providers stay independent and must never be used as a fallback.
	env.APIBaseURL = "http://rhinai.invalid:1"
	env.APIKey = "rhinai-chat-key"
	env.XTermAPIKey = "xterm-key-must-not-be-used"
	env.XTermAPIURL = "http://xterm.invalid:1"

	a, replies := rhinAPINativeApp(t, env)
	deps := a.pending.cmdDeps
	if deps.RhinAPI == nil {
		t.Fatal("Boot did not wire RhinAPI from RHINAPI_BASE_URL/RHINAPI_API_KEY")
	}
	sent := &bridgeSentMedia{}
	deps.Media = sent
	deps.ProviderLookup = bridgePublicLookup()
	dl := &bridgeMediaDownload{}
	deps.DownloadMedia = dl.fn(png, "image/png")
	nativeSeedUser(t, a, nativeUser)

	// The reported failure: photo + caption `.removebg`.
	if got := a.HandleInboundMessage(context.Background(),
		bridgeImageEvent("removebg-env-1", nativeUser, nativeUser, ".removebg")); got != dispatch.ResultOK {
		t.Fatalf("removebg dispatch = %v", got)
	}
	if images := sent.imageBytes(); len(images) != 1 || !bytes.Equal(images[0], png) {
		t.Fatalf("removebg sent images = %d, want provider result once", len(images))
	}
	if len(dl.envelopes) != 1 || dl.envelopes[0].Media.Kind != ingest.MediaImage {
		t.Fatalf("removebg download envelopes = %+v, want one attached image", dl.envelopes)
	}

	// The compared nil-client families: `.cekmlbb <id> <zone>` and `.kbbi`.
	for _, tc := range []struct {
		id, text, wantReply string
	}{
		{"cekmlbb-env-1", ".cekmlbb 34032190 2048", "Player Satu"},
		{"kbbi-env-1", ".kbbi hebat", "sangat baik"},
	} {
		replies.texts = nil
		if got := a.HandleInboundMessage(context.Background(),
			dmEvent(tc.id, nativeUser, nativeUser, tc.text)); got != dispatch.ResultOK {
			t.Fatalf("%s dispatch = %v", tc.text, got)
		}
		joined := strings.Join(replies.texts, "\n")
		if !strings.Contains(joined, tc.wantReply) {
			t.Fatalf("%s reply = %q, want %q", tc.text, joined, tc.wantReply)
		}
		if strings.Contains(joined, "belum aktif") || strings.Contains(joined, "belum tersedia") {
			t.Fatalf("%s still reported unconfigured: %q", tc.text, joined)
		}
	}

	mu.Lock()
	gotCalls := append([]string(nil), calls...)
	mu.Unlock()
	if len(gotCalls) != 4 {
		t.Fatalf("RhinAPI calls = %q, want upload + removebg + profile + dictionary", gotCalls)
	}
	if gotCalls[0] != "POST /v1/tools/tourl?" {
		t.Errorf("upload call = %q", gotCalls[0])
	}
	if !strings.Contains(gotCalls[1], "GET /v1/ai/image-edit?") ||
		!strings.Contains(gotCalls[1], "style=removebg") ||
		!strings.Contains(gotCalls[1], "image_url=https%3A%2F%2F93.184.216.34%2Fup%2Ffile.png") {
		t.Errorf("image-edit call = %q", gotCalls[1])
	}
	if !strings.Contains(gotCalls[2], "GET /v1/profile/public?") ||
		!strings.Contains(gotCalls[2], "platform=mlbb") ||
		!strings.Contains(gotCalls[2], "username=34032190") ||
		!strings.Contains(gotCalls[2], "zone=2048") {
		t.Errorf("profile call = %q", gotCalls[2])
	}
	if gotCalls[3] != "GET /v1/search/dictionary?q=hebat" {
		t.Errorf("dictionary call = %q", gotCalls[3])
	}
	for _, call := range gotCalls {
		if strings.Contains(call, "rhinapi-env-key") || strings.Contains(call, "rhinai-chat-key") {
			t.Errorf("API key leaked into query: %q", call)
		}
	}
}

func TestRhinAPIGatewayMissingEnvReportsUnavailableWithoutWork(t *testing.T) {
	env := testEnv(t)
	env.RhinAPIBaseURL = ""
	env.RhinAPIAPIKey = ""
	env.XTermAPIKey = "xterm-key-must-not-be-used"
	env.XTermAPIURL = "http://127.0.0.1:1"

	a, replies := rhinAPINativeApp(t, env)
	deps := a.pending.cmdDeps
	if deps.RhinAPI != nil {
		t.Fatal("Boot wired RhinAPI without RHINAPI_BASE_URL")
	}
	sent := &bridgeSentMedia{}
	deps.Media = sent
	deps.ProviderLookup = bridgePublicLookup()
	dl := &bridgeMediaDownload{}
	deps.DownloadMedia = dl.fn(bridgePNG(t), "image/png")
	nativeSeedUser(t, a, nativeUser)

	for _, tc := range []struct {
		name, id, text, want string
		image                bool
	}{
		{"removebg", "removebg-missing-env", ".removebg", "fitur ini belum aktif", true},
		{"cekmlbb", "cekmlbb-missing-env", ".cekmlbb 34032190 2048", "layanannya belum nyala nih", false},
		{"kbbi", "kbbi-missing-env", ".kbbi hebat", "layanannya belum nyala nih", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies.texts = nil
			event := dmEvent(tc.id, nativeUser, nativeUser, tc.text)
			if tc.image {
				event = bridgeImageEvent(tc.id, nativeUser, nativeUser, tc.text)
			}
			if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultOK {
				t.Fatalf("dispatch = %v", got)
			}
			joined := strings.Join(replies.texts, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("reply = %q, want %q", joined, tc.want)
			}
			if strings.Contains(joined, "RHINAPI_") || strings.Contains(joined, "XTERM") {
				t.Fatalf("hint leaked env name: %q", joined)
			}
		})
	}
	if len(dl.envelopes) != 0 || len(sent.imageBytes()) != 0 {
		t.Fatalf("unconfigured runtime did work: downloads=%d images=%d", len(dl.envelopes), len(sent.imageBytes()))
	}
}
